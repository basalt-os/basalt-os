#!/usr/bin/env bash
# When does the published repository metadata expire? sign.sh gives every
# repomd.xml.asc a signature expiration time (OB_METADATA_VALID_DAYS) and
# dnf refuses metadata whose signature has expired, so each repository must
# be signed again before then (docs/publishing.md, Metadata validity). This
# check needs no key material and no credentials: it reads the public
# repositories and verifies them with the public release key.
#
#   scripts/release/metadata-expiry.sh [--min-days N] [--scheduled-min-days S] [REPO]  (REPO may be given more than once)
#   scripts/release/metadata-expiry.sh --file REPOMD_XML REPOMD_XML_ASC [--min-days N]
#
# REPO: basalt, basalt-tools, basalt-testing, basalt-nonfree,
# basalt-nonfree-testing (default: all of them), under OB_PUBLIC_URL
# (default https://obpkg.org), for FEDORA_RELEASE and ARCH plus source. A
# repository that is not published (404) is skipped. --file checks one
# local pair instead.
#
# It fails when a signature is not a good one by the packages subkey
# (OB_SIGNING_SUBKEY, with the key in OB_RELEASE_PUBKEY), has expired, has a
# creation time more than an hour in the future (clients refuse it until
# then), or expires in fewer than N days (default 10; S days, default N,
# for a repository whose published signature schedule belongs to the
# published repomd.xml, which metadata-renew.yml renews every 7 days), and
# when the check cannot run
# (download, key import). A signature without an expiration (made before
# metadata expiry existed) is a warning, not a failure: the repository
# should be signed again, but nothing is about to break. Under GitHub
# Actions both show as annotations and as lines of the job summary.
# The scheduled workflow .github/workflows/metadata-expiry.yml runs it, so
# a repository about to expire shows up as a failed run.
# The schedule is encrypted, so whether it belongs to the published
# repomd.xml is judged from the times the server gives (Last-Modified):
# upload.sh writes a schedule right before its repomd.xml and a renewal
# writes it after, so a schedule more than an hour older than repomd.xml is
# one left from an earlier publish, and the repository gets N days. Without
# those times it gets N days too.
# Every fetch gives up after OB_FETCH_MAX_TIME seconds (default 60), with
# OB_FETCH_RETRIES more tries (default 5) OB_FETCH_RETRY_DELAY seconds apart
# (default 5).
source "$(dirname "$0")/../lib.sh"

: "${OB_PUBLIC_URL:=https://obpkg.org}"
# Plain http only for a test server named as such in OB_PUBLIC_URL.
url_proto='=https'
[[ "$OB_PUBLIC_URL" == http://* ]] && url_proto='=http,https'
: "${OB_SIGNING_SUBKEY:=302461D26520E077D07FFCA9AA27C62C36CCFC4B}"
: "${OB_RELEASE_PUBKEY:=$REPO_ROOT/packages/basalt-release/RPM-GPG-KEY-basalt}"
: "${OB_FETCH_MAX_TIME:=60}"
: "${OB_FETCH_RETRIES:=5}"
: "${OB_FETCH_RETRY_DELAY:=5}"
for v in OB_FETCH_MAX_TIME OB_FETCH_RETRIES OB_FETCH_RETRY_DELAY; do
  [[ "${!v}" =~ ^[0-9]{1,4}$ ]] || die "$v must be a number"
done
min_days=10 sched_min_days=""
file_mode=0 repomd="" asc=""
repos=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --min-days) min_days="${2:?--min-days N}"; shift 2 ;;
    --scheduled-min-days) sched_min_days="${2:?--scheduled-min-days S}"; shift 2 ;;
    --file) file_mode=1 repomd="${2:?--file REPOMD_XML REPOMD_XML_ASC}" asc="${3:?--file REPOMD_XML REPOMD_XML_ASC}"; shift 3 ;;
    -h | --help) sed -n '2,22p' "$0"; exit 0 ;;
    basalt | basalt-tools | basalt-testing | basalt-nonfree | basalt-nonfree-testing) repos+=("$1"); shift ;;
    *) die "unknown argument $1 (see --help)" ;;
  esac
