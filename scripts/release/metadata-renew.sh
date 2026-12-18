#!/usr/bin/env bash
# Metadata renewal: publish the next signature of each repository's
# signature schedule, so the published repository metadata never expires
# while nobody signs (docs/publishing.md, Metadata renewal). The scheduled
# workflow .github/workflows/metadata-renew.yml runs it every day.
#
#   scripts/release/metadata-renew.sh [--dry-run]
#
# For every repository in obpkg/metadata-pins (OB_METADATA_PINS: lines
# "<sha256>  <repo>/<releasever>/<arch or source>/repodata/repomd.xml",
# written by upload.sh after each publish and committed):
#   1. repomd.xml, repomd.xml.asc and repomd.xml.schedule are read from
#      OB_PUBLIC_URL (default https://obpkg.org);
#   2. repomd.xml must be the pinned one, else nothing is published for it:
#      the workflow never signs, it only publishes signatures made with the
#      release key for exactly that file, and the pin keeps it from
#      reviving an older repomd.xml that someone put back in the bucket;
#   3. the schedule is decrypted with the renewal key (OB_RENEW_KEY_FILE,
#      an armored secret key, 0600 on a tmpfs); its manifest must name this
#      repomd.xml, and every signature in it is checked with the public
#      release key (OB_RELEASE_PUBKEY, a good signature by the packages
#      subkey OB_SIGNING_SUBKEY);
#   4. the newest signature created at least OB_RENEW_DELAY_HOURS ago
#      (default 24, so a client whose clock runs up to a day late accepts
#      it) and not expired is uploaded as repomd.xml.asc, when it is newer
#      than the published one. Only keys of the form
#      <repo>/<releasever>/<arch or source>/repodata/repomd.xml.asc are ever
#      written.
# Credentials for the upload: OB_R2_ACCESS_KEY_ID_FILE,
# OB_R2_SECRET_ACCESS_KEY_FILE, OB_R2_ENDPOINT_FILE (or OB_R2_ENDPOINT), as
# for upload.sh; OB_R2_BUCKET defaults to obpkg.
#
# --dry-run, or no OB_RENEW_KEY_FILE: nothing is uploaded. Without the key it
# reports how long each published signature stays valid, as
# metadata-expiry.sh does.
#
# It fails (the failed run is the reminder) when a repository is not the
# pinned one, when its published signature expires in fewer than
# OB_RENEW_FAIL_DAYS days (default 5) after this run, or in fewer than
# OB_RENEW_MANUAL_FAIL_DAYS days (default 10) for a repository without a
# schedule, which needs someone to sign it, or when its schedule
# ends in fewer than OB_RENEW_END_FAIL_DAYS days (default 14): then sign
# again with renew-sign.sh, one approval for every repository. A schedule
# that ends in fewer than OB_RENEW_END_WARN_DAYS days (default 30) is a
# warning. Under GitHub Actions each finding is an annotation and a line of
# the job summary.
#
# OB_RENEW_NOW (epoch) replaces the current time, for tests only: it is
# refused for the obpkg bucket unless --dry-run.
source "$(dirname "$0")/../lib.sh"
# shellcheck source=scripts/release/signing-key.sh
source "$(dirname "$0")/signing-key.sh"

: "${OB_PUBLIC_URL:=https://obpkg.org}"
: "${OB_R2_BUCKET:=obpkg}"
: "${OB_METADATA_PINS:=$REPO_ROOT/obpkg/metadata-pins}"
: "${OB_SIGNING_SUBKEY:=302461D26520E077D07FFCA9AA27C62C36CCFC4B}"
: "${OB_RELEASE_PUBKEY:=$REPO_ROOT/packages/basalt-release/RPM-GPG-KEY-basalt}"
: "${OB_RENEW_DELAY_HOURS:=24}"
: "${OB_RENEW_FAIL_DAYS:=5}"
: "${OB_RENEW_MANUAL_FAIL_DAYS:=10}"
: "${OB_RENEW_END_FAIL_DAYS:=14}"
: "${OB_RENEW_END_WARN_DAYS:=30}"
for v in OB_RENEW_DELAY_HOURS OB_RENEW_FAIL_DAYS OB_RENEW_MANUAL_FAIL_DAYS OB_RENEW_END_FAIL_DAYS OB_RENEW_END_WARN_DAYS; do
  [[ "${!v}" =~ ^[0-9]{1,3}$ ]] || die "$v must be a number of 0 to 999"
done
dry=0
case "${1:-}" in
  --dry-run) dry=1 ;;
  "") ;;
  -h | --help) sed -n '2,49p' "$0"; exit 0 ;;
  *) die "unknown argument $1 (see --help)" ;;
esac
now="$(date +%s)"
if [[ -n "${OB_RENEW_NOW:-}" ]]; then
  [[ "$OB_RENEW_NOW" =~ ^[0-9]+$ ]] || die "OB_RENEW_NOW must be an epoch"
  [[ "$OB_R2_BUCKET" != obpkg || $dry == 1 ]] || die "OB_RENEW_NOW is for tests; not with the obpkg bucket"
  now="$OB_RENEW_NOW"
