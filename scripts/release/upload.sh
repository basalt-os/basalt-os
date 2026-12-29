#!/usr/bin/env bash
# Publish a signed repository tree (scripts/release/sign.sh) to the obpkg
# bucket (Cloudflare R2, served as https://obpkg.org).
#
#   scripts/release/upload.sh [--dry-run] TREE_DIR
#
# TREE_DIR is sign.sh's OUT_DIR: SIGNED-OK and <repo>/<releasever>/{<arch>,source}/,
# where <repo> (basalt, basalt-tools, basalt-testing or basalt-nonfree) is the "repo:" line
# of SIGNED-OK (basalt when the line is missing); or sign-apt.sh's OUT_DIR:
# SIGNED-OK with "repo: apt" and apt/{pool,dists}/; or sign-iso.sh's
# OUT_DIR: SIGNED-OK with "repo: iso" and iso/testing/<version>/ or
# iso/<version>/ (the images, SHA256SUMS, SHA256SUMS.asc).
# Every file is checked against SIGNED-OK before anything is sent, and a
# tree signed with a test key is refused for the obpkg bucket.
#
# Credentials (never on a command line, never printed): files of mode 0600
# owned by the caller, named by
#   OB_R2_ACCESS_KEY_ID_FILE      S3 access key id of the publish token
#   OB_R2_SECRET_ACCESS_KEY_FILE  S3 secret access key
#   OB_R2_ENDPOINT_FILE           https://<account id>.r2.cloudflarestorage.com
#                                 (or the URL itself in OB_R2_ENDPOINT)
# OB_R2_BUCKET defaults to obpkg. The AWS CLI configuration is written to a
# tmpfs and shredded on exit.
#
# Order: RPMs and repodata blobs first (OB_UPLOAD_JOBS at a time, default
# 4), then, once all of them are in the bucket, repomd.xml and repomd.xml.asc
# of each repository, so a client never sees metadata that points at missing
# files. Cache-Control: repomd.xml and its signature public, max-age=60; RPMs
# and repodata blobs (content-addressed names) public, max-age=2592000,
# immutable. A published RPM is never replaced: one listing of each
# repository directory gives the ETag (the MD5 of a single-part upload) and
# size of every published object, and an existing object with the same key
# and other content stops the upload before anything is sent. A new object
# is checked once more with a HEAD right before its upload. Objects carry
# their SHA-256 as metadata (x-amz-meta-sha256).
# APT: .deb files and the by-hash indexes, then Packages* and the
# per-architecture Release, then Release, Release.gpg and InRelease last.
# .deb files and by-hash objects are immutable (never replaced, max-age
# 30 days); the other files under dists/ are metadata (max-age=60).
#
# Images (repo: iso): a published release directory is never changed.
# Before an upload to the obpkg bucket the release is verified with the
# release key and the releases subkey (verify-iso.sh), and each image's
# provenance file must name the repomd.xml files https://obpkg.org serves
# now (the packages first, then the image). Every object of an image
# release is created only if it does not exist (If-None-Match: *).
# An image goes in one PUT: an ISO must stay under the single PUT limit
# (about 5 GiB).
# The images go first (Cache-Control public, max-age=2592000, immutable),
# then SHA256SUMS.asc and SHA256SUMS last (max-age=60), so the sums are
# never served before what they list. Any file of the release already in
# the bucket with other content stops the upload before anything is sent;
# identical files are skipped, so an interrupted upload can be run again.
#
# RPM repository metadata expires (sign.sh, OB_METADATA_VALID_DAYS): a tree
# whose "metadata expires:" line in SIGNED-OK is missing, or leaves fewer
# than OB_METADATA_MIN_DAYS days (default 7), is refused; sign it again.
# A tree with a signature schedule (repomd.xml.schedule, sign.sh with the
# renewal key) uploads it with repomd.xml, as metadata (max-age=60).
# After an RPM repository is published to the obpkg bucket, its lines in
# obpkg/metadata-pins (OB_METADATA_PINS) are set to the new repomd.xml
# files: commit that change, metadata-renew.sh renews only pinned files.
# A renewal tree (renew-sign.sh, "repo: renewal" in SIGNED-OK) holds
# repomd.xml, repomd.xml.asc and repomd.xml.schedule of one or more
# repositories: only the schedules and then the signatures are uploaded,
# and only while the published repomd.xml is still the one in the tree.
#
# Later publishes must start from the whole published package set (the
# metadata built by sign.sh lists only the packages in its input).
source "$(dirname "$0")/../lib.sh"

