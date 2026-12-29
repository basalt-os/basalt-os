#!/usr/bin/env bash
# Tests of scripts/release/closure-expect.sh, the version check of
# closure-check.sh --expect: a promoted tree must hold exactly the listed
# builds as its newest ones, and dnf must resolve those. No container.
#
#   scripts/release/tests/closure-expect-test.sh
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
cmp="$here/../closure-expect.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fails=0 pass=0
run() { rc=0; out="$("$cmp" "$@" 2>&1)" || rc=$?; }
eq() { if [[ "$2" == "$3" ]]; then pass=$((pass + 1)); else printf 'FAIL %s: expected [%s], got [%s]\n' "$1" "$2" "$3" >&2; printf '%s\n' "$out" | sed 's/^/    /' >&2; fails=$((fails + 1)); fi; }
has() { if [[ "$out" == *"$2"* ]]; then pass=$((pass + 1)); else printf 'FAIL %s: [%s] not in output\n' "$1" "$2" >&2; printf '%s\n' "$out" | sed 's/^/    /' >&2; fails=$((fails + 1)); fi; }

cat >"$tmp/expect" <<'L'
# promotion list
basalt-desktop 0.11.2-1.fc44 noarch
basalt-gate 0.3.3-2.fc44 x86_64
basalt-shell-niri 0.11.2-1.fc44 noarch

basalt-release 44-15.fc44 noarch
L
cat >"$tmp/latest" <<'L'
basalt-desktop 0.11.2-1.fc44 noarch
basalt-gate 0.3.3-2.fc44 x86_64
basalt-shell-niri 0.11.2-1.fc44 noarch
basalt-release 44-15.fc44 noarch
L
cat >"$tmp/resolved" <<'L'
basalt-desktop 0.11.2-1.fc44 noarch basalt
basalt-gate 0.3.3-2.fc44 x86_64 basalt
basalt-release 44-15.fc44 noarch basalt
basalt-llm 0.3.0-1.fc44 x86_64 basalt
L
run "$tmp/expect" "$tmp/latest" "$tmp/resolved"
eq "the promoted tree passes" 0 "$rc"

# A dropped promotion line: the tree keeps the older build of basalt-gate.
sed 's/^basalt-gate .*/basalt-gate 0.2.0-1.fc44 x86_64/' "$tmp/latest" >"$tmp/latest.old"
sed 's/^basalt-gate .*/basalt-gate 0.2.0-1.fc44 x86_64 basalt/' "$tmp/resolved" >"$tmp/resolved.old"
run "$tmp/expect" "$tmp/latest.old" "$tmp/resolved.old"
eq "an older build in the tree fails" 1 "$rc"
has "names the newest build" "basalt-gate.x86_64: the newest build in the tree is 0.2.0-1.fc44, the release expects 0.3.3-2.fc44" "$out"
has "names the resolved build" "resolved basalt-gate.x86_64 0.2.0-1.fc44 from basalt" "$out"

# A package that is not installed by either desktop is still checked.
grep -v '^basalt-shell-niri ' "$tmp/latest" >"$tmp/latest.noniri"
run "$tmp/expect" "$tmp/latest.noniri" "$tmp/resolved"
eq "a missing package fails" 1 "$rc"
has "names it" "basalt-shell-niri.noarch 0.11.2-1.fc44: not in the tree" "$out"

# A newer build than expected (an unplanned one) fails too.
sed 's/^basalt-release .*/basalt-release 44-16.fc44 noarch/' "$tmp/latest" >"$tmp/latest.new"
run "$tmp/expect" "$tmp/latest.new" "$tmp/resolved"
eq "a different newest build fails" 1 "$rc"

# A broken or contradictory list.
printf 'basalt-gate 0.3.3-2.fc44\n' >"$tmp/bad"
run "$tmp/bad" "$tmp/latest" "$tmp/resolved"
eq "a malformed line fails" 1 "$rc"
printf 'basalt-gate 0.3.3-2.fc44 x86_64\nbasalt-gate 0.3.3-3.fc44 x86_64\n' >"$tmp/twice"
run "$tmp/twice" "$tmp/latest" "$tmp/resolved"
eq "a package listed twice with two versions fails" 1 "$rc"
printf '# nothing\n' >"$tmp/empty"
run "$tmp/empty" "$tmp/latest" "$tmp/resolved"
eq "an empty list fails" 1 "$rc"

# The release lists in the tree are well-formed.
rel="$here/../promotions"
for f in "$rel"/*.list; do
  bad="$(awk '$0 !~ /^[[:space:]]*(#|$)/ && (NF != 3 || $2 !~ /^[0-9A-Za-z._+~^]+-[0-9A-Za-z._+~^]+$/ || $3 !~ /^(noarch|x86_64)$/)' "$f")"
  eq "$(basename "$f"): every line is <name> <version>-<release> <arch>" "" "$bad"
done

printf 'closure-expect-test: %d passed, %d failed\n' "$pass" "$fails" >&2
[[ $fails == 0 ]]
