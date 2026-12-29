#!/usr/bin/env bash
# Tests for the NVIDIA kernel module alert:
# - scripts/release/nonfree-kernel-check.sh against a fake tree: Fedora's
#   fedora, updates and updates-testing repositories (file://) and the
#   basalt-nonfree channels served over HTTP by fake-s3.py, signed with a
#   throwaway key. Cases: every kernel covered; a kernel of updates without
#   a module; kmod-nvidia-open behind; only an updates-testing kernel
#   without a module; no channel published; a tampered and an unsigned
#   repository refused; the JSON shape.
# - scripts/release/nonfree-kernel-issues.sh with a stub gh: an issue is
#   opened once, left alone when nothing changed, reopened, closed when the
#   module is published, never closed when a channel could not be read.
# Needs dnf5, createrepo_c, rpmbuild, gpg and python3, and root (dnf's
# repository signature check); the CI lint container has them. Elsewhere it
# is skipped, in CI it must run.
#
#   scripts/release/tests/nonfree-kernel-check-test.sh
#
# No network, no real key.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
check="$here/../nonfree-kernel-check.sh"
issues="$here/../nonfree-kernel-issues.sh"
missing=""
for t in dnf5 createrepo_c rpmbuild gpg python3 curl; do command -v "$t" >/dev/null || missing+=" $t"; done
[[ $(id -u) == 0 ]] || missing+=" root"
if [[ -n "$missing" ]]; then
  if [[ -n "${CI:-}" ]]; then
    echo "nonfree-kernel-check-test: CI must run it, missing:$missing" >&2
    exit 1
  fi
  echo "nonfree-kernel-check-test: skipped (missing:$missing)" >&2
  exit 0
fi

tmp="$(mktemp -d)"
server=""
cleanup() {
  [[ -n "$server" ]] && kill "$server" 2>/dev/null
  rm -rf "$tmp"
}
trap cleanup EXIT
export GNUPGHOME="$tmp/gnupg"
mkdir -m 700 "$GNUPGHOME"
fails=0 pass=0
ok() { pass=$((pass + 1)); }
fail() { printf 'FAIL %s\n' "$*" >&2; fails=$((fails + 1)); }

gpg -q --batch --passphrase '' --quick-gen-key 'kernel check test <test@example.invalid>' rsa3072 sign 0 2>/dev/null
gpg --batch --armor --export 'kernel check test' >"$tmp/key.asc"

# Fake packages. Build times: base is "now" for the check (OB_CHECK_NOW).
base=1798600000
day=86400
rpmdir="$tmp/rpms"
mkdir -p "$rpmdir"
cat >"$tmp/fake.spec" <<'EOF'
Name: %{n}
Version: %{v}
Release: %{r}
Summary: fake package for the kernel check test
License: MIT
%description
A fake package.
%files
EOF
mkrpm() { # mkrpm NAME VERSION RELEASE BUILDTIME
  SOURCE_DATE_EPOCH="$4" rpmbuild -bb --quiet --target x86_64 --define "_topdir $tmp/rpmbuild" --define "dist %{nil}" \
    --define "use_source_date_epoch_as_buildtime 1" --define "n $1" --define "v $2" --define "r $3" "$tmp/fake.spec" >/dev/null 2>&1 ||
    { echo "rpmbuild $1 failed" >&2; exit 1; }
  mv "$tmp/rpmbuild/RPMS/x86_64/$1-$2-$3.x86_64.rpm" "$rpmdir/"
}
drv=595.104.02
mkrpm kernel-core 6.19.10 300.fc44 $((base - 270 * day))
mkrpm kernel-core 7.3.11 200.fc44 $((base - 6 * day))
mkrpm kernel-core 7.3.12 200.fc44 $((base - 2 * day))
for k in 6.19.10-300.fc44 7.3.7-200.fc44 7.3.11-200.fc44 7.3.12-200.fc44; do
  mkrpm "kmod-nvidia-open-$k.x86_64" "$drv" 1.fc44 "$base"
  v="${k%-*}" r="${k##*-}"
  mkrpm kmod-nvidia-open "$drv" "$v.${r%.fc44}.1.fc44" "$base"
