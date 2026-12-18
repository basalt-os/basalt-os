#!/usr/bin/env bash
# Write obpkg/metadata-pins from what is published now: the SHA-256 of each
# published repomd.xml whose signature is a good one by the packages subkey
# (expired or not). The pins say which repomd.xml metadata-renew.sh and
# renew-sign.sh may renew; upload.sh updates them after each publish, so
# this is only for the first pins, or to resynchronize after a publish
# whose pins were not committed. It trusts the bucket as it is now: review
# the change (git diff obpkg/metadata-pins) before committing it.
#
#   scripts/release/pin-published.sh [REPO...]   (default: every repository)
#
# OB_PUBLIC_URL (default https://obpkg.org), FEDORA_RELEASE, ARCH plus
# source; OB_RELEASE_PUBKEY and OB_SIGNING_SUBKEY as in metadata-expiry.sh;
# OB_METADATA_PINS (default obpkg/metadata-pins). A repository that is not
# published (404) gets no pin; pins of other repositories are kept.
source "$(dirname "$0")/../lib.sh"

: "${OB_PUBLIC_URL:=https://obpkg.org}"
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

# Pins of the repositories not looked at here stay as they are.
: >"$work/pins"
if [[ -f "$OB_METADATA_PINS" ]]; then
  while read -r sum path; do
    [[ -z "${sum:-}" || "$sum" == \#* ]] && continue
    printf '%s\n' "${repos[@]}" | grep -qxF "${path%%/*}" || printf '%s  %s\n' "$sum" "$path" >>"$work/pins"
  done <"$OB_METADATA_PINS"
fi
for repo in "${repos[@]}"; do
  for sub in "$ARCH" source; do
    path="$repo/$FEDORA_RELEASE/$sub/repodata/repomd.xml"
    code="$(curl -sSL --proto '=https,http' "${CURL_RETRY[@]}" -H 'Cache-Control: no-cache' -o "$work/repomd.xml" -w '%{http_code}' "$OB_PUBLIC_URL/$path?v=$(date +%s)")" ||
      die "cannot fetch $OB_PUBLIC_URL/$path"
    case "$code" in 200) ;; 404) log "not published: $path"; continue ;; *) die "$OB_PUBLIC_URL/$path: HTTP $code" ;; esac
    curl -fsSL --proto '=https,http' "${CURL_RETRY[@]}" -H 'Cache-Control: no-cache' -o "$work/repomd.xml.asc" "$OB_PUBLIC_URL/$path.asc?v=$(date +%s)" ||
      die "cannot fetch $OB_PUBLIC_URL/$path.asc"
    st="$(gpg --batch --status-fd 1 --verify "$work/repomd.xml.asc" "$work/repomd.xml" 2>/dev/null || true)"
    if ! grep -q "^\[GNUPG:\] VALIDSIG $fpr " <<<"$st" || grep -q '^\[GNUPG:\] REVKEYSIG ' <<<"$st"; then
      die "$path: not a good signature by $fpr"
    fi
    printf '%s  %s\n' "$(sha256sum "$work/repomd.xml" | cut -d' ' -f1)" "$path" >>"$work/pins"
    log "pinned $path (signed $(awk '/^\[GNUPG:\] VALIDSIG / {print $4; exit}' <<<"$st"))"
  done
done
{
  echo "# Published repomd.xml files that metadata-renew.sh and renew-sign.sh may"
  echo "# renew (docs/publishing.md, Metadata renewal). Written by upload.sh after"
  echo "# each publish and by pin-published.sh; commit every change."
  sort -k2 "$work/pins"
} >"$OB_METADATA_PINS"
log "wrote $OB_METADATA_PINS: $(grep -vc '^#' "$OB_METADATA_PINS") repositories; review and commit it"
