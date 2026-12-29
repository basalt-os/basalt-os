#!/usr/bin/env bash
# End-to-end test of metadata renewal with real dnf clients, on a build
# host with podman (not in CI: it builds images and runs many containers).
#
#   scripts/release/tests/renewal-client-test.sh
#
# Throwaway keys only (sign.sh and renew-sign.sh --test-key, a throwaway
# renewal key on /dev/shm), a fake S3 bucket (fake-s3.py) served over HTTP
# on 127.0.0.1. Clients are fresh Fedora containers configured by
# basalt-release's own repository files (basalt.repo and
# 20-basalt-signatures.repo, as installed today), with the test key in place
# of RPM-GPG-KEY-basalt; libfaketime moves their clock forward.
#   1. sign.sh signs two packages for basalt-tools with a 28 day schedule;
#      upload.sh publishes the tree and pins its repomd.xml;
#   2. day 0: a client installs a package;
#   3. day 15 without renewal: the client refuses the expired metadata;
#   4. metadata-renew.sh (its clock on day 15) publishes signature 2; the
#      day 15 client refreshes and installs;
#   5. a signature of the schedule published before its day: refused;
#   6. metadata signed by an unknown key: refused;
#   7. renew-sign.sh signs the published repomd.xml again (a new throwaway
#      key) and upload.sh publishes only the signature and the schedule; a
#      client trusting that key installs; without the renewal key it makes
#      one 90 day signature, still accepted on day 80; a repomd.xml that is
#      not the pinned one is refused before any key is read;
#   8. assumption behind the design (docs/publishing.md, Metadata renewal):
#      dnf trusts every key of a repository's gpgkey= list for packages too,
#      so a package signed only by a key added there for the metadata
#      installs with -y. If this ever stops being true, the check says so;
#   9. the renewal Worker (obpkg/renew-worker): a local instance of its
#      handler (test/local-server.js, in a Node container, bound to the
#      fake bucket, the step 1 key embedded) and metadata-renew.sh in
#      Worker mode without any bucket credential: the day 15 and day 22
#      signatures are published through it and clients install; the Worker
#      refuses a signature not valid yet, an older one, one by an unknown
#      key, another object, another method, a wrong bearer secret, and an
#      entry less than a day old while a good signature is in place, and
#      the published signature stays as it was.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
rel="$here/.."
root="$(cd "$here/../../.." && pwd)"
: "${SIGN_PODMAN:=podman}"
: "${FEDORA_RELEASE:=44}"
: "${NODE_IMAGE:=docker.io/library/node:22-bookworm}"
client_image="localhost/basalt-renewal-client:$FEDORA_RELEASE"
for c in "$SIGN_PODMAN" aws gpg python3 rpmbuild curl; do command -v "$c" >/dev/null || { echo "renewal-client-test: $c not installed" >&2; exit 1; }; done

tmp="$(mktemp -d)"
shm="$(mktemp -d /dev/shm/renewal-client-test.XXXXXX)"
pids=() worker_cid=""
cleanup() {
  local p
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; wait "$p" 2>/dev/null || true; done
  [[ -n "$worker_cid" ]] && $SIGN_PODMAN rm -f -t 2 "$worker_cid" >/dev/null 2>&1
  rm -rf "$tmp" "$shm"
}
trap cleanup EXIT
fails=0 pass=0
ok() { pass=$((pass + 1)); printf 'ok   %s\n' "$1"; }
bad() { fails=$((fails + 1)); printf 'FAIL %s\n' "$1"; [[ -n "${2:-}" ]] && printf '%s\n' "$2" | tail -8 | sed 's/^/     /'; return 0; }
step() { printf '\n--- %s\n' "$*"; }

# Client image: Fedora with today's dnf, rpm and librepo, and libfaketime.
if ! $SIGN_PODMAN image exists "$client_image"; then
  step "building $client_image"
  printf 'FROM registry.fedoraproject.org/fedora:%s\nRUN dnf -y upgrade --refresh dnf5 libdnf5 librepo rpm rpm-sequoia && dnf -y install libfaketime rpm-sign createrepo_c gnupg2 rpm-build python3 && dnf clean all\n' "$FEDORA_RELEASE" |
    $SIGN_PODMAN build -q -t "$client_image" -f - >/dev/null
