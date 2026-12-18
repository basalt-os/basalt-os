#!/usr/bin/env bash
# Repository metadata watch that does not depend on GitHub's schedules.
# GitHub disables the scheduled workflows of a public repository after 60
# days without activity in it; the renewal (metadata-renew.yml) and the
# daily expiry check (metadata-expiry.yml) would then stop together, and
# nothing would say so. This runs on another machine (a systemd user timer,
# scripts/release/watch/), reads only public data and holds no secret:
#   - scripts/release/metadata-expiry.sh against https://obpkg.org with the
#     thresholds of metadata-expiry.yml;
#   - through GitHub's public API, that metadata-renew.yml and
#     metadata-expiry.yml are active (not disabled), and that
#     metadata-renew.yml ran in the last OB_WATCH_MAX_HOURS hours (default
#     50: a daily run plus a day of delay) without failing. An answer it
#     cannot read counts as a problem.
#
#   scripts/release/metadata-watch.sh                run the checks
#   scripts/release/metadata-watch.sh --on-failure   for the OnFailure= unit
#
# Every fetch gives up after OB_FETCH_MAX_TIME seconds (default 60), with
# OB_FETCH_RETRIES more tries (default 2) OB_FETCH_RETRY_DELAY seconds apart
# (default 5), so a server that never answers cannot hold it.
# On a problem it runs OB_WATCH_HOOK (a command, for example one that sends
# a mail or a phone alert) with the report on its standard input and exits
# 3. Without OB_WATCH_HOOK a problem only reaches the exit status and the
# journal; it says so at the start. Any other way of ending (a timeout, a
# crash, a hook that failed) is left to the unit's OnFailure=, which runs
# --on-failure: that sends the hook a short report unless the run already
# did (exit 3). When everything is fine it touches OB_WATCH_OK_FILE and runs
# OB_WATCH_OK_HOOK, when set: a heartbeat, so that a watch machine that
# stopped can be noticed elsewhere.
# OB_GITHUB_API (default https://api.github.com) and OB_GITHUB_REPO (default
# basalt-os/basalt-os) say where to look; OB_WATCH_NOW (epoch) replaces the
# current time, for tests.
# A disabled workflow is enabled again with
#   gh workflow enable metadata-renew.yml --repo basalt-os/basalt-os
# (and the same for metadata-expiry.yml).
source "$(dirname "$0")/../lib.sh"

: "${OB_GITHUB_API:=https://api.github.com}"
: "${OB_GITHUB_REPO:=basalt-os/basalt-os}"
: "${OB_WATCH_MAX_HOURS:=50}"
: "${OB_FETCH_MAX_TIME:=60}"
: "${OB_FETCH_RETRIES:=2}"
: "${OB_FETCH_RETRY_DELAY:=5}"
for v in OB_WATCH_MAX_HOURS OB_FETCH_MAX_TIME OB_FETCH_RETRIES OB_FETCH_RETRY_DELAY; do
  [[ "${!v}" =~ ^[0-9]{1,4}$ ]] || die "$v must be a number"
done
export OB_FETCH_MAX_TIME OB_FETCH_RETRIES OB_FETCH_RETRY_DELAY

# run_hook: OB_WATCH_HOOK with the report on stdin; 0 when it ran.
run_hook() {
  [[ -n "${OB_WATCH_HOOK:-}" ]] || return 1
  bash -c "$OB_WATCH_HOOK" || { log "OB_WATCH_HOOK failed"; return 1; }
}

if [[ "${1:-}" == --on-failure ]]; then
  # systemd sets these for an OnFailure= unit (systemd 251 and later).
  result="${MONITOR_SERVICE_RESULT:-unknown}" status="${MONITOR_EXIT_STATUS:-unknown}"
  if [[ "$result" == exit-code && "$status" == 3 ]]; then
    log "the watch found problems and its hook already sent them"
    exit 0
  fi
  printf 'FAIL the repository metadata watch itself failed (result %s, exit status %s): see journalctl --user -u basalt-metadata-watch.service\n' \
    "$result" "$status" | run_hook || die "the watch failed (result $result, exit status $status) and OB_WATCH_HOOK is not set or failed"
  exit 0
