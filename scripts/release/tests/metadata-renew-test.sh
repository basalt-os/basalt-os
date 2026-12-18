#!/usr/bin/env bash
# Tests for metadata renewal (docs/publishing.md, Metadata renewal):
# - sign-schedule.sh: signatures of one repomd.xml made ahead of time, each
#   with its planned creation and expiration time, encrypted to the renewal
#   key;
# - metadata-renew.sh against a local fake S3 endpoint (fake-s3.py) and a
#   local HTTP server for the public reads: it publishes the newest
#   signature that is due, only for the pinned repomd.xml, never one that
#   is not a good signature by the packages subkey, and reports when the
#   schedule runs out;
# - upload.sh with a renewal tree (only schedules and signatures, and only
#   while the published repomd.xml is unchanged) and with a schedule in a
#   normal tree (uploaded as metadata, pins updated).
#
#   scripts/release/tests/metadata-renew-test.sh
#
# No network, no real key: throwaway keys in a temporary GNUPGHOME. Needs
# gpg, python3, curl, tar, openssl and the AWS CLI v2 (skipped without aws).
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
rel="$here/.."
command -v aws >/dev/null || { echo "metadata-renew-test: aws (AWS CLI v2) not installed, skipped" >&2; exit 0; }
for c in gpg python3 curl tar openssl; do command -v "$c" >/dev/null || { echo "metadata-renew-test: $c not installed" >&2; exit 1; }; done
[[ "$(stat -f -c %T /dev/shm 2>/dev/null)" == tmpfs ]] || { echo "metadata-renew-test: needs a tmpfs at /dev/shm" >&2; exit 1; }

tmp="$(mktemp -d)"
shm="$(mktemp -d /dev/shm/metadata-renew-test.XXXXXX)"
pids=()
cleanup() {
  local p
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; wait "$p" 2>/dev/null || true; done
  rm -rf "$tmp" "$shm"
}
trap cleanup EXIT
fails=0 pass=0
eq() { if [[ "$2" == "$3" ]]; then pass=$((pass + 1)); else printf 'FAIL %s: expected [%s], got [%s]\n' "$1" "$2" "$3" >&2; fails=$((fails + 1)); fi; }
has() {
  if [[ "$3" == *"$2"* ]]; then pass=$((pass + 1)); else
    printf 'FAIL %s: [%s] not in output\n' "$1" "$2" >&2
    printf '%s\n' "$3" | sed 's/^/    /' >&2
    fails=$((fails + 1))
  fi
}

# --- Keys: a release-like signing key made 60 days ago, another signing key,
# and the renewal (encryption) key.
export GNUPGHOME="$tmp/gnupg"
mkdir -m 700 "$GNUPGHOME"
past="$(date -u -d '-60 days' +%Y%m%dT%H%M%S)"
printf 'test-passphrase' >"$shm/pass"
gpg -q --batch --pinentry-mode loopback --passphrase-file "$shm/pass" --faked-system-time "$past!" \
  --quick-gen-key 'renew test <renew@example.invalid>' rsa3072 sign 2y 2>/dev/null
gpg -q --batch --pinentry-mode loopback --passphrase-file "$shm/pass" --faked-system-time "$past!" \
  --quick-gen-key 'other key <other@example.invalid>' rsa3072 sign 2y 2>/dev/null
gpg -q --batch --pinentry-mode loopback --passphrase '' --quick-gen-key 'renewal test <renewal@example.invalid>' ed25519 cert 1y 2>/dev/null
gpg -q --batch --pinentry-mode loopback --passphrase '' --quick-add-key \
  "$(gpg --batch --with-colons --list-keys 'renewal test' | awk -F: '/^fpr:/ {print $10; exit}')" cv25519 encr 1y 2>/dev/null
fpr="$(gpg --batch --with-colons --list-keys 'renew test' | awk -F: '/^fpr:/ {print $10; exit}')"
other="$(gpg --batch --with-colons --list-keys 'other key' | awk -F: '/^fpr:/ {print $10; exit}')"
renewal="$(gpg --batch --with-colons --list-keys 'renewal test' | awk -F: '/^fpr:/ {print $10; exit}')"
gpg --batch --armor --export "$fpr" >"$tmp/release.asc"
gpg --batch --armor --export "$renewal" >"$tmp/renewal.asc"
(umask 077 && gpg --batch --armor --export-secret-keys "$renewal" >"$shm/renewal-secret.asc")
chmod 600 "$shm/renewal-secret.asc"