done

# Fedora's repositories: fedora (GA), updates, updates-testing.
fedora="$tmp/fedora"
fedora_tree() { # fedora_tree TESTING_KERNEL|none
  rm -rf "$fedora"
  mkdir -p "$fedora"/{fedora,updates,updates-testing}
  cp "$rpmdir/kernel-core-6.19.10-300.fc44.x86_64.rpm" "$fedora/fedora/"
  cp "$rpmdir/kernel-core-7.3.11-200.fc44.x86_64.rpm" "$fedora/updates/"
  [[ "$1" == none ]] || cp "$rpmdir/kernel-core-$1.x86_64.rpm" "$fedora/updates-testing/"
  for d in fedora updates updates-testing; do createrepo_c -q "$fedora/$d"; done
}

# The channels, as obpkg.org serves them: <bucket>/<repo>/44/x86_64/.
python3 "$here/fake-s3.py" "$tmp/s3" "$tmp/s3/port" &
server=$!
mkdir -p "$tmp/s3/objects"
for _ in $(seq 50); do [[ -s "$tmp/s3/port" ]] && break; sleep 0.1; done
[[ -s "$tmp/s3/port" ]] || { echo "fake-s3.py did not start" >&2; exit 1; }
public="http://127.0.0.1:$(cat "$tmp/s3/port")/obpkg"
channel() { # channel REPO FOLLOWS MODULE_KERNEL...  (FOLLOWS: a kernel, or none)
  local repo="$1" follows="$2" dir
  shift 2
  dir="$tmp/s3/objects/$repo/44/x86_64"
  rm -rf "$tmp/s3/objects/$repo"
  mkdir -p "$dir"
  for k in "$@"; do cp "$rpmdir/kmod-nvidia-open-$k.x86_64-$drv-1.fc44.x86_64.rpm" "$dir/"; done
  if [[ "$follows" != none ]]; then
    v="${follows%-*}" r="${follows##*-}"
    cp "$rpmdir/kmod-nvidia-open-$drv-$v.${r%.fc44}.1.fc44.x86_64.rpm" "$dir/"
  fi
  createrepo_c -q "$dir"
  gpg -q --batch --local-user 'kernel check test' --detach-sign --armor -o "$dir/repodata/repomd.xml.asc" "$dir/repodata/repomd.xml"
}
unpublish() { rm -rf "$tmp/s3/objects/$1"; }

run() { # run: status in $rc, JSON in $tmp/out.json, text in $out
  rc=0
  out="$(OB_KERNEL_CHECK_HOST=1 OB_PUBLIC_URL="$public" OB_FEDORA_URL="file://$fedora" OB_RELEASE_PUBKEY="$tmp/key.asc" \
    OB_CHECK_NOW="$base" GITHUB_ACTIONS='' "$check" --json 2>"$tmp/err")" || rc=$?
  printf '%s\n' "$out" >"$tmp/out.json"
}
jq_() { python3 -I -c "import json,sys; d=json.load(open(sys.argv[1])); print($1)" "$tmp/out.json" 2>/dev/null || echo "(no json)"; }

# 1. Every kernel covered; basalt-nonfree not published.
fedora_tree none
channel basalt-nonfree-testing 7.3.11-200.fc44 6.19.10-300.fc44 7.3.7-200.fc44 7.3.11-200.fc44
unpublish basalt-nonfree
run
[[ $rc == 0 ]] && ok || fail "all covered: exit $rc, $(cat "$tmp/err")"
[[ "$(jq_ 'd["result"]')" == ok ]] && ok || fail "all covered: result $(jq_ 'd["result"]')"
[[ "$(jq_ '[r["status"] for r in d["repositories"] if r["name"]=="basalt-nonfree"][0]')" == not-published ]] && ok ||
  fail "basalt-nonfree must be not-published: $(cat "$tmp/out.json")"