dry=0
[[ "${1:-}" == --dry-run ]] && { dry=1; shift; }
tree="${1:?usage: $0 [--dry-run] TREE_DIR}"
tree="$(cd "$tree" && pwd)" || die "no $tree"
: "${OB_R2_BUCKET:=obpkg}"
: "${OB_PUBLIC_URL:=https://obpkg.org}"
: "${OB_UPLOAD_JOBS:=4}"
[[ "$OB_UPLOAD_JOBS" =~ ^[1-9][0-9]?$ ]] || die "OB_UPLOAD_JOBS must be 1 to 99"

# 1. The tree is exactly what sign.sh verified.
[[ -f "$tree/SIGNED-OK" ]] || die "$tree/SIGNED-OK missing: sign and verify with scripts/release/sign.sh first"
mode="$(awk '/^mode: / {print $2}' "$tree/SIGNED-OK")"
if [[ ( "$mode" == test-key || "$mode" == test-run ) && "$OB_R2_BUCKET" == obpkg ]]; then
  die "this tree was signed with a throwaway test key; it never goes to the obpkg bucket"
fi
repo="$(awk '/^repo: / {print $2}' "$tree/SIGNED-OK")"
repo="${repo:-basalt}"
case "$repo" in basalt | basalt-tools | basalt-testing | basalt-nonfree | basalt-nonfree-testing | apt | iso | renewal) ;; *) die "unknown repository \"$repo\" in SIGNED-OK" ;; esac
if [[ "$repo" != apt && "$repo" != iso ]]; then
  : "${OB_METADATA_MIN_DAYS:=7}"
  [[ "$OB_METADATA_MIN_DAYS" =~ ^[0-9]{1,2}$ ]] || die "OB_METADATA_MIN_DAYS must be 0 to 99"
  expires="$(sed -n 's/^metadata expires: .* (\([0-9]*\))$/\1/p' "$tree/SIGNED-OK")"
  [[ "$expires" =~ ^[0-9]+$ ]] || die "SIGNED-OK says nothing about when the metadata expires: sign the tree again with this sign.sh"
  left=$(( (expires - $(date +%s)) / 86400 ))
  (( expires - $(date +%s) >= OB_METADATA_MIN_DAYS * 86400 )) ||
    die "the metadata of this tree expires in $left day(s) (under $OB_METADATA_MIN_DAYS): sign it again"
  log "metadata valid until $(date -u -d "@$expires" +%Y-%m-%dT%H:%M:%SZ) ($left days)"
fi
if [[ "$repo" == renewal ]]; then
  # Every file of the tree, under one or more repositories.
  listed="$(grep -E '^[0-9a-f]{64}  [a-z-]+/' "$tree/SIGNED-OK")"
  (cd "$tree" && sha256sum -c --quiet <<<"$listed") || die "the tree changed after it was verified"
  [[ "$(awk '{print $2}' <<<"$listed" | sort)" == "$(cd "$tree" && find . -mindepth 2 -type f -printf '%P\n' | sort)" ]] ||
    die "files in $tree and SIGNED-OK differ"
  awk '{print $2}' <<<"$listed" | grep -qvE '^(basalt|basalt-tools|basalt-testing|basalt-nonfree|basalt-nonfree-testing)/[0-9]+/(x86_64|aarch64|source)/repodata/repomd\.xml(\.asc|\.schedule)?$' &&
    die "a renewal tree holds only repomd.xml, repomd.xml.asc and repomd.xml.schedule"
else
listed="$(grep -E "^[0-9a-f]{64}  $repo/" "$tree/SIGNED-OK")"
(cd "$tree" && sha256sum -c --quiet <<<"$listed") || die "the tree changed after it was verified"
[[ "$(awk '{print $2}' <<<"$listed" | sort)" == "$(cd "$tree" && find "$repo" -type f | sort)" ]] ||
  die "files in $tree/$repo and SIGNED-OK differ"
fi

