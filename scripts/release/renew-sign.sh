#!/usr/bin/env bash
# Sign the published repository metadata again, every repository at once,
# with one approval of the release key: a new repomd.xml.asc and, with the
# renewal key, a new signature schedule for each published repomd.xml,
# without new packages and without downloading any (docs/publishing.md,
# Metadata renewal). Upload the result with scripts/release/upload.sh.
#
#   scripts/release/renew-sign.sh --op       OUT_DIR [REPO...]
#   scripts/release/renew-sign.sh --key-file OUT_DIR [REPO...]
#   scripts/release/renew-sign.sh --test-key OUT_DIR [REPO...]
#
# Key material and modes as in sign.sh (--op from 1Password, --key-file from
# 0600 files on a tmpfs, --test-key a throwaway key for dry runs). REPO
# limits the run to those repositories (basalt, basalt-tools, ...); by
# default every repository in obpkg/metadata-pins (OB_METADATA_PINS).
#
# What gets signed is only ever a repomd.xml that was already signed with
# the release key and that is the pinned one: before any key material is
# read, each published repomd.xml (OB_PUBLIC_URL, default
# https://obpkg.org) must match its line in the pins file and carry a good
# signature by the packages subkey (OB_SIGNING_SUBKEY, checked with
# OB_PUBLISHED_PUBKEY, default the release key), expired or not. So a
# bucket that someone changed, or an older repomd.xml put back, is refused
# instead of being signed again: the message gives the revision (the time
# the metadata was made) of the published and of the pinned repomd.xml, and
# a published repomd.xml older than the pinned one is named as such.
#
# Validity and schedule as in sign.sh: OB_METADATA_VALID_DAYS (default 14
# with the renewal key, 30 without, at most 90), OB_SCHEDULE_DAYS (default
# 182) and OB_RENEWAL_PUBKEY (default obpkg/metadata-renewal-key.asc when
# it exists; in a --test-key run only when set). Without a renewal key the
# signatures are only renewed for OB_METADATA_VALID_DAYS: run it again
# before then.
#
# OUT_DIR gets <repo>/<releasever>/<arch or source>/repodata/ with
# repomd.xml (the published one, unchanged), repomd.xml.asc and
# repomd.xml.schedule, and SIGNED-OK ("repo: renewal"), which upload.sh
# reads: it uploads only the schedules and the signatures.
source "$(dirname "$0")/../lib.sh"
# shellcheck source=scripts/release/signing-key.sh
source "$(dirname "$0")/signing-key.sh"
# shellcheck source=scripts/release/pins.sh
source "$(dirname "$0")/pins.sh"

: "${OB_SIGNING_SUBKEY:=302461D26520E077D07FFCA9AA27C62C36CCFC4B}"
: "${OB_RELEASE_PUBKEY:=$REPO_ROOT/packages/basalt-release/RPM-GPG-KEY-basalt}"
: "${OB_PUBLISHED_PUBKEY:=$OB_RELEASE_PUBKEY}"
: "${OB_PUBKEY_URL:=https://obpkg.org/keys/openbasalt-release-key.asc}"
: "${OB_PUBLIC_URL:=https://obpkg.org}"
# Plain http only for a test server named as such in OB_PUBLIC_URL.
url_proto='=https'
[[ "$OB_PUBLIC_URL" == http://* ]] && url_proto='=http,https'
: "${OB_METADATA_PINS:=$REPO_ROOT/obpkg/metadata-pins}"

mode="${1:-}"
case "$mode" in --op | --key-file | --test-key) shift ;; *) sed -n '2,37p' "$0"; exit 2 ;; esac
out="${1:?OUT_DIR}"
shift
only=("$@")
for r in "${only[@]}"; do
  case "$r" in basalt | basalt-tools | basalt-testing | basalt-nonfree | basalt-nonfree-testing) ;; *) die "unknown repository $r" ;; esac
done
[[ ! -e "$out" ]] || [[ -d "$out" && -z "$(ls -A "$out")" ]] || die "$out exists and is not empty; sign into a new directory"
mkdir -p "$out"
out="$(cd "$out" && pwd)"

renewal_pubkey="" renewal_fpr=""
if [[ -n "${OB_RENEWAL_PUBKEY:-}" ]]; then
  renewal_pubkey="$OB_RENEWAL_PUBKEY"
elif [[ "$mode" != --test-key && -f "$REPO_ROOT/obpkg/metadata-renewal-key.asc" ]]; then
  renewal_pubkey="$REPO_ROOT/obpkg/metadata-renewal-key.asc"
