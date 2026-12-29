#!/usr/bin/env bash
# Tests for metadata renewal (docs/publishing.md, Metadata renewal):
# - sign-schedule.sh: signatures of one repomd.xml made ahead of time, each
#   with its planned creation and expiration time, the one published now as
#   entry 000, encrypted to the renewal key, and cut short (with a warning)
#   at the expiration of the signing subkey;
# - metadata-renew.sh against a local fake S3 endpoint (fake-s3.py): it
#   publishes the newest signature that clients accept now, only for the
#   pinned repomd.xml, never one that is not a good signature by the
#   packages subkey; it leaves a repomd.xml written in the last hour alone,
#   fails loudly when a publish runs at the same moment, replaces a
#   published signature that clients refuse (from another key, or created
#   in the future), goes on with the other repositories when one cannot be
#   read, and reports when the schedule runs out;
# - metadata-renew.sh's options for the renewal Worker (an https URL, a
#   0600 bearer secret file, no test clock against a real Worker), and the
#   bucket token used only with OB_RENEW_UPLOAD=s3 and never next to the
#   Worker, in the script and in the workflow's run block; a published
#   signature that lasts longer is not replaced; the
#   Worker itself is tested in obpkg/renew-worker and, with dnf clients, by
#   renewal-client-test.sh;
# - renew-sign.sh and pin-published.sh refuse a repomd.xml older than the
#   pinned one;
# - metadata-expiry.sh: a signature created in the future fails; a
#   repository with a schedule has its own threshold;
# - metadata-watch.sh against a local stand-in for GitHub's API and a
#   server that never answers: disabled, stale or unreadable workflows are
#   reported within the time limit, the hook gets the report, a heartbeat
#   when all is well, and --on-failure for the OnFailure= unit;
# - upload.sh with a renewal tree (only schedules and signatures, and only
#   while the published repomd.xml is unchanged) and with a schedule in a
#   normal tree (uploaded as metadata, pins with revisions updated).
#
#   scripts/release/tests/metadata-renew-test.sh
#
# No network, no real key: throwaway keys in a temporary GNUPGHOME. Needs
# gpg, python3, curl, tar, openssl and the AWS CLI v2. Without the AWS CLI it
# is skipped with a message, except in CI ($CI set), where that fails.
set -euo pipefail
# As on CI runners, which start jobs with SIGPIPE ignored: a write to a
# closed pipe then fails with an error message instead of ending the
# writer quietly (bash 5.2 prints it for a process substitution that
# writes after read returned), and the checks below see that message.
trap '' PIPE

here="$(cd "$(dirname "$0")" && pwd)"
rel="$here/.."
if ! command -v aws >/dev/null; then
  if [[ -n "${CI:-}" ]]; then
    echo "metadata-renew-test: FAIL: aws (AWS CLI v2) is not installed, and CI must run this test" >&2
    exit 1
  fi
  echo "metadata-renew-test: SKIPPED: aws (AWS CLI v2) not installed" >&2
  exit 0
fi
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
hasnt() {
  if [[ "$3" != *"$2"* ]]; then pass=$((pass + 1)); else
    printf 'FAIL %s: [%s] in output\n' "$1" "$2" >&2
    fails=$((fails + 1))
  fi
}
sha() { sha256sum <"$1"; }

# --- Keys: release-like signing keys made 60 days ago (one valid 2 years,
# one that expires in 20 days), another signing key, the renewal key.
export GNUPGHOME="$tmp/gnupg"
mkdir -m 700 "$GNUPGHOME"
now="$(date +%s)"
day=86400
past="$(date -u -d '-60 days' +%Y%m%dT%H%M%S)"
printf 'test-passphrase' >"$shm/pass"
G=(gpg -q --batch --pinentry-mode loopback --passphrase-file "$shm/pass")
"${G[@]}" --faked-system-time "$past!" --quick-gen-key 'renew test <renew@example.invalid>' rsa3072 sign 2y 2>/dev/null
"${G[@]}" --faked-system-time "$past!" --quick-gen-key 'other key <other@example.invalid>' rsa3072 sign 2y 2>/dev/null
"${G[@]}" --faked-system-time "$past!" --quick-gen-key 'short key <short@example.invalid>' rsa3072 sign 80d 2>/dev/null
gpg -q --batch --pinentry-mode loopback --passphrase '' --quick-gen-key 'renewal test <renewal@example.invalid>' ed25519 cert 1y 2>/dev/null
gpg -q --batch --pinentry-mode loopback --passphrase '' --quick-add-key \
  "$(gpg --batch --with-colons --list-keys 'renewal test' | awk -F: '/^fpr:/ {print $10; exit}')" cv25519 encr 1y 2>/dev/null
keyfpr() { gpg --batch --with-colons --list-keys "$1" | awk -F: '/^fpr:/ {print $10; exit}'; }
fpr="$(keyfpr 'renew test')" other="$(keyfpr 'other key')" short="$(keyfpr 'short key')" renewal="$(keyfpr 'renewal test')"
gpg --batch --armor --export "$fpr" >"$tmp/release.asc"
gpg --batch --armor --export "$renewal" >"$tmp/renewal.asc"
(umask 077 && gpg --batch --armor --export-secret-keys "$renewal" >"$shm/renewal-secret.asc")
chmod 600 "$shm/renewal-secret.asc"

# --- Servers: fake S3, plain HTTP over the same objects (public reads), and
# a stand-in for GitHub's API (files under $tmp/gh, <path>.json).
mkdir -p "$tmp/s3/objects" "$tmp/s3/meta" "$tmp/s3/fail" "$tmp/gh"
: >"$tmp/s3/requests"
python3 "$here/fake-s3.py" "$tmp/s3" "$tmp/s3/port" &
pids+=($!)
python3 -c '
import http.server, functools, os, sys, urllib.parse
class Quiet(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *args):
        pass
