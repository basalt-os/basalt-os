#!/usr/bin/env bash
# Check downloaded Basalt OS images: SHA256SUMS signed by the releases
# subkey of the OpenBasalt release key, and each image against it.
#
#   scripts/release/verify-iso.sh DIR           images next to SHA256SUMS and SHA256SUMS.asc
#   scripts/release/verify-iso.sh URL [IMAGE]   a published release directory, for example
#                                               https://obpkg.org/iso/testing/44.0-alpha.1/
#
# DIR: every image listed in SHA256SUMS that is in DIR is checked (at
# least one must be); images listed but not downloaded are named and
# skipped. URL: SHA256SUMS and its signature are fetched and checked; with
# IMAGE (a file name from SHA256SUMS) that image is downloaded too, into
# the current directory, and checked. Without IMAGE only the signature of
# the published sums is checked (no large download). When the directory
# (or the last part of URL) is named after a release version, such as
# 44.0-alpha.1, every image in SHA256SUMS must carry that version; a
# directory with another name is not checked for it.
#
# Key: OB_RELEASE_PUBKEY (default the release key next to this script,
# packages/basalt-release/RPM-GPG-KEY-basalt) or, outside a checkout, the
# key from https://obpkg.org/keys/openbasalt-release-key.asc. Whichever is
# used, the signature must be made by the releases subkey
# (OB_ISO_SIGNING_SUBKEY, 2F99675812FB851DCF037753FF36A935DF30DC8F) of the
# primary key 3601734842BD4E482D19DE4AE4EED5ECA395B302, so a key file
# swapped for another one is caught. The keyring is a temporary one; the
# person's own GnuPG keyring is never touched.
#
# The same check by hand (docs/versioning.md, Checking an image):
#   curl -fsSLO https://obpkg.org/keys/openbasalt-release-key.asc
#   gpg --show-keys --with-subkey-fingerprints openbasalt-release-key.asc
#   gpg --no-default-keyring --keyring ./basalt.kbx --import openbasalt-release-key.asc
#   gpg --no-default-keyring --keyring ./basalt.kbx --verify SHA256SUMS.asc SHA256SUMS
#   sha256sum --ignore-missing -c SHA256SUMS
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
: "${OB_ISO_SIGNING_SUBKEY:=2F99675812FB851DCF037753FF36A935DF30DC8F}"
: "${OB_RELEASE_PRIMARY:=3601734842BD4E482D19DE4AE4EED5ECA395B302}"
: "${OB_PUBKEY_URL:=https://obpkg.org/keys/openbasalt-release-key.asc}"
[[ -n "${OB_RELEASE_PUBKEY:-}" ]] || { [[ -f "$here/../../packages/basalt-release/RPM-GPG-KEY-basalt" ]] &&
  OB_RELEASE_PUBKEY="$here/../../packages/basalt-release/RPM-GPG-KEY-basalt"; } || OB_RELEASE_PUBKEY=""
die() { printf 'error: %s\n' "$*" >&2; exit 1; }
log() { printf '==> %s\n' "$*" >&2; }
for c in gpg sha256sum; do command -v "$c" >/dev/null || die "$c not installed"; done
src="${1:?usage: $0 DIR | URL [IMAGE]}"
image="${2:-}"
fpr="${OB_ISO_SIGNING_SUBKEY^^}" primary="${OB_RELEASE_PRIMARY^^}"

tmp="$(mktemp -d)"
trap 'gpgconf --homedir "$tmp/gnupg" --kill all 2>/dev/null || true; rm -rf "$tmp"' EXIT
mkdir -m 700 "$tmp/gnupg"
export GNUPGHOME="$tmp/gnupg"
if [[ -z "$OB_RELEASE_PUBKEY" ]]; then
  command -v curl >/dev/null || die "curl not installed"
  curl -fsSL --proto '=https' -o "$tmp/key.asc" "$OB_PUBKEY_URL" || die "cannot fetch $OB_PUBKEY_URL"
  OB_RELEASE_PUBKEY="$tmp/key.asc"