fi
for c in curl gpg tar sha256sum; do command -v "$c" >/dev/null || die "$c not installed"; done
[[ -f "$OB_METADATA_PINS" ]] || die "$OB_METADATA_PINS missing"
fpr="${OB_SIGNING_SUBKEY^^}"
[[ "$fpr" =~ ^[0-9A-F]{40}$ ]] || die "OB_SIGNING_SUBKEY must be a fingerprint"
path_re='^(basalt|basalt-tools|basalt-testing|basalt-nonfree|basalt-nonfree-testing)/[0-9]+/(x86_64|aarch64|source)/repodata/repomd\.xml$'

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
publish=0
[[ $have_key == 1 && $dry == 0 ]] && publish=1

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

# fetch URL FILE: 0 when fetched, 1 on 404, dies otherwise.
fetch() {
  local code
  code="$(curl -sSL --proto '=https,http' "${CURL_RETRY[@]}" -H 'Cache-Control: no-cache' -o "$2" -w '%{http_code}' "$1?v=$now.$RANDOM")" ||
    die "cannot fetch $1"
  case "$code" in 200) return 0 ;; 404) return 1 ;; *) die "$1: HTTP $code" ;; esac
}
# sig_times SIG FILE: "<created> <expires>" of a good signature of FILE by the
# packages subkey (expired or not), nothing otherwise.
sig_times() {
  local st
  st="$(gpg --batch --status-fd 1 --verify "$1" "$2" 2>/dev/null || true)"
  grep -q '^\[GNUPG:\] REVKEYSIG ' <<<"$st" && return 0
  awk -v f="$fpr" '/^\[GNUPG:\] VALIDSIG / && $3 == f {print $5, $6; exit}' <<<"$st"
}

