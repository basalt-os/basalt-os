#!/usr/bin/env bash
# The earlier name of scripts/release/nonfree-kernel-check.sh, kept for
# the commands that call it. It runs that check with the same arguments
# and keeps this script's exit status: it fails when machines are held
# back or the check cannot run (nonfree-kernel-check.sh exit 2 or 1), and
# an updates-testing kernel without a module (exit 3) is a warning only.
#
#   scripts/release/nonfree-kernels.sh [REPO...]
rc=0
"$(dirname "$0")/nonfree-kernel-check.sh" "$@" || rc=$?
[[ $rc == 3 ]] && rc=0
exit "$rc"