fi
: "${OB_SCHEDULE_DAYS:=182}"
[[ "$OB_SCHEDULE_DAYS" =~ ^[0-9]{1,3}$ ]] && (( OB_SCHEDULE_DAYS <= 366 )) || die "OB_SCHEDULE_DAYS must be 0 to 366"
(( OB_SCHEDULE_DAYS > 0 )) || renewal_pubkey=""
if [[ -n "$renewal_pubkey" ]]; then
  : "${OB_METADATA_VALID_DAYS:=14}"
  renewal_fpr="$(renewal_key_fpr "$renewal_pubkey")" || exit 1
else
  : "${OB_METADATA_VALID_DAYS:=30}"
  log "no renewal key: no signature schedule, the new signatures expire after $OB_METADATA_VALID_DAYS days"
fi
[[ "$OB_METADATA_VALID_DAYS" =~ ^[1-9][0-9]?$ ]] && (( OB_METADATA_VALID_DAYS >= 7 && OB_METADATA_VALID_DAYS <= 90 )) ||
  die "OB_METADATA_VALID_DAYS must be 7 to 90"
[[ -z "$renewal_pubkey" ]] || (( OB_METADATA_VALID_DAYS >= 10 )) ||
  die "with a signature schedule OB_METADATA_VALID_DAYS must be 10 or more (one signature every 7 days, overlapping)"
for c in curl gpg sha256sum; do command -v "$c" >/dev/null || die "$c not installed"; done

# 1. The published repomd.xml files, checked against the pins and the
# release key, before any key material exists.
[[ -f "$OB_METADATA_PINS" ]] || die "$OB_METADATA_PINS missing"
[[ "$mode" == --test-key ]] || [[ "${OB_PUBLISHED_PUBKEY}" == "$OB_RELEASE_PUBKEY" ]] ||
  die "OB_PUBLISHED_PUBKEY is for --test-key dry runs only"