fi
[[ -n "$*" ]] && die "unknown argument $1"
[[ -n "${OB_WATCH_HOOK:-}" ]] ||
  log "WARNING: OB_WATCH_HOOK is not set: a problem will only show in the exit status and the journal, nobody is alerted"
for c in curl python3; do command -v "$c" >/dev/null || die "$c not installed"; done
now="${OB_WATCH_NOW:-$(date +%s)}"
api_proto='=https'
[[ "$OB_GITHUB_API" == http://* ]] && api_proto='=http,https'

report="$(mktemp)"
trap 'rm -f "$report"' EXIT
problems=0
problem() { echo "FAIL $1" | tee -a "$report"; problems=$((problems + 1)); }

# 1. The published metadata, as the expiry workflow checks it.
if out="$("$(dirname "$0")/metadata-expiry.sh" --min-days 10 --scheduled-min-days 4 2>&1)"; then
  printf '%s\n' "$out" >>"$report"
else
  printf '%s\n' "$out" >>"$report"
  problem "metadata-expiry.sh: the published repository metadata needs attention (above)"
fi

# api PATH: a GitHub API answer as JSON on stdout, empty on failure.
api() {
  curl -fsSL --proto "$api_proto" --max-time "$OB_FETCH_MAX_TIME" --retry "$OB_FETCH_RETRIES" --retry-delay "$OB_FETCH_RETRY_DELAY" \
    --retry-all-errors -H 'Accept: application/vnd.github+json' "$OB_GITHUB_API/repos/$OB_GITHUB_REPO/$1" 2>/dev/null || true
}
# 2. The workflows: enabled, and the renewal ran recently.
for wf in metadata-renew.yml metadata-expiry.yml; do
  state="$(api "actions/workflows/$wf" | python3 -c 'import json,sys
try: print(json.load(sys.stdin).get("state", ""))
except Exception: print("")')"
  case "$state" in
    active) echo "ok   $wf is active" >>"$report" ;;
    "") problem "$wf: cannot read its state from the GitHub API" ;;
    *) problem "$wf is $state: enable it again (gh workflow enable $wf --repo $OB_GITHUB_REPO)" ;;
  esac
done
created="" conclusion=""
read -r created conclusion < <(api "actions/workflows/metadata-renew.yml/runs?per_page=5&status=completed" | python3 -c 'import json,sys
try:
    r = json.load(sys.stdin)["workflow_runs"][0]
    print(r["created_at"], r["conclusion"])
except Exception:
    print("none none")') || true
created_at=""
[[ -n "$created" && "$created" != none ]] && created_at="$(date -d "$created" +%s 2>/dev/null || true)"
if [[ -z "$created" || "$created" == none ]]; then
  problem "metadata-renew.yml: cannot read its last completed run from the GitHub API"
elif ! [[ "$created_at" =~ ^[0-9]+$ ]]; then
  problem "metadata-renew.yml: cannot read the time of its last run (\"$created\")"
else
  age=$(( (now - created_at) / 3600 ))
  if (( age > OB_WATCH_MAX_HOURS )); then
    problem "metadata-renew.yml: last completed run $created, $age hours ago (more than $OB_WATCH_MAX_HOURS)"
  elif [[ "$conclusion" != success ]]; then
    problem "metadata-renew.yml: last run $created ended with \"$conclusion\": see its annotations"
  else
    echo "ok   metadata-renew.yml ran $age hours ago ($conclusion)" >>"$report"
  fi
fi

if (( problems > 0 )); then
  # Exit 3: the problems are reported (OnFailure= then stays quiet).
  # Without a hook, or when it fails, any other status lets OnFailure= try.
  if run_hook <"$report"; then
    log "$problems problem(s) with the repository metadata or its workflows; the hook was run"
    exit 3
  fi
  die "$problems problem(s) with the repository metadata or its workflows"
fi
if [[ -n "${OB_WATCH_OK_FILE:-}" ]]; then touch "$OB_WATCH_OK_FILE" || die "cannot touch $OB_WATCH_OK_FILE"; fi
if [[ -n "${OB_WATCH_OK_HOOK:-}" ]]; then bash -c "$OB_WATCH_OK_HOOK" <"$report" || die "OB_WATCH_OK_HOOK failed"; fi
log "repository metadata and its workflows are fine"
