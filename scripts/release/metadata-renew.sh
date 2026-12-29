#!/usr/bin/env bash
# Metadata renewal: publish the next signature of each repository's
# signature schedule, so the published repository metadata never expires
# while nobody signs (docs/publishing.md, Metadata renewal). The scheduled
# workflow .github/workflows/metadata-renew.yml runs it every day.
#
#   scripts/release/metadata-renew.sh [--dry-run]
#
# For every repository in obpkg/metadata-pins (OB_METADATA_PINS, see
# scripts/release/pins.sh; written by upload.sh after each publish and
# committed):
#   1. repomd.xml, repomd.xml.asc and repomd.xml.schedule are read from the
#      bucket, through the renewal Worker or the bucket's S3 API (never
#      through the CDN, whose copy can be up to a minute old), or, for a
#      report without either, from OB_PUBLIC_URL (default
#      https://obpkg.org);
#   2. repomd.xml must be the pinned one, else nothing is published for it:
#      the workflow never signs, it only publishes signatures made with the
#      release key for exactly that file, and the pin keeps it from
#      reviving an older repomd.xml that someone put back in the bucket. A
#      repomd.xml written less than OB_RENEW_SETTLE_MINUTES ago (default
#      60) is left alone until the next run: a publish may be under way;
#   3. the schedule is decrypted with the renewal key (OB_RENEW_KEY_FILE,
#      an armored secret key, 0600 on a tmpfs); its manifest must name this
#      repomd.xml, and every signature in it is checked with the public
#      release key (OB_RELEASE_PUBKEY, a good signature by the packages
#      subkey OB_SIGNING_SUBKEY);
#   4. the newest signature that clients accept now (created at least
#      OB_RENEW_DELAY_HOURS ago, default 24, so a client whose clock runs up
#      to a day late accepts it too, and not expired) is uploaded as
#      repomd.xml.asc when it is newer than the published one and does not
#      expire before it (so a renewal never shortens what clients accept;
#      the renewal Worker refuses that too), or when the published one is
#      not valid now (expired, from another key, or with a creation time
#      more than 5 minutes in the future, which clients refuse). Right before the
#      upload, and again after it, repomd.xml is read again: if it is no
#      longer the pinned one, a publish ran at the same time and the run
#      fails. When the publish's own signature was overwritten, it puts that
#      signature back from the new repomd.xml's schedule (entry 000, checked
#      against the new repomd.xml with the release key), or says what to do
#      when it cannot. Only keys of the form
#      <repo>/<releasever>/<arch or source>/repodata/repomd.xml.asc are
#      ever written.
# How it reaches the bucket (OB_RENEW_UPLOAD, default auto):
#   worker  the renewal Worker (obpkg/renew-worker, the recommended way):
#           OB_RENEW_WORKER_URL (https://renew.obpkg.org) and
#           OB_RENEW_WORKER_TOKEN_FILE (a 0600 file with its bearer
#           secret). The Worker reads only these three objects and writes
#           only a repomd.xml.asc that the release key's packages subkey
#           made over the stored repomd.xml, valid now, newer than the
#           stored one and expiring no earlier; it checks that itself,
#           whatever this script sends.
#   s3      the bucket's S3 API with an R2 token (the earlier way, kept as
#           a fallback, only when asked for by name): OB_R2_ACCESS_KEY_ID_FILE,
#           OB_R2_SECRET_ACCESS_KEY_FILE, OB_R2_ENDPOINT_FILE (or
#           OB_R2_ENDPOINT), as for upload.sh; OB_R2_BUCKET defaults to
#           obpkg. That token can write any object of the bucket.
#   auto    worker when OB_RENEW_WORKER_URL is set, else the public URL
#           (report only). The bucket credentials are never picked by
#           auto: with OB_R2_ACCESS_KEY_ID_FILE set and no OB_RENEW_UPLOAD=s3
#           it fails, and so does any mode with both the Worker and the
#           bucket credentials set.
#
# --dry-run, or no OB_RENEW_KEY_FILE: nothing is uploaded. Without the key it
# reports how long each published signature stays valid, as
# metadata-expiry.sh does.
#
# It fails (the failed run is the reminder) when a repository is not the
# pinned one or cannot be read, when its published signature is not valid
# or expires in fewer than OB_RENEW_FAIL_DAYS days (default 5) after this
# run, or in fewer than OB_RENEW_MANUAL_FAIL_DAYS days (default 10) for a
# repository without a schedule, which needs someone to sign it, or when its
# schedule ends in fewer than OB_RENEW_END_FAIL_DAYS days (default 14):
# then sign again with renew-sign.sh, one approval for every repository. A
# schedule that ends in fewer than OB_RENEW_END_WARN_DAYS days (default 30)
# is a warning. A problem with one repository does not stop the others.
# Under GitHub Actions each finding is an annotation and a line of the job
# summary.
#
# Why 5 days: a schedule has a signature every 7 days, each valid 14 days,
# and one becomes due a day (OB_RENEW_DELAY_HOURS) after its creation time.
# A daily run publishes it within the next day, so the one it replaces had
# at least 14 - 7 - 1 - 1 = 5 days left, and at least 6 at every run before.
#
# For tests only (refused for the obpkg bucket, and for a Worker that is
# not on http://127.0.0.1, unless --dry-run): OB_RENEW_NOW (epoch) replaces
# the current time, and OB_RENEW_TEST_HOOK is a command run right after an
# upload (to simulate a publish at the same moment).
source "$(dirname "$0")/../lib.sh"
# shellcheck source=scripts/release/signing-key.sh
source "$(dirname "$0")/signing-key.sh"
# shellcheck source=scripts/release/pins.sh
source "$(dirname "$0")/pins.sh"