class Api(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass
    def do_GET(self):
        p = os.path.join(sys.argv[3], urllib.parse.urlsplit(self.path).path.lstrip("/") + ".json")
        if not os.path.isfile(p):
            self.send_response(404); self.end_headers(); return
        body = open(p, "rb").read()
        self.send_response(200); self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
import threading
for handler, port_file in ((functools.partial(Quiet, directory=sys.argv[1]), sys.argv[2]), (Api, sys.argv[4])):
    s = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
    open(port_file, "w").write(str(s.server_address[1]))
    threading.Thread(target=s.serve_forever, daemon=True).start()
threading.Event().wait()' "$tmp/s3/objects" "$tmp/http-port" "$tmp/gh" "$tmp/gh-port" &
pids+=($!)
# A server that accepts connections and never answers.
python3 -c '
import socket, sys, time
s = socket.socket(); s.bind(("127.0.0.1", 0)); s.listen(64)
open(sys.argv[1], "w").write(str(s.getsockname()[1]))
held = []
while True:
    c, _ = s.accept(); held.append(c)' "$tmp/hang-port" &
pids+=($!)
for _ in $(seq 100); do [[ -s "$tmp/s3/port" && -s "$tmp/http-port" && -s "$tmp/gh-port" && -s "$tmp/hang-port" ]] && break; sleep 0.05; done
endpoint="http://127.0.0.1:$(cat "$tmp/s3/port")"
public="http://127.0.0.1:$(cat "$tmp/http-port")"
ghapi="http://127.0.0.1:$(cat "$tmp/gh-port")"
hang="http://127.0.0.1:$(cat "$tmp/hang-port")"
umask 077
printf 'AKIDTEST\n' >"$tmp/key_id"
printf 'secret-test\n' >"$tmp/secret"
chmod 600 "$tmp/key_id" "$tmp/secret"
umask 022

R=basalt-tools/44/x86_64/repodata
obj="$tmp/s3/objects"
mkdir -p "$obj/$R"
# repomd REVISION TEXT: a repomd.xml in the bucket, written two hours ago.
repomd() {
  printf '<repomd><revision>%s</revision><data>%s</data></repomd>\n' "$1" "$2" >"$obj/$R/repomd.xml"
  touch -d '2 hours ago' "$obj/$R/repomd.xml"
}
# sign_at OUT EPOCH DAYS [KEY]: a signature of the bucket's repomd.xml created at EPOCH.
sign_at() {
  "${G[@]}" --yes --faked-system-time "$(date -u -d "@$2" +%Y%m%dT%H%M%S)!" --local-user "${4:-$fpr}!" \
    --default-sig-expire "$3d" --detach-sign --armor -o "$1" "$obj/$R/repomd.xml" 2>/dev/null
}
rev0=$((now - 20 * day))
repomd "$rev0" first
# The signature published at T0 (10 days ago, valid 14 days) and its schedule.
t0=$((now - 10 * day))
sign_at "$obj/$R/repomd.xml.asc" "$t0" 14
cp "$obj/$R/repomd.xml.asc" "$tmp/sig0.asc"
schedule() { # schedule SIGNER OUT [T0] [FIRST] [SCHEDULE_DAYS]: from T0 (default: the T0 above)
  local src=0
  FPR="$1" PASSFILE="$shm/pass" T0="${3:-$t0}" FIRST="${4:-$tmp/sig0.asc}" VALID_DAYS=14 SCHEDULE_DAYS="${5:-28}" \
    RECIPIENT="$tmp/renewal.asc" LABEL=basalt-tools/44/x86_64 "$rel/sign-schedule.sh" "$obj/$R/repomd.xml" "$2" \
    2>"$tmp/schedule.err" || src=$?
  cat "$tmp/schedule.err" >>"$tmp/stderr.log"
  cat "$tmp/schedule.err" >&2
  return "$src"
}
# Every run's stderr (or combined output) is kept here: no write error may
# show in it, so a real error is never lost among harmless ones.
: >"$tmp/stderr.log"

# --- 1. sign-schedule.sh --------------------------------------------------------
rep="$(schedule "$fpr" "$obj/$R/repomd.xml.schedule")"
eq "schedule report: entry 000 and 4 more" "schedule: 5 $((t0 + 28 * day + 14 * day))" "$rep"
gpg -q --batch --decrypt -o "$tmp/s.tar" "$obj/$R/repomd.xml.schedule" 2>/dev/null
mkdir "$tmp/s" && tar -C "$tmp/s" -xf "$tmp/s.tar"
has "manifest names the repomd.xml" "repomd-sha256 $(sha "$obj/$R/repomd.xml" | cut -d' ' -f1)" "$(cat "$tmp/s/MANIFEST")"
eq "five signatures" 5 "$(find "$tmp/s" -name '*.asc' | wc -l)"
eq "entry 000 is the signature published at T0" "$(sha "$tmp/sig0.asc")" "$(sha "$tmp/s/000.asc")"
st="$(gpg --batch --status-fd 1 --verify "$tmp/s/002.asc" "$obj/$R/repomd.xml" 2>/dev/null || true)"
eq "signature 2: created T0 + 14 days, expires 14 days later" "$((t0 + 14 * day)) $((t0 + 28 * day))" \
  "$(awk '/^\[GNUPG:\] VALIDSIG / {print $5, $6; exit}' <<<"$st")"
has "the schedule is encrypted to the renewal key" "keyid" "$(gpg --batch --list-packets "$obj/$R/repomd.xml.schedule" 2>&1 | grep 'pubkey enc packet')"
rc=0
FPR="$fpr" PASSFILE="$shm/pass" T0="$t0" FIRST="$tmp/sig0.asc" VALID_DAYS=8 SCHEDULE_DAYS=28 RECIPIENT="$tmp/renewal.asc" LABEL=x \
  "$rel/sign-schedule.sh" "$obj/$R/repomd.xml" "$tmp/x" >/dev/null 2>&1 || rc=$?
eq "signatures that would not overlap are refused" 1 "$rc"
sign_at "$tmp/sig0-10d.asc" "$t0" 10
rc=0; schedule "$fpr" "$tmp/x" "$t0" "$tmp/sig0-10d.asc" >/dev/null 2>&1 || rc=$?
eq "a first signature without the schedule's validity is refused" 1 "$rc"
# A subkey that expires in 20 days: the schedule stops before, with a warning.
sign_at "$tmp/short0.asc" "$t0" 14 "$short"
rc=0
out="$(schedule "$short" "$tmp/short.schedule" "$t0" "$tmp/short0.asc" 2>&1)" || rc=$?
eq "a subkey that expires first: no failure" 0 "$rc"
has "a subkey that expires first: a warning" "the schedule stops at" "$out"
has "a subkey that expires first: entry 000 and 2 more (each ends before the subkey)" "schedule: 3 $((t0 + 14 * day + 14 * day))" "$out"
rm -rf "$tmp/s" "$tmp/s.tar"

pin_line() { printf '%s  %s  %s\n' "$(sha "$obj/$R/repomd.xml" | cut -d' ' -f1)" "$R/repomd.xml" "$1"; }
pin_line "$rev0" >"$tmp/pins"
renew() { # renew [VAR=VALUE...]: metadata-renew.sh through the S3 API, output in $out, status in $rc
  rc=0
  out="$(env OB_PUBLIC_URL="$public" OB_R2_BUCKET=testbucket OB_R2_ENDPOINT="$endpoint" \
    OB_R2_ACCESS_KEY_ID_FILE="$tmp/key_id" OB_R2_SECRET_ACCESS_KEY_FILE="$tmp/secret" \
    OB_METADATA_PINS="$tmp/pins" OB_RELEASE_PUBKEY="$tmp/release.asc" OB_SIGNING_SUBKEY="$fpr" \
    OB_RENEW_KEY_FILE="$shm/renewal-secret.asc" OB_RENEW_UPLOAD=s3 "$@" "$rel/metadata-renew.sh" 2>&1)" || rc=$?
  printf '%s\n' "$out" >>"$tmp/stderr.log"
}
created() { gpg --batch --status-fd 1 --verify "$obj/$R/repomd.xml.asc" "$obj/$R/repomd.xml" 2>/dev/null | awk '/^\[GNUPG:\] VALIDSIG / {print $5; exit}'; }
puts() { grep -c '^PUT ' "$tmp/s3/requests" || true; }

# --- 2. A repomd.xml written minutes ago is left alone; then signature 1 is due --
touch "$obj/$R/repomd.xml"
renew
eq "fresh repomd.xml: exit 0" 0 "$rc"
has "fresh repomd.xml: left for the next run" "left for the next run" "$out"
eq "fresh repomd.xml: nothing uploaded" 0 "$(puts)"
touch -d '2 hours ago' "$obj/$R/repomd.xml"
: >"$tmp/s3/requests"
renew
eq "renewal exits 0" 0 "$rc"; [[ $rc == 0 ]] || printf '%s\n' "$out" >&2
has "renewal publishes signature 1" "published the signature of $(date -u -d "@$((t0 + 7 * day))" +%Y-%m-%dT%H:%M:%SZ)" "$out"
eq "published signature is signature 1" "$((t0 + 7 * day))" "$(created)"
eq "one PUT, the signature" "PUT $R/repomd.xml.asc" "$(grep '^PUT ' "$tmp/s3/requests")"
eq "repomd.xml read through the S3 API, three times" 3 "$(grep -c "^GET $R/repomd.xml\$" "$tmp/s3/requests")"
has "signature cache-control" "max-age=60" "$(cat "$tmp/s3/meta/$R/repomd.xml.asc.json")"
has "schedule end reported" "renewable until" "$out"
cp "$obj/$R/repomd.xml.asc" "$tmp/sig1.asc"

# --- 3. Again: nothing newer is due ------------------------------------------------
: >"$tmp/s3/requests"
renew
eq "second run exits 0" 0 "$rc"
eq "second run uploads nothing" 0 "$(puts)"

# --- 3b. A published signature that lasts longer is kept -----------------------------
# A 90 day signature (renewed by hand) next to the schedule: signature 2 is
# newer but expires first, so it does not replace it.
sign_at "$obj/$R/repomd.xml.asc" $((t0 + day)) 90
: >"$tmp/s3/requests"
renew OB_RENEW_NOW=$((t0 + 15 * day + 60))
eq "a longer published signature: exit 0" 0 "$rc"
eq "a longer published signature: not replaced by a shorter one" 0 "$(puts)"
has "a longer published signature: reported valid until its end" "valid until $(date -u -d "@$((t0 + 91 * day))" +%Y-%m-%dT%H:%M:%SZ)" "$out"
cp "$tmp/sig1.asc" "$obj/$R/repomd.xml.asc"

# --- 4. Due only after OB_RENEW_DELAY_HOURS: signature 2 (T0 + 14 days) -----------
renew OB_RENEW_NOW=$((t0 + 14 * day + 12 * 3600))
eq "half a day after its creation time: nothing published" "$((t0 + 7 * day))" "$(created)"
renew OB_RENEW_NOW=$((t0 + 15 * day + 60))
eq "a day after: signature 2 published" "$((t0 + 14 * day))" "$(created)"

# --- 5. The end of the schedule: a warning 30 days before, a failure 14 days before -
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

# --- 6. A published signature created in the future: a failure, and replaced ----
cp "$tmp/sig1.asc" "$obj/$R/repomd.xml.asc"
sign_at "$obj/$R/repomd.xml.asc" $((now + 5 * day)) 14
renew
eq "future signature: the run fails" 1 "$rc"
has "future signature: named" "in the future" "$out"
eq "future signature: replaced by the newest one valid now (signature 1)" "$((t0 + 7 * day))" "$(created)"
sign_at "$tmp/future.asc" $((now + 5 * day)) 14
rc=0
out="$(OB_RELEASE_PUBKEY="$tmp/release.asc" OB_SIGNING_SUBKEY="$fpr" "$rel/metadata-expiry.sh" --file "$obj/$R/repomd.xml" "$tmp/future.asc" 2>&1)" || rc=$?
eq "metadata-expiry.sh: a future signature fails" 1 "$rc"
has "metadata-expiry.sh: future named" "in the future" "$out"

# --- 7. Entry 000 repairs a wrong signature right after a publish ------------------
# A schedule made two days ago: only its entry 000 is valid now.
t1=$((now - 2 * day))
sign_at "$tmp/t1-0.asc" "$t1" 14
schedule "$fpr" "$obj/$R/repomd.xml.schedule" "$t1" "$tmp/t1-0.asc" >/dev/null
sign_at "$obj/$R/repomd.xml.asc" "$t0" 14 "$other"
renew
eq "a signature by another key: the run fails" 1 "$rc"
has "a signature by another key: named" "not a good signature" "$out"
eq "entry 000 published in its place" "$t1" "$(created)"
schedule "$fpr" "$obj/$R/repomd.xml.schedule" >/dev/null
cp "$tmp/sig1.asc" "$obj/$R/repomd.xml.asc"

# --- 8. A publish at the same moment as the renewal ------------------------------------
# The renewal is due (signature 0 published); the hook stands for upload.sh
# writing a new repomd.xml (and, in the first case, its signature) right
# after the renewal's upload.
cp "$tmp/sig0.asc" "$obj/$R/repomd.xml.asc"
cp "$obj/$R/repomd.xml" "$tmp/repomd.orig"
hook_both="printf '<repomd><revision>$now</revision></repomd>\n' >'$obj/$R/repomd.xml' && GNUPGHOME='$GNUPGHOME' gpg -q --batch --yes --pinentry-mode loopback --passphrase-file '$shm/pass' --local-user '$fpr!' --default-sig-expire 14d --detach-sign --armor -o '$obj/$R/repomd.xml.asc' '$obj/$R/repomd.xml'"
renew OB_RENEW_TEST_HOOK="$hook_both"
eq "publish during the renewal, finished: the run fails" 1 "$rc"
has "publish during the renewal, finished: its own signature is in place" "its repomd.xml and its own signature are in place" "$out"
cp "$tmp/repomd.orig" "$obj/$R/repomd.xml" && touch -d '2 hours ago' "$obj/$R/repomd.xml"
cp "$tmp/sig0.asc" "$obj/$R/repomd.xml.asc"
renew OB_RENEW_TEST_HOOK="printf '<repomd><revision>$now</revision></repomd>\n' >'$obj/$R/repomd.xml'"
eq "publish during the renewal, half done, no new schedule: the run fails" 1 "$rc"
has "publish during the renewal, half done: says to run upload.sh again" "run upload.sh of that publish again" "$out"
has "publish during the renewal, half done: and what if the tree is gone" "if that tree is gone, sign again with sign.sh from the inputs" "$out"
cp "$tmp/repomd.orig" "$obj/$R/repomd.xml" && touch -d '2 hours ago' "$obj/$R/repomd.xml"
cp "$tmp/sig0.asc" "$obj/$R/repomd.xml.asc"
# The publish wrote its repomd.xml and schedule; its signature was overwritten.
printf '<repomd><revision>%s</revision><data>new publish</data></repomd>\n' "$now" >"$tmp/new-repomd.xml"
"${G[@]}" --local-user "$fpr!" --default-sig-expire 14d --detach-sign --armor -o "$tmp/new0.asc" "$tmp/new-repomd.xml" 2>/dev/null
new_t0="$(gpg --batch --status-fd 1 --verify "$tmp/new0.asc" "$tmp/new-repomd.xml" 2>/dev/null | awk '/^\[GNUPG:\] VALIDSIG / {print $5; exit}')"
FPR="$fpr" PASSFILE="$shm/pass" T0="$new_t0" FIRST="$tmp/new0.asc" VALID_DAYS=14 SCHEDULE_DAYS=28 RECIPIENT="$tmp/renewal.asc" \
  LABEL=basalt-tools/44/x86_64 "$rel/sign-schedule.sh" "$tmp/new-repomd.xml" "$tmp/new.schedule" >/dev/null
cp "$obj/$R/repomd.xml.schedule" "$tmp/schedule.keep"
renew OB_RENEW_TEST_HOOK="cp '$tmp/new-repomd.xml' '$obj/$R/repomd.xml' && cp '$tmp/new.schedule' '$obj/$R/repomd.xml.schedule'"
eq "publish during the renewal, signature overwritten: the run fails" 1 "$rc"
has "publish during the renewal, signature overwritten: put back from entry 000" "put back from the new repomd.xml's schedule (entry 000)" "$out"
eq "publish during the renewal, signature overwritten: the publish's own signature is back" "$(sha "$tmp/new0.asc")" "$(sha "$obj/$R/repomd.xml.asc")"
cp "$tmp/schedule.keep" "$obj/$R/repomd.xml.schedule"
cp "$tmp/repomd.orig" "$obj/$R/repomd.xml" && touch -d '2 hours ago' "$obj/$R/repomd.xml"
cp "$tmp/sig1.asc" "$obj/$R/repomd.xml.asc"

# --- 9. A repomd.xml that is not the pinned one: nothing published ----------------
cp "$obj/$R/repomd.xml.asc" "$tmp/asc.before"
repomd $((rev0 - day)) older
: >"$tmp/s3/requests"
renew
eq "unpinned repomd.xml fails" 1 "$rc"
has "unpinned message, with the revisions" "is not the pinned one (revision $(date -u -d "@$rev0" +%Y-%m-%dT%H:%M:%SZ)) and not newer: someone changed the bucket" "$out"
eq "unpinned: nothing uploaded" 0 "$(puts)"
repomd "$now" "just published"
touch "$obj/$R/repomd.xml"
renew
eq "a new publish in its first hour: settling, not a failure" 0 "$rc"
has "a new publish in its first hour: settling" "(settling: a publish may be under way)" "$out"
touch -d '2 hours ago' "$obj/$R/repomd.xml"
renew
eq "a new publish whose pins were not committed: a failure" 1 "$rc"
has "a new publish whose pins were not committed: says so plainly" "commit obpkg/metadata-pins" "$out"
cp "$tmp/repomd.orig" "$obj/$R/repomd.xml" && touch -d '2 hours ago' "$obj/$R/repomd.xml"

# --- 10. A schedule with signatures by another key: nothing published --------------
cp "$obj/$R/repomd.xml.schedule" "$tmp/schedule.good"
sign_at "$tmp/other0.asc" "$t0" 14 "$other"
schedule "$other" "$obj/$R/repomd.xml.schedule" "$t0" "$tmp/other0.asc" >/dev/null
: >"$tmp/s3/requests"
renew
eq "foreign signatures fail" 1 "$rc"
has "foreign signatures message" "are not good signatures by" "$out"
eq "foreign signatures: nothing uploaded" 0 "$(puts)"
eq "signature untouched" "$(sha "$tmp/asc.before")" "$(sha "$obj/$R/repomd.xml.asc")"
cp "$tmp/schedule.good" "$obj/$R/repomd.xml.schedule"

# --- 11. One repository that cannot be read does not stop the others ---------------
R2=basalt-testing/44/x86_64/repodata
mkdir -p "$obj/$R2" "$tmp/s3/fail/$R2"
cp "$obj/$R/repomd.xml" "$obj/$R/repomd.xml.asc" "$obj/$R/repomd.xml.schedule" "$obj/$R2/"
touch -d '2 hours ago' "$obj/$R2/repomd.xml"
: >"$tmp/s3/fail/$R2/repomd.xml"
cp "$tmp/pins" "$tmp/pins.one"
printf '%s  %s  %s\n' "$(sha "$obj/$R2/repomd.xml" | cut -d' ' -f1)" "$R2/repomd.xml" "$rev0" >>"$tmp/pins"
renew
eq "an unreadable repository: the run fails" 1 "$rc"
has "an unreadable repository: named" "FAIL basalt-testing/44/x86_64: cannot read repomd.xml" "$out"
has "the other repository is still checked" "ok   basalt-tools/44/x86_64: valid until" "$out"
rm -rf "${tmp:?}/s3/fail/${R2:?}" "${obj:?}/${R2:?}"
cp "$tmp/pins.one" "$tmp/pins"

# --- 12. Without the renewal key, without the bucket: a report from the public URL --
report() {
  rc=0
  out="$(env OB_PUBLIC_URL="$public" OB_R2_BUCKET=testbucket OB_METADATA_PINS="$tmp/pins" OB_RELEASE_PUBKEY="$tmp/release.asc" \
    OB_SIGNING_SUBKEY="$fpr" "$rel/metadata-renew.sh" 2>&1)" || rc=$?
  printf '%s\n' "$out" >>"$tmp/stderr.log"
}
: >"$tmp/s3/requests"
report
eq "report mode exits 0 while the signature is valid" 0 "$rc"
has "report mode says why nothing is renewed" "no renewal key here" "$out"
eq "report mode does not touch the S3 API" 0 "$(wc -l <"$tmp/s3/requests")"
rc=0
env OB_PUBLIC_URL="$public" OB_R2_BUCKET=testbucket OB_METADATA_PINS="$tmp/pins" OB_RELEASE_PUBKEY="$tmp/release.asc" \
  OB_SIGNING_SUBKEY="$fpr" OB_RENEW_KEY_FILE="$shm/renewal-secret.asc" "$rel/metadata-renew.sh" >/dev/null 2>&1 || rc=$?
eq "the renewal key without bucket credentials is refused" 1 "$rc"
rc=0
out="$(env OB_PUBLIC_URL="$public" OB_R2_BUCKET=testbucket OB_METADATA_PINS="$tmp/pins" OB_RELEASE_PUBKEY="$tmp/release.asc" \
  OB_SIGNING_SUBKEY="$fpr" OB_RENEW_KEY_FILE="$shm/renewal-secret.asc" OB_RENEW_NOW=$((t0 + 22 * day)) "$rel/metadata-renew.sh" --dry-run 2>&1)" || rc=$?
printf '%s\n' "$out" >>"$tmp/stderr.log"
has "dry run (key, no bucket) plans a signature" "plan basalt-tools/44/x86_64: would publish" "$out"
rc=0
OB_R2_BUCKET=obpkg OB_RENEW_NOW=1 OB_METADATA_PINS="$tmp/pins" "$rel/metadata-renew.sh" >/dev/null 2>&1 || rc=$?
eq "OB_RENEW_NOW is refused for the obpkg bucket" 1 "$rc"
# The Worker mode's options (renewal-client-test.sh runs it against a local Worker).
(umask 077 && printf 'renew-worker-test-secret-0123456789abcdef\n' >"$tmp/worker-token" && printf 'short\n' >"$tmp/worker-short")
cp "$tmp/worker-token" "$tmp/worker-token-open" && chmod 644 "$tmp/worker-token-open"
wcase() { # wcase NAME PATTERN VAR=VALUE...: metadata-renew.sh must fail and print PATTERN
  local name="$1" pat="$2"; shift 2
  rc=0
  out="$(env OB_PUBLIC_URL="$public" OB_METADATA_PINS="$tmp/pins" OB_RELEASE_PUBKEY="$tmp/release.asc" OB_SIGNING_SUBKEY="$fpr" \
    OB_RENEW_KEY_FILE="$shm/renewal-secret.asc" "$@" "$rel/metadata-renew.sh" 2>&1)" || rc=$?
  printf '%s\n' "$out" >>"$tmp/stderr.log"
  eq "$name: refused" 1 "$rc"
  has "$name: says why" "$pat" "$out"
}
wcase "OB_RENEW_UPLOAD=worker without a URL" "needs OB_RENEW_WORKER_URL" OB_RENEW_UPLOAD=worker
wcase "OB_RENEW_UPLOAD with another value" "must be auto, worker or s3" OB_RENEW_UPLOAD=token
wcase "a plain http Worker URL that is not 127.0.0.1" "must be https" OB_RENEW_WORKER_URL=http://renew.example.invalid OB_RENEW_WORKER_TOKEN_FILE="$tmp/worker-token"
wcase "a Worker URL with a path" "must be https" OB_RENEW_WORKER_URL=https://renew.example.invalid/x OB_RENEW_WORKER_TOKEN_FILE="$tmp/worker-token"
wcase "the Worker without a token file" "set OB_RENEW_WORKER_TOKEN_FILE" OB_RENEW_WORKER_URL=https://renew.example.invalid
wcase "a token file readable by others" "must be mode 0600" OB_RENEW_WORKER_URL=https://renew.example.invalid OB_RENEW_WORKER_TOKEN_FILE="$tmp/worker-token-open"
wcase "a short token" "32 or more characters" OB_RENEW_WORKER_URL=https://renew.example.invalid OB_RENEW_WORKER_TOKEN_FILE="$tmp/worker-short"
# The bucket token only by name, never next to the Worker.
r2=(OB_R2_BUCKET=testbucket OB_R2_ENDPOINT="$endpoint" OB_R2_ACCESS_KEY_ID_FILE="$tmp/key_id" OB_R2_SECRET_ACCESS_KEY_FILE="$tmp/secret")
wcase "the bucket credentials without OB_RENEW_UPLOAD=s3" "used only with OB_RENEW_UPLOAD=s3" "${r2[@]}"
wcase "the bucket credentials next to the Worker" "both the renewal Worker" "${r2[@]}" OB_RENEW_WORKER_URL=https://renew.example.invalid OB_RENEW_WORKER_TOKEN_FILE="$tmp/worker-token"
wcase "OB_RENEW_UPLOAD=s3 next to the Worker" "both the renewal Worker" "${r2[@]}" OB_RENEW_UPLOAD=s3 OB_RENEW_WORKER_URL=https://renew.example.invalid OB_RENEW_WORKER_TOKEN_FILE="$tmp/worker-token"
wcase "OB_RENEW_UPLOAD=s3 without the bucket credentials" "needs OB_R2_ACCESS_KEY_ID_FILE" OB_RENEW_UPLOAD=s3
wcase "a delay under a day with the Worker" "must be 24 or more with the renewal Worker" OB_RENEW_DELAY_HOURS=12 OB_RENEW_WORKER_URL=https://renew.example.invalid OB_RENEW_WORKER_TOKEN_FILE="$tmp/worker-token"
wcase "OB_RENEW_NOW with an https Worker" "OB_RENEW_NOW is for tests" OB_RENEW_WORKER_URL=https://renew.example.invalid OB_RENEW_WORKER_TOKEN_FILE="$tmp/worker-token" OB_RENEW_NOW=1 OB_R2_BUCKET=testbucket
wcase "OB_RENEW_TEST_HOOK with an https Worker" "OB_RENEW_TEST_HOOK is for tests" OB_RENEW_WORKER_URL=https://renew.example.invalid OB_RENEW_WORKER_TOKEN_FILE="$tmp/worker-token" OB_RENEW_TEST_HOOK=true OB_R2_BUCKET=testbucket

# The workflow's choice of mode: its run block, from the workflow file, with
# a stand-in for curl (the environment's branch policy: main only) and for
# metadata-renew.sh (prints what it was given).
wf="$tmp/wf"
mkdir -p "$wf/bin" "$wf/repo/scripts/release"
python3 - "$here/../../../.github/workflows/metadata-renew.yml" "$wf/run.sh" <<'PY'
import sys, yaml
steps = yaml.safe_load(open(sys.argv[1]))["jobs"]["renew"]["steps"]
run = [x["run"] for x in steps if x.get("name") == "Publish the signatures that are due"][0]
open(sys.argv[2], "w").write(run)
PY
cat >"$wf/bin/curl" <<'SH'
#!/usr/bin/env bash
for a in "$@"; do last="$a"; done
case "$last" in
  */deployment-branch-policies) echo '{"branch_policies":[{"name":"main","type":"branch"}]}' ;;
  *) echo '{"deployment_branch_policy":{"protected_branches":false,"custom_branch_policies":true}}' ;;