done
[[ "$min_days" =~ ^[0-9]{1,2}$ ]] || die "--min-days must be 0 to 99"
: "${sched_min_days:=$min_days}"
[[ "$sched_min_days" =~ ^[0-9]{1,2}$ ]] || die "--scheduled-min-days must be 0 to 99"
[[ ${#repos[@]} -gt 0 ]] || repos=(basalt basalt-tools basalt-testing basalt-nonfree basalt-nonfree-testing)
for c in curl gpg; do command -v "$c" >/dev/null || die "$c not installed"; done

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
export GNUPGHOME="$work/gnupg"
mkdir -m 700 "$GNUPGHOME"
gpg --batch --quiet --import "$OB_RELEASE_PUBKEY" 2>/dev/null || die "cannot import $OB_RELEASE_PUBKEY"
fpr="${OB_SIGNING_SUBKEY^^}"
now="$(date +%s)"
fails=0 warns=0

# note LEVEL TEXT: a GitHub Actions annotation (error or warning) and a
# line of the job summary, when running there.
note() {
  [[ "${GITHUB_ACTIONS:-}" == true ]] || return 0
  echo "::$1 title=Repository metadata expiry::$2"
  [[ -n "${GITHUB_STEP_SUMMARY:-}" ]] && printf -- '- %s: %s\n' "$1" "$2" >>"$GITHUB_STEP_SUMMARY"
  return 0
}
# failed TEXT, warned TEXT: print, annotate, count.
failed() { echo "FAIL $1"; note error "$1"; fails=$((fails + 1)); }
warned() { echo "WARN $1"; note warning "$1"; warns=$((warns + 1)); }

# check NAME REPOMD ASC [MIN_DAYS]: print when the signature expires; count a failure.
check() {
  local name="$1" st exp left created limit="${4:-$min_days}"
  st="$(gpg --batch --status-fd 1 --verify "$3" "$2" 2>/dev/null || true)"
  if ! grep -q "^\[GNUPG:\] VALIDSIG $fpr " <<<"$st" || grep -q '^\[GNUPG:\] REVKEYSIG ' <<<"$st"; then
    failed "$name: not a good signature by the packages subkey $fpr"
    return
  fi
  # VALIDSIG <fpr> <date> <created> <expires> and more fields; 0 means it never expires.
  exp="$(awk '/^\[GNUPG:\] VALIDSIG / {print $6; exit}' <<<"$st")"
  created="$(awk '/^\[GNUPG:\] VALIDSIG / {print $5; exit}' <<<"$st")"
  if [[ "$created" =~ ^[0-9]+$ ]] && (( created > now + 3600 )); then
    failed "$name: the signature was created on $(date -u -d "@$created" +%Y-%m-%dT%H:%M:%SZ), in the future: clients refuse it until then"
    return
  fi
  if ! [[ "$exp" =~ ^[0-9]+$ ]] || [[ "$exp" == 0 ]]; then
    warned "$name: the signature never expires (signed before metadata expiry existed): sign the repository again with scripts/release/sign.sh (docs/publishing.md, Metadata validity)"
    return
  fi
  left=$(( (exp - now) / 86400 ))
  if (( exp <= now )); then
    failed "$name: expired on $(date -u -d "@$exp" +%Y-%m-%dT%H:%M:%SZ): clients refuse it, sign the repository again"
  elif (( exp - now < limit * 86400 )); then
    failed "$name: expires on $(date -u -d "@$exp" +%Y-%m-%dT%H:%M:%SZ), in $left day(s) (under $limit): sign the repository again"
  else
    echo "ok   $name: expires on $(date -u -d "@$exp" +%Y-%m-%dT%H:%M:%SZ), in $left days"
  fi
}

# fetch URL FILE: 0 when fetched, 1 when the server answers 404, 2 otherwise
# (a failure of that repository, counted; the others are still checked).
# $fetch_modified: the object's Last-Modified (epoch), empty when unknown.
fetch_modified=""
fetch() {
  local code lm
  fetch_modified=""
  if ! code="$(curl -sSL --proto "$url_proto" --max-time "$OB_FETCH_MAX_TIME" --retry "$OB_FETCH_RETRIES" \
    --retry-delay "$OB_FETCH_RETRY_DELAY" --retry-all-errors -H 'Cache-Control: no-cache' -D "$work/headers" \
    -o "$2" -w '%{http_code}' "$1" 2>&1)"; then
    failed "cannot fetch ${1%%\?*}: ${code//$'\n'/ }"
    return 2
  fi
  lm="$(tr -d '\r' <"$work/headers" | sed -n 's/^[Ll]ast-[Mm]odified: *//p' | tail -1)"
  [[ -n "$lm" ]] && fetch_modified="$(date -d "$lm" +%s 2>/dev/null || true)"
  case "$code" in 200) return 0 ;; 404) return 1 ;; *) failed "${1%%\?*}: HTTP $code"; return 2 ;; esac
}

if [[ $file_mode == 1 ]]; then
  check "$repomd" "$repomd" "$asc"
else
  for repo in "${repos[@]}"; do
    for sub in "$ARCH" source; do
      url="$OB_PUBLIC_URL/$repo/$FEDORA_RELEASE/$sub/repodata"
      rc=0; fetch "$url/repomd.xml?v=$now" "$work/repomd.xml" || rc=$?
      repomd_modified="$fetch_modified"
      [[ $rc == 2 ]] && continue
      if [[ $rc == 1 ]]; then
        echo "--   $repo/$FEDORA_RELEASE/$sub: not published"
        continue
      fi
      rc=0; fetch "$url/repomd.xml.asc?v=$now" "$work/repomd.xml.asc" || rc=$?
      [[ $rc == 1 ]] && failed "$repo/$FEDORA_RELEASE/$sub: repomd.xml.asc missing"
      [[ $rc == 0 ]] || continue
      # A repository whose schedule belongs to its repomd.xml is renewed
      # every 7 days (see the top: judged from Last-Modified).
      limit="$min_days"
      rc=0; fetch "$url/repomd.xml.schedule?v=$now" "$work/schedule" || rc=$?
      [[ $rc == 2 ]] && continue
      if [[ $rc == 0 && "$repomd_modified" =~ ^[0-9]+$ && "$fetch_modified" =~ ^[0-9]+$ ]] &&
        (( fetch_modified >= repomd_modified - 3600 )); then
        limit="$sched_min_days"
      elif [[ $rc == 0 ]]; then
        echo "--   $repo/$FEDORA_RELEASE/$sub: its schedule is not known to belong to repomd.xml (older, or no Last-Modified): $min_days days apply"
      fi
      check "$repo/$FEDORA_RELEASE/$sub" "$work/repomd.xml" "$work/repomd.xml.asc" "$limit"
    done
  done
fi
if [[ "${GITHUB_ACTIONS:-}" == true && -n "${GITHUB_STEP_SUMMARY:-}" && $((fails + warns)) == 0 ]]; then
  echo "- every published repository metadata signature expires in $sched_min_days (with a schedule) or $min_days (without) days or more" >>"$GITHUB_STEP_SUMMARY"
fi
(( warns == 0 )) || log "$warns signature(s) without an expiration: sign those repositories again"
[[ $fails == 0 ]] || die "$fails repository metadata signature(s) need attention"
