#!/usr/bin/env bash
# The NVIDIA kernel module check (scripts/release/nonfree-kernel-check.sh)
# on a machine outside GitHub, with an alert through a hook command. It
# follows scripts/release/metadata-watch.sh: a systemd user timer
# (scripts/release/watch/basalt-nonfree-kernel-watch.*), public data only,
# no secret.
#
#   scripts/release/nonfree-kernel-watch.sh                run the check
#   scripts/release/nonfree-kernel-watch.sh --on-failure   for the OnFailure= unit
#
# When a kernel of Fedora's updates waits for its module (check exit 2),
# when the check cannot read a channel (exit 1), and, unless
# OB_KERNEL_WATCH_AHEAD=0, when an updates-testing kernel has no module yet
# (exit 3, build ahead), it runs OB_WATCH_HOOK (a command, for example one
# that sends a mail or a phone alert) with the check's report on its
# standard input and exits 3. Without OB_WATCH_HOOK the result only reaches
# the exit status and the journal; it says so at the start. Any other way
# of ending (a timeout, a crash, a hook that failed) is left to the unit's
# OnFailure=, which runs --on-failure: that sends the hook a short report
# unless the run already did (exit 3). When everything is covered it
# touches OB_WATCH_OK_FILE and runs OB_WATCH_OK_HOOK, when set (a
# heartbeat). The hook runs on every run that finds something, so a kernel
# that keeps waiting is reported again each run.
# The check runs dnf in a Fedora container ($PODMAN, by default
# "sudo podman"; PODMAN=podman for rootless podman) or, with
# OB_KERNEL_CHECK_HOST=1, on this host (Fedora or Basalt OS).
source "$(dirname "$0")/../lib.sh"

: "${OB_KERNEL_WATCH_AHEAD:=1}"

# run_hook: OB_WATCH_HOOK with the report on stdin; 0 when it ran.
run_hook() {
  [[ -n "${OB_WATCH_HOOK:-}" ]] || return 1
  bash -c "$OB_WATCH_HOOK" || { log "OB_WATCH_HOOK failed"; return 1; }
}

if [[ "${1:-}" == --on-failure ]]; then
  # systemd sets these for an OnFailure= unit (systemd 251 and later).
  result="${MONITOR_SERVICE_RESULT:-unknown}" status="${MONITOR_EXIT_STATUS:-unknown}"
  if [[ "$result" == exit-code && "$status" == 3 ]]; then
    log "the watch found kernels waiting and its hook already sent them"
    exit 0
  fi
  printf 'FAIL the NVIDIA kernel module watch itself failed (result %s, exit status %s): see journalctl --user -u basalt-nonfree-kernel-watch.service\n' \
    "$result" "$status" | run_hook || die "the watch failed (result $result, exit status $status) and OB_WATCH_HOOK is not set or failed"
  exit 0
fi
[[ -n "$*" ]] && die "unknown argument $1"
[[ -n "${OB_WATCH_HOOK:-}" ]] ||
  log "WARNING: OB_WATCH_HOOK is not set: a waiting kernel will only show in the exit status and the journal, nobody is alerted"

report="$(mktemp)"
trap 'rm -f "$report"' EXIT
rc=0
"$(dirname "$0")/nonfree-kernel-check.sh" >"$report" 2>&1 || rc=$?
cat "$report" >&2
case "$rc" in
  0) ;;
  1) printf 'FAIL the NVIDIA kernel module check could not read every channel (above)\n' >>"$report" ;;
  2) printf 'FAIL a kernel of Fedora updates is waiting for its signed NVIDIA module (above): build, sign and publish it (docs/nvidia.md, Kernel module alert)\n' >>"$report" ;;
  3)
    if [[ "$OB_KERNEL_WATCH_AHEAD" == 1 ]]; then
      printf 'WARN an updates-testing kernel has no NVIDIA module yet (above): build it ahead of time with NONFREE_TESTING_KERNELS=1\n' >>"$report"
    else
      rc=0
    fi
    ;;
  *) die "the check ended with status $rc" ;;
esac
if [[ $rc != 0 ]]; then
  # Exit 3: the result is reported (OnFailure= then stays quiet).
  if run_hook <"$report"; then
    log "the NVIDIA kernel module check found something (status $rc); the hook was run"
    exit 3
  fi
  die "the NVIDIA kernel module check found something (status $rc)"
fi
if [[ -n "${OB_WATCH_OK_FILE:-}" ]]; then touch "$OB_WATCH_OK_FILE" || die "cannot touch $OB_WATCH_OK_FILE"; fi
if [[ -n "${OB_WATCH_OK_HOOK:-}" ]]; then bash -c "$OB_WATCH_OK_HOOK" <"$report" || die "OB_WATCH_OK_HOOK failed"; fi
log "every Fedora kernel has its NVIDIA module"
