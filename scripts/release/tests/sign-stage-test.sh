#!/usr/bin/env bash
# Tests of the stage check of scripts/release/sign.sh: with OB_REPO=basalt
# a new basalt-release whose os-release says BASALT_STAGE=dev is refused
# before any key is read; a release stage passes that check, and a
# published one (PUBLISHED) is kept as it is. No key, no container: the
# runs that pass the check stop at the signer image (SIGN_PODMAN=false).
#
#   scripts/release/tests/sign-stage-test.sh
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
command -v rpmbuild >/dev/null || { echo "sign-stage-test: rpmbuild not installed, skipped" >&2; exit 0; }
# shellcheck source=scripts/release/tests/fake-rpm.sh
source "$here/fake-rpm.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
export ENV_FILE=/dev/null
fails=0 pass=0
has() { if [[ "$out" == *"$2"* ]]; then pass=$((pass + 1)); else printf 'FAIL %s: [%s] not in output\n' "$1" "$2" >&2; printf '%s\n' "$out" | sed 's/^/    /' >&2; fails=$((fails + 1)); fi; }
hasnt() { if [[ "$out" != *"$2"* ]]; then pass=$((pass + 1)); else printf 'FAIL %s: [%s] in output\n' "$1" "$2" >&2; printf '%s\n' "$out" | sed 's/^/    /' >&2; fails=$((fails + 1)); fi; }
input() { # input STAGE: IN_DIR with one basalt-release built with that stage
  rm -rf "$tmp/in" "$tmp/out"
  fake_rpm "$tmp/in" basalt-release 44 15 /usr/lib/os-release.d/os-release-server "NAME=\"Basalt OS\"
BASALT_STAGE=$1"
  rm -f "$tmp/in"/*.src.rpm
  (cd "$tmp/in" && sha256sum *.rpm >SHA256SUMS)
}
run() { rc=0; out="$(OB_REPO="${REPO:-basalt}" SIGN_PODMAN=false "$here/../sign.sh" --test-key "$tmp/in" "$tmp/out" 2>&1)" || rc=$?; }

input dev
run
has "basalt-release built with stage dev: refused" "was built with BASALT_STAGE=dev"
input alpha.1
run
hasnt "alpha.1 passes the stage check" "BASALT_STAGE=dev"
has "the stage is logged" "BASALT_STAGE=alpha.1"
input dev
REPO=basalt-testing run
hasnt "another repository is not checked" "BASALT_STAGE=dev"
input dev
(cd "$tmp/in" && sha256sum *.rpm >PUBLISHED)
run
hasnt "a published basalt-release is kept as it is" "was built with BASALT_STAGE=dev"

printf 'sign-stage-test: %d passed, %d failed\n' "$pass" "$fails" >&2
[[ $fails == 0 ]]