# S3 access for the upload, set up once.
s3_ready=0
s3_setup() {
  local var f endpoint
  for var in OB_R2_ACCESS_KEY_ID_FILE OB_R2_SECRET_ACCESS_KEY_FILE; do
    f="${!var:-}"
    [[ -n "$f" ]] || die "set $var"
    [[ -f "$f" && ! -L "$f" ]] || die "$var: $f is not a regular file"
    [[ "$(stat -c '%a %u' "$f")" == "600 $(id -u)" ]] || die "$var: $f must be mode 0600 and owned by $(id -un)"
  done
  endpoint="${OB_R2_ENDPOINT:-}"
  [[ -z "$endpoint" && -n "${OB_R2_ENDPOINT_FILE:-}" ]] && endpoint="$(tr -d '[:space:]' <"$OB_R2_ENDPOINT_FILE")"
  [[ "$endpoint" =~ ^https?://[A-Za-z0-9.:-]+/?$ ]] || die "set OB_R2_ENDPOINT or OB_R2_ENDPOINT_FILE"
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
  S3_ENDPOINT="$endpoint"
  s3_ready=1
}
# put_signature KEY FILE: upload a repomd.xml.asc, then read back its checksum.
put_signature() {
  local k="$1" f="$2" sha got
  [[ "$k" =~ ${path_re%\$}\.asc$ ]] || die "refusing to write $k: only repomd.xml.asc objects are renewed"
  [[ $s3_ready == 1 ]] || s3_setup
  sha="$(sha256sum "$f" | cut -d' ' -f1)"
  aws --endpoint-url "$S3_ENDPOINT" s3api put-object --bucket "$OB_R2_BUCKET" --key "$k" --body "$f" \
    --content-type application/pgp-signature --cache-control "public, max-age=60" \
    --metadata "sha256=$sha" --content-md5 "$(openssl dgst -md5 -binary "$f" | base64)" >/dev/null ||
    return 1
  got="$(aws --endpoint-url "$S3_ENDPOINT" s3api head-object --bucket "$OB_R2_BUCKET" --key "$k" \
    --query 'Metadata.sha256' --output text)" || return 1
  [[ "$got" == "$sha" ]]
}

delay=$((OB_RENEW_DELAY_HOURS * 3600))
n=0
while read -r pin path rest; do
  [[ -z "${pin:-}" || "$pin" == \#* ]] && continue
  [[ "$pin" =~ ^[0-9a-f]{64}$ && "$path" =~ $path_re && -z "${rest:-}" ]] || die "$OB_METADATA_PINS: bad line: $pin $path $rest"
  n=$((n + 1))
  name="${path%/repodata/repomd.xml}"
  d="$work/r$n"
  mkdir "$d"
  url="$OB_PUBLIC_URL/${path%/repomd.xml}"
  if ! fetch "$url/repomd.xml" "$d/repomd.xml"; then
    failed "$name: pinned in $(basename "$OB_METADATA_PINS") but not published"
    continue
  fi
  if [[ "$(sha256sum "$d/repomd.xml" | cut -d' ' -f1)" != "$pin" ]]; then
    failed "$name: the published repomd.xml is not the pinned one (a publish without a commit of $(basename "$OB_METADATA_PINS"), or someone changed the bucket); nothing renewed"
    continue
  fi
  cur_created=0 cur_expires=0
  if fetch "$url/repomd.xml.asc" "$d/current.asc"; then
    read -r cur_created cur_expires < <(sig_times "$d/current.asc" "$d/repomd.xml"; echo) || true
    [[ "${cur_created:-}" =~ ^[0-9]+$ ]] || { warned "$name: the published repomd.xml.asc is not a good signature by $fpr"; cur_created=0 cur_expires=0; }
  else
    warned "$name: no repomd.xml.asc published"
  fi
  [[ "${cur_expires:-0}" =~ ^[0-9]+$ ]] || cur_expires=0
  new_expires="$cur_expires"
  fail_days="$OB_RENEW_MANUAL_FAIL_DAYS"

  # The schedule.
  if ! fetch "$url/repomd.xml.schedule" "$d/schedule.gpg"; then
    sched_end=""
    [[ $cur_expires == 0 && $cur_created != 0 ]] && { warned "$name: the published signature never expires and there is no schedule: sign it again with renew-sign.sh"; continue; }
    warned "$name: no signature schedule (signed without a renewal key): sign it again with renew-sign.sh before it expires"
  elif [[ $have_key == 0 ]]; then
    sched_end=""
    warned "$name: no renewal key here (OB_RENEW_KEY_FILE): the schedule is not read, nothing renewed"
  else
    mkdir "$d/s"
    if ! gpg --batch --quiet --decrypt -o "$d/schedule.tar" "$d/schedule.gpg" 2>/dev/null ||
      ! tar -C "$d/s" --no-same-owner --no-same-permissions -xf "$d/schedule.tar" 2>/dev/null; then
      failed "$name: cannot decrypt or unpack the signature schedule (another renewal key?)"
      continue
    fi
    best="" best_created=0 best_expires=0 sched_end=0 bad=0 total=0
    # A schedule left from an earlier publish (the last one was signed
    # without the renewal key) names another repomd.xml: no schedule.
    if ! grep -qxF "repomd-sha256 $pin" "$d/s/MANIFEST" 2>/dev/null; then
      warned "$name: the published signature schedule belongs to another repomd.xml (signed without the renewal key?): sign it again with renew-sign.sh before it expires"
      sched_end=""
      rm -f "$d"/s/*.asc
    fi
    [[ -n "$sched_end" ]] && fail_days="$OB_RENEW_FAIL_DAYS"
    for sig in "$d"/s/*.asc; do
      [[ -f "$sig" && ! -L "$sig" ]] || continue
      total=$((total + 1))
      read -r c e < <(sig_times "$sig" "$d/repomd.xml"; echo) || true
      if ! [[ "${c:-}" =~ ^[0-9]+$ && "${e:-}" =~ ^[1-9][0-9]*$ ]]; then
        bad=$((bad + 1))
        continue
      fi
      (( e > sched_end )) && sched_end="$e"
      if (( c <= now - delay && e > now + 3600 && c > best_created )); then
        best="$sig" best_created="$c" best_expires="$e"
      fi
    done
    if (( bad > 0 )); then
      failed "$name: $bad of $total signatures in the schedule are not good signatures by $fpr; nothing renewed"
      continue
    fi
    if [[ -n "$best" ]] && (( best_created > cur_created )); then
      if [[ $publish == 1 ]]; then
        if put_signature "$path.asc" "$best"; then
          info "$name: published the signature of $(day "$best_created"), valid until $(day "$best_expires")"
          new_expires="$best_expires"
        else
          failed "$name: upload of repomd.xml.asc failed"
          continue
        fi
      else
        echo "plan $name: would publish the signature of $(day "$best_created"), valid until $(day "$best_expires")"
        new_expires="$best_expires"
      fi
    fi
  fi

  # Report: the signature clients get from now on, and the end of the schedule.
  if (( new_expires <= now )); then
    failed "$name: the published signature expired on $(day "$new_expires"): clients refuse the repository; sign it again with renew-sign.sh"
  elif (( new_expires - now < fail_days * 86400 )); then
    failed "$name: the published signature expires on $(day "$new_expires") and nothing newer can be published: sign it again with renew-sign.sh"
  else
    echo "ok   $name: valid until $(day "$new_expires")"
  fi
  if [[ "${sched_end:-}" =~ ^[0-9]+$ ]] && (( sched_end > 0 )); then
    left=$(( (sched_end - now) / 86400 ))
    if (( sched_end - now < OB_RENEW_END_FAIL_DAYS * 86400 )); then
      failed "$name: the signature schedule ends on $(day "$sched_end") ($left days): sign every repository again with renew-sign.sh (one approval)"
    elif (( sched_end - now < OB_RENEW_END_WARN_DAYS * 86400 )); then
      warned "$name: the signature schedule ends on $(day "$sched_end") ($left days): plan a renew-sign.sh run"
    else
      echo "ok   $name: renewable until $(day "$sched_end") ($left days)"
    fi
  fi
done <"$OB_METADATA_PINS"
(( n > 0 )) || die "no repository in $OB_METADATA_PINS"
[[ $fails == 0 ]] || die "$fails repository metadata renewal problem(s)"
log "$n repositories checked, $warns warning(s)"