grep -q 'basalt-nonfree: not published' "$tmp/err" && ok || fail "the text report must say not published: $(cat "$tmp/err")"
[[ "$(jq_ 'd["repositories"][0]["other_modules"]')" == "['7.3.7-200.fc44.x86_64']" ]] && ok ||
  fail "older module must be listed as other_modules: $(jq_ 'd["repositories"][0]["other_modules"]')"
# The text report on stdout without --json.
rc=0
txt="$(OB_KERNEL_CHECK_HOST=1 OB_PUBLIC_URL="$public" OB_FEDORA_URL="file://$fedora" OB_RELEASE_PUBKEY="$tmp/key.asc" \
  OB_CHECK_NOW="$base" GITHUB_ACTIONS='' "$check" 2>/dev/null)" || rc=$?
[[ $rc == 0 && "$txt" == *"covered: 6.19.10-300.fc44.x86_64, 7.3.11-200.fc44.x86_64"* && "$txt" == *"result: ok"* ]] && ok ||
  fail "text report: exit $rc, $txt"
cp "$tmp/out.json" "$tmp/covered.json"

# 2. A kernel of updates without its module: held, exit 2, days since build.
channel basalt-nonfree-testing 7.3.7-200.fc44 6.19.10-300.fc44 7.3.7-200.fc44
run
[[ $rc == 2 ]] && ok || fail "updates kernel missing: exit $rc, $(cat "$tmp/err")"
[[ "$(jq_ 'd["repositories"][0]["missing"][0]["kernel"], d["repositories"][0]["missing"][0]["held"], d["repositories"][0]["missing"][0]["days_since_build"], d["repositories"][0]["missing"][0]["source"]')" == \
  "7.3.11-200.fc44.x86_64 True 6 updates" ]] && ok ||
  fail "held kernel facts: $(jq_ 'd["repositories"][0]["missing"]')"
[[ "$(jq_ 'd["repositories"][0]["follows"], d["repositories"][0]["driver_versions"]')" == "7.3.7-200.fc44.x86_64 ['595.104.02']" ]] && ok ||
  fail "follows and driver: $(jq_ 'd["repositories"][0]')"
cp "$tmp/out.json" "$tmp/held.json"
# Under GitHub Actions: an error annotation and a job summary line.
summary="$tmp/summary.md"
: >"$summary"
rc=0
OB_KERNEL_CHECK_HOST=1 OB_PUBLIC_URL="$public" OB_FEDORA_URL="file://$fedora" OB_RELEASE_PUBKEY="$tmp/key.asc" \
  OB_CHECK_NOW="$base" GITHUB_ACTIONS=true GITHUB_STEP_SUMMARY="$summary" "$check" >"$tmp/gha.out" 2>&1 || rc=$?
[[ $rc == 2 ]] && grep -q '^::error title=NVIDIA kernel modules::basalt-nonfree-testing: kernel 7.3.11' "$tmp/gha.out" && ok ||
  fail "no error annotation: $(cat "$tmp/gha.out")"
grep -q '^- error: basalt-nonfree-testing: kernel 7.3.11' "$summary" && ok || fail "no job summary line: $(cat "$summary")"
# The earlier name keeps its exit status.
rc=0
OB_KERNEL_CHECK_HOST=1 OB_PUBLIC_URL="$public" OB_FEDORA_URL="file://$fedora" OB_RELEASE_PUBKEY="$tmp/key.asc" \
  "$here/../nonfree-kernels.sh" >/dev/null 2>&1 || rc=$?
[[ $rc == 2 ]] && ok || fail "nonfree-kernels.sh must fail with 2 on a held kernel: $rc"