: "${OB_PUBLIC_URL:=https://obpkg.org}"
# Plain http only for a test server named as such in OB_PUBLIC_URL.
url_proto='=https'
[[ "$OB_PUBLIC_URL" == http://* ]] && url_proto='=http,https'
: "${OB_R2_BUCKET:=obpkg}"
: "${OB_METADATA_PINS:=$REPO_ROOT/obpkg/metadata-pins}"
: "${OB_SIGNING_SUBKEY:=302461D26520E077D07FFCA9AA27C62C36CCFC4B}"
: "${OB_RELEASE_PUBKEY:=$REPO_ROOT/packages/basalt-release/RPM-GPG-KEY-basalt}"
: "${OB_RENEW_DELAY_HOURS:=24}"
: "${OB_RENEW_SETTLE_MINUTES:=60}"
: "${OB_RENEW_FAIL_DAYS:=5}"
: "${OB_RENEW_MANUAL_FAIL_DAYS:=10}"
: "${OB_RENEW_END_FAIL_DAYS:=14}"
: "${OB_RENEW_END_WARN_DAYS:=30}"
for v in OB_RENEW_DELAY_HOURS OB_RENEW_SETTLE_MINUTES OB_RENEW_FAIL_DAYS OB_RENEW_MANUAL_FAIL_DAYS OB_RENEW_END_FAIL_DAYS OB_RENEW_END_WARN_DAYS; do
  [[ "${!v}" =~ ^[0-9]{1,3}$ ]] || die "$v must be a number of 0 to 999"
done
dry=0
case "${1:-}" in
  --dry-run) dry=1 ;;
  "") ;;
  -h | --help) sed -n '2,88p' "$0"; exit 0 ;;
  *) die "unknown argument $1 (see --help)" ;;
esac
now="$(date +%s)"
: "${OB_RENEW_UPLOAD:=auto}"
case "$OB_RENEW_UPLOAD" in
  auto | worker | s3) ;;
  *) die "OB_RENEW_UPLOAD must be auto, worker or s3" ;;
esac
# The bucket token only when asked for by name, and never next to the Worker.
if [[ -n "${OB_RENEW_WORKER_URL:-}" && -n "${OB_R2_ACCESS_KEY_ID_FILE:-}" ]]; then
  die "both the renewal Worker (OB_RENEW_WORKER_URL) and the bucket credentials (OB_R2_*) are set: unset the bucket credentials (or the Worker URL, with OB_RENEW_UPLOAD=s3)"
fi
case "$OB_RENEW_UPLOAD" in
  auto)
    [[ -z "${OB_R2_ACCESS_KEY_ID_FILE:-}" ]] ||
      die "the bucket credentials (OB_R2_*) are used only with OB_RENEW_UPLOAD=s3; the renewal Worker (OB_RENEW_WORKER_URL) is the narrower way"
    if [[ -n "${OB_RENEW_WORKER_URL:-}" ]]; then OB_RENEW_UPLOAD=worker; else OB_RENEW_UPLOAD=none; fi ;;
  worker) [[ -n "${OB_RENEW_WORKER_URL:-}" ]] || die "OB_RENEW_UPLOAD=worker needs OB_RENEW_WORKER_URL" ;;
  s3) [[ -n "${OB_R2_ACCESS_KEY_ID_FILE:-}" ]] || die "OB_RENEW_UPLOAD=s3 needs OB_R2_ACCESS_KEY_ID_FILE" ;;
