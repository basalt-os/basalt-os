#!/usr/bin/env bash
# Write obpkg/metadata-pins from what is published now: the SHA-256 and the
# revision of each published repomd.xml whose signature is a good one by
# the packages subkey (expired or not). The pins say which repomd.xml
# metadata-renew.sh and renew-sign.sh may renew; upload.sh updates them
# after each publish, so this is only for the first pins of a repository.
# It trusts the bucket as it is now: review the change (git diff
# obpkg/metadata-pins) before committing it.
#
#   scripts/release/pin-published.sh [REPO...]   (default: every repository)
#
# A repomd.xml whose revision (the time its metadata was made) is not newer
# than the one already pinned for that path, while its content differs, is
# refused: it is an older or another index, maybe put back in the bucket by
# someone, and pinning it would let renew-sign.sh sign it again. Each pin is
# printed with its revision and the date of its signature.
#
# OB_PUBLIC_URL (default https://obpkg.org), FEDORA_RELEASE, ARCH plus
# source; OB_RELEASE_PUBKEY and OB_SIGNING_SUBKEY as in metadata-expiry.sh;
# OB_METADATA_PINS (default obpkg/metadata-pins). A repository that is not
# published (404) gets no pin; pins of other repositories are kept.
source "$(dirname "$0")/../lib.sh"
# shellcheck source=scripts/release/pins.sh
source "$(dirname "$0")/pins.sh"

: "${OB_PUBLIC_URL:=https://obpkg.org}"
# Plain http only for a test server named as such in OB_PUBLIC_URL.
url_proto='=https'
[[ "$OB_PUBLIC_URL" == http://* ]] && url_proto='=http,https'
: "${OB_SIGNING_SUBKEY:=302461D26520E077D07FFCA9AA27C62C36CCFC4B}"
: "${OB_RELEASE_PUBKEY:=$REPO_ROOT/packages/basalt-release/RPM-GPG-KEY-basalt}"
: "${OB_METADATA_PINS:=$REPO_ROOT/obpkg/metadata-pins}"
repos=("$@")
[[ ${#repos[@]} -gt 0 ]] || repos=(basalt basalt-tools basalt-testing basalt-nonfree basalt-nonfree-testing)
for r in "${repos[@]}"; do
  case "$r" in basalt | basalt-tools | basalt-testing | basalt-nonfree | basalt-nonfree-testing) ;; *) die "unknown repository $r" ;; esac
done
for c in curl gpg sha256sum; do command -v "$c" >/dev/null || die "$c not installed"; done
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
export GNUPGHOME="$work/gnupg"
mkdir -m 700 "$GNUPGHOME"
gpg --batch --quiet --import "$OB_RELEASE_PUBKEY" 2>/dev/null || die "cannot import $OB_RELEASE_PUBKEY"
fpr="${OB_SIGNING_SUBKEY^^}"

# The existing pins: those of other repositories are kept, those of these
# repositories are the reference a new pin must be newer than.
declare -A old_sum=() old_rev=()
: >"$work/pins"
if [[ -f "$OB_METADATA_PINS" ]]; then
  while IFS= read -r line || [[ -n "$line" ]]; do
    pin_parse "$line" || continue
    if printf '%s\n' "${repos[@]}" | grep -qxF "${pin_path%%/*}"; then
      old_sum["$pin_path"]="$pin_sum" old_rev["$pin_path"]="$pin_rev"
    else
      printf '%s %s %s\n' "$pin_sum" "$pin_path" "$pin_rev" >>"$work/pins"
    fi
  done <"$OB_METADATA_PINS"
fi
for repo in "${repos[@]}"; do
  for sub in "$ARCH" source; do
    path="$repo/$FEDORA_RELEASE/$sub/repodata/repomd.xml"
    code="$(curl -sSL --proto "$url_proto" --max-time 60 "${CURL_RETRY[@]}" -H 'Cache-Control: no-cache' -o "$work/repomd.xml" -w '%{http_code}' "$OB_PUBLIC_URL/$path?v=$(date +%s)")" ||
      die "cannot fetch $OB_PUBLIC_URL/$path"
    case "$code" in
      200) ;;
      404)
        log "not published: $path"
        [[ -n "${old_sum[$path]:-}" ]] && log "  its pin is dropped (it was revision $(revision_date "${old_rev[$path]:-0}"))"
        continue
        ;;
      *) die "$OB_PUBLIC_URL/$path: HTTP $code" ;;
    esac
    curl -fsSL --proto "$url_proto" --max-time 60 "${CURL_RETRY[@]}" -H 'Cache-Control: no-cache' -o "$work/repomd.xml.asc" "$OB_PUBLIC_URL/$path.asc?v=$(date +%s)" ||
      die "cannot fetch $OB_PUBLIC_URL/$path.asc"
    st="$(gpg --batch --status-fd 1 --verify "$work/repomd.xml.asc" "$work/repomd.xml" 2>/dev/null || true)"
    if ! grep -q "^\[GNUPG:\] VALIDSIG $fpr " <<<"$st" || grep -q '^\[GNUPG:\] REVKEYSIG ' <<<"$st"; then
      die "$path: not a good signature by $fpr"
    fi
    sum="$(sha256sum "$work/repomd.xml" | cut -d' ' -f1)"
    rev="$(repomd_revision "$work/repomd.xml")"
    signed="$(awk '/^\[GNUPG:\] VALIDSIG / {print $5; exit}' <<<"$st")"
    prev_sum="${old_sum[$path]:-}" prev_rev="${old_rev[$path]:-}"
    if [[ -n "$prev_sum" && "$prev_sum" != "$sum" && -n "$prev_rev" ]] && (( rev <= prev_rev )); then
      die "$path: the published repomd.xml (revision $(revision_date "$rev"), signed $(revision_date "$signed")) is not newer than the pinned one (revision $(revision_date "$prev_rev")): an older or another index is in the bucket; not pinned. Find out who changed the bucket."
    fi
    printf '%s %s %s\n' "$sum" "$path" "$rev" >>"$work/pins"
    log "pinned $path: revision $(revision_date "$rev"), signed $(revision_date "$signed")$([[ "${old_sum[$path]:-}" == "$sum" ]] && echo ' (unchanged)')"
  done
done
pins_write "$OB_METADATA_PINS" <"$work/pins"
log "wrote $OB_METADATA_PINS: $(grep -vc '^#' "$OB_METADATA_PINS") repositories; review and commit it"