# --- Servers: fake S3 (writes) and plain HTTP over the same objects (reads).
mkdir -p "$tmp/s3/objects" "$tmp/s3/meta"
: >"$tmp/s3/requests"
python3 "$here/fake-s3.py" "$tmp/s3" "$tmp/s3/port" &
pids+=($!)
python3 -c '
import http.server, functools, sys
class Quiet(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *args):
        pass
h = functools.partial(Quiet, directory=sys.argv[1])
s = http.server.ThreadingHTTPServer(("127.0.0.1", 0), h)
open(sys.argv[2], "w").write(str(s.server_address[1]))
s.serve_forever()' "$tmp/s3/objects" "$tmp/http-port" &
pids+=($!)
for _ in $(seq 100); do [[ -s "$tmp/s3/port" && -s "$tmp/http-port" ]] && break; sleep 0.05; done
endpoint="http://127.0.0.1:$(cat "$tmp/s3/port")"
public="http://127.0.0.1:$(cat "$tmp/http-port")"
umask 077
printf 'AKIDTEST\n' >"$tmp/key_id"
printf 'secret-test\n' >"$tmp/secret"
chmod 600 "$tmp/key_id" "$tmp/secret"
umask 022

now="$(date +%s)"
day=86400
R=basalt-tools/44/x86_64/repodata
obj="$tmp/s3/objects"
mkdir -p "$obj/$R"
printf '<repomd>renew test %s</repomd>\n' "$now" >"$obj/$R/repomd.xml"
# The signature published at T0 (10 days ago, valid 14 days) and its schedule.
t0=$((now - 10 * day))
gpg -q --batch --pinentry-mode loopback --passphrase-file "$shm/pass" --faked-system-time "$(date -u -d "@$t0" +%Y%m%dT%H%M%S)!" \
  --local-user "$fpr!" --default-sig-expire 14d --detach-sign --armor -o "$obj/$R/repomd.xml.asc" "$obj/$R/repomd.xml" 2>/dev/null
schedule() { # schedule SIGNER OUT: a 28 day schedule from T0 (4 signatures)
  FPR="$1" PASSFILE="$shm/pass" T0="$t0" VALID_DAYS=14 SCHEDULE_DAYS=28 RECIPIENT="$tmp/renewal.asc" \
    LABEL=basalt-tools/44/x86_64 "$rel/sign-schedule.sh" "$obj/$R/repomd.xml" "$2"
}

# --- 1. sign-schedule.sh --------------------------------------------------------
rep="$(schedule "$fpr" "$obj/$R/repomd.xml.schedule")"
eq "schedule report" "schedule: 4 $((t0 + 28 * day + 14 * day))" "$rep"
gpg -q --batch --decrypt -o "$tmp/s.tar" "$obj/$R/repomd.xml.schedule" 2>/dev/null
mkdir "$tmp/s" && tar -C "$tmp/s" -xf "$tmp/s.tar"
has "manifest names the repomd.xml" "repomd-sha256 $(sha256sum "$obj/$R/repomd.xml" | cut -d' ' -f1)" "$(cat "$tmp/s/MANIFEST")"
eq "four signatures" 4 "$(find "$tmp/s" -name '*.asc' | wc -l)"
st="$(gpg --batch --status-fd 1 --verify "$tmp/s/002.asc" "$obj/$R/repomd.xml" 2>/dev/null || true)"
eq "signature 2: created T0 + 14 days, expires 14 days later" "$((t0 + 14 * day)) $((t0 + 28 * day))" \
  "$(awk '/^\[GNUPG:\] VALIDSIG / {print $5, $6; exit}' <<<"$st")"
has "the schedule is encrypted to the renewal key" "keyid" "$(gpg --batch --list-packets "$obj/$R/repomd.xml.schedule" 2>&1 | grep 'pubkey enc packet')"
rc=0
FPR="$fpr" PASSFILE="$shm/pass" T0="$t0" VALID_DAYS=8 SCHEDULE_DAYS=28 RECIPIENT="$tmp/renewal.asc" LABEL=x \
  "$rel/sign-schedule.sh" "$obj/$R/repomd.xml" "$tmp/x" >/dev/null 2>&1 || rc=$?