# 3. The module is published, kmod-nvidia-open still follows the older kernel.
channel basalt-nonfree-testing 7.3.7-200.fc44 6.19.10-300.fc44 7.3.7-200.fc44 7.3.11-200.fc44
run
[[ $rc == 2 && "$(jq_ 'd["repositories"][0]["follower_behind"], d["repositories"][0]["missing"]')" == "True []" ]] && ok ||
  fail "follower behind: exit $rc, $(cat "$tmp/out.json")"
cp "$tmp/out.json" "$tmp/follower.json"

# 4. Only an updates-testing kernel without its module: exit 3.
fedora_tree 7.3.12-200.fc44
channel basalt-nonfree-testing 7.3.11-200.fc44 6.19.10-300.fc44 7.3.11-200.fc44
run
[[ $rc == 3 && "$(jq_ 'd["result"], d["newest_testing"], d["repositories"][0]["missing"][0]["held"]')" == "ahead 7.3.12-200.fc44.x86_64 False" ]] && ok ||
  fail "testing kernel missing: exit $rc, $(cat "$tmp/out.json") $(cat "$tmp/err")"
cp "$tmp/out.json" "$tmp/ahead.json"
rc=0
OB_KERNEL_CHECK_HOST=1 OB_PUBLIC_URL="$public" OB_FEDORA_URL="file://$fedora" OB_RELEASE_PUBKEY="$tmp/key.asc" \
  "$here/../nonfree-kernels.sh" >/dev/null 2>&1 || rc=$?
[[ $rc == 0 ]] && ok || fail "nonfree-kernels.sh must pass on a testing kernel only: $rc"
fedora_tree none

# 5. Nothing published: both reported, exit 0.
unpublish basalt-nonfree-testing
run
[[ $rc == 0 && "$(jq_ '[r["status"] for r in d["repositories"]]')" == "['not-published', 'not-published']" ]] && ok ||
  fail "nothing published: exit $rc, $(cat "$tmp/out.json")"

# 6. A tampered repository (repomd.xml changed after signing) and an
#    unsigned one (no repomd.xml.asc) are refused: exit 1.
channel basalt-nonfree-testing 7.3.11-200.fc44 6.19.10-300.fc44 7.3.11-200.fc44
d="$tmp/s3/objects/basalt-nonfree-testing/44/x86_64/repodata"
printf '<!-- changed -->\n' >>"$d/repomd.xml"
run
[[ $rc == 1 && "$(jq_ 'd["repositories"][0]["status"]')" == error ]] && ok ||
  fail "tampered repository must be refused: exit $rc, $(cat "$tmp/out.json")"
cp "$tmp/out.json" "$tmp/error.json"
channel basalt-nonfree-testing 7.3.11-200.fc44 6.19.10-300.fc44 7.3.11-200.fc44
rm "$d/repomd.xml.asc"
run
[[ $rc == 1 && "$(jq_ 'd["repositories"][0]["status"]')" == error ]] && ok ||
  fail "unsigned repository must be refused: exit $rc, $(cat "$tmp/out.json")"
# Signed by another key: refused too.
channel basalt-nonfree-testing 7.3.11-200.fc44 6.19.10-300.fc44 7.3.11-200.fc44
gpg -q --batch --passphrase '' --quick-gen-key 'other key <other@example.invalid>' rsa3072 sign 0 2>/dev/null
gpg -q --batch --yes --local-user 'other key' --detach-sign --armor -o "$d/repomd.xml.asc" "$d/repomd.xml"
run
[[ $rc == 1 ]] && ok || fail "a repository signed by another key must be refused: exit $rc"

# 7. The JSON shape.
python3 -I - "$tmp/held.json" <<'EOF' && ok || fail "JSON shape"
import json, sys
d = json.load(open(sys.argv[1]))
top = {"fedora_release", "arch", "public_url", "checked_at", "time_source", "fedora", "newest_stable",
       "newest_testing", "notes", "repositories", "result", "exit_code"}