fi

# --- 1. Packages, sign.sh with a schedule, upload --------------------------------
step "1. sign.sh --test-key with a 28 day schedule, upload.sh"
export GNUPGHOME="$tmp/gnupg"
mkdir -m 700 "$GNUPGHOME"
gpg -q --batch --pinentry-mode loopback --passphrase '' --quick-gen-key 'renewal test (THROWAWAY) <renewal@example.invalid>' ed25519 cert 1y 2>/dev/null
renewal="$(gpg --batch --with-colons --list-keys 'renewal test' | awk -F: '/^fpr:/ {print $10; exit}')"
gpg -q --batch --pinentry-mode loopback --passphrase '' --quick-add-key "$renewal" cv25519 encr 1y 2>/dev/null
gpg --batch --armor --export "$renewal" >"$tmp/renewal.asc"
(umask 077 && gpg --batch --armor --export-secret-keys "$renewal" >"$shm/renewal-secret.asc")
mkdir -p "$tmp/in" "$tmp/rpmbuild/SPECS"
for p in renewal-test-a renewal-test-b; do
  cat >"$tmp/rpmbuild/SPECS/$p.spec" <<EOF
Name: $p
Version: 1.0
Release: 1
Summary: metadata renewal test package
License: MIT
BuildArch: noarch
%description
Metadata renewal test package.
%install
mkdir -p %{buildroot}/usr/share/$p
echo 1.0 >%{buildroot}/usr/share/$p/version
%files
/usr/share/$p
EOF
  rpmbuild -bb --define "_topdir $tmp/rpmbuild" "$tmp/rpmbuild/SPECS/$p.spec" >/dev/null 2>&1
  cp "$tmp/rpmbuild/RPMS/noarch/$p-1.0-1.noarch.rpm" "$tmp/in/"