eq "signatures that would not overlap are refused" 1 "$rc"
rm -rf "$tmp/s" "$tmp/s.tar"

printf '%s  %s\n' "$(sha256sum "$obj/$R/repomd.xml" | cut -d' ' -f1)" "$R/repomd.xml" >"$tmp/pins"
renew() { # renew [VAR=VALUE...]: metadata-renew.sh, output in $out, status in $rc
  rc=0
  out="$(env OB_PUBLIC_URL="$public" OB_R2_BUCKET=testbucket OB_R2_ENDPOINT="$endpoint" \
    OB_R2_ACCESS_KEY_ID_FILE="$tmp/key_id" OB_R2_SECRET_ACCESS_KEY_FILE="$tmp/secret" \
    OB_METADATA_PINS="$tmp/pins" OB_RELEASE_PUBKEY="$tmp/release.asc" OB_SIGNING_SUBKEY="$fpr" \
    OB_RENEW_KEY_FILE="$shm/renewal-secret.asc" "$@" "$rel/metadata-renew.sh" 2>&1)" || rc=$?
}
created() { gpg --batch --status-fd 1 --verify "$obj/$R/repomd.xml.asc" "$obj/$R/repomd.xml" 2>/dev/null | awk '/^\[GNUPG:\] VALIDSIG / {print $5; exit}'; }
puts() { grep -c '^PUT ' "$tmp/s3/requests" || true; }

# --- 2. Due now: signature 1 (created 3 days ago) replaces the one of T0 ----------
renew
eq "renewal exits 0" 0 "$rc"; [[ $rc == 0 ]] || printf '%s\n' "$out" >&2
has "renewal publishes signature 1" "published the signature of $(date -u -d "@$((t0 + 7 * day))" +%Y-%m-%dT%H:%M:%SZ)" "$out"
eq "published signature is signature 1" "$((t0 + 7 * day))" "$(created)"
eq "one PUT, the signature" "PUT $R/repomd.xml.asc" "$(grep '^PUT ' "$tmp/s3/requests")"
has "signature cache-control" "max-age=60" "$(cat "$tmp/s3/meta/$R/repomd.xml.asc.json")"
has "schedule end reported" "renewable until" "$out"
cp "$obj/$R/repomd.xml.asc" "$tmp/sig1.asc"

# --- 3. Again: nothing newer is due ------------------------------------------------
: >"$tmp/s3/requests"
renew
eq "second run exits 0" 0 "$rc"
eq "second run uploads nothing" 0 "$(puts)"

# --- 4. Due only after OB_RENEW_DELAY_HOURS: signature 2 (T0 + 14 days) -----------
renew OB_RENEW_NOW=$((t0 + 14 * day + 12 * 3600))
eq "half a day after its creation time: nothing published" "0 $((t0 + 7 * day))" "$(puts) $(created)"
renew OB_RENEW_NOW=$((t0 + 15 * day + 60))
eq "a day after: signature 2 published" "$((t0 + 14 * day))" "$(created)"

# --- 5. The end of the schedule: a warning 30 days before, a failure 14 days before -
: >"$tmp/s3/requests"
renew OB_RENEW_NOW=$((t0 + 15 * day))
has "schedule end within 30 days warns" "WARN basalt-tools/44/x86_64: the signature schedule ends" "$out"
eq "warning only: exit 0" 0 "$rc"
renew OB_RENEW_NOW=$((t0 + 29 * day + 2 * 3600))
eq "schedule end within 14 days fails" 1 "$rc"
has "failure names renew-sign.sh" "sign every repository again with renew-sign.sh" "$out"
eq "it still publishes the last signature" "$((t0 + 28 * day))" "$(created)"
renew OB_RENEW_NOW=$((t0 + 43 * day))
eq "after the last signature expired: failure" 1 "$rc"
has "expired reported" "expired on" "$out"
# Back to signature 1 for the next cases.
cp "$tmp/sig1.asc" "$obj/$R/repomd.xml.asc"

