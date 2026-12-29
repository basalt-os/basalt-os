#!/usr/bin/env bash
# Tests of scripts/release/promote.sh against a local mirror of fake
# packages (OB_PROMOTE_MIRROR): listed RPMs and their source RPMs are
# copied as they are and recorded in PUBLISHED, a list whose last line has
# no newline is read whole, and wrong lines are refused. No network.
#
#   scripts/release/tests/promote-test.sh
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
command -v rpmbuild >/dev/null || { echo "promote-test: rpmbuild not installed, skipped" >&2; exit 0; }
# shellcheck source=scripts/release/tests/fake-rpm.sh
source "$here/fake-rpm.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
export ENV_FILE=/dev/null
fails=0 pass=0
eq() { if [[ "$2" == "$3" ]]; then pass=$((pass + 1)); else printf 'FAIL %s: expected [%s], got [%s]\n' "$1" "$2" "$3" >&2; printf '%s\n' "$out" | sed 's/^/    /' >&2; fails=$((fails + 1)); fi; }
has() { if [[ "$out" == *"$2"* ]]; then pass=$((pass + 1)); else printf 'FAIL %s: [%s] not in output\n' "$1" "$2" >&2; printf '%s\n' "$out" | sed 's/^/    /' >&2; fails=$((fails + 1)); fi; }

# The mirror of basalt-testing: binary and source trees.
m="$tmp/mirror"
mkdir -p "$m/44/x86_64/repodata" "$m/44/source/repodata"
fake_rpm "$tmp/built" pkg-a 1.0 2
fake_rpm "$tmp/built" pkg-b 2.1 1
mv "$tmp/built"/*.src.rpm "$m/44/source/"
mv "$tmp/built"/*.rpm "$m/44/x86_64/"
# A package of the published basalt set, as merge-published.sh leaves it.
fake_rpm "$tmp/published" pkg-c 3.0 1
fresh_in() {
  rm -rf "$tmp/in" && mkdir -p "$tmp/in"
  cp "$tmp/published/pkg-c-3.0-1.noarch.rpm" "$tmp/in/"
  (cd "$tmp/in" && sha256sum *.rpm >SHA256SUMS && cp SHA256SUMS PUBLISHED)
}
run() { rc=0; out="$(OB_PROMOTE_MIRROR="$m" "$here/../promote.sh" "$tmp/in" "$1" 2>&1)" || rc=$?; }

# Last line without a newline.
fresh_in
printf '# list\npkg-a 1.0-2 noarch\npkg-b 2.1-1 noarch' >"$tmp/list"
run "$tmp/list"
eq "promote exits 0" 0 "$rc"
eq "both packages, the last line without a newline too" "pkg-a-1.0-2.noarch.rpm pkg-a-1.0-2.src.rpm pkg-b-2.1-1.noarch.rpm pkg-b-2.1-1.src.rpm pkg-c-3.0-1.noarch.rpm" \
  "$(cd "$tmp/in" && ls *.rpm | LC_ALL=C sort | paste -sd' ')"
eq "PUBLISHED lists the published one and the four promoted" 5 "$(wc -l <"$tmp/in/PUBLISHED")"
eq "SHA256SUMS checks" 0 "$(cd "$tmp/in" && sha256sum -c --quiet SHA256SUMS >/dev/null 2>&1; echo $?)"
eq "copied byte-identical" yes "$(cmp -s "$m/44/x86_64/pkg-b-2.1-1.noarch.rpm" "$tmp/in/pkg-b-2.1-1.noarch.rpm" && echo yes || echo no)"

# Refusals.
fresh_in
printf 'pkg-a 1.0-3 noarch\n' >"$tmp/list"
run "$tmp/list"
eq "a version not in the channel: refused" 1 "$rc"
has "names it" "pkg-a-1.0-3.noarch is not in basalt-testing" "$out"
fresh_in
printf 'pkg-a 1.0-2\n' >"$tmp/list"
run "$tmp/list"
eq "a malformed line: refused" 1 "$rc"
fresh_in
cp "$m/44/x86_64/pkg-a-1.0-2.noarch.rpm" "$tmp/in/" && printf 'x' >>"$tmp/in/pkg-a-1.0-2.noarch.rpm"
(cd "$tmp/in" && sha256sum *.rpm >SHA256SUMS)
printf 'pkg-a 1.0-2 noarch\n' >"$tmp/list"
run "$tmp/list"
eq "the same file name with other content: refused" 1 "$rc"
has "says it is never replaced" "never replaced" "$out"
rm -rf "$tmp/in" && mkdir -p "$tmp/in" && : >"$tmp/in/SHA256SUMS"
run "$tmp/list"
eq "without merge-published first: refused" 1 "$rc"
# Nothing rebuilt and nothing published yet: an empty SHA256SUMS is fine.
rm -rf "$tmp/in" && mkdir -p "$tmp/in" && : >"$tmp/in/SHA256SUMS" && : >"$tmp/in/PUBLISHED"
printf 'pkg-a 1.0-2 noarch\n' >"$tmp/list"
run "$tmp/list"
eq "an empty SHA256SUMS is accepted" 0 "$rc"

printf 'promote-test: %d passed, %d failed\n' "$pass" "$fails" >&2
[[ $fails == 0 ]]