assert top <= set(d), set(d) ^ top
assert set(d["fedora"]) == {"fedora", "updates", "updates-testing"}
for k in d["fedora"]["updates"]:
    assert set(k) == {"kernel", "source", "built", "days_since_build"}, k
repo = {"name", "status", "error", "driver_versions", "follows", "follower_behind", "covered", "missing", "other_modules", "result"}
for r in d["repositories"]:
    assert set(r) == repo, set(r) ^ repo
for m in d["repositories"][0]["missing"]:
    assert set(m) == {"kernel", "source", "built", "days_since_build", "held", "superseded"}, m
assert d["exit_code"] == 2 and d["result"] == "held" and d["checked_at"].endswith("Z")
EOF

# --- the issues, with a stub gh -------------------------------------------
stub="$tmp/bin"
mkdir -p "$stub"
cat >"$stub/gh" <<'EOF'
#!/usr/bin/env bash
# Records every call (one line, arguments separated by tabs, the body
# saved separately); "issue list" answers from $GH_STUB_LIST.
printf '%s' "$1 $2" >>"$GH_STUB_LOG"
for a in "${@:3}"; do printf '\t%s' "$a" | tr '\n' ' ' >>"$GH_STUB_LOG"; done
printf '\n' >>"$GH_STUB_LOG"
if [[ "$1 $2" == "issue list" ]]; then cat "$GH_STUB_LIST"; fi
prev=""
for a in "$@"; do [[ "$prev" == --body ]] && printf '%s' "$a" >"$GH_STUB_LOG.body"; prev="$a"; done
exit 0
EOF
chmod +x "$stub/gh"
export GH_STUB_LOG="$tmp/gh.log" GH_STUB_LIST="$tmp/gh.list"
issues_run() { # issues_run REPORT EXISTING_JSON
  : >"$GH_STUB_LOG"
  printf '%s' "$2" >"$GH_STUB_LIST"
  PATH="$stub:$PATH" GH_REPO=test/test "$issues" "$1" >/dev/null 2>"$tmp/issues.err" || fail "issues script failed: $(cat "$tmp/issues.err")"
}
held_title='Kernel 7.3.11-200.fc44.x86_64 is waiting for its signed NVIDIA module'
ahead_title='Build the NVIDIA module ahead of time for kernel 7.3.12-200.fc44.x86_64 (updates-testing)'

# a. A held kernel, no issue yet: the label and one issue, with the steps.
issues_run "$tmp/held.json" '[]'
grep -q "^issue create.*$held_title" "$GH_STUB_LOG" && [[ $(grep -c '^issue create' "$GH_STUB_LOG") == 1 ]] && ok ||
  fail "a held kernel must open one issue: $(cat "$GH_STUB_LOG")"
grep -q '^label create' "$GH_STUB_LOG" && ok || fail "the label must be created: $(cat "$GH_STUB_LOG")"
body="$(cat "$GH_STUB_LOG.body")"
for want in 'sign-modules.sh --op /tmp/nvidia-modules /tmp/nvidia-sigs' 'OB_REPO=basalt-nonfree-testing scripts/release/upload.sh' \
  'Built: 2026-12-' 'release routine'; do
  [[ "$body" == *"${want#OB_REPO=basalt-nonfree-testing }"* ]] && ok || fail "the issue body lacks \"$want\": $body"
done
# Public text rules: no em or en dash, no ellipsis character, no bold.
python3 -I -c 'import sys; t = open(sys.argv[1], encoding="utf-8").read(); sys.exit(any(c in t for c in ("\u2014", "\u2013", "\u2026", "**")))' \
  "$GH_STUB_LOG.body" && ok || fail "the issue body breaks the text rules: $body"