# --- 6. A repomd.xml that is not the pinned one: nothing published ----------------
cp "$obj/$R/repomd.xml" "$tmp/repomd.orig"
cp "$obj/$R/repomd.xml.asc" "$tmp/asc.before"
printf '<repomd>older</repomd>\n' >"$obj/$R/repomd.xml"
: >"$tmp/s3/requests"
renew
eq "unpinned repomd.xml fails" 1 "$rc"
has "unpinned message" "is not the pinned one" "$out"
eq "unpinned: nothing uploaded" 0 "$(puts)"
cp "$tmp/repomd.orig" "$obj/$R/repomd.xml"

# --- 7. A schedule with signatures by another key: nothing published --------------
cp "$obj/$R/repomd.xml.schedule" "$tmp/schedule.good"
schedule "$other" "$obj/$R/repomd.xml.schedule" >/dev/null
: >"$tmp/s3/requests"
renew
eq "foreign signatures fail" 1 "$rc"
has "foreign signatures message" "are not good signatures by" "$out"
eq "foreign signatures: nothing uploaded" 0 "$(puts)"
eq "signature untouched" "$(sha256sum <"$tmp/asc.before")" "$(sha256sum <"$obj/$R/repomd.xml.asc")"
cp "$tmp/schedule.good" "$obj/$R/repomd.xml.schedule"

# --- 8. Without the renewal key: a report, no upload ------------------------------
: >"$tmp/s3/requests"
renew OB_RENEW_KEY_FILE=
eq "report mode exits 0 while the signature is valid" 0 "$rc"
has "report mode says why nothing is renewed" "no renewal key here" "$out"
eq "report mode uploads nothing" 0 "$(puts)"

# --- 9. --dry-run with the key: a plan, no upload -----------------------------------
renew_dry() {
  rc=0
  out="$(OB_PUBLIC_URL="$public" OB_R2_BUCKET=testbucket OB_METADATA_PINS="$tmp/pins" OB_RELEASE_PUBKEY="$tmp/release.asc" \
    OB_SIGNING_SUBKEY="$fpr" OB_RENEW_KEY_FILE="$shm/renewal-secret.asc" OB_RENEW_NOW=$((t0 + 22 * day)) \
    "$rel/metadata-renew.sh" --dry-run 2>&1)" || rc=$?
}
: >"$tmp/s3/requests"
renew_dry
has "dry run plans a signature" "plan basalt-tools/44/x86_64: would publish" "$out"
eq "dry run uploads nothing" 0 "$(puts)"
rc=0
OB_R2_BUCKET=obpkg OB_RENEW_NOW=1 OB_METADATA_PINS="$tmp/pins" "$rel/metadata-renew.sh" >/dev/null 2>&1 || rc=$?
eq "OB_RENEW_NOW is refused for the obpkg bucket" 1 "$rc"

# --- 10. upload.sh: a renewal tree ---------------------------------------------------
mk_renewal_tree() { # mk_renewal_tree DIR: what renew-sign.sh writes
  local d="$1" exp
  rm -rf "$d"
  mkdir -p "$d/$R"
  cp "$obj/$R/repomd.xml" "$d/$R/repomd.xml"
  gpg -q --batch --pinentry-mode loopback --passphrase-file "$shm/pass" --local-user "$fpr!" --default-sig-expire 14d \
    --detach-sign --armor -o "$d/$R/repomd.xml.asc" "$d/$R/repomd.xml" 2>/dev/null
  head -c 300 /dev/urandom >"$d/$R/repomd.xml.schedule"
  exp=$((now + 14 * day))
  {
    echo "signed and verified 2026-01-01T00:00:00Z"
    echo "mode: key-file"
    echo "repo: renewal"
    echo "metadata expires: $(date -u -d "@$exp" +%Y-%m-%dT%H:%M:%SZ) ($exp)"
    (cd "$d" && find . -mindepth 2 -type f -printf '%P\n' | sort | xargs -d '\n' sha256sum)
  } >"$d/SIGNED-OK"
}
run_upload() {
  rc=0
  out="$(OB_R2_BUCKET=testbucket OB_R2_ENDPOINT="$endpoint" OB_R2_ACCESS_KEY_ID_FILE="$tmp/key_id" \
    OB_R2_SECRET_ACCESS_KEY_FILE="$tmp/secret" "$@" 2>&1)" || rc=$?
}
mk_renewal_tree "$tmp/renewal"
: >"$tmp/s3/requests"
run_upload "$rel/upload.sh" "$tmp/renewal"
eq "renewal upload exits 0" 0 "$rc"; [[ $rc == 0 ]] || printf '%s\n' "$out" >&2
eq "renewal upload: the schedule, then the signature" "PUT $R/repomd.xml.schedule PUT $R/repomd.xml.asc" \
  "$(grep '^PUT ' "$tmp/s3/requests" | tr '\n' ' ' | sed 's/ $//')"
