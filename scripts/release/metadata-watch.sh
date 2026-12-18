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
#     50: a daily run plus a day of delay) without failing.
#
#   scripts/release/metadata-watch.sh
#
# On any problem it exits 1, after running OB_WATCH_HOOK (a command, for
# example one that sends a mail or a phone alert) with the report on its
# standard input. OB_GITHUB_API (default https://api.github.com) and
# OB_GITHUB_REPO (default basalt-os/basalt-os) say where to look;
# OB_WATCH_NOW (epoch) replaces the current time, for tests.
# A disabled workflow is enabled again with
#   gh workflow enable metadata-renew.yml --repo basalt-os/basalt-os
# (and the same for metadata-expiry.yml).
source "$(dirname "$0")/../lib.sh"

: "${OB_GITHUB_API:=https://api.github.com}"
: "${OB_GITHUB_REPO:=basalt-os/basalt-os}"
: "${OB_WATCH_MAX_HOURS:=50}"
[[ "$OB_WATCH_MAX_HOURS" =~ ^[1-9][0-9]{0,3}$ ]] || die "OB_WATCH_MAX_HOURS must be a number of hours"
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
  curl -fsSL --proto "$api_proto" "${CURL_RETRY[@]}" -H 'Accept: application/vnd.github+json' "$OB_GITHUB_API/repos/$OB_GITHUB_REPO/$1" 2>/dev/null || true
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
read -r created conclusion < <(api "actions/workflows/metadata-renew.yml/runs?per_page=5&status=completed" | python3 -c 'import json,sys
try:
    r = json.load(sys.stdin)["workflow_runs"][0]
    print(r["created_at"], r["conclusion"])
except Exception:
    print("none none")') || true
if [[ "${created:-none}" == none ]]; then
  problem "metadata-renew.yml: no completed run found"
else
  age=$(( (now - $(date -d "$created" +%s)) / 3600 ))
  if (( age > OB_WATCH_MAX_HOURS )); then
    problem "metadata-renew.yml: last completed run $created, $age hours ago (more than $OB_WATCH_MAX_HOURS)"
  elif [[ "$conclusion" != success ]]; then
    problem "metadata-renew.yml: last run $created ended with \"$conclusion\": see its annotations"
  else
    echo "ok   metadata-renew.yml ran $age hours ago ($conclusion)" >>"$report"
  fi
fi

if (( problems > 0 )); then
  if [[ -n "${OB_WATCH_HOOK:-}" ]]; then
    bash -c "$OB_WATCH_HOOK" <"$report" || log "OB_WATCH_HOOK failed"
  fi
  die "$problems problem(s) with the repository metadata or its workflows"
fi
log "repository metadata and its workflows are fine"
