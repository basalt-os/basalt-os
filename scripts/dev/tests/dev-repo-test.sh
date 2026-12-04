#!/usr/bin/env bash
# Tests of scripts/dev/dev-repo.sh that need no build host and no network:
# how rpm orders dev builds against released packages (rpm's own
# comparison: rpmdev-vercmp, or rpm's Lua rpm.vercmp), which packages of
# the basalt-os tree carry the mark in the Release, the refusals, the build
# time that prune reads, and the lock with --wait.
#
#   scripts/dev/tests/dev-repo-test.sh
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
export BASALT_DEV_HOME="$work/home"
# shellcheck source=scripts/dev/dev-repo.sh
source "$here/../dev-repo.sh"

pass=0 fail=0
ok() { pass=$((pass + 1)); printf 'ok    %s\n' "$1"; }
nok() { fail=$((fail + 1)); printf 'FAIL  %s\n' "$1"; }

# vercmp A B: -1, 0 or 1 as rpm orders the two EVRs.
vercmp() {
  local rc=0
  if command -v rpmdev-vercmp >/dev/null; then
    rpmdev-vercmp "$1" "$2" >/dev/null || rc=$?
    case "$rc" in
      0) echo 0 ;;
      11) echo 1 ;;
      12) echo -1 ;;
      *) echo "rpmdev-vercmp $1 $2 failed ($rc)" >&2; return 1 ;;
    esac
  else
    rpm --eval "%{lua: print(rpm.vercmp('$1', '$2'))}"
  fi
}
command -v rpmdev-vercmp >/dev/null || command -v rpm >/dev/null || { echo "needs rpmdev-vercmp or rpm" >&2; exit 1; }

# newer A B WHY: A must sort above B.
newer() {
  if [[ "$(vercmp "$1" "$2")" == 1 ]]; then ok "$1 > $2 ($3)"; else nok "$1 > $2 ($3)"; fi
}

sha=0123456789abcdef0123456789abcdef01234567
t1=20261204100000 t2=20261204110000

printf '== ordering: mark in the Release (the Version is the pinned upstream one)\n'
rel1="$(dev_release 2 "$t1" "$sha")" rel2="$(dev_release 2 "$t2" "$sha")"
[[ "$rel1" == 2.0.dev20261204100000.g0123456789ab ]] && ok "dev_release: $rel1" || nok "dev_release: $rel1"
d1="0.5-$rel1.fc44" d2="0.5-$rel2.fc44"
newer "$d1" 0.5-1.fc44 "replaces Fedora's package of the same Version"
newer "$d1" 0.5-2.fc44 "sorts above the same Version-Release, Fedora's or ours"
newer "$d1" 0.5-2 "satisfies Requires: >= 0.5-2"
newer "$d2" "$d1" "a later dev build replaces an earlier one"
newer 0.5-3.fc44 "$d1" "the next Release replaces the dev build"
newer 0.5-2.1.fc44 "$d1" "a minor Release bump replaces the dev build"
newer 0.5.1-1.fc44 "$d1" "a new upstream Version replaces the dev build"
newer 0.6-1.fc44 "$d1" "a new upstream Version replaces the dev build"
newer "0.6-$(dev_release 2 "$t1" "$sha").fc44" 0.6-1.fc44 "swayfx dev over Fedora's swayfx"
newer "1.8.0-$(dev_release 1 "$t1" "$sha").fc44" 1.8.0-1.fc44 "basalt-voice-piper dev over the same release"
newer 0.5-1.fc44 0.5-0.fc44 "control"
# The trap the numeric 0 segment avoids: letters sort below letters of dist.
[[ "$(vercmp 0.5-2.dev20261204100000.g0123456789ab.fc44 0.5-2.fc44)" == -1 ]] &&
  ok "without the 0 segment the mark would sort below 0.5-2.fc44 (why it is there)" ||
  nok "without the 0 segment the mark would sort below 0.5-2.fc44"

printf '== ordering: mark in the Version (unchanged)\n'
v1="$(dev_version 0.13.5 "$t1" "$sha")-1.fc44" v2="$(dev_version 0.13.5 "$t2" "$sha")-1.fc44"
[[ "$v1" == 0.13.5^dev20261204100000.g0123456789ab-1.fc44 ]] && ok "dev_version: $v1" || nok "dev_version: $v1"
newer "$v1" 0.13.5-1.fc44 "dev build over the released version"
newer "$v2" "$v1" "a later dev build replaces an earlier one"
newer 0.13.6-1.fc44 "$v1" "the next Version replaces the dev build"
newer "$v1" 0.13.5-2.fc44 "a Release bump of the same Version does not (documented)"

printf '== the dev mark\n'
for e in "$d1" "$v1" "basalt-shell-0.10.6^dev20261203170000.gceff82664586-1.fc44"; do
  [[ "$e" =~ $DEV_MARK_RE ]] && ok "marked: $e" || nok "marked: $e"
done
for e in 0.5-2.fc44 0.5-2.0.fc44 1.0-1.0.devel.fc44 0.13.5-1.fc44; do
  [[ ! "$e" =~ $DEV_MARK_RE ]] && ok "not marked: $e" || nok "not marked: $e"
done
got="$(printf 'scenefx\t%s\ta.rpm\nscenefx\t0.5-2.fc44\tb.rpm\nbasalt-gate\t%s\tc.rpm\n' "$d2" "$v1" | dev_build_times)"
want="$(printf 'scenefx\t%s\ta.rpm\nbasalt-gate\t%s\tc.rpm' "$t2" "$t1")"
[[ "$got" == "$want" ]] && ok "prune reads the build time of both marks" || nok "prune reads the build time of both marks: $got"