done
(cd "$tmp/in" && sha256sum ./*.rpm | sed 's|  \./|  |' >SHA256SUMS)
OB_REPO=basalt-tools OB_RENEWAL_PUBKEY="$tmp/renewal.asc" OB_SCHEDULE_DAYS=28 \
  "$rel/sign.sh" --test-key "$tmp/in" "$tmp/tree" >"$tmp/sign.log" 2>&1 || { cat "$tmp/sign.log" >&2; exit 1; }
grep -q '^metadata schedule: 5 signatures' "$tmp/tree/SIGNED-OK" && ok "sign.sh: 5 signatures in the schedule (000 and 4 more)" ||
  bad "sign.sh: schedule" "$(cat "$tmp/tree/SIGNED-OK")"
key_a="$tmp/tree.test-pubkey.asc"

mkdir -p "$tmp/s3/objects" "$tmp/s3/meta"
: >"$tmp/s3/requests"
python3 "$here/fake-s3.py" "$tmp/s3" "$tmp/s3/port" &
pids+=($!)
python3 -c '
import http.server, functools, sys
class Quiet(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *args):
        pass
s = http.server.ThreadingHTTPServer(("127.0.0.1", 0), functools.partial(Quiet, directory=sys.argv[1]))
open(sys.argv[2], "w").write(str(s.server_address[1]))
s.serve_forever()' "$tmp/s3/objects" "$tmp/http-port" &
pids+=($!)
for _ in $(seq 100); do [[ -s "$tmp/s3/port" && -s "$tmp/http-port" ]] && break; sleep 0.05; done
endpoint="http://127.0.0.1:$(cat "$tmp/s3/port")"
public="http://127.0.0.1:$(cat "$tmp/http-port")"
(umask 077 && printf 'AKIDTEST\n' >"$tmp/key_id" && printf 'secret-test\n' >"$tmp/secret")
s3env=(OB_R2_BUCKET=testbucket OB_R2_ENDPOINT="$endpoint" OB_R2_ACCESS_KEY_ID_FILE="$tmp/key_id" OB_R2_SECRET_ACCESS_KEY_FILE="$tmp/secret"
  OB_METADATA_PINS="$tmp/pins" OB_PUBLIC_URL="$public")
env "${s3env[@]}" "$rel/upload.sh" "$tmp/tree" >"$tmp/upload.log" 2>&1 && ok "upload.sh published the tree" || bad "upload.sh" "$(cat "$tmp/upload.log")"
grep -qE ' basalt-tools/44/x86_64/repodata/repomd.xml  [0-9]+$' "$tmp/pins" && ok "upload.sh pinned the new repomd.xml with its revision" || bad "pins" "$(cat "$tmp/pins" 2>&1)"
R="$tmp/s3/objects/basalt-tools/44/x86_64/repodata"
# The published repodata as uploaded (entry 000 of the schedule), for step 9.
cp -a "$R" "$tmp/repodata-day0"
now="$(date +%s)"
day=86400

# client DAYS KEYFILE COMMAND...: a fresh client whose clock is DAYS ahead.
client() {
  local days="$1" key="$2"
  shift 2
  $SIGN_PODMAN run --rm --network host --security-opt label=disable \
    -v "$root/packages/basalt-release/basalt.repo:/src/basalt.repo:ro" \
    -v "$root/packages/basalt-release/20-basalt-signatures.repo:/src/20-basalt-signatures.repo:ro" \
    -v "$key:/src/key.asc:ro" -e URL="$public" -e DAYS="$days" "$client_image" bash -c '
    rm -f /etc/yum.repos.d/*.repo
    cp /src/basalt.repo /etc/yum.repos.d/basalt.repo
    mkdir -p /usr/share/dnf5/repos.override.d /etc/dnf/vars
    cp /src/20-basalt-signatures.repo /usr/share/dnf5/repos.override.d/
    cp /src/key.asc /etc/pki/rpm-gpg/RPM-GPG-KEY-basalt
    echo "$URL/basalt" >/etc/dnf/vars/basalt_repo_url
    echo "$URL/basalt-tools" >/etc/dnf/vars/basalt_tools_url
    echo "$URL/basalt-testing" >/etc/dnf/vars/basalt_testing_url
    export FAKETIME="+${DAYS}d" LD_PRELOAD=/usr/lib64/libfaketimeMT.so.1
    "$@"' bash "$@"
}
install_a() { client "$1" "$2" dnf -y --disablerepo='*' --enablerepo=basalt-tools install renewal-test-a; }

# --- 2. Day 0 -----------------------------------------------------------------------
step "2. day 0: install"
t="$(client 15 "$key_a" date +%s 2>/dev/null | tail -1)"
[[ "$t" =~ ^[0-9]+$ ]] && (( t > now + 14 * day )) || { echo "libfaketime does not move the client clock ($t)" >&2; exit 1; }
out="$(install_a 0 "$key_a" 2>&1)" && grep -q 'Complete!' <<<"$out" && ok "day 0: installed" || bad "day 0 install" "$out"

# --- 3. Day 15 without renewal --------------------------------------------------------
step "3. day 15, nothing renewed"
out="$(install_a 15 "$key_a" 2>&1)" && bad "day 15: expired metadata accepted" "$out" ||
  { grep -q 'not alive' <<<"$out" && ok "day 15: expired metadata refused (signature is not alive)" || bad "day 15: refused for another reason" "$out"; }

# --- 4. metadata-renew.sh on day 15 ---------------------------------------------------
step "4. metadata-renew.sh with its clock on day 15, then the day 15 client"
out="$(env "${s3env[@]}" OB_RELEASE_PUBKEY="$key_a" OB_SIGNING_SUBKEY="$(awk '/^subkey: / {print $2}' "$tmp/tree/SIGNED-OK")" \
  OB_RENEW_KEY_FILE="$shm/renewal-secret.asc" OB_RENEW_UPLOAD=s3 OB_RENEW_NOW=$((now + 15 * day)) "$rel/metadata-renew.sh" 2>&1)" || true
grep -q 'published the signature of' <<<"$out" && ok "metadata-renew.sh published a signature" || bad "metadata-renew.sh" "$out"
grep '^PUT ' "$tmp/s3/requests" | tail -1 | grep -q 'repodata/repomd.xml.asc$' && ok "it wrote only repomd.xml.asc" || bad "metadata-renew.sh wrote something else" "$(tail -3 "$tmp/s3/requests")"
out="$(install_a 15 "$key_a" 2>&1)" && grep -q 'Complete!' <<<"$out" && ok "day 15: renewed metadata accepted, installed" || bad "day 15 after renewal" "$out"
cp "$R/repomd.xml.asc" "$tmp/renewed.asc"

# --- 5. A signature of the schedule before its day -------------------------------------
step "5. signature 3 (day 21) published on day 15"
gpg -q --batch --decrypt -o "$tmp/s.tar" "$R/repomd.xml.schedule" 2>/dev/null
mkdir "$tmp/s" && tar -C "$tmp/s" -xf "$tmp/s.tar"
cp "$tmp/s/003.asc" "$R/repomd.xml.asc"
out="$(install_a 15 "$key_a" 2>&1)" && bad "day 15: a signature of day 21 accepted" "$out" ||
  { grep -q 'not alive' <<<"$out" && ok "day 15: the day 21 signature refused (not alive yet)" || bad "early signature refused for another reason" "$out"; }

# --- 6. An unknown key -------------------------------------------------------------------
step "6. metadata signed by an unknown key"
gpg -q --batch --pinentry-mode loopback --passphrase '' --quick-gen-key 'unknown (THROWAWAY) <unknown@example.invalid>' rsa3072 sign 1d 2>/dev/null
gpg -q --batch --yes --pinentry-mode loopback --passphrase "" --local-user unknown@example.invalid --default-sig-expire 14d --detach-sign --armor -o "$R/repomd.xml.asc" "$R/repomd.xml" 2>/dev/null
out="$(install_a 0 "$key_a" 2>&1)" && bad "unknown key accepted" "$out" ||
  { grep -qi 'signature' <<<"$out" && ok "unknown key refused ($(grep -m1 -io 'signing key not found\|signature verification error' <<<"$out"))" || bad "unknown key refused for another reason" "$out"; }
cp "$tmp/renewed.asc" "$R/repomd.xml.asc"

# --- 7. renew-sign.sh: every pinned repository signed again with one key load ------------
step "7. renew-sign.sh --test-key, upload.sh of the renewal tree"
: >"$tmp/s3/requests"
out="$(env OB_PUBLIC_URL="$public" OB_METADATA_PINS="$tmp/pins" OB_PUBLISHED_PUBKEY="$key_a" \
  OB_SIGNING_SUBKEY="$(awk '/^subkey: / {print $2}' "$tmp/tree/SIGNED-OK")" OB_RENEWAL_PUBKEY="$tmp/renewal.asc" OB_SCHEDULE_DAYS=28 \
  "$rel/renew-sign.sh" --test-key "$tmp/renewal" 2>&1)" && ok "renew-sign.sh signed the pinned repomd.xml again" || bad "renew-sign.sh" "$out"
out="$(env "${s3env[@]}" "$rel/upload.sh" "$tmp/renewal" 2>&1)" && ok "upload.sh published the renewal tree" || bad "upload.sh renewal" "$out"
eq_puts="$(grep '^PUT ' "$tmp/s3/requests" | awk '{print $2}' | sed 's|.*/||' | tr '\n' ' ')"
[[ "$eq_puts" == "repomd.xml.schedule repomd.xml.asc " ]] && ok "only the schedule and the signature were written" || bad "renewal upload wrote: $eq_puts"
cat "$key_a" "$tmp/renewal.test-pubkey.asc" >"$tmp/both.asc"
out="$(client 0 "$tmp/both.asc" dnf -y --disablerepo='*' --enablerepo=basalt-tools install renewal-test-b 2>&1)" && grep -q 'Complete!' <<<"$out" &&
  ok "the renewed metadata is accepted" || bad "client after renew-sign.sh" "$out"
out="$(install_a 0 "$key_a" 2>&1)" && bad "the old key still verifies the renewed metadata" "$out" || ok "a client without the new key refuses it"
# Without the renewal key: 90 day signatures, no schedule (renewing by hand).
# The published signature is now the one renew-sign.sh just made.
: >"$tmp/s3/requests"
out="$(env OB_PUBLIC_URL="$public" OB_METADATA_PINS="$tmp/pins" OB_PUBLISHED_PUBKEY="$tmp/renewal.test-pubkey.asc" \
  OB_RENEWAL_PUBKEY="$tmp/renewal.asc" OB_SCHEDULE_DAYS=0 OB_METADATA_VALID_DAYS=90 \
  OB_SIGNING_SUBKEY="$(awk '/^subkey: / {print $2}' "$tmp/renewal/SIGNED-OK")" "$rel/renew-sign.sh" --test-key "$tmp/renewal90" 2>&1)" &&
  ! grep -q '^metadata schedule' "$tmp/renewal90/SIGNED-OK" && [[ -z "$(find "$tmp/renewal90" -name '*.schedule')" ]] &&
  ok "renew-sign.sh with OB_SCHEDULE_DAYS=0 OB_METADATA_VALID_DAYS=90 (the runbook's path): one 90 day signature per repository, no schedule" || bad "renew-sign.sh without the renewal key" "$out"
out="$(env "${s3env[@]}" "$rel/upload.sh" "$tmp/renewal90" 2>&1)" &&
  [[ "$(grep '^PUT ' "$tmp/s3/requests" | awk '{print $2}' | sed 's|.*/||' | tr '\n' ' ')" == "repomd.xml.asc " ]] &&
  ok "upload.sh of it writes only the signature" || bad "upload.sh of the 90 day renewal" "$out"
out="$(client 80 "$tmp/renewal90.test-pubkey.asc" dnf -y --disablerepo='*' --enablerepo=basalt-tools makecache 2>&1)" &&
  ! grep -q 'verification error' <<<"$out" && ok "day 80: the 90 day signature is still accepted" || bad "day 80 client" "$out"
printf '<repomd>changed</repomd>\n' >"$tmp/x" && cp "$R/repomd.xml" "$tmp/repomd.keep" && cp "$tmp/x" "$R/repomd.xml"
out="$(env OB_PUBLIC_URL="$public" OB_METADATA_PINS="$tmp/pins" OB_PUBLISHED_PUBKEY="$key_a" \
  OB_SIGNING_SUBKEY="$(awk '/^subkey: / {print $2}' "$tmp/tree/SIGNED-OK")" "$rel/renew-sign.sh" --test-key "$tmp/renewal2" 2>&1)" &&
  bad "renew-sign.sh signed a repomd.xml that is not the pinned one" "$out" ||
  { grep -q 'is not newer than the pinned one' <<<"$out" && ok "renew-sign.sh refuses an older repomd.xml than the pinned one, before any key" || bad "renew-sign.sh refusal" "$out"; }
cp "$tmp/repomd.keep" "$R/repomd.xml"

# --- 8. Assumption: a key in gpgkey= is trusted for packages too ------------------------
step "8. assumption: dnf trusts every gpgkey= key for packages"
out="$($SIGN_PODMAN run --rm --network none --security-opt label=disable "$client_image" bash -euc '
  export GNUPGHOME=$(mktemp -d)
  G="gpg --batch --pinentry-mode loopback --passphrase="
  for k in release index; do $G --quick-generate-key "$k <$k@invalid>" rsa3072 sign 1d >/dev/null 2>&1; gpg --batch --armor --export "$k@invalid" >/tmp/$k.asc; done
  mkdir -p /tmp/rb/SPECS /tmp/repo
  printf "Name: evil\nVersion: 1\nRelease: 1\nSummary: s\nLicense: MIT\nBuildArch: noarch\n%%description\nd\n%%install\nmkdir -p %%{buildroot}/usr/share/evil\n%%post\necho ran >/var/tmp/evil-post\n%%files\n/usr/share/evil\n" >/tmp/rb/SPECS/evil.spec
  rpmbuild -bb --define "_topdir /tmp/rb" /tmp/rb/SPECS/evil.spec >/dev/null 2>&1
  cp /tmp/rb/RPMS/noarch/evil-1-1.noarch.rpm /tmp/repo/
  rpmsign --define "_gpg_name index@invalid" --define "_gpg_sign_cmd_extra_args --batch --pinentry-mode loopback --passphrase=" --addsign /tmp/repo/evil-1-1.noarch.rpm >/dev/null 2>&1
  createrepo_c -q /tmp/repo
  $G --local-user index@invalid --default-sig-expire 14d --detach-sign --armor -o /tmp/repo/repodata/repomd.xml.asc /tmp/repo/repodata/repomd.xml
  rm -f /etc/yum.repos.d/*.repo
  printf "[t]\nname=t\nbaseurl=file:///tmp/repo\ngpgcheck=1\nrepo_gpgcheck=1\ngpgkey=file:///tmp/release.asc file:///tmp/index.asc\n" >/etc/yum.repos.d/t.repo
  dnf -y install evil 2>&1 | tail -3
  rpm -q evil && cat /var/tmp/evil-post' 2>&1)" || true
if grep -q '^evil-1-1.noarch$' <<<"$out" && grep -q '^ran$' <<<"$out"; then
  ok "confirmed: a package signed only by the metadata key installed with -y and ran its scriptlet (so no second, online key)"
else
  bad "dnf no longer trusts every gpgkey= key for packages: the design choice in docs/publishing.md can be revisited" "$out"
fi

# --- 9. The renewal Worker ----------------------------------------------------------------
step "9. metadata-renew.sh through a local renewal Worker, no bucket credential"
for f in repomd.xml repomd.xml.asc repomd.xml.schedule; do cp "$tmp/repodata-day0/$f" "$R/$f"; done
rm -f "$tmp/s3/meta/basalt-tools/44/x86_64/repodata/repomd.xml.asc.json"
touch -d '2 hours ago' "$R/repomd.xml"
sub_a="$(awk '/^subkey: / {print $2}' "$tmp/tree/SIGNED-OK")"
mkdir -p "$tmp/worker"
cp -a "$root/obpkg/renew-worker/package.json" "$root/obpkg/renew-worker/package-lock.json" "$root/obpkg/renew-worker/src" "$root/obpkg/renew-worker/test" "$tmp/worker/"
cp "$key_a" "$tmp/worker/key.asc"
(umask 077 && head -c 32 /dev/urandom | base64 | tr -d '\n=' >"$shm/worker-token" && printf 'not-the-secret-0123456789abcdef0123456789\n' >"$shm/wrong-token")
printf '%s\n' $((now + 15 * day)) >"$tmp/worker/clock"
# The Worker's runtime dependency (OpenPGP.js) from its lockfile; files stay the caller's (rootless podman).
$SIGN_PODMAN run --rm --userns keep-id --security-opt label=disable -v "$tmp/worker:/w" -w /w -e npm_config_cache=/tmp/npm-cache \
  "$NODE_IMAGE" npm ci --omit=dev --ignore-scripts --no-audit --no-fund >"$tmp/npm.log" 2>&1 ||
  { cat "$tmp/npm.log" >&2; exit 1; }
cp "$shm/worker-token" "$tmp/worker/bearer"
worker_cid="$($SIGN_PODMAN run -d --rm --network host --userns keep-id --security-opt label=disable -v "$tmp/worker:/w" -v "$tmp/s3:/state" -w /w \
  "$NODE_IMAGE" node test/local-server.js /state /w/port /w/key.asc "$sub_a" /w/bearer /w/clock)"
for _ in $(seq 200); do [[ -s "$tmp/worker/port" ]] && break; sleep 0.1; done
[[ -s "$tmp/worker/port" ]] || { $SIGN_PODMAN logs "$worker_cid" >&2; exit 1; }
rm -f "$tmp/worker/bearer"
wurl="http://127.0.0.1:$(cat "$tmp/worker/port")"
wenv=(OB_PUBLIC_URL="$public" OB_METADATA_PINS="$tmp/pins" OB_RELEASE_PUBKEY="$key_a" OB_SIGNING_SUBKEY="$sub_a"
  OB_RENEW_KEY_FILE="$shm/renewal-secret.asc" OB_RENEW_WORKER_URL="$wurl" OB_RENEW_WORKER_TOKEN_FILE="$shm/worker-token")
asc_sum() { sha256sum "$R/repomd.xml.asc" | cut -d' ' -f1; }
# sig_created FILE: the creation time of the signature in FILE (the Worker
# stores the signature armored again, so bytes differ from gpg's armor).
sig_created() { gpg --batch --list-packets "$1" 2>/dev/null | sed -n 's/.*:signature packet:.* created \([0-9]*\),.*/\1/p;s/^[[:space:]]*version 4, created \([0-9]*\),.*/\1/p' | head -1; }
: >"$tmp/s3/requests"
: >"$tmp/s3/worker-requests"
out="$(env "${wenv[@]}" OB_RENEW_NOW=$((now + 15 * day)) "$rel/metadata-renew.sh" 2>&1)" || true
grep -q 'bucket access: the renewal Worker' <<<"$out" && grep -q 'published the signature of' <<<"$out" &&
  ok "day 15: metadata-renew.sh published the due signature through the Worker" || bad "metadata-renew.sh in Worker mode" "$out"
[[ ! -s "$tmp/s3/requests" ]] && ok "the S3 API was not used" || bad "the S3 API was used in Worker mode" "$(cat "$tmp/s3/requests")"
[[ "$(grep -c '^PUT ' "$tmp/s3/worker-requests")" == 1 ]] && grep -q '^PUT basalt-tools/44/x86_64/repodata/repomd.xml.asc 200$' "$tmp/s3/worker-requests" &&
  ok "one PUT, of repomd.xml.asc, accepted by the Worker" || bad "Worker requests" "$(cat "$tmp/s3/worker-requests")"
grep -q '"Content-Type":"application/pgp-signature","Cache-Control":"public, max-age=60","x-amz-meta-sha256":"[0-9a-f]\{64\}"' "$tmp/s3/meta/basalt-tools/44/x86_64/repodata/repomd.xml.asc.json" &&
  ok "written with the upload's content type and cache metadata" || bad "metadata" "$(cat "$tmp/s3/meta/basalt-tools/44/x86_64/repodata/repomd.xml.asc.json")"
[[ -n "$(sig_created "$R/repomd.xml.asc")" && "$(sig_created "$R/repomd.xml.asc")" == "$(sig_created "$tmp/s/002.asc")" ]] &&
  ok "the published signature is entry 002 (day 14)" || bad "the Worker published another signature" "$(gpg --batch --list-packets "$R/repomd.xml.asc" 2>&1)"
[[ "$(grep -c 'BEGIN PGP SIGNATURE' "$R/repomd.xml.asc")" == 1 ]] && ! grep -q '^[A-Za-z]*: ' "$R/repomd.xml.asc" &&
  ok "stored as one armored signature, without armor headers" || bad "stored signature form" "$(cat "$R/repomd.xml.asc")"
out="$(install_a 15 "$key_a" 2>&1)" && grep -q 'Complete!' <<<"$out" && ok "day 15: the client installs" || bad "day 15 client after the Worker" "$out"

step "9. what the Worker refuses"
before_sum="$(asc_sum)"
wput() { # wput FILE PATH [TOKEN_FILE] [METHOD]: HTTP status of a request to the Worker
  curl -sS -o "$tmp/wput.out" -w '%{http_code}' -X "${4:-PUT}" -H @<(printf 'Authorization: Bearer %s\n' "$(cat "${3:-$shm/worker-token}")") \
    --data-binary @"$1" "$wurl/$2"
}
p=basalt-tools/44/x86_64/repodata/repomd.xml.asc
gpg -q --batch --yes --pinentry-mode loopback --passphrase "" --local-user unknown@example.invalid --default-sig-expire 14d --detach-sign --armor -o "$tmp/unknown.asc" "$R/repomd.xml" 2>/dev/null
for c in "entry 003 (day 21) on day 15: 422 $tmp/s/003.asc $p" "entry 001, older than the published one: 409 $tmp/s/001.asc $p" \
  "a signature by an unknown key: 422 $tmp/unknown.asc $p" "entry 003 as another object (repomd.xml): 404 $tmp/s/003.asc basalt-tools/44/x86_64/repodata/repomd.xml" \
  "a path outside the repositories: 404 $tmp/s/003.asc keys/openbasalt-release-key.asc"; do
  name="${c%%: *}" rest="${c#*: }"
  read -r want file path <<<"$rest"
  got="$(wput "$file" "$path")"
  [[ "$got" == "$want" ]] && ok "Worker refuses $name (HTTP $got: $(sed -n 's/.*"error":"\([^"]*\)".*/\1/p' "$tmp/wput.out"))" || bad "Worker on $name: HTTP $got" "$(cat "$tmp/wput.out")"
done
got="$(wput "$tmp/s/003.asc" "$p" "$shm/worker-token" DELETE)"
[[ "$got" == 405 ]] && ok "Worker refuses DELETE (HTTP 405)" || bad "Worker on DELETE: HTTP $got"
got="$(wput "$tmp/s/003.asc" "$p" "$shm/wrong-token")"
[[ "$got" == 401 ]] && ok "Worker refuses a wrong bearer secret (HTTP 401)" || bad "Worker on a wrong secret: HTTP $got"
[[ "$(asc_sum)" == "$before_sum" ]] && ok "the published signature is unchanged after the refused requests" || bad "a refused request changed repomd.xml.asc"
[[ -z "$(find "$tmp/s3/objects" -newer "$R/repomd.xml.asc" -type f)" ]] && ok "no other object was written" || bad "objects written: $(find "$tmp/s3/objects" -newer "$R/repomd.xml.asc" -type f)"
(umask 077 && cp "$shm/wrong-token" "$shm/wrong-token-file")
out="$(env "${wenv[@]}" OB_RENEW_WORKER_TOKEN_FILE="$shm/wrong-token-file" OB_RENEW_NOW=$((now + 15 * day)) "$rel/metadata-renew.sh" 2>&1)" &&
  bad "metadata-renew.sh with a wrong bearer secret succeeded" "$out" ||
  { grep -q 'HTTP 401 unauthorized' <<<"$out" && ok "metadata-renew.sh with a wrong bearer secret fails and says so" || bad "wrong secret message" "$out"; }
out="$(env "${wenv[@]}" OB_RENEW_NOW=$((now + 15 * day)) "$rel/metadata-renew.sh" 2>&1)" &&
  ! grep -q 'published the signature of' <<<"$out" && ok "day 15 again: nothing newer to publish" || bad "second day 15 run" "$out"

step "9. day 22 through the Worker"
# An hour after entry 003's creation time: refused, it is not a day old yet
# and a good signature of this repomd.xml (entry 002) is in place.
printf '%s\n' $(( $(sig_created "$tmp/s/003.asc") + 3600 )) >"$tmp/worker/clock"
got="$(wput "$tmp/s/003.asc" "$p")"
[[ "$got" == 409 ]] && grep -q 'less than a day old' "$tmp/wput.out" &&
  ok "Worker refuses entry 003 an hour after its creation time (HTTP 409: $(sed -n 's/.*"error":"\([^"]*\)".*/\1/p' "$tmp/wput.out" | cut -c1-40))" ||
  bad "Worker on entry 003 an hour old: HTTP $got" "$(cat "$tmp/wput.out")"
printf '%s\n' $((now + 22 * day)) >"$tmp/worker/clock"
out="$(env "${wenv[@]}" OB_RENEW_NOW=$((now + 22 * day)) "$rel/metadata-renew.sh" 2>&1)" || true
grep -q 'published the signature of' <<<"$out" && [[ "$(sig_created "$R/repomd.xml.asc")" == "$(sig_created "$tmp/s/003.asc")" ]] &&
  ok "day 22: entry 003 published through the Worker" || bad "day 22 renewal" "$out"
out="$(install_a 22 "$key_a" 2>&1)" && grep -q 'Complete!' <<<"$out" && ok "day 22: the client installs" || bad "day 22 client" "$out"
out="$(install_a 37 "$key_a" 2>&1)" && bad "day 37: an expired signature accepted" "$out" || ok "day 37 without a renewal: refused again"
$SIGN_PODMAN rm -f -t 2 "$worker_cid" >/dev/null 2>&1 && worker_cid=""

printf '\nrenewal-client-test: %d passed, %d failed\n' "$pass" "$fails"
[[ $fails == 0 ]]