eq "renewed signature published" "$(sha256sum <"$tmp/renewal/$R/repomd.xml.asc")" "$(sha256sum <"$obj/$R/repomd.xml.asc")"
mk_renewal_tree "$tmp/renewal"
printf '<repomd>published meanwhile</repomd>\n' >"$obj/$R/repomd.xml"
: >"$tmp/s3/requests"
run_upload "$rel/upload.sh" "$tmp/renewal"
eq "renewal of a repomd.xml that changed meanwhile fails" 1 "$rc"
has "changed meanwhile message" "changed since renew-sign.sh read it" "$out"
eq "changed meanwhile: nothing uploaded" 0 "$(puts)"
cp "$tmp/repomd.orig" "$obj/$R/repomd.xml"
mk_renewal_tree "$tmp/renewal"
echo extra >"$tmp/renewal/$R/primary.xml.zst"
(cd "$tmp/renewal" && sha256sum "$R/primary.xml.zst") >>"$tmp/renewal/SIGNED-OK"
run_upload "$rel/upload.sh" "$tmp/renewal"
eq "a renewal tree with other files is refused" 1 "$rc"

# --- 11. upload.sh: a normal tree with a schedule, and the pins ---------------------
d="$tmp/tree"
mkdir -p "$d/basalt-testing/44/x86_64/repodata"
head -c 2000 /dev/urandom >"$d/basalt-testing/44/x86_64/pkg-1.0-1.fc44.x86_64.rpm"
head -c 500 /dev/urandom >"$d/basalt-testing/44/x86_64/repodata/aaaa-primary.xml.zst"
echo "<repomd new/>" >"$d/basalt-testing/44/x86_64/repodata/repomd.xml"
echo sig >"$d/basalt-testing/44/x86_64/repodata/repomd.xml.asc"
echo schedule >"$d/basalt-testing/44/x86_64/repodata/repomd.xml.schedule"
exp=$((now + 14 * day))
{
  echo "signed and verified 2026-01-01T00:00:00Z"
  echo "mode: key-file"
  echo "repo: basalt-testing"
  echo "metadata expires: $(date -u -d "@$exp" +%Y-%m-%dT%H:%M:%SZ) ($exp)"
  (cd "$d" && find basalt-testing -type f | sort | xargs -d '\n' sha256sum)
} >"$d/SIGNED-OK"
printf '# old\n%s  basalt-testing/44/x86_64/repodata/repomd.xml\n%s  %s\n' "$(printf '%064d' 0)" "$(sha256sum "$obj/$R/repomd.xml" | cut -d' ' -f1)" "$R/repomd.xml" >"$tmp/pins2"
: >"$tmp/s3/requests"
run_upload env OB_METADATA_PINS="$tmp/pins2" "$rel/upload.sh" "$d"
eq "normal upload exits 0" 0 "$rc"; [[ $rc == 0 ]] || printf '%s\n' "$out" >&2
eq "schedule uploaded before repomd.xml and its signature" "repomd.xml.schedule repomd.xml repomd.xml.asc" \
  "$(grep '^PUT ' "$tmp/s3/requests" | tail -3 | awk '{print $2}' | sed 's|.*/||' | tr '\n' ' ' | sed 's/ $//')"
has "schedule cache-control" "max-age=60" "$(cat "$tmp/s3/meta/basalt-testing/44/x86_64/repodata/repomd.xml.schedule.json")"
eq "pins: the new repomd.xml, the other repository kept" \
  "$(sha256sum "$d/basalt-testing/44/x86_64/repodata/repomd.xml" | cut -d' ' -f1)  basalt-testing/44/x86_64/repodata/repomd.xml|$(sha256sum "$obj/$R/repomd.xml" | cut -d' ' -f1)  $R/repomd.xml" \
  "$(grep -v '^#' "$tmp/pins2" | tr '\n' '|' | sed 's/|$//')"

printf 'metadata-renew-test: %d passed, %d failed\n' "$pass" "$fails" >&2
[[ $fails == 0 ]]