printf '== which packages carry the mark in the Release\n'
tree="$work/tree"
# pkg NAME VERSION-LINE RELEASE [LINE]: a package directory; each LINE goes into its build.sh.
pkg() {
  local n="$1" v="$2" r="$3" d="$tree/packages/$1"
  shift 3
  mkdir -p "$d"
  printf '%%global tag 0.6\n%%global piper_version 1.8.0\n%%global fedora_release 44\n%%global knowledge_date 20261004\nName: %s\nVersion: %s\nRelease: %s\n' \
    "$n" "$v" "$r" >"$d/$n.spec"
  if [[ $# -gt 0 ]]; then printf '%s\n' "$@" >"$d/build.sh" && chmod +x "$d/build.sh"; fi
}
pin='echo "$X_SHA256  $tarball" | sha256sum -c --quiet -'
pkg scenefx 0.5 '2%{?dist}' 'SCENEFX_VERSION=0.5' 'SCENEFX_SHA256=00' "$pin"
pkg swayfx '%{tag}' '2%{?dist}' 'SWAYFX_VERSION=0.6' "$pin"
pkg basalt-voice-piper '%{piper_version}' '1%{?dist}' 'PIPER_VERSION="1.8.0"' "$pin"
pkg basalt-llm 0.3.0 '1%{?dist}' 'LLAMA_VERSION=0.5.0' "$pin"
pkg basalt-gate 0.3.3 '1%{?dist}' 'ver="$(awk '"'"'/^Version:/ {print $2}'"'"' "$pkg/basalt-gate.spec")"'
pkg basalt-logos 0.3.1 '1%{?dist}'
pkg basalt-knowledge '%{fedora_release}.%{knowledge_date}' '2%{?dist}'
pkg basalt-audit-suite '%{suite_version}' '1%{?dist}' "$pin"
pkg unpinned-macro '%{tag}' '1%{?dist}' 'SWAYFX_VERSION=0.6'
pkg odd-release 1.0 '0.rc1%{?dist}'
mkdir -p "$tree/packages/nvidia/basalt-nvidia" "$tree/packages/kmodpkg"
printf 'Name: basalt-nvidia\nVersion: 0.1.0\nRelease: 1%%{?dist}\n' >"$tree/packages/nvidia/basalt-nvidia/basalt-nvidia.spec"
printf 'Name: kmodpkg\nVersion: 1.0\nRelease: 1%%{?dist}\nBuildRequires: kernel-devel\n' >"$tree/packages/kmodpkg/kmodpkg.spec"

# scheme NAME WANT: buildable, with the mark where WANT says.
scheme() {
  local why got
  why="$(inrepo_refusal "$tree" "$1")"
  got="$(inrepo_scheme "$tree" "$1")"
  if [[ -z "$why" && "$got" == "$2" ]]; then ok "$1: mark in the $2"; else nok "$1: want $2, got ${why:-$got}"; fi
}
scheme scenefx release
scheme swayfx release
scheme basalt-voice-piper release
scheme basalt-llm version
scheme basalt-gate version
scheme basalt-logos version
[[ "$(spec_version "$tree/packages/swayfx/swayfx.spec")" == 0.6 ]] && ok "spec_version expands %{tag}" || nok "spec_version expands %{tag}"
[[ -z "$(spec_version "$tree/packages/basalt-audit-suite/basalt-audit-suite.spec")" ]] &&
  ok "spec_version: a macro given at build time does not resolve" || nok "spec_version: a macro given at build time does not resolve"

# refused NAME PATTERN: refused, with PATTERN in the reason.
refused() {
  local why
  why="$(inrepo_refusal "$tree" "$1")"
  if [[ -n "$why" && "$why" == *"$2"* ]]; then ok "$1 refused: $2"; else nok "$1 refused with '$2', got: ${why:-nothing}"; fi
}
refused basalt-knowledge 'build time data'
refused basalt-audit-suite 'build time data'
refused unpinned-macro 'no packages/unpinned-macro/build.sh pins it'
refused odd-release 'not a plain number'
refused basalt-nvidia 'basalt-nonfree module signing key'
refused kmod-nvidia-open 'module signing key'
refused kmodpkg 'module signing key'

printf '== the lock and --wait\n'
(parse_wait --wait && [[ $WAIT == -1 ]]) && ok "--wait waits without a limit" || nok "--wait"
(parse_wait --wait=30 && [[ $WAIT == 30 ]]) && ok "--wait=30" || nok "--wait=30"
(parse_wait --wait=x) 2>/dev/null && nok "--wait=x accepted" || ok "--wait=x refused"
mkdir -p "$BASALT_DEV_HOME"
flock "$BASALT_DEV_HOME/.lock" bash -c "touch '$work/held'; sleep 3" &
holder=$!
for _ in $(seq 100); do [[ -e "$work/held" ]] && break; sleep 0.05; done
err="$( (WAIT=0; lock_home) 2>&1)" && nok "no --wait: took a held lock" || {
  [[ "$err" == *"--wait"* ]] && ok "no --wait: fails at once, names --wait" || nok "no --wait message: $err"; }
s=$SECONDS
(WAIT=1; lock_home) 2>/dev/null && nok "--wait=1: took a held lock" || ok "--wait=1: gives up after $((SECONDS - s))s"
(WAIT=-1; lock_home) 2>/dev/null && ok "--wait: takes the lock once the other run ends" || nok "--wait: did not take the lock"
wait "$holder"

printf '\n%d passed, %d failed\n' "$pass" "$fail"
[[ $fail == 0 ]]