esac
SH
cat >"$wf/repo/scripts/release/metadata-renew.sh" <<'SH'
#!/usr/bin/env bash
echo "RENEW mode=${OB_RENEW_UPLOAD:-auto} key=${OB_RENEW_KEY_FILE:+yes} worker=${OB_RENEW_WORKER_TOKEN_FILE:+yes} r2=${OB_R2_ACCESS_KEY_ID_FILE:+yes}"
SH
chmod +x "$wf/bin/curl" "$wf/repo/scripts/release/metadata-renew.sh"
wfcase() { # wfcase NAME RC PATTERN VAR=VALUE...: the run block with these secrets and variables
  local name="$1" want="$2" pat="$3"; shift 3
  rc=0
  out="$(cd "$wf/repo" && env -i PATH="$wf/bin:$PATH" HOME="$HOME" GITHUB_REPOSITORY=basalt-os/basalt-os "$@" bash -e "$wf/run.sh" 2>&1)" || rc=$?
  eq "workflow: $name: exit $want" "$want" "$rc"
  has "workflow: $name" "$pat" "$out"
}
wf_w=(WORKER_URL=https://renew.example.invalid WORKER_TOKEN=worker-secret-0123456789abcdef0123456789)
wf_k=(RENEW_KEY=renewal-key)
wf_t=(R2_ACCESS_KEY_ID=id R2_SECRET_ACCESS_KEY=secret R2_ENDPOINT=https://r2.example.invalid)
wfcase "the Worker" 0 "RENEW mode=worker key=yes worker=yes r2=" "${wf_k[@]}" "${wf_w[@]}"
wfcase "the Worker and a leftover token" 1 "is still set: delete them" "${wf_k[@]}" "${wf_w[@]}" "${wf_t[@]}"
wfcase "the Worker and a leftover token: no secret used" 1 "RENEW mode=auto key= worker= r2=" "${wf_k[@]}" "${wf_w[@]}" R2_ENDPOINT=x
wfcase "the Worker and OB_RENEW_UPLOAD=s3" 1 "is still set" "${wf_k[@]}" "${wf_w[@]}" UPLOAD_MODE=s3
wfcase "the Worker URL deleted, its secret kept" 1 "needs the OB_RENEW_KEY and OB_RENEW_WORKER_TOKEN" "${wf_k[@]}" WORKER_TOKEN=worker-secret-0123456789abcdef0123456789
wfcase "the Worker settings deleted, a token kept" 1 "a bucket token is used only with the variable OB_RENEW_UPLOAD=s3" "${wf_k[@]}" "${wf_t[@]}"
wfcase "the Worker settings deleted, only the renewal key" 1 "renewal secrets are set but not the renewal Worker" "${wf_k[@]}"
wfcase "the token chosen by name" 0 "RENEW mode=s3 key=yes worker= r2=yes" "${wf_k[@]}" "${wf_t[@]}" UPLOAD_MODE=s3
wfcase "the token chosen by name: a warning" 0 "renewing with the bucket token" "${wf_k[@]}" "${wf_t[@]}" UPLOAD_MODE=s3
wfcase "the token chosen by name, incomplete" 1 "OB_RENEW_UPLOAD=s3 needs" "${wf_k[@]}" R2_ACCESS_KEY_ID=id UPLOAD_MODE=s3
wfcase "OB_RENEW_UPLOAD=worker without the Worker settings" 1 "needs the renewal Worker settings" "${wf_k[@]}" UPLOAD_MODE=worker
wfcase "another OB_RENEW_UPLOAD value" 1 "may only be worker or s3" "${wf_k[@]}" UPLOAD_MODE=token
wfcase "the Worker and an unknown OB_RENEW_UPLOAD value" 1 "may only be worker or s3" "${wf_k[@]}" "${wf_w[@]}" UPLOAD_MODE=token
wfcase "the Worker and OB_RENEW_UPLOAD=worker" 0 "RENEW mode=worker key=yes worker=yes r2=" "${wf_k[@]}" "${wf_w[@]}" UPLOAD_MODE=worker
wfcase "no renewal secret at all" 0 "RENEW mode=auto key= worker= r2=" 

# --- 13. renew-sign.sh and pin-published.sh refuse an older repomd.xml ----------------
older_setup() {
  repomd $((rev0 - 5 * day)) "put back"
  sign_at "$obj/$R/repomd.xml.asc" $((rev0 - 5 * day)) 14
}
older_setup
rc=0
out="$(OB_PUBLIC_URL="$public" OB_METADATA_PINS="$tmp/pins" OB_PUBLISHED_PUBKEY="$tmp/release.asc" OB_SIGNING_SUBKEY="$fpr" \
  "$rel/renew-sign.sh" --test-key "$tmp/renew-out" 2>&1)" || rc=$?
eq "renew-sign.sh: an older repomd.xml is refused" 1 "$rc"
has "renew-sign.sh: says it is not newer, with dates" "is not newer than the pinned one (revision $(date -u -d "@$rev0" +%Y-%m-%dT%H:%M:%SZ))" "$out"
hasnt "renew-sign.sh: no pin-published.sh advice" "pin-published" "$out"
cp "$tmp/pins" "$tmp/pins.keep"
rc=0
out="$(OB_PUBLIC_URL="$public" OB_METADATA_PINS="$tmp/pins" OB_RELEASE_PUBKEY="$tmp/release.asc" OB_SIGNING_SUBKEY="$fpr" \
  "$rel/pin-published.sh" basalt-tools 2>&1)" || rc=$?
eq "pin-published.sh: an older repomd.xml is refused" 1 "$rc"
has "pin-published.sh: says it is not newer" "is not newer than the pinned one" "$out"
eq "pin-published.sh: pins untouched" "$(sha "$tmp/pins.keep")" "$(sha "$tmp/pins")"
repomd $((now - 3 * 3600)) newer
sign_at "$obj/$R/repomd.xml.asc" $((now - 3 * 3600)) 14
rc=0
out="$(OB_PUBLIC_URL="$public" OB_METADATA_PINS="$tmp/pins" OB_PUBLISHED_PUBKEY="$tmp/release.asc" OB_SIGNING_SUBKEY="$fpr" \
  "$rel/renew-sign.sh" --test-key "$tmp/renew-out2" 2>&1)" || rc=$?
eq "renew-sign.sh: a newer unpinned repomd.xml is refused too" 1 "$rc"
has "renew-sign.sh: newer: says to commit the pins upload.sh wrote" "that upload.sh updated in the checkout you published from" "$out"
rc=0
out="$(OB_PUBLIC_URL="$public" OB_METADATA_PINS="$tmp/pins" OB_RELEASE_PUBKEY="$tmp/release.asc" OB_SIGNING_SUBKEY="$fpr" \
  "$rel/pin-published.sh" basalt-tools 2>&1)" || rc=$?
eq "pin-published.sh: a newer repomd.xml is pinned" 0 "$rc"
eq "pin-published.sh: the pin carries the revision" "$(sha "$obj/$R/repomd.xml" | cut -d' ' -f1)  $R/repomd.xml  $((now - 3 * 3600))" "$(grep -v '^#' "$tmp/pins")"
printf '<repomd><revision>0999999999</revision><data>zero</data></repomd>\n' >"$obj/$R/repomd.xml"
sign_at "$obj/$R/repomd.xml.asc" $((now - 3600)) 14
cp "$tmp/pins.keep" "$tmp/pins"
rc=0
out="$(OB_PUBLIC_URL="$public" OB_METADATA_PINS="$tmp/pins" OB_RELEASE_PUBKEY="$tmp/release.asc" OB_SIGNING_SUBKEY="$fpr" \
  "$rel/pin-published.sh" basalt-tools 2>&1)" || rc=$?
eq "pin-published.sh: a revision with a leading zero counts as none, refused" 1 "$rc"
has "pin-published.sh: leading zero: no revision" "(revision no revision" "$out"
cp "$tmp/repomd.orig" "$obj/$R/repomd.xml" && touch -d '2 hours ago' "$obj/$R/repomd.xml"
cp "$tmp/sig1.asc" "$obj/$R/repomd.xml.asc"
cp "$tmp/pins.keep" "$tmp/pins"

# --- 14. metadata-expiry.sh: a repository with a schedule has its own threshold -----
expiry() { rc=0; out="$(OB_PUBLIC_URL="$public" OB_RELEASE_PUBKEY="$tmp/release.asc" OB_SIGNING_SUBKEY="$fpr" "$rel/metadata-expiry.sh" "$@" basalt-tools 2>&1)" || rc=$?; }
sign_at "$obj/$R/repomd.xml.asc" $((now - 8 * day)) 14
expiry --min-days 10 --scheduled-min-days 4
eq "6 days left with a schedule: ok under 4" 0 "$rc"
mv "$obj/$R/repomd.xml.schedule" "$tmp/schedule.aside"
expiry --min-days 10 --scheduled-min-days 4
eq "6 days left without a schedule: fails under 10" 1 "$rc"
has "without a schedule: the 10 day limit" "(under 10)" "$out"
mv "$tmp/schedule.aside" "$obj/$R/repomd.xml.schedule"
touch -d '5 hours ago' "$obj/$R/repomd.xml.schedule"
expiry --min-days 10 --scheduled-min-days 4
eq "6 days left, a schedule older than repomd.xml (an earlier publish's): fails under 10" 1 "$rc"
has "an older schedule is named" "is not known to belong to repomd.xml" "$out"
touch "$obj/$R/repomd.xml.schedule"
# Fetches give up: a server that accepts and never answers.
rc=0
out="$(timeout 60 env OB_PUBLIC_URL="$hang" OB_FETCH_MAX_TIME=1 OB_FETCH_RETRIES=0 OB_FETCH_RETRY_DELAY=0 OB_RELEASE_PUBKEY="$tmp/release.asc" \
  OB_SIGNING_SUBKEY="$fpr" "$rel/metadata-expiry.sh" basalt-tools 2>&1)" || rc=$?
eq "metadata-expiry.sh against a server that never answers: fails, does not hang" 1 "$rc"
has "a server that never answers: named" "cannot fetch" "$out"
cp "$tmp/sig1.asc" "$obj/$R/repomd.xml.asc"

# --- 15. metadata-watch.sh: outside GitHub ----------------------------------------------
W="$tmp/gh/repos/basalt-os/basalt-os/actions/workflows"
mkdir -p "$W/metadata-renew.yml"
gh_state() { printf '{"state": "%s"}' "$2" >"$W/$1.json"; }
gh_run() { printf '{"workflow_runs": [{"created_at": "%s", "conclusion": "%s"}]}' "$(date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ)" "$2" >"$W/metadata-renew.yml/runs.json"; }
watch() { # watch [VAR=VALUE...]: exit 3 when it found problems and ran the hook
  rc=0
  out="$(timeout 120 env OB_PUBLIC_URL="$public" OB_GITHUB_API="$ghapi" OB_RELEASE_PUBKEY="$tmp/release.asc" OB_SIGNING_SUBKEY="$fpr" \
    OB_WATCH_HOOK="cat >'$tmp/hook.out'" OB_WATCH_OK_FILE="$tmp/watch.ok" OB_FETCH_MAX_TIME=2 OB_FETCH_RETRIES=0 OB_FETCH_RETRY_DELAY=0 \
    "$@" "$rel/metadata-watch.sh" 2>&1)" || rc=$?
}
gh_state metadata-renew.yml active; gh_state metadata-expiry.yml active; gh_run $((now - 5 * 3600)) success
rm -f "$tmp/hook.out" "$tmp/watch.ok"
watch
eq "watch: all fine, exit 0" 0 "$rc"; [[ $rc == 0 ]] || printf '%s\n' "$out" >&2
eq "watch: all fine, the hook is not run" no "$([[ -e "$tmp/hook.out" ]] && echo yes || echo no)"
eq "watch: all fine, the heartbeat file is touched" yes "$([[ -e "$tmp/watch.ok" ]] && echo yes || echo no)"
watch OB_WATCH_HOOK=
has "watch: no hook is a warning at the start" "OB_WATCH_HOOK is not set" "$out"
gh_state metadata-renew.yml disabled_inactivity
rm -f "$tmp/watch.ok"
watch
eq "watch: a disabled workflow: problems reported, exit 3" 3 "$rc"
has "watch: names the state and the fix" "metadata-renew.yml is disabled_inactivity: enable it again" "$out"
has "watch: the hook gets the report" "disabled_inactivity" "$(cat "$tmp/hook.out" 2>/dev/null)"
eq "watch: no heartbeat on a problem" no "$([[ -e "$tmp/watch.ok" ]] && echo yes || echo no)"
watch OB_WATCH_HOOK=
eq "watch: a problem without a hook: exit 1 (for OnFailure=)" 1 "$rc"
gh_state metadata-renew.yml active; gh_run $((now - 80 * 3600)) success
watch
eq "watch: a renewal that has not run for 80 hours: reported" 3 "$rc"
has "watch: stale run named" "80 hours ago" "$out"
gh_run $((now - 3600)) failure
watch
eq "watch: a failed renewal run: reported" 3 "$rc"
printf '{"workflow_runs": [{"created_at": "yesterday-ish", "conclusion": "success"}]}' >"$W/metadata-renew.yml/runs.json"
watch
eq "watch: a run time it cannot read: reported, not a crash" 3 "$rc"
has "watch: a run time it cannot read: named" "cannot read the time of its last run" "$(cat "$tmp/hook.out")"
gh_run $((now - 3600)) success
rm -f "$tmp/hook.out"
watch OB_GITHUB_API="$hang"
eq "watch: an API that never answers: reported within the time limit" 3 "$rc"
has "watch: an API that never answers: cannot read" "cannot read its state from the GitHub API" "$(cat "$tmp/hook.out" 2>/dev/null)"
# The OnFailure= unit: quiet after a reported run, the hook otherwise.
rm -f "$tmp/hook.out"
rc=0
MONITOR_SERVICE_RESULT=exit-code MONITOR_EXIT_STATUS=3 OB_WATCH_HOOK="cat >'$tmp/hook.out'" "$rel/metadata-watch.sh" --on-failure >/dev/null 2>&1 || rc=$?
eq "--on-failure after a reported run: quiet" "0 no" "$rc $([[ -e "$tmp/hook.out" ]] && echo yes || echo no)"
rc=0
MONITOR_SERVICE_RESULT=timeout MONITOR_EXIT_STATUS=15 OB_WATCH_HOOK="cat >'$tmp/hook.out'" "$rel/metadata-watch.sh" --on-failure >/dev/null 2>&1 || rc=$?
eq "--on-failure after a timeout: exit 0" 0 "$rc"
has "--on-failure after a timeout: the hook is told" "result timeout" "$(cat "$tmp/hook.out" 2>/dev/null)"

# --- 16. upload.sh: a renewal tree ---------------------------------------------------
mk_renewal_tree() { # mk_renewal_tree DIR: what renew-sign.sh writes
  local d="$1" exp
  rm -rf "$d"
  mkdir -p "$d/$R"
  cp "$obj/$R/repomd.xml" "$d/$R/repomd.xml"
  "${G[@]}" --local-user "$fpr!" --default-sig-expire 14d --detach-sign --armor -o "$d/$R/repomd.xml.asc" "$d/$R/repomd.xml" 2>/dev/null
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
eq "renewed signature published" "$(sha "$tmp/renewal/$R/repomd.xml.asc")" "$(sha "$obj/$R/repomd.xml.asc")"
mk_renewal_tree "$tmp/renewal"
repomd "$now" "published meanwhile"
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

# --- 17. upload.sh: a normal tree with a schedule, and the pins ---------------------
d="$tmp/tree"
mkdir -p "$d/basalt-testing/44/x86_64/repodata"
head -c 2000 /dev/urandom >"$d/basalt-testing/44/x86_64/pkg-1.0-1.fc44.x86_64.rpm"
head -c 500 /dev/urandom >"$d/basalt-testing/44/x86_64/repodata/aaaa-primary.xml.zst"
echo "<repomd><revision>1797000000</revision></repomd>" >"$d/basalt-testing/44/x86_64/repodata/repomd.xml"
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
printf '# old\n%s  basalt-testing/44/x86_64/repodata/repomd.xml  1\n%s  basalt-testing/44/source/repodata/repomd.xml  2\n%s  %s  %s\n' \
  "$(printf '%064d' 0)" "$(printf '%064d' 1)" "$(sha "$obj/$R/repomd.xml" | cut -d' ' -f1)" "$R/repomd.xml" "$rev0" >"$tmp/pins2"
: >"$tmp/s3/requests"
run_upload env OB_METADATA_PINS="$tmp/pins2" "$rel/upload.sh" "$d"
eq "normal upload exits 0" 0 "$rc"; [[ $rc == 0 ]] || printf '%s\n' "$out" >&2
eq "schedule uploaded before repomd.xml and its signature" "repomd.xml.schedule repomd.xml repomd.xml.asc" \
  "$(grep '^PUT ' "$tmp/s3/requests" | tail -3 | awk '{print $2}' | sed 's|.*/||' | tr '\n' ' ' | sed 's/ $//')"
has "schedule cache-control" "max-age=60" "$(cat "$tmp/s3/meta/basalt-testing/44/x86_64/repodata/repomd.xml.schedule.json")"
eq "pins: the new repomd.xml with its revision, the source pin and the other repository kept" \
  "$(printf '%064d' 1)  basalt-testing/44/source/repodata/repomd.xml  2|$(sha "$d/basalt-testing/44/x86_64/repodata/repomd.xml" | cut -d' ' -f1)  basalt-testing/44/x86_64/repodata/repomd.xml  1797000000|$(sha "$obj/$R/repomd.xml" | cut -d' ' -f1)  $R/repomd.xml  $rev0" \
  "$(grep -v '^#' "$tmp/pins2" | tr '\n' '|' | sed 's/|$//')"
has "pins: a kept source pin is named" "basalt-testing/44/source/repodata/repomd.xml stays pinned" "$out"

hasnt "no run of sign-schedule.sh or metadata-renew.sh printed a write error" "Broken pipe" "$(cat "$tmp/stderr.log")"
# Not every bash prints that error, so the pattern that caused it is
# checked in the sources too: read from a process substitution that writes
# more after the line read takes.
eq "no read from a process substitution that ends with an echo" "" "$(grep -nE '< <\(.*; *echo *\)' "$rel"/*.sh || true)"
grep -q 'plan basalt-tools/44/x86_64' "$tmp/stderr.log" && pass=$((pass + 1)) ||
  { echo "FAIL the stderr log holds the runs' output" >&2; fails=$((fails + 1)); }

printf 'metadata-renew-test: %d passed, %d failed\n' "$pass" "$fails" >&2
[[ $fails == 0 ]]