# b. The next day, the same report: nothing changes.
existing="$(python3 -I -c 'import json,sys; print(json.dumps([{"number": 7, "title": sys.argv[1], "state": "OPEN", "body": open(sys.argv[2]).read()}]))' \
  "$held_title" "$GH_STUB_LOG.body")"
issues_run "$tmp/held.json" "$existing"
[[ "$(grep -vc '^issue list' "$GH_STUB_LOG")" == 0 ]] && ok || fail "an unchanged issue must not be touched: $(cat "$GH_STUB_LOG")"
# c. The follower is now the only step: the same issue, body updated.
issues_run "$tmp/follower.json" "$existing"
grep -q $'^issue edit\t7\t--body' "$GH_STUB_LOG" && ! grep -q '^issue create' "$GH_STUB_LOG" && ok ||
  fail "the issue must be updated, not opened again: $(cat "$GH_STUB_LOG")"
grep -q 'build-nonfree.sh follower /tmp/follower-in' "$GH_STUB_LOG.body" && ok || fail "the follower steps are missing: $(cat "$GH_STUB_LOG.body")"
# d. Everything covered: the issue is closed with a comment.
issues_run "$tmp/covered.json" "$existing"
grep -q $'^issue close\t7\t--comment\tThe signed NVIDIA module for kernel 7.3.11-200.fc44.x86_64 is published in basalt-nonfree-testing' "$GH_STUB_LOG" && ok ||
  fail "the issue must be closed: $(cat "$GH_STUB_LOG")"
# e. A channel could not be read: nothing is closed.
issues_run "$tmp/error.json" "$existing"
! grep -q '^issue close' "$GH_STUB_LOG" && ok || fail "no issue may be closed when a channel could not be read: $(cat "$GH_STUB_LOG")"
# f. A closed issue with the same title is reopened, not duplicated.
closed="${existing/\"OPEN\"/\"CLOSED\"}"
issues_run "$tmp/held.json" "$closed"
grep -q $'^issue reopen\t7' "$GH_STUB_LOG" && ! grep -q '^issue create' "$GH_STUB_LOG" && ok ||
  fail "a closed issue must be reopened: $(cat "$GH_STUB_LOG")"
# g. An updates-testing kernel: the ahead of time issue.
issues_run "$tmp/ahead.json" '[]'
grep -q "^issue create.*$ahead_title" "$GH_STUB_LOG" && ok || fail "the ahead of time issue: $(cat "$GH_STUB_LOG")"
grep -q 'NONFREE_TESTING_KERNELS=1 scripts/release/build-nonfree.sh modules' "$GH_STUB_LOG.body" && ok || fail "ahead body: $(cat "$GH_STUB_LOG.body")"
# h. That kernel reached updates without its module: the ahead issue is
#    closed, pointing at the held one, which is opened.
sed 's/7\.3\.11-200/7.3.12-200/g' "$tmp/held.json" >"$tmp/held12.json"
issues_run "$tmp/held12.json" "[{\"number\": 9, \"title\": \"$ahead_title\", \"state\": \"OPEN\", \"body\": \"x\"}]"
grep -q $'^issue close\t9\t--comment\tKernel 7.3.12-200.fc44.x86_64 reached Fedora' "$GH_STUB_LOG" &&
  grep -q '^issue create.*Kernel 7.3.12-200.fc44.x86_64 is waiting' "$GH_STUB_LOG" && ok ||
  fail "ahead issue must close when the kernel is held: $(cat "$GH_STUB_LOG")"
# i. Issues with other titles are left alone.
issues_run "$tmp/covered.json" '[{"number": 3, "title": "Something else", "state": "OPEN", "body": ""}]'
! grep -q '^issue close' "$GH_STUB_LOG" && ok || fail "an unrelated issue was closed: $(cat "$GH_STUB_LOG")"

printf 'nonfree-kernel-check-test: %d passed, %d failed\n' "$pass" "$fails" >&2
[[ $fails == 0 ]]