esac
# How far in the future a signature's creation time may be and still count
# as valid now: the renewal Worker's CLOCK_SKEW_SECONDS (clients refuse a
# signature created after their own time).
skew=300
worker_url="" worker_proto='=https'
if [[ $OB_RENEW_UPLOAD == worker ]]; then
  worker_url="${OB_RENEW_WORKER_URL%/}"
  if [[ "$worker_url" =~ ^http://127\.0\.0\.1:[0-9]{1,5}$ ]]; then
    worker_proto='=http'
  elif ! [[ "$worker_url" =~ ^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?$ ]]; then
    die "OB_RENEW_WORKER_URL must be https://<host> (plain http only on 127.0.0.1, for tests)"
  fi
fi
# A target that is not the real bucket: a test bucket, or a Worker on 127.0.0.1.
test_target=0
if [[ $OB_RENEW_UPLOAD == worker ]]; then
  [[ $worker_proto == '=http' ]] && test_target=1
else
  [[ "$OB_R2_BUCKET" != obpkg ]] && test_target=1
fi
if [[ -n "${OB_RENEW_NOW:-}" ]]; then
  [[ "$OB_RENEW_NOW" =~ ^[0-9]+$ ]] || die "OB_RENEW_NOW must be an epoch"
  [[ $test_target == 1 || $dry == 1 ]] || die "OB_RENEW_NOW is for tests; not with the obpkg bucket"
  now="$OB_RENEW_NOW"
fi
if [[ -n "${OB_RENEW_TEST_HOOK:-}" ]]; then
  [[ $test_target == 1 ]] || die "OB_RENEW_TEST_HOOK is for tests; not with the obpkg bucket"
fi
for c in curl gpg tar sha256sum; do command -v "$c" >/dev/null || die "$c not installed"; done
[[ -f "$OB_METADATA_PINS" ]] || die "$OB_METADATA_PINS missing"
fpr="${OB_SIGNING_SUBKEY^^}"
[[ "$fpr" =~ ^[0-9A-F]{40}$ ]] || die "OB_SIGNING_SUBKEY must be a fingerprint"

# Work directory (decrypted schedules, the AWS configuration) on a tmpfs.
signing_key_init
work="$secret"
export GNUPGHOME="$work/gnupg"
mkdir -m 700 "$GNUPGHOME"
gpg --batch --quiet --import "$OB_RELEASE_PUBKEY" 2>/dev/null || die "cannot import $OB_RELEASE_PUBKEY"
have_key=0
if [[ -n "${OB_RENEW_KEY_FILE:-}" ]]; then
  check_secret_file "$OB_RENEW_KEY_FILE"
  gpg --batch --quiet --import "$OB_RENEW_KEY_FILE" 2>/dev/null || die "cannot import the renewal key"
  have_key=1
fi

fails=0 warns=0
note() {
  [[ "${GITHUB_ACTIONS:-}" == true ]] || return 0
  echo "::$1 title=Repository metadata renewal::$2"
  [[ -n "${GITHUB_STEP_SUMMARY:-}" ]] && printf -- '- %s: %s\n' "$1" "$2" >>"$GITHUB_STEP_SUMMARY"
  return 0
}
failed() { echo "FAIL $1"; note error "$1"; fails=$((fails + 1)); }
warned() { echo "WARN $1"; note warning "$1"; warns=$((warns + 1)); }
info() { echo "ok   $1"; [[ "${GITHUB_ACTIONS:-}" == true && -n "${GITHUB_STEP_SUMMARY:-}" ]] && printf -- '- ok: %s\n' "$1" >>"$GITHUB_STEP_SUMMARY"; return 0; }
day() { date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }

# --- Bucket access -------------------------------------------------------------
s3=0 worker=0
if [[ $OB_RENEW_UPLOAD == worker ]]; then
  f="${OB_RENEW_WORKER_TOKEN_FILE:-}"
  [[ -n "$f" ]] || die "set OB_RENEW_WORKER_TOKEN_FILE (the renewal Worker's bearer secret)"
  [[ -f "$f" && ! -L "$f" ]] || die "OB_RENEW_WORKER_TOKEN_FILE: $f is not a regular file"
  [[ "$(stat -c '%a %u' "$f")" == "600 $(id -u)" ]] || die "OB_RENEW_WORKER_TOKEN_FILE: $f must be mode 0600 and owned by $(id -un)"
  token="$(tr -d '[:space:]' <"$f")"
  [[ ${#token} -ge 32 && "$token" =~ ^[A-Za-z0-9+/=._~-]+$ ]] || die "OB_RENEW_WORKER_TOKEN_FILE: not a bearer secret of 32 or more characters"
  # A curl header file on the tmpfs, so the secret is never on a command line.
  printf 'Authorization: Bearer %s\n' "$token" >"$work/worker-auth"
  unset token
  # The Worker takes an entry only a day after its creation time while a
  # good signature of the same repomd.xml is stored (its SETTLE_SECONDS).
  (( OB_RENEW_DELAY_HOURS >= 24 )) || die "OB_RENEW_DELAY_HOURS must be 24 or more with the renewal Worker (it refuses younger signatures)"
  worker=1
elif [[ $OB_RENEW_UPLOAD == s3 ]]; then
  for var in OB_R2_ACCESS_KEY_ID_FILE OB_R2_SECRET_ACCESS_KEY_FILE; do
    f="${!var:-}"
    [[ -n "$f" ]] || die "set $var"
    [[ -f "$f" && ! -L "$f" ]] || die "$var: $f is not a regular file"
    [[ "$(stat -c '%a %u' "$f")" == "600 $(id -u)" ]] || die "$var: $f must be mode 0600 and owned by $(id -un)"
  done
  S3_ENDPOINT="${OB_R2_ENDPOINT:-}"
  [[ -z "$S3_ENDPOINT" && -n "${OB_R2_ENDPOINT_FILE:-}" ]] && S3_ENDPOINT="$(tr -d '[:space:]' <"$OB_R2_ENDPOINT_FILE")"
  [[ "$S3_ENDPOINT" =~ ^https?://[A-Za-z0-9.:-]+/?$ ]] || die "set OB_R2_ENDPOINT or OB_R2_ENDPOINT_FILE"
  command -v aws >/dev/null || die "aws (AWS CLI v2) not installed"
  command -v openssl >/dev/null || die "openssl not installed"
  {
    echo "[default]"
    printf 'aws_access_key_id = %s\n' "$(tr -d '[:space:]' <"$OB_R2_ACCESS_KEY_ID_FILE")"
    printf 'aws_secret_access_key = %s\n' "$(tr -d '[:space:]' <"$OB_R2_SECRET_ACCESS_KEY_FILE")"
  } >"$work/aws-credentials"
  printf '[default]\nregion = auto\n' >"$work/aws-config"
  export AWS_SHARED_CREDENTIALS_FILE="$work/aws-credentials" AWS_CONFIG_FILE="$work/aws-config" AWS_PROFILE=default
  export AWS_REQUEST_CHECKSUM_CALCULATION=when_required AWS_RESPONSE_CHECKSUM_VALIDATION=when_required
  export AWS_EC2_METADATA_DISABLED=true AWS_PAGER=""
  s3=1
elif [[ $have_key == 1 && $dry == 0 ]]; then
  die "the renewal key without a way to publish (OB_RENEW_WORKER_URL, or the bucket credentials OB_R2_*): nothing could be published; use --dry-run for a plan"
fi
publish=0
[[ $have_key == 1 && $dry == 0 && ( $s3 == 1 || $worker == 1 ) ]] && publish=1
if [[ $worker == 1 ]]; then
  log "bucket access: the renewal Worker at $worker_url"
elif [[ $s3 == 1 ]]; then
  log "bucket access: the S3 API with a bucket token (the renewal Worker is the narrower way, docs/metadata-renewal-setup.md)"
fi
# worker_error FILE: the Worker's error message in a JSON reply, if any.
worker_error() { sed -n 's/.*"error":"\([^"]*\)".*/\1/p' "$1" 2>/dev/null | head -1; }

# get KEY FILE: reads one object of the bucket (the renewal Worker or the
# S3 API, the public URL without either). 0 when read, 1 when it does not
# exist, 2 on any other error (reported in $get_err). Through the Worker or
# the S3 API, $get_modified is when the object was written (epoch).
get_err="" get_modified=""
get() {
  local k="$1" f="$2" out code lm
  get_err="" get_modified=""
  if [[ $worker == 1 ]]; then
    if ! code="$(curl -sS --proto "$worker_proto" --max-time 60 "${CURL_RETRY[@]}" -H @"$work/worker-auth" -D "$work/get.headers" \
      -o "$f" -w '%{http_code}' "$worker_url/$k" 2>&1)"; then
      get_err="cannot reach the renewal Worker: ${code//$'\n'/ }"
      return 2
    fi
    case "$code" in
      200)
        lm="$(sed -n 's/^[Ll]ast-[Mm]odified: *//p' "$work/get.headers" | tr -d '\r' | tail -1)"
        get_modified="$(date -d "$lm" +%s 2>/dev/null || true)"
        return 0 ;;
      404) rm -f "$f"; return 1 ;;
      *) get_err="renewal Worker: HTTP $code $(worker_error "$f")"; rm -f "$f"; return 2 ;;
    esac
  fi
  if [[ $s3 == 1 ]]; then
    if out="$(aws --endpoint-url "$S3_ENDPOINT" s3api get-object --bucket "$OB_R2_BUCKET" --key "$k" "$f" \
      --query LastModified --output text 2>&1)"; then
      get_modified="$(date -d "$out" +%s 2>/dev/null || true)"
      return 0
    fi
    [[ "$out" == *NoSuchKey* || "$out" == *"(404)"* || "$out" == *"Not Found"* ]] && return 1
    get_err="${out//$'\n'/ }"
    return 2
  fi
  if ! code="$(curl -sSL --proto "$url_proto" --max-time 60 "${CURL_RETRY[@]}" -H 'Cache-Control: no-cache' -o "$f" -w '%{http_code}' \
    "$OB_PUBLIC_URL/$k?v=$now.$RANDOM" 2>&1)"; then
    get_err="cannot fetch $OB_PUBLIC_URL/$k: ${code//$'\n'/ }"
    return 2
  fi
  case "$code" in 200) return 0 ;; 404) return 1 ;; *) get_err="$OB_PUBLIC_URL/$k: HTTP $code"; return 2 ;; esac
}
# sig_times SIG FILE: "<created> <expires>" of a good signature of FILE by the
# packages subkey (expired or not, 0 for no expiration), nothing otherwise.
sig_times() {
  local st
  st="$(gpg --batch --status-fd 1 --verify "$1" "$2" 2>/dev/null || true)"
  grep -q '^\[GNUPG:\] REVKEYSIG ' <<<"$st" && return 0
  awk -v f="$fpr" '/^\[GNUPG:\] VALIDSIG / && $3 == f {print $5, $6; exit}' <<<"$st"
}
# put_signature KEY FILE DATA: upload FILE as repomd.xml.asc (a signature
# of DATA, the repomd.xml), then read it back. Through the Worker, which
# stores the verified signature armored again, the stored object must be
# the one it reports (its sha256) and carry the same signature (creation
# and expiration over DATA). $put_err says why when it fails.
put_err=""
put_signature() {
  local k="$1" f="$2" data="$3" sha got code reported mine
  put_err=""
  put_err=""
  [[ "$k" =~ ${PIN_PATH_RE%\$}\.asc$ ]] || die "refusing to write $k: only repomd.xml.asc objects are renewed"
  sha="$(sha256sum "$f" | cut -d' ' -f1)"
  if [[ $worker == 1 ]]; then
    if ! code="$(curl -sS --proto "$worker_proto" --max-time 60 "${CURL_RETRY[@]}" -X PUT -H @"$work/worker-auth" \
      -H 'Content-Type: application/pgp-signature' --data-binary @"$f" -o "$work/put.out" -w '%{http_code}' "$worker_url/$k" 2>&1)"; then
      code="none"
    fi
    # Read back in every case: a retried PUT whose first try was written
    # is refused as not newer, though the signature is in place.
    reported="$(sed -n 's/.*"sha256":"\([0-9a-f]\{64\}\)".*/\1/p' "$work/put.out" 2>/dev/null | head -1)"
    mine="$(sig_times "$f" "$data")"
    if [[ -n "$mine" ]] && get "$k" "$work/readback.asc" && [[ "$(sig_times "$work/readback.asc" "$data")" == "$mine" ]]; then
      got="$(sha256sum "$work/readback.asc" | cut -d' ' -f1)"
      if [[ "$code" != 200 || "$got" == "$reported" ]]; then
        return 0
      fi
    fi
    if [[ "$code" == 200 ]]; then
      put_err="the renewal Worker accepted it but the stored signature differs"
    elif [[ "$code" == none ]]; then
      put_err="cannot reach the renewal Worker"
    else
      put_err="the renewal Worker refused it (HTTP $code: $(worker_error "$work/put.out"))"
    fi
    return 1
  fi
  aws --endpoint-url "$S3_ENDPOINT" s3api put-object --bucket "$OB_R2_BUCKET" --key "$k" --body "$f" \
    --content-type application/pgp-signature --cache-control "public, max-age=60" \
    --metadata "sha256=$sha" --content-md5 "$(openssl dgst -md5 -binary "$f" | base64)" >/dev/null ||
    return 1
  got="$(aws --endpoint-url "$S3_ENDPOINT" s3api head-object --bucket "$OB_R2_BUCKET" --key "$k" \
    --query 'Metadata.sha256' --output text)" || return 1
  [[ "$got" == "$sha" ]]
}
# still_pinned PATH PIN DIR: 0 when the bucket's repomd.xml is still the pinned one.
still_pinned() {
  get "$1" "$3/check.xml" && [[ "$(sha256sum "$3/check.xml" | cut -d' ' -f1)" == "$2" ]]
}

# repair_new PATH DIR: after a publish landed during an upload, put back the
# publish's own signature: entry 000 of the new repomd.xml's schedule, when
# the schedule names that repomd.xml and entry 000 is a good signature of it
# by the packages subkey that clients accept now. $DIR/check.xml holds the
# new repomd.xml. 0 when done; otherwise $repair_why says why not.
repair_why=""
repair_new() {
  local path="$1" d="$2" new c e rc times
  new="$(sha256sum "$d/check.xml" | cut -d' ' -f1)"
  rc=0; get "$path.schedule" "$d/new.schedule" || rc=$?
  [[ $rc == 0 ]] || { repair_why="no schedule for the new repomd.xml"; return 1; }
  mkdir -p "$d/new"
  if ! gpg --batch --quiet --decrypt -o "$d/new.tar" "$d/new.schedule" 2>/dev/null ||
    ! tar -C "$d/new" --no-same-owner --no-same-permissions -xf "$d/new.tar" 2>/dev/null; then
    repair_why="cannot decrypt the new schedule"; return 1
  fi
  grep -qxF "repomd-sha256 $new" "$d/new/MANIFEST" 2>/dev/null ||
    { repair_why="the schedule in the bucket is not the new repomd.xml's"; return 1; }
  [[ -f "$d/new/000.asc" && ! -L "$d/new/000.asc" ]] || { repair_why="the new schedule has no entry 000"; return 1; }
  c="" e=""
  times="$(sig_times "$d/new/000.asc" "$d/check.xml")" || times=""
  read -r c e <<<"$times" || true
  [[ "$c" =~ ^[0-9]+$ && "$e" =~ ^[1-9][0-9]*$ ]] && (( c <= now + skew && e > now + 3600 )) ||
    { repair_why="entry 000 of the new schedule is not a valid signature of the new repomd.xml"; return 1; }
  put_signature "$path.asc" "$d/new/000.asc" "$d/check.xml" || { repair_why="upload of entry 000 failed${put_err:+: $put_err}"; return 1; }
  get "$path" "$d/check2.xml" && [[ "$(sha256sum "$d/check2.xml" | cut -d' ' -f1)" == "$new" ]] ||
    { repair_why="repomd.xml changed again"; return 1; }
  return 0
}

# --- One repository -------------------------------------------------------------
# renew_one PIN PATH REVISION: everything for one repository; a problem is
# reported and ends this function, never the run.
delay=$((OB_RENEW_DELAY_HOURS * 3600))
renew_one() {
  local pin="$1" path="$2" prev="$3" name d rc cur_created=0 cur_expires=0 cur_ok=0 new_expires fail_days
  local sched_end="" best="" best_created=0 best_expires=0 bad=0 total=0 sig c e left asc_key times
  name="${path%/repodata/repomd.xml}"
  asc_key="$path.asc"
  d="$work/r$n"
  mkdir "$d"

  rc=0; get "$path" "$d/repomd.xml" || rc=$?
  case $rc in
    1) failed "$name: pinned in $(basename "$OB_METADATA_PINS") but not published"; return ;;
    2) failed "$name: cannot read repomd.xml: $get_err"; return ;;
  esac
  if [[ $publish == 1 && "$get_modified" =~ ^[0-9]+$ ]] && (( now - get_modified < OB_RENEW_SETTLE_MINUTES * 60 )); then
    warned "$name: repomd.xml was written $(( (now - get_modified) / 60 )) minutes ago (settling: a publish may be under way): left for the next run"
    return
  fi
  if [[ "$(sha256sum "$d/repomd.xml" | cut -d' ' -f1)" != "$pin" ]]; then
    local got_rev
    got_rev="$(repomd_revision "$d/repomd.xml")"
    if [[ -n "$prev" ]] && (( got_rev > prev )); then
      failed "$name: the published repomd.xml (revision $(revision_date "$got_rev")) is newer than the pinned one (revision $(revision_date "$prev")): commit obpkg/metadata-pins as upload.sh updated it after that publish; nothing renewed until then"
    else
      failed "$name: the published repomd.xml (revision $(revision_date "$got_rev")) is not the pinned one (revision $(revision_date "${prev:-0}")) and not newer: someone changed the bucket; nothing renewed"
    fi
    return
  fi

  # The published signature: valid now, or not (clients refuse it).
  rc=0; get "$asc_key" "$d/current.asc" || rc=$?
  if [[ $rc == 0 ]]; then
    times="$(sig_times "$d/current.asc" "$d/repomd.xml")" || times=""
    read -r cur_created cur_expires <<<"$times" || true
    if ! [[ "${cur_created:-}" =~ ^[0-9]+$ && "${cur_expires:-}" =~ ^[0-9]+$ ]]; then
      failed "$name: the published repomd.xml.asc is not a good signature by $fpr: clients refuse the repository"
      cur_created=0 cur_expires=0
    elif (( cur_created > now + skew )); then
      failed "$name: the published signature was created on $(day "$cur_created"), in the future: clients refuse it until then"
      cur_created=0 cur_expires=0
    elif (( cur_expires != 0 && cur_expires <= now )); then
      cur_ok=0
    else
      cur_ok=1
    fi
  elif [[ $rc == 1 ]]; then
    failed "$name: no repomd.xml.asc published: clients refuse the repository"
  else
    failed "$name: cannot read repomd.xml.asc: $get_err"
    return
  fi
  new_expires="$cur_expires"
  fail_days="$OB_RENEW_MANUAL_FAIL_DAYS"

  # The schedule.
  rc=0; get "$path.schedule" "$d/schedule.gpg" || rc=$?
  if [[ $rc == 2 ]]; then
    failed "$name: cannot read repomd.xml.schedule: $get_err"
    return
  elif [[ $rc == 1 ]]; then
    if [[ $cur_ok == 1 && $cur_expires == 0 ]]; then
      warned "$name: the published signature never expires and there is no schedule: sign it again with renew-sign.sh"
      return
    fi
    warned "$name: no signature schedule (signed without a renewal key): sign it again with renew-sign.sh before it expires"
  elif [[ $have_key == 0 ]]; then
    warned "$name: no renewal key here (OB_RENEW_KEY_FILE): the schedule is not read, nothing renewed"
  else
    mkdir "$d/s"
    if ! gpg --batch --quiet --decrypt -o "$d/schedule.tar" "$d/schedule.gpg" 2>/dev/null ||
      ! tar -C "$d/s" --no-same-owner --no-same-permissions -xf "$d/schedule.tar" 2>/dev/null; then
      failed "$name: cannot decrypt or unpack the signature schedule (another renewal key?)"
      return
    fi
    if ! grep -qxF "repomd-sha256 $pin" "$d/s/MANIFEST" 2>/dev/null; then
      # Left from an earlier publish (the last one was signed without the
      # renewal key): no schedule for this repomd.xml.
      warned "$name: the published signature schedule belongs to another repomd.xml (signed without the renewal key?): sign it again with renew-sign.sh before it expires"
    else
      sched_end=0
      fail_days="$OB_RENEW_FAIL_DAYS"
      for sig in "$d"/s/*.asc; do
        [[ -f "$sig" && ! -L "$sig" ]] || continue
        total=$((total + 1))
        c="" e=""
        times="$(sig_times "$sig" "$d/repomd.xml")" || times=""
        read -r c e <<<"$times" || true
        if ! [[ "${c:-}" =~ ^[0-9]+$ && "${e:-}" =~ ^[1-9][0-9]*$ ]]; then
          bad=$((bad + 1))
          continue
        fi
        (( e > sched_end )) && sched_end="$e"
        # Valid for clients now (a day of slack for late clocks), the newest such.
        if (( c <= now - delay && e > now + 3600 && c > best_created )); then
          best="$sig" best_created="$c" best_expires="$e"
        fi
      done
      if (( bad > 0 )); then
        failed "$name: $bad of $total signatures in the schedule are not good signatures by $fpr; nothing renewed"
        return
      fi
    fi
    # Newer, and not shorter: the published one, when clients accept it,
    # is replaced only by a signature created later that expires no
    # earlier (one without expiration is never replaced here).
    if [[ -n "$best" ]] && { [[ $cur_ok == 0 ]] || (( best_created > cur_created && cur_expires != 0 && best_expires >= cur_expires )); }; then
      if [[ $publish == 1 ]]; then
        # A publish at the same moment must not lose its signature to this one.
        if ! still_pinned "$path" "$pin" "$d"; then
          failed "$name: repomd.xml changed while renewing (a publish at the same time?); nothing renewed"
          return
        fi
        if ! put_signature "$asc_key" "$best" "$d/repomd.xml"; then
          failed "$name: upload of repomd.xml.asc failed${put_err:+: $put_err}"
          return
        fi
        if [[ -n "${OB_RENEW_TEST_HOOK:-}" ]]; then bash -c "$OB_RENEW_TEST_HOOK" || die "OB_RENEW_TEST_HOOK failed"; fi
        if ! still_pinned "$path" "$pin" "$d"; then
          rc=0; get "$asc_key" "$d/after.asc" || rc=$?
          if [[ $rc == 0 && -n "$(sig_times "$d/after.asc" "$d/check.xml")" ]]; then
            failed "$name: a publish ran during the renewal; its repomd.xml and its own signature are in place now (commit obpkg/metadata-pins)"
          elif repair_new "$path" "$d"; then
            failed "$name: a publish ran during the renewal and its signature was overwritten; it was put back from the new repomd.xml's schedule (entry 000). Commit obpkg/metadata-pins"
          else
            failed "$name: a publish ran during the renewal and repomd.xml.asc in the bucket does not match its repomd.xml now ($repair_why): run upload.sh of that publish again (it rewrites the signature); if that tree is gone, sign again with sign.sh from the inputs. Clients refuse the repository until then"
          fi
          return
        fi
        info "$name: published the signature of $(day "$best_created"), valid until $(day "$best_expires")"
      else
        echo "plan $name: would publish the signature of $(day "$best_created"), valid until $(day "$best_expires")"
      fi
      new_expires="$best_expires" cur_ok=1
    fi
  fi

  # Report: the signature clients get from now on, and the end of the schedule.
  if [[ $cur_ok == 0 ]]; then
    (( new_expires > 0 && new_expires <= now )) &&
      failed "$name: the published signature expired on $(day "$new_expires"): clients refuse the repository; sign it again with renew-sign.sh"
    (( new_expires == 0 )) && failed "$name: no valid signature can be published: sign it again with renew-sign.sh"
  elif (( new_expires != 0 && new_expires - now < fail_days * 86400 )); then
    failed "$name: the published signature expires on $(day "$new_expires") and nothing newer can be published: sign it again with renew-sign.sh"
  else
    echo "ok   $name: valid until $( (( new_expires == 0 )) && echo never || day "$new_expires")"
  fi
  if [[ "$sched_end" =~ ^[1-9][0-9]*$ ]]; then
    left=$(( (sched_end - now) / 86400 ))
    if (( sched_end - now < OB_RENEW_END_FAIL_DAYS * 86400 )); then
      failed "$name: the signature schedule ends on $(day "$sched_end") ($left days): sign every repository again with renew-sign.sh (one approval)"
    elif (( sched_end - now < OB_RENEW_END_WARN_DAYS * 86400 )); then
      warned "$name: the signature schedule ends on $(day "$sched_end") ($left days): plan a renew-sign.sh run"
    else
      echo "ok   $name: renewable until $(day "$sched_end") ($left days)"
    fi
  fi
  return 0
}

n=0
while IFS= read -r line || [[ -n "$line" ]]; do
  pin_parse "$line" || continue
  n=$((n + 1))
  renew_one "$pin_sum" "$pin_path" "$pin_rev"
done <"$OB_METADATA_PINS"
(( n > 0 )) || die "no repository in $OB_METADATA_PINS"
[[ $fails == 0 ]] || die "$fails repository metadata renewal problem(s)"
log "$n repositories checked, $warns warning(s)"