check_home="$(mktemp -d)"
trap 'rm -rf "$check_home"' EXIT
GNUPGHOME="$check_home" gpg --batch --quiet --import "$OB_PUBLISHED_PUBKEY" 2>/dev/null || die "cannot import $OB_PUBLISHED_PUBKEY"
published_fpr="${OB_SIGNING_SUBKEY^^}"
[[ "$published_fpr" =~ ^[0-9A-F]{40}$ ]] || die "OB_SIGNING_SUBKEY must be a fingerprint"
paths=()
while IFS= read -r line || [[ -n "$line" ]]; do
  pin_parse "$line" || continue
  pin="$pin_sum" path="$pin_path"
  repo="${path%%/*}"
  if [[ ${#only[@]} -gt 0 ]]; then
    printf '%s\n' "${only[@]}" | grep -qxF "$repo" || continue
  fi
  d="$out/${path%/repomd.xml}"
  mkdir -p "$d"
  url="$OB_PUBLIC_URL/$path"
  curl -fsSL --proto "$url_proto" --max-time 60 "${CURL_RETRY[@]}" -H 'Cache-Control: no-cache' -o "$d/repomd.xml" "$url?v=$(date +%s)" ||
    die "cannot fetch $url"
  curl -fsSL --proto "$url_proto" --max-time 60 "${CURL_RETRY[@]}" -H 'Cache-Control: no-cache' -o "$check_home/current.asc" "$url.asc?v=$(date +%s)" ||
    die "cannot fetch $url.asc"
  if [[ "$(sha256sum "$d/repomd.xml" | cut -d' ' -f1)" != "$pin" ]]; then
    got_rev="$(repomd_revision "$d/repomd.xml")"
    if [[ -n "$pin_rev" ]] && (( got_rev <= pin_rev )); then
      die "${path%/repodata/repomd.xml}: the published repomd.xml (revision $(revision_date "$got_rev")) is not newer than the pinned one (revision $(revision_date "$pin_rev")): someone put back an older or another index; nothing signed. Find out who changed the bucket before signing anything."
    fi
    die "${path%/repodata/repomd.xml}: the published repomd.xml (revision $(revision_date "$got_rev")) is not the pinned one (revision $(revision_date "${pin_rev:-0}")); nothing signed. If you published it, commit the $(basename "$OB_METADATA_PINS") that upload.sh updated in the checkout you published from; if nobody did, someone changed the bucket."
  fi
  st="$(GNUPGHOME="$check_home" gpg --batch --status-fd 1 --verify "$check_home/current.asc" "$d/repomd.xml" 2>/dev/null || true)"
  if ! grep -q "^\[GNUPG:\] VALIDSIG $published_fpr " <<<"$st" || grep -q '^\[GNUPG:\] REVKEYSIG ' <<<"$st"; then
    die "${path%/repodata/repomd.xml}: the published repomd.xml is not signed by $published_fpr; nothing signed"
  fi
  rm -f "$check_home/current.asc"
  paths+=("${path%/repomd.xml}")
  log "to sign again: ${path%/repodata/repomd.xml}"
done <"$OB_METADATA_PINS"
[[ ${#paths[@]} -gt 0 ]] || die "nothing to sign (no repository in $OB_METADATA_PINS${only[*]:+ matching ${only[*]}})"

# 2. The public key the result is verified with.
if [[ "$mode" != --test-key ]]; then
  [[ "$published_fpr" =~ ^[0-9A-F]{40}$ ]] || die "OB_SIGNING_SUBKEY must be a fingerprint"
  curl -fsSL --proto '=https' -o "$check_home/published.asc" "$OB_PUBKEY_URL" || die "cannot fetch $OB_PUBKEY_URL"
  cmp -s "$check_home/published.asc" "$OB_RELEASE_PUBKEY" || die "$OB_RELEASE_PUBKEY differs from $OB_PUBKEY_URL"
  pubkey="$OB_RELEASE_PUBKEY"
fi

# 3. Signer image, then the key material on a tmpfs (one approval).
signer_image
signing_key_init
trap 'signing_key_cleanup; rm -rf "$check_home"' EXIT
case "$mode" in
  --op | --key-file) signing_key_read "$mode" ;;
  --test-key)
    test_days=1
    [[ -n "$renewal_pubkey" ]] && test_days=$((OB_SCHEDULE_DAYS + OB_METADATA_VALID_DAYS + 2))
    signing_key_test "$test_days"
    pubkey="$secret/pub.asc"
    ;;
esac
signing_key_check
fpr="${OB_SIGNING_SUBKEY^^}"
list="$check_home/paths"
printf '%s\n' "${paths[@]}" >"$list"
chmod 644 "$list"
sched_info="$check_home/schedule.info"
: >"$sched_info"
chmod 600 "$sched_info"  # rootless podman: the container root is the caller
sched_days=0
[[ -n "$renewal_pubkey" ]] && sched_days="$OB_SCHEDULE_DAYS"

# 4. Sign: a new repomd.xml.asc and the schedule of each repomd.xml.
log "signing ${#paths[@]} repomd.xml again with subkey $fpr (valid $OB_METADATA_VALID_DAYS days$([[ $sched_days != 0 ]] && echo ", schedule of $sched_days days"))"
signer -v "$secret:/secret:ro" -v "$out:/out" -v "$list:/paths:ro" -e FPR="$fpr" \
  -e VALID_DAYS="$OB_METADATA_VALID_DAYS" -e SCHEDULE_DAYS="$sched_days" \
  -v "$REPO_ROOT/scripts/release/sign-schedule.sh:/sign-schedule.sh:ro" -v "${renewal_pubkey:-/dev/null}:/renewal.asc:ro" \
  -v "$sched_info:/schedule.info" "$SIGNER_IMAGE" bash -euc '
  gpg --batch --quiet --import /secret/key.asc 2>/dev/null || { echo "key import failed" >&2; exit 1; }
  gpg --batch --with-colons --list-secret-keys >/gnupg/list
  awk -F: "/^sec:/ && \$15 != \"#\" {bad=1} END {exit bad}" /gnupg/list ||
    { echo "the export contains the secret PRIMARY key; use the packages subkey export (--export-secret-subkeys)" >&2; exit 1; }
  awk -F: -v f="$FPR" "/^ssb:/ {s=\$15} /^fpr:/ && \$10 == f {found=1; ok=(s != \"#\")} END {exit !(found && ok)}" /gnupg/list ||
    { echo "secret subkey $FPR not in the export" >&2; exit 1; }
  rm -f /gnupg/list
  gpgopts="--batch --pinentry-mode loopback --passphrase-file /secret/passphrase"
  while read -r p; do
    d="/out/$p"
    gpg $gpgopts --local-user "$FPR!" --default-sig-expire "${VALID_DAYS}d" \
      --detach-sign --armor -o "$d/repomd.xml.asc" "$d/repomd.xml"
    if [ "$SCHEDULE_DAYS" != 0 ]; then
      t0=$(gpg --batch --status-fd 1 --verify "$d/repomd.xml.asc" "$d/repomd.xml" 2>/dev/null |
        awk "/^\[GNUPG:\] VALIDSIG / {print \$5; exit}")
      FPR="$FPR" PASSFILE=/secret/passphrase T0="$t0" FIRST="$d/repomd.xml.asc" VALID_DAYS="$VALID_DAYS" SCHEDULE_DAYS="$SCHEDULE_DAYS" \
        RECIPIENT=/renewal.asc LABEL="${p%/repodata}" TMPDIR=/gnupg \
        bash /sign-schedule.sh "$d/repomd.xml" "$d/repomd.xml.schedule" >>/schedule.info ||
        { echo "signature schedule failed: $p" >&2; exit 1; }
    fi
  done </paths
  gpgconf --kill gpg-agent 2>/dev/null || true'
if [[ "$mode" == --test-key ]]; then
  cp "$secret/pub.asc" "$out.test-pubkey.asc"
  pubkey="$out.test-pubkey.asc"
fi
signing_key_cleanup
trap 'rm -rf "$check_home"' EXIT
log "key material shredded"

# 5. Verify with the public key only, in a container that never saw a secret.
renewal_ids=""
[[ -n "$renewal_pubkey" ]] && renewal_ids="$(renewal_key_ids "$renewal_pubkey" | tr a-f A-F)"
verify_out="$(signer -v "$out:/out:ro" -v "$list:/paths:ro" -v "$pubkey:/pub/key.asc:ro" -e FPR="$fpr" \
  -e VALID_DAYS="$OB_METADATA_VALID_DAYS" -e RENEWAL_IDS="$renewal_ids" "$SIGNER_IMAGE" bash -euc '
  gpg --batch --quiet --import /pub/key.asc 2>/dev/null
  now=$(date +%s) bad=0
  : >/tmp/expires
  while read -r p; do
    d="/out/$p"
    st=$(gpg --batch --status-fd 1 --verify "$d/repomd.xml.asc" "$d/repomd.xml" 2>/dev/null || true)
    if ! grep -q "^\[GNUPG:\] GOODSIG " <<<"$st" || ! grep -q "^\[GNUPG:\] VALIDSIG $FPR " <<<"$st"; then
      echo "BAD metadata signature: $p" >&2; bad=1; continue
    fi
    exp=$(awk "/^\[GNUPG:\] VALIDSIG / {print \$6; exit}" <<<"$st")
    if ! [[ "$exp" =~ ^[0-9]+$ ]] || [ "$exp" -le "$now" ] || [ "$exp" -gt $((now + VALID_DAYS * 86400 + 3600)) ]; then
      echo "metadata signature without the expected expiration: $p" >&2; bad=1; continue
    fi
    echo "$exp" >>/tmp/expires
    if [ -n "$RENEWAL_IDS" ]; then
      pk=$(gpg --batch --list-packets "$d/repomd.xml.schedule" 2>&1 | sed -n "s/.*pubkey enc packet: .* keyid \([0-9A-Fa-f]*\).*/\1/p" | tr a-f A-F)
      grep -qxF "${pk:-none}" <<<"$RENEWAL_IDS" || { echo "no schedule encrypted to the renewal key: $p" >&2; bad=1; }
    fi
  done </paths
  [ -s /tmp/expires ] && echo "expires: $(sort -n /tmp/expires | head -1)"
  [ "$bad" = 0 ]')" || die "verification failed; do not publish $out"
meta_expires="$(sed -n 's/^expires: \([0-9]*\)$/\1/p' <<<"$verify_out")"
[[ "$meta_expires" =~ ^[0-9]+$ ]] || die "the verification did not report when the metadata expires"
sched_n=0 sched_last=0
if [[ -n "$renewal_pubkey" ]]; then
  [[ "$(grep -c '^schedule: ' "$sched_info")" == "${#paths[@]}" ]] || die "sign-schedule.sh did not report every repository"
  read -r sched_n sched_last < <(awk '$1 == "schedule:" {print $2, $3}' "$sched_info" | sort -k2,2n | head -1)
fi

# 6. Marker for upload.sh.
{
  echo "signed and verified $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "mode: ${mode#--}"
  echo "subkey: $fpr"
  echo "repo: renewal"
  echo "metadata expires: $(date -u -d "@$meta_expires" +%Y-%m-%dT%H:%M:%SZ) ($meta_expires)"
  if [[ -n "$renewal_pubkey" ]]; then
    echo "renewal key: $renewal_fpr"
    echo "metadata schedule: $sched_n signatures, renewable until $(date -u -d "@$sched_last" +%Y-%m-%dT%H:%M:%SZ) ($sched_last)"
  fi
  (cd "$out" && find . -mindepth 2 -type f -printf '%P\n' | sort | xargs -d '\n' sha256sum)
} >"$out/SIGNED-OK"
log "signed again: ${#paths[@]} repomd.xml, valid until $(date -u -d "@$meta_expires" +%Y-%m-%dT%H:%M:%SZ)$([[ -n "$renewal_pubkey" ]] && echo ", renewable until $(date -u -d "@$sched_last" +%Y-%m-%dT%H:%M:%SZ)")"
log "next: scripts/release/upload.sh $out"
