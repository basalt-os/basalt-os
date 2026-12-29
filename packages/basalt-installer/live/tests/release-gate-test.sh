#!/usr/bin/env bash
# Tests of the release gate of build-live.sh: what a release build
# (BASALT_STAGE other than dev) refuses before it builds or downloads
# anything. No container, no network: every case stops at the gate or at
# the first check after it (a staging tree that does not exist).
#
#   packages/basalt-installer/live/tests/release-gate-test.sh
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
build="$here/../build-live.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fails=0 pass=0
run() { # run ENV...: build-live.sh output in $out (every case here stops with an error)
  out="$(env -i PATH="$PATH" HOME="$tmp" ENV_FILE=/dev/null BUILD_DIR="$tmp/build" PODMAN=false LIVE_PROFILE=desktop "$@" "$build" 2>&1)" || true
}
has() { # has DESCRIPTION NEEDLE
  if [[ "$out" == *"$2"* ]]; then pass=$((pass + 1)); else
    printf 'FAIL %s: [%s] not in output\n' "$1" "$2" >&2; printf '%s\n' "$out" | sed 's/^/    /' >&2; fails=$((fails + 1)); fi
}
hasnt() { # hasnt DESCRIPTION NEEDLE
  if [[ "$out" != *"$2"* ]]; then pass=$((pass + 1)); else
    printf 'FAIL %s: [%s] in output\n' "$1" "$2" >&2; printf '%s\n' "$out" | sed 's/^/    /' >&2; fails=$((fails + 1)); fi
}
stage=(BASALT_STAGE=alpha.1 LIVE_SOURCE=staging LIVE_STAGING_DIR="$tmp/no-such-tree")

# The default plan and no extra kernel argument pass the gate (and stop at
# the missing staging tree).
run "${stage[@]}"
has "default release build passes the gate" "no $tmp/no-such-tree"

# A plan that turns basalt-testing on (YAML, other spellings, JSON).
for plan in "repos:\n  testing: true" "repos:\n  testing: True" "repos:\n  'testing': yes" '{"repos": {"testing": true}}'; do
  rm -rf "$tmp/plans" && mkdir "$tmp/plans" && printf "edition: desktop\n$plan\n" >"$tmp/plans/default.yaml"
  run "${stage[@]}" LIVE_PLANS="$tmp/plans"
  has "plan with testing on is refused ($plan)" "never turns basalt-testing on"
done
printf 'edition: desktop\nrepos:\n  testing: false\n' >"$tmp/plans/default.yaml"
run "${stage[@]}" LIVE_PLANS="$tmp/plans"
hasnt "a plan with testing off passes" "never turns basalt-testing on"

# Another repository on the boot line.
run "${stage[@]}" LIVE_CMDLINE="quiet basalt.inst.repo=http://192.0.2.1/basalt"
has "basalt.inst.repo= is refused" "remove basalt.inst.repo="
run "${stage[@]}" LIVE_CMDLINE="quiet basalt.inst.hostname=lab"
hasnt "other boot arguments pass" "basalt.inst.repo"

# What the gate already refused.
run BASALT_STAGE=alpha.1 LIVE_SOURCE=local REPO_DIR="$tmp/repo"
has "a local repository is refused" "is built from signed trees"
run "${stage[@]}" LIVE_TESTING=1
has "basalt-testing on is refused" "official channel only"

# A development build is not held to it.
rm -rf "$tmp/plans" && mkdir "$tmp/plans" && printf 'repos:\n  testing: true\n' >"$tmp/plans/default.yaml"
run LIVE_SOURCE=staging LIVE_STAGING_DIR="$tmp/no-such-tree" LIVE_PLANS="$tmp/plans" LIVE_CMDLINE="basalt.inst.repo=http://192.0.2.1/x"
hasnt "development build: plan accepted" "never turns basalt-testing on"
hasnt "development build: boot line accepted" "remove basalt.inst.repo="

printf 'release-gate-test: %d passed, %d failed\n' "$pass" "$fails" >&2
[[ $fails == 0 ]]