fi
gpg --batch --quiet --import "$OB_RELEASE_PUBKEY" 2>/dev/null || die "cannot import $OB_RELEASE_PUBKEY"
# The subkey must belong to the expected primary key (not only be named).
gpg --batch --with-colons --list-keys 2>/dev/null |
  awk -F: -v p="$primary" -v f="$fpr" '/^pub:/ {n=0} /^fpr:/ {n++; if (n == 1) cur=$10; else if ($10 == f && cur == p) ok=1} END {exit !ok}' ||
  die "$OB_RELEASE_PUBKEY: no subkey $fpr of the primary key $primary"

case "$src" in
  https://* | http://*)
    command -v curl >/dev/null || die "curl not installed"
    base="${src%/}"
    dir="$tmp/sums"
    mkdir -p "$dir"
    for f in SHA256SUMS SHA256SUMS.asc; do
      curl -fsSL --proto '=https,http' -H 'Cache-Control: no-cache' -o "$dir/$f" "$base/$f" || die "cannot fetch $base/$f"
    done
    ;;
  *)
    dir="$(cd "$src" && pwd)" || die "no $src"
    [[ -f "$dir/SHA256SUMS" && -f "$dir/SHA256SUMS.asc" ]] || die "$dir: SHA256SUMS and SHA256SUMS.asc are needed"
    ;;
esac

st="$(gpg --batch --status-fd 1 --verify "$dir/SHA256SUMS.asc" "$dir/SHA256SUMS" 2>/dev/null || true)"
grep -q '^\[GNUPG:\] GOODSIG ' <<<"$st" || die "SHA256SUMS: BAD signature (not signed by the OpenBasalt release key)"
grep -q "^\[GNUPG:\] VALIDSIG $fpr " <<<"$st" || die "SHA256SUMS: signed, but not by the releases subkey $fpr"
grep -qE '^\[GNUPG:\] (REVKEYSIG|EXPKEYSIG|KEYREVOKED)' <<<"$st" && die "SHA256SUMS: the signing key is expired or revoked"
log "SHA256SUMS: good signature by the releases subkey $fpr"
# Every line is "<sha256>  <image name>" (no paths).
grep -vqE '^[0-9a-f]{64}  basalt-os-[A-Za-z0-9._-]+\.iso$' "$dir/SHA256SUMS" && die "SHA256SUMS: unexpected lines"
# A release directory is named after its version (iso/testing/44.0-alpha.1,
# iso/44.0): every image listed must carry that version, so the signed
# sums of one release cannot be served as another's.
case "$src" in https://* | http://*) dirname="${src%/}"; dirname="${dirname##*/}" ;; *) dirname="$(basename "$dir")" ;; esac
if [[ "$dirname" =~ ^[0-9]+\.[0-9]+(-(alpha|beta|rc)\.[1-9][0-9]*)?$ ]]; then
  awk '{print $2}' "$dir/SHA256SUMS" | grep -qvE "^basalt-os-${dirname//./\\.}-(server|desktop)-[a-z0-9_]+(-[a-z0-9]+)?\.iso$" &&
    die "SHA256SUMS lists an image of another version than the directory $dirname"
  log "every image in SHA256SUMS is of version $dirname"
fi

case "$src" in
  https://* | http://*)
    [[ -n "$image" ]] || { log "no image named: only the published sums were checked"; exit 0; }
    want="$(awk -v f="$image" '$2 == f {print $1}' "$dir/SHA256SUMS")"
    [[ -n "$want" ]] || die "$image is not listed in $base/SHA256SUMS"
    [[ -f "$image" ]] || curl -fL --proto '=https,http' -o "$image" "$base/$image" || die "cannot download $base/$image"
    [[ "$(sha256sum "$image" | cut -d' ' -f1)" == "$want" ]] || die "$image: checksum MISMATCH (delete it and download it again)"
    log "$image: OK"
    ;;
  *)
    n=0 bad=0
    while read -r sum name; do
      if [[ ! -f "$dir/$name" ]]; then log "$name: not downloaded, skipped"; continue; fi
      n=$((n + 1))
      if [[ "$(sha256sum "$dir/$name" | cut -d' ' -f1)" == "$sum" ]]; then log "$name: OK"; else printf 'error: %s: checksum MISMATCH\n' "$name" >&2; bad=1; fi
    done <"$dir/SHA256SUMS"
    [[ $bad == 0 ]] || exit 1
    [[ $n -gt 0 ]] || die "none of the images in SHA256SUMS is in $dir"
    ;;
esac