# 2. Upload plan.
if [[ "$repo" == iso ]]; then
  # One release directory: iso/testing/<version>/ or iso/<version>/.
  rel="$(awk '/^path: / {print $2}' "$tree/SIGNED-OK")"
  [[ "$rel" =~ ^iso/(testing/)?[0-9]+\.[0-9]+(-(alpha|beta|rc)\.[1-9][0-9]*)?$ ]] || die "SIGNED-OK names no release directory (path: iso/...)"
  [[ "$(cd "$tree" && find iso -type f -printf '%h\n' | sort -u)" == "$rel" ]] || die "files outside $rel in $tree/iso"
  for f in SHA256SUMS SHA256SUMS.asc; do [[ -f "$tree/$rel/$f" ]] || die "$rel/$f missing"; done
  repos=("$rel")
  plan=()
  mapfile -t plan < <(cd "$tree" && find "$rel" -maxdepth 1 -type f -name '*.iso' | LC_ALL=C sort)
  [[ ${#plan[@]} -gt 0 ]] || die "no images in $tree/$rel"
  images=("${plan[@]}")
  for k in "${images[@]}"; do
    [[ -f "$tree/${k%.iso}.provenance" ]] || die "${k%.iso}.provenance missing: sign the images with scripts/release/sign-iso.sh"
    plan+=("${k%.iso}.provenance")
  done
  plan+=("$rel/SHA256SUMS.asc" "$rel/SHA256SUMS")
  [[ ${#plan[@]} -eq $(cd "$tree" && find iso -type f | wc -l) ]] || die "unexpected files in $tree/$rel"
elif [[ "$repo" == renewal ]]; then
  mapfile -t repos < <(cd "$tree" && find . -mindepth 2 -type f -path '*/repodata/repomd.xml' -printf '%h\n' | sed 's|^\./||; s|/repodata$||' | sort)
  [[ ${#repos[@]} -gt 0 ]] || die "no repositories in $tree"
  plan=()
  for r in "${repos[@]}"; do [[ -f "$tree/$r/repodata/repomd.xml.schedule" ]] && plan+=("$r/repodata/repomd.xml.schedule"); done
  for r in "${repos[@]}"; do plan+=("$r/repodata/repomd.xml.asc"); done
elif [[ "$repo" == apt ]]; then
  # Suites in this tree (sign-apt.sh signs one suite per run).
  mapfile -t repos < <(cd "$tree" && find apt/dists -mindepth 2 -maxdepth 2 -name InRelease -printf '%h\n' | sort)
  [[ ${#repos[@]} -gt 0 ]] || die "no suites in $tree/apt/dists"
  plan=()
  mapfile -t -O 0 plan < <(cd "$tree" && find apt/pool -type f -name '*.deb' | LC_ALL=C sort)
  mapfile -t -O "${#plan[@]}" plan < <(cd "$tree" && find apt/dists -type f -path '*/by-hash/*' | LC_ALL=C sort)
  mapfile -t -O "${#plan[@]}" plan < <(cd "$tree" && find apt/dists -mindepth 3 -type f ! -path '*/by-hash/*' | LC_ALL=C sort)
  for r in "${repos[@]}"; do plan+=("$r/Release" "$r/Release.gpg" "$r/InRelease"); done
  [[ ${#plan[@]} -eq $(cd "$tree" && find apt -type f | wc -l) ]] || die "unexpected files in $tree/apt"
else
mapfile -t repos < <(cd "$tree" && find "$repo" -type f -path '*/repodata/repomd.xml' -printf '%h\n' | xargs -n1 dirname | sort)
[[ ${#repos[@]} -gt 0 ]] || die "no repositories in $tree"
plan=()
for r in "${repos[@]}"; do [[ "$r" == */source ]] && mapfile -t -O "${#plan[@]}" plan < <(cd "$tree" && find "$r" -maxdepth 1 -name '*.rpm' | sort); done
for r in "${repos[@]}"; do [[ "$r" != */source ]] && mapfile -t -O "${#plan[@]}" plan < <(cd "$tree" && find "$r" -maxdepth 1 -name '*.rpm' | sort); done
for r in "${repos[@]}"; do
  mapfile -t -O "${#plan[@]}" plan < <(cd "$tree" && find "$r/repodata" -type f ! -name 'repomd.xml*' | sort)
done
for r in "${repos[@]}"; do
  [[ -f "$tree/$r/repodata/repomd.xml.schedule" ]] && plan+=("$r/repodata/repomd.xml.schedule")
  plan+=("$r/repodata/repomd.xml" "$r/repodata/repomd.xml.asc")
done
fi

content_type() {
  case "$1" in
    iso/*.provenance) echo "text/plain; charset=utf-8" ;;
    *.rpm) echo application/x-rpm ;;
    *.iso) echo application/x-iso9660-image ;;
    iso/*/SHA256SUMS) echo "text/plain; charset=utf-8" ;;
    *.deb) echo application/vnd.debian.binary-package ;;
    */by-hash/SHA256/*) echo application/octet-stream ;;
    */InRelease | */Release | */Packages) echo "text/plain; charset=utf-8" ;;
    */Release.gpg) echo application/pgp-signature ;;
    *.xml) echo application/xml ;;
    *.asc) echo application/pgp-signature ;;
    *.gz) echo application/gzip ;;
    *.zst) echo application/zstd ;;
    *.xz) echo application/x-xz ;;
    *.bz2) echo application/x-bzip2 ;;
    *.sqlite) echo application/vnd.sqlite3 ;;
    *) echo application/octet-stream ;;
  esac
}
# Mutable metadata: replaced on every publish.
is_metadata() {
  case "$1" in
    */repomd.xml | */repomd.xml.asc | */repomd.xml.schedule) return 0 ;;
    apt/dists/*/by-hash/*) return 1 ;;
    apt/dists/*) return 0 ;;
    *) return 1 ;;
  esac
}
cache_control() {
  case "$1" in
    iso/*/SHA256SUMS | iso/*/SHA256SUMS.asc | iso/*.provenance) echo "public, max-age=60" ;;
    */by-hash/*) echo "public, max-age=2592000, immutable" ;;
    */repomd.xml | */repomd.xml.asc | */repomd.xml.schedule | apt/dists/*) echo "public, max-age=60" ;;
    *) echo "public, max-age=2592000, immutable" ;;
  esac
}

# 2b. Images: before anything goes to the obpkg bucket (or with
# OB_ISO_PUBLISH_CHECKS=1, for tests against another bucket), check the
# release as a person would (verify-iso.sh: SHA256SUMS signed by the
# releases subkey of the release key, every image listed) instead of
# trusting the mode: line of SIGNED-OK, and check that obpkg.org serves
# exactly the repomd.xml of every repository each image was built from
# (its provenance file): an image is published after its packages, never
# before, and never with packages other than the published ones.
RELEASES_SUBKEY=2F99675812FB851DCF037753FF36A935DF30DC8F
RELEASE_PRIMARY=3601734842BD4E482D19DE4AE4EED5ECA395B302
if [[ "$repo" == iso ]] && [[ "$OB_R2_BUCKET" == obpkg || "${OB_ISO_PUBLISH_CHECKS:-0}" == 1 ]]; then
  if [[ "$OB_R2_BUCKET" == obpkg ]]; then
    for var in OB_ISO_RELEASE_PUBKEY OB_ISO_SIGNING_SUBKEY OB_ISO_RELEASE_PRIMARY; do
      [[ -z "${!var:-}" ]] || die "$var is for tests against another bucket; the obpkg bucket is checked with the release key only"
    done
    [[ "$OB_PUBLIC_URL" == https://obpkg.org ]] || die "the obpkg bucket is checked against https://obpkg.org, not $OB_PUBLIC_URL"
  fi
  OB_RELEASE_PUBKEY="${OB_ISO_RELEASE_PUBKEY:-$REPO_ROOT/packages/basalt-release/RPM-GPG-KEY-basalt}" \
    OB_ISO_SIGNING_SUBKEY="${OB_ISO_SIGNING_SUBKEY:-$RELEASES_SUBKEY}" OB_RELEASE_PRIMARY="${OB_ISO_RELEASE_PRIMARY:-$RELEASE_PRIMARY}" \
    "$REPO_ROOT/scripts/release/verify-iso.sh" "$tree/$rel" ||
    die "$rel does not verify with the release key and the releases subkey; nothing was sent"
  url_proto='=https'
  [[ "$OB_R2_BUCKET" != obpkg && "$OB_PUBLIC_URL" == http://* ]] && url_proto='=http,https'
  for k in "${images[@]}"; do
    p="$tree/${k%.iso}.provenance"
    [[ "$(awk '$1 == "image-sha256:" {print $2}' "$p")" == "$(sha256sum "$tree/$k" | cut -d' ' -f1)" ]] ||
      die "${k%.iso}.provenance does not match $k"
    src="$(awk '$1 == "source:" {print $2}' "$p")"
    [[ "$src" == obpkg || "$src" == staging ]] || die "$k was built from a ${src:-unknown} repository; it is never published"
    n=0
    while read -r _ path sum; do
      [[ "$path" =~ ^[a-z-]+/[0-9]+/[a-z0-9_]+/repodata/repomd\.xml$ ]] || die "${k%.iso}.provenance: unexpected repository $path"
      got="$(curl -fsSL --proto "$url_proto" --max-time 60 --retry 3 --retry-delay 2 -H 'Cache-Control: no-cache' "$OB_PUBLIC_URL/$path?v=$(date +%s)" | sha256sum | cut -d' ' -f1)" ||
        die "cannot fetch $OB_PUBLIC_URL/$path to compare it with the provenance of $k"
      [[ "$got" == "$sum" ]] ||
        die "$k was built from another ${path%/repodata/repomd.xml} than $OB_PUBLIC_URL serves (repomd.xml $sum, published $got): publish its packages first (docs/publishing.md, Order of a release), or rebuild the image with LIVE_SOURCE=obpkg; nothing was sent"
      n=$((n + 1))
    done < <(grep '^repomd: ' "$p")
    [[ $n -gt 0 ]] || die "${k%.iso}.provenance names no repository"
    log "$k: built from the repositories $OB_PUBLIC_URL serves ($n repomd.xml, source $src)"
  done
fi

if [[ $dry == 1 ]]; then
  log "dry run: ${#plan[@]} objects to s3://$OB_R2_BUCKET/ (signed: $mode)"
  for k in "${plan[@]}"; do printf '  %-90s %-26s %s\n' "$k" "$(content_type "$k")" "$(cache_control "$k")"; done
  exit 0
fi

# 3. Credentials into a tmpfs AWS configuration.
for var in OB_R2_ACCESS_KEY_ID_FILE OB_R2_SECRET_ACCESS_KEY_FILE; do
  f="${!var:-}"
  [[ -n "$f" ]] || die "set $var"
  [[ -f "$f" && ! -L "$f" ]] || die "$var: $f is not a regular file"
  [[ "$(stat -c '%a %u' "$f")" == "600 $(id -u)" ]] || die "$var: $f must be mode 0600 and owned by $(id -un)"
done
endpoint="${OB_R2_ENDPOINT:-}"
[[ -z "$endpoint" && -n "${OB_R2_ENDPOINT_FILE:-}" ]] && endpoint="$(tr -d '[:space:]' <"$OB_R2_ENDPOINT_FILE")"
[[ "$endpoint" =~ ^https?://[A-Za-z0-9.:-]+/?$ ]] || die "set OB_R2_ENDPOINT or OB_R2_ENDPOINT_FILE (https://<account id>.r2.cloudflarestorage.com)"
command -v aws >/dev/null || die "aws (AWS CLI v2) not installed"

base="${XDG_RUNTIME_DIR:-/dev/shm}"
[[ "$(stat -f -c %T "$base")" == tmpfs ]] || base=/dev/shm
umask 077
cfg="$(mktemp -d "$base/basalt-upload.XXXXXX")"
trap 'find "$cfg" -type f -exec shred -u {} + 2>/dev/null; rm -rf "$cfg"' EXIT
{
  echo "[default]"
  printf 'aws_access_key_id = %s\n' "$(tr -d '[:space:]' <"$OB_R2_ACCESS_KEY_ID_FILE")"
  printf 'aws_secret_access_key = %s\n' "$(tr -d '[:space:]' <"$OB_R2_SECRET_ACCESS_KEY_FILE")"
} >"$cfg/credentials"
printf '[default]\nregion = auto\ns3 =\n  multipart_threshold = 5GB\n' >"$cfg/config"
export AWS_SHARED_CREDENTIALS_FILE="$cfg/credentials" AWS_CONFIG_FILE="$cfg/config" AWS_PROFILE=default
export AWS_REQUEST_CHECKSUM_CALCULATION=when_required AWS_RESPONSE_CHECKSUM_VALIDATION=when_required
export AWS_EC2_METADATA_DISABLED=true AWS_PAGER=""
s3api() { aws --endpoint-url "$endpoint" s3api "$@"; }

# 4. Immutable objects: refuse to replace a different RPM or blob; skip identical ones.
# One paged listing per repository directory gives the key, ETag and size of
# every published object (instead of one request per object). put-object is
# a single-part upload (multipart_threshold above), so the ETag of what this
# script published is the MD5 of the content; an object with another ETag form
# (multipart) is proved by its sha256 metadata or by downloading it.
log "listing published objects in $OB_R2_BUCKET"
if [[ "$repo" == apt ]]; then prefixes=(apt/); elif [[ "$repo" == iso ]]; then prefixes=("${repos[0]}/"); elif [[ "$repo" == renewal ]]; then
  prefixes=()
  for r in "${repos[@]}"; do prefixes+=("$r/repodata/"); done
else prefixes=(); for r in "${repos[@]}"; do prefixes+=("$r/"); done; fi
declare -A remote_etag=() remote_size=()
i=0
for p in "${prefixes[@]}"; do
  i=$((i + 1))
  # A failed listing must stop here: read as empty, it would let a different
  # object be overwritten.
  s3api list-objects-v2 --bucket "$OB_R2_BUCKET" --prefix "$p" \
    --query 'Contents[].[Key,ETag,Size]' --output text >"$cfg/list.$i" || die "cannot list s3://$OB_R2_BUCKET/$p"
  while IFS=$'\t' read -r key etag size; do
    [[ -z "$key" || "$key" == None ]] && continue
    remote_etag["$key"]="${etag//\"/}"
    remote_size["$key"]="$size"
  done <"$cfg/list.$i"
done
log "${#remote_etag[@]} objects published under ${prefixes[*]}"

dl="$(mktemp -d "${TMPDIR:-/tmp}/basalt-upload-check.XXXXXX")"
trap 'find "$cfg" -type f -exec shred -u {} + 2>/dev/null; rm -rf "$cfg" "$dl"' EXIT

# same_object KEY ETAG SIZE: 0 when the published object with this ETag and
# size has the content of the tree's file, 1 when it differs, dies when it
# cannot tell.
same_object() {
  local k="$1" etag="$2" size="$3" f="$tree/$1" sha meta tmpf
  [[ "$size" == "$(stat -c %s "$f")" ]] || return 1
  if [[ "$etag" =~ ^[0-9a-f]{32}$ ]]; then
    [[ "$etag" == "$(md5sum "$f" | cut -d' ' -f1)" ]]
    return
  fi
  sha="$(sha256sum "$f" | cut -d' ' -f1)"
  meta="$(s3api head-object --bucket "$OB_R2_BUCKET" --key "$k" --query 'Metadata.sha256' --output text)" ||
    die "cannot read the metadata of $k"
  if [[ "$meta" =~ ^[0-9a-f]{64}$ ]]; then
    [[ "$meta" == "$sha" ]]
    return
  fi
  tmpf="$(mktemp "$dl/obj.XXXXXX")"
  s3api get-object --bucket "$OB_R2_BUCKET" --key "$k" "$tmpf" >/dev/null || die "cannot download $k to compare it"
  [[ "$(sha256sum "$tmpf" | cut -d' ' -f1)" == "$sha" ]] && { rm -f "$tmpf"; return 0; }
  rm -f "$tmpf"
  return 1
}

# A renewal signs the published repomd.xml again: it must still be the one
# renew-sign.sh signed, or the new signature would not match it.
if [[ "$repo" == renewal ]]; then
  for r in "${repos[@]}"; do
    k="$r/repodata/repomd.xml"
    [[ -n "${remote_etag[$k]+x}" ]] || die "$k is not published; a renewal only signs published metadata again"
    same_object "$k" "${remote_etag[$k]}" "${remote_size[$k]}" ||
      die "$k changed since renew-sign.sh read it (a publish in between?); sign again"
  done
fi

immutable=() metadata=() last=()
for k in "${plan[@]}"; do
  if [[ "$repo" == iso && "$k" == */SHA256SUMS* ]]; then
    # Never replaced either, but sent after the images (new_object below).
    if [[ -n "${remote_etag[$k]+x}" ]]; then
      same_object "$k" "${remote_etag[$k]}" "${remote_size[$k]}" ||
        die "$k is already published with different content; a published release is never changed (if an upload of this same OUT_DIR was interrupted, run it again with the same OUT_DIR)"
      log "already published, identical: $k"
    else
      last+=("$k")
    fi
  elif is_metadata "$k"; then
    metadata+=("$k")
  elif [[ -n "${remote_etag[$k]+x}" ]]; then
    if same_object "$k" "${remote_etag[$k]}" "${remote_size[$k]}"; then
      log "already published, identical: $k"
    else
      die "$k is already published with different content; a published file is never replaced$([[ "$repo" == iso ]] && echo " (if an upload of this same OUT_DIR was interrupted, run it again with the same OUT_DIR)")"
    fi
  else
    immutable+=("$k")
  fi
done

# put_object KEY: one single-part upload, checked by the server against
# Content-MD5, with the SHA-256 of the content as object metadata.
put_object() {
  local k="$1" cond=()
  # Image releases are create only (If-None-Match: *): two uploads of the
  # same release cannot overwrite each other's objects.
  [[ "$repo" == iso ]] && cond=(--if-none-match '*')
  s3api put-object --bucket "$OB_R2_BUCKET" --key "$k" --body "$tree/$k" "${cond[@]}" \
    --content-type "$(content_type "$k")" --cache-control "$(cache_control "$k")" \
    --metadata "sha256=$(sha256sum "$tree/$k" | cut -d' ' -f1)" \
    --content-md5 "$(openssl dgst -md5 -binary "$tree/$k" | base64)" >/dev/null
}

# new_object KEY: upload an object the listing did not show. A HEAD first
# covers an object published since the listing (or missing from it): that one
# is compared like a listed one and never replaced.
new_object() {
  local k="$1" head err etag size ef="$cfg/err.$BASHPID"
  if head="$(s3api head-object --bucket "$OB_R2_BUCKET" --key "$k" --query '[ETag,ContentLength]' --output text 2>"$ef")"; then
    read -r etag size <<<"${head//\"/}"
    if same_object "$k" "$etag" "$size"; then
      log "already published, identical: $k"
      return 0
    fi
    printf 'error: %s is already published with different content; a published file is never replaced%s\n' "$k" \
      "$([[ "$repo" == iso ]] && echo " (if an upload of this same OUT_DIR was interrupted, run it again with the same OUT_DIR)")" >&2
    return 1
  fi
  err="$(cat "$ef")"
  [[ "$err" == *"(404)"* || "$err" == *"Not Found"* ]] || { printf 'error: cannot check %s: %s\n' "$k" "$err" >&2; return 1; }
  if ! put_object "$k" 2>"$ef"; then
    err="$(cat "$ef")"
    if [[ "$err" == *PreconditionFailed* || "$err" == *"(412)"* ]]; then
      # Another upload created it between the HEAD and this PUT: never replaced.
      printf 'error: %s was created by another upload meanwhile; nothing replaced. Run the upload again with the same OUT_DIR: identical files are skipped\n' "$k" >&2
      return 1
    fi
    printf 'error: upload of %s failed: %s\n' "$k" "$err" >&2
    return 1
  fi
  log "uploaded $k"
}

# 5. Upload: new RPMs and blobs in parallel (at most OB_UPLOAD_JOBS at once),
# then, once every one of them is in the bucket, the metadata in order.
log "uploading ${#immutable[@]} new objects (${OB_UPLOAD_JOBS} at a time), then ${#metadata[@]} metadata files"
failed=0 running=0
for k in "${immutable[@]}"; do
  if ((running >= OB_UPLOAD_JOBS)); then
    wait -n || failed=1
    running=$((running - 1))
  fi
  [[ $failed == 0 ]] || break
  new_object "$k" &
  running=$((running + 1))
done
while ((running > 0)); do
  wait -n || failed=1
  running=$((running - 1))
done
[[ $failed == 0 ]] || die "an upload failed; no metadata was published"
for k in "${last[@]}"; do
  new_object "$k" || die "upload of $k failed; the release is incomplete, run the upload again"
done
n=0
for k in "${metadata[@]}"; do
  put_object "$k" || die "upload of $k failed"
  n=$((n + 1))
  log "[$n/${#metadata[@]}] $k"
done
todo=("${immutable[@]}" "${last[@]}" "${metadata[@]}")

# 6. Public check: the metadata served by obpkg.org is the one just signed.
if [[ "$OB_R2_BUCKET" == obpkg && "$repo" == iso ]]; then
  for f in SHA256SUMS SHA256SUMS.asc; do
    got="$(curl -fsSL --proto '=https' -H 'Cache-Control: no-cache' "$OB_PUBLIC_URL/${repos[0]}/$f?v=$(date +%s)" | sha256sum | cut -d' ' -f1)"
    [[ "$got" == "$(sha256sum "$tree/${repos[0]}/$f" | cut -d' ' -f1)" ]] &&
      log "public: $OB_PUBLIC_URL/${repos[0]}/$f matches" ||
      log "WARNING: $OB_PUBLIC_URL/${repos[0]}/$f does not match yet (edge cache, up to 60 s)"
  done
elif [[ "$OB_R2_BUCKET" == obpkg && "$repo" == apt ]]; then
  for r in "${repos[@]}"; do
    for f in InRelease Release; do
      got="$(curl -fsSL --proto '=https' -H 'Cache-Control: no-cache' "$OB_PUBLIC_URL/$r/$f?v=$(date +%s)" | sha256sum | cut -d' ' -f1)"
      [[ "$got" == "$(sha256sum "$tree/$r/$f" | cut -d' ' -f1)" ]] &&
        log "public: $OB_PUBLIC_URL/$r/$f matches" ||
        log "WARNING: $OB_PUBLIC_URL/$r/$f does not match yet (edge cache, up to 60 s)"
    done
  done
elif [[ "$OB_R2_BUCKET" == obpkg ]]; then
  for r in "${repos[@]}"; do
    for f in repomd.xml repomd.xml.asc; do
      [[ -f "$tree/$r/repodata/$f" ]] || continue
      got="$(curl -fsSL --proto '=https' -H 'Cache-Control: no-cache' "$OB_PUBLIC_URL/$r/repodata/$f?v=$(date +%s)" | sha256sum | cut -d' ' -f1)"
      [[ "$got" == "$(sha256sum "$tree/$r/repodata/$f" | cut -d' ' -f1)" ]] &&
        log "public: $OB_PUBLIC_URL/$r/repodata/$f matches" ||
        log "WARNING: $OB_PUBLIC_URL/$r/repodata/$f does not match yet (edge cache, up to 60 s)"
    done
  done
fi
# 7. Pins: the repomd.xml files metadata-renew.sh may renew from now on.
if [[ "$repo" != apt && "$repo" != iso && "$repo" != renewal ]] && [[ "$OB_R2_BUCKET" == obpkg || -n "${OB_METADATA_PINS:-}" ]]; then
  # shellcheck source=scripts/release/pins.sh
  source "$(dirname "$0")/pins.sh"
  pins="${OB_METADATA_PINS:-$REPO_ROOT/obpkg/metadata-pins}"
  new_pins="$(mktemp)"
  if [[ -f "$pins" ]]; then
    while IFS= read -r line || [[ -n "$line" ]]; do
      pin_parse "$line" || continue
      # Only the repomd.xml files of this tree change; a subdirectory the
      # tree does not have (a publish without source RPMs) keeps its pin.
      if printf '%s\n' "${repos[@]}" | sed 's|$|/repodata/repomd.xml|' | grep -qxF "$pin_path"; then
        continue
      fi
      [[ "$pin_path" == "$repo/"* ]] &&
        log "WARNING: $pin_path stays pinned: this tree does not publish it, so the older one stays in the bucket and is renewed from its own schedule if it has one"
      printf '%s %s %s\n' "$pin_sum" "$pin_path" "$pin_rev" >>"$new_pins"
    done <"$pins"
  fi
  for r in "${repos[@]}"; do
    printf '%s %s %s\n' "$(sha256sum "$tree/$r/repodata/repomd.xml" | cut -d' ' -f1)" "$r/repodata/repomd.xml" \
      "$(repomd_revision "$tree/$r/repodata/repomd.xml")" >>"$new_pins"
  done
  pins_write "$pins" <"$new_pins"
  rm -f "$new_pins"
  log "updated $pins for $repo: commit it, the renewal workflow renews only pinned metadata"
fi
if [[ "$repo" == renewal ]]; then
  log "published ${#todo[@]} objects to $OB_R2_BUCKET (renewed: ${repos[*]})"
else
  log "published ${#todo[@]} objects to $OB_R2_BUCKET ($OB_PUBLIC_URL/$repo/)"
fi
