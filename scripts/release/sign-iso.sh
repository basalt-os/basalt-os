#!/usr/bin/env bash
# Release signer: write SHA256SUMS for the installation images of one
# release and sign it with the releases subkey of the OpenBasalt release
# key, laid out as scripts/release/upload.sh publishes it to
# https://obpkg.org (docs/versioning.md, Where to find them).
#
#   scripts/release/sign-iso.sh --op       IN_DIR OUT_DIR   key from 1Password (op), the real run
#   scripts/release/sign-iso.sh --key-file IN_DIR OUT_DIR   key from files (OB_SIGNING_KEY_FILE, OB_SIGNING_PASSPHRASE_FILE)
#   scripts/release/sign-iso.sh --test-key IN_DIR OUT_DIR   throwaway key made here (dry run, never published)
#
# IN_DIR is the output directory of the image build ($BUILD_DIR/live of
# packages/basalt-installer/live/build-live.sh). Every image in it named
# basalt-os-<version>-<edition>-<arch>.iso with a release version
# (44.0-alpha.1, 44.0-rc.2, 44.0) is taken; all must have the same
# version. A development image (44.0-dev.<date>) is refused, and so is a
# test variant with a name suffix (-lab, -testkey) except with --test-key.
# When IN_DIR has the build's SHA256SUMS, each image must match it.
#
# OUT_DIR gets the tree as it appears under https://obpkg.org/:
#   iso/testing/<version>/   alpha, beta and release candidate images
#   iso/<version>/           an official release
# with the images (hard links when IN_DIR is on the same file system),
# their provenance files (<image>.provenance, from build-live.sh; each must
# match its image and name the signed repositories it was built from),
# SHA256SUMS over them and SHA256SUMS.asc, a detached ASCII armored
# signature made with exactly the releases subkey (OB_ISO_SIGNING_SUBKEY,
# 2F99675812FB851DCF037753FF36A935DF30DC8F, forced with gpg's "!" suffix).
# The signature does not expire: the sums of a published image stay
# checkable for as long as the release key is valid.
#
# Key material, as in sign.sh:
# - --op reads from 1Password the ASCII armored export of the subkeys
#   (made with --export-secret-subkeys; it must hold the secret releases
#   subkey): OB_OP_KEY_REF, an op:// reference, or OB_OP_KEY_DOCUMENT, a
#   document item in vault OB_OP_VAULT (default OpenBasalt); and its
#   passphrase, OB_OP_PASSPHRASE_REF (op:// reference). Both go with
#   --out-file into a 0700 directory on a tmpfs.
# - --key-file takes the same two files, which must be 0600, owned by the
#   caller and on a tmpfs. They are shredded when this script exits.
# - The keyring exists only in a tmpfs inside a container started with
#   --network none (SIGN_PODMAN, default podman). The export must not hold
#   the secret primary key (only its stub), and it must hold the secret
#   releases subkey: an export of another subkey (the packages subkey, for
#   example) is refused before anything is signed.
# - Nothing secret is passed on a command line or printed.
#
# Verification uses only the public key (OB_RELEASE_PUBKEY, default
# packages/basalt-release/RPM-GPG-KEY-basalt, which must equal
# https://obpkg.org/keys/openbasalt-release-key.asc and carry the releases
# subkey), in a second container that never sees secret material: gpg
# --verify must report a good signature by the releases subkey, and every
# image must match SHA256SUMS. On success OUT_DIR/SIGNED-OK lists every
# file with its checksum ("repo: iso"); upload.sh requires it.
#
# Tests only: OB_ISO_TEST_RUN=1 allows SIGN_PODMAN=none (gpg runs on this
# host, in a tmpfs keyring) and another OB_ISO_SIGNING_SUBKEY, and checks
# the public key without fetching it; SIGNED-OK then says "mode:
# test-run", which upload.sh refuses for the obpkg bucket like a test key.
source "$(dirname "$0")/../lib.sh"

RELEASES_SUBKEY=2F99675812FB851DCF037753FF36A935DF30DC8F
: "${OB_ISO_SIGNING_SUBKEY:=$RELEASES_SUBKEY}"
: "${OB_RELEASE_PUBKEY:=$REPO_ROOT/packages/basalt-release/RPM-GPG-KEY-basalt}"
: "${OB_PUBKEY_URL:=https://obpkg.org/keys/openbasalt-release-key.asc}"
: "${OP_ACCOUNT:=my.1password.com}"
: "${OB_OP_VAULT:=OpenBasalt}"
: "${SIGN_PODMAN:=podman}"
: "${OB_ISO_TEST_RUN:=0}"
# The same signer image as sign.sh (its tag carries a digest of this list).
SIGNER_PKGS="rpm-sign createrepo_c gnupg2 coreutils appstream-compose python3 cpio"
SIGNER_IMAGE="localhost/basalt-signer:$FEDORA_RELEASE-$(printf '%s' "$SIGNER_PKGS" | sha256sum | cut -c1-8)"
export OP_ACCOUNT

mode="${1:-}"
case "$mode" in --op | --key-file | --test-key) shift ;; *) sed -n '2,57p' "$0"; exit 2 ;; esac
in="${1:?IN_DIR}"
out="${2:?OUT_DIR}"
in="$(cd "$in" && pwd)" || die "no $in"
[[ "$OB_ISO_TEST_RUN" == 0 || "$OB_ISO_TEST_RUN" == 1 ]] || die "OB_ISO_TEST_RUN must be 0 or 1"
if [[ "$OB_ISO_TEST_RUN" == 0 ]]; then
  [[ "$SIGN_PODMAN" != none ]] || die "SIGN_PODMAN=none is for the tests only (OB_ISO_TEST_RUN=1)"
  [[ "$mode" == --test-key || "${OB_ISO_SIGNING_SUBKEY^^}" == "$RELEASES_SUBKEY" ]] ||
    die "OB_ISO_SIGNING_SUBKEY must be the releases subkey $RELEASES_SUBKEY: image checksums are signed with no other key"
fi
fpr="${OB_ISO_SIGNING_SUBKEY^^}"
[[ "$mode" == --test-key || "$fpr" =~ ^[0-9A-F]{40}$ ]] || die "OB_ISO_SIGNING_SUBKEY must be a fingerprint"
for c in gpg sha256sum shred; do command -v "$c" >/dev/null || die "$c not installed"; done

# 1. The images: release names only, one version.
release_re="^basalt-os-([0-9]+\.[0-9]+(-(alpha|beta|rc)\.[1-9][0-9]*)?)-(server|desktop)-$ARCH(-[a-z0-9]+)?\.iso$"
images=() version=""
while IFS= read -r f; do
  [[ "$f" =~ $release_re ]] || die "$f: not a release image name (basalt-os-<version>-<edition>-$ARCH.iso; development builds are never published)"
  [[ -z "${BASH_REMATCH[5]}" || "$mode" == --test-key ]] ||
    die "$f: a test variant (name suffix ${BASH_REMATCH[5]}) is never published; build the image without LIVE_NAME"
  [[ -z "$version" || "$version" == "${BASH_REMATCH[1]}" ]] ||
    die "images of more than one version in $in ($version, ${BASH_REMATCH[1]}): sign one release at a time"
  version="${BASH_REMATCH[1]}"
  images+=("$f")
done < <(find "$in" -maxdepth 1 -type f -name 'basalt-os-*.iso' -printf '%P\n' | LC_ALL=C sort)
[[ ${#images[@]} -gt 0 ]] || die "no images (basalt-os-*.iso) in $in"
if [[ -f "$in/SHA256SUMS" ]]; then
  for f in "${images[@]}"; do
    want="$(awk -v f="$f" '$2 == f || $2 == "*" f {print $1}' "$in/SHA256SUMS")"
    [[ -z "$want" ]] && continue
    [[ "$(sha256sum "$in/$f" | cut -d' ' -f1)" == "$want" ]] || die "$f does not match $in/SHA256SUMS"
  done
fi
# Provenance (build-live.sh writes <image>.provenance next to the image):
# it must describe this very image, built from signed trees. upload.sh
# checks its repomd.xml lines against obpkg.org before it publishes.
for f in "${images[@]}"; do
  p="$in/${f%.iso}.provenance"
  [[ -f "$p" ]] || die "${f%.iso}.provenance missing next to $f: build the image with packages/basalt-installer/live/build-live.sh"
  [[ "$(awk '$1 == "image:" {print $2}' "$p")" == "$f" ]] || die "${f%.iso}.provenance names another image"
  [[ "$(awk '$1 == "image-sha256:" {print $2}' "$p")" == "$(sha256sum "$in/$f" | cut -d' ' -f1)" ]] ||
    die "${f%.iso}.provenance does not match $f (rebuilt or changed after the build)"
  grep -qE '^repomd: [a-z-]+/[0-9]+/[a-z0-9_]+/repodata/repomd\.xml [0-9a-f]{64}$' "$p" ||
    die "${f%.iso}.provenance names no repository the image was built from"
  src="$(awk '$1 == "source:" {print $2}' "$p")"
  case "$src" in
    obpkg | staging) ;;
    *) [[ "$mode" == --test-key ]] || die "$f was built from a ${src:-unknown} repository; a published image comes from obpkg or a signed staging tree" ;;
  esac
  if [[ "$(awk '$1 == "staging-mode:" {print $2}' "$p")" == test-key && "$mode" != --test-key ]]; then
    die "$f was built from a staging tree signed with a throwaway test key; it is never published"
  fi
done
case "$version" in
  *-alpha.* | *-beta.* | *-rc.*) dest="iso/testing/$version" ;;
  *) dest="iso/$version" ;;
esac

# 2. Output tree.
[[ ! -e "$out" ]] || [[ -d "$out" && -z "$(ls -A "$out")" ]] || die "$out exists and is not empty; sign into a new directory"
mkdir -p "$out/$dest"
out="$(cd "$out" && pwd)"
for f in "${images[@]}"; do
  ln "$in/$f" "$out/$dest/$f" 2>/dev/null || cp -p "$in/$f" "$out/$dest/$f"
  cp -p "$in/${f%.iso}.provenance" "$out/$dest/${f%.iso}.provenance"
done
(cd "$out/$dest" && printf '%s\n' "${images[@]}" | xargs -d '\n' sha256sum >SHA256SUMS)
log "SHA256SUMS for ${#images[@]} image(s) of $version in $dest"

# 3. Secret work directory on a tmpfs, removed (files shredded) on exit.
base="${XDG_RUNTIME_DIR:-/dev/shm}"
[[ "$(stat -f -c %T "$base")" == tmpfs ]] || base=/dev/shm
[[ "$(stat -f -c %T "$base")" == tmpfs ]] || die "no tmpfs for the key material"
umask 077
secret="$(mktemp -d "$base/basalt-sign-iso.XXXXXX")"
work="$(mktemp -d "$base/basalt-sign-iso-work.XXXXXX")"
key_file="" pass_file=""
cleanup() {
  local f
  for f in "$secret"/* "$secret"/gnupg/* "$secret"/gnupg/*/* "$key_file" "$pass_file"; do
    [[ -n "$f" && -f "$f" ]] && shred -u "$f" 2>/dev/null
  done
  rm -rf "$secret" "$work"
}
trap cleanup EXIT
on_tmpfs() { [[ "$(stat -f -c %T "$1")" == tmpfs ]]; }
check_secret_file() {
  local f="$1"
  [[ -f "$f" && ! -L "$f" ]] || die "$f: not a regular file"
  on_tmpfs "$f" || die "$f: not on a tmpfs"
  [[ "$(stat -c '%a %u' "$f")" == "600 $(id -u)" ]] || die "$f: must be mode 0600 and owned by $(id -un)"
}

# signer SCRIPT [ENV=VALUE...]: run a bash script with SECRET (the key
# material, read only), WORK (SHA256SUMS in, SHA256SUMS.asc out) and
# GNUPGHOME (an empty tmpfs keyring): in a network-less container, or on
# this host for the tests (SIGN_PODMAN=none).
signer() {
  local script="$1" e envs=()
  shift
  if [[ "$SIGN_PODMAN" == none ]]; then
    local rc=0
    mkdir -m 700 "$secret/gnupg"
    env SECRET="$secret" WORK="$work" GNUPGHOME="$secret/gnupg" "$@" bash -euc "$script" || rc=$?
    gpgconf --homedir "$secret/gnupg" --kill all 2>/dev/null || true
    rm -rf "$secret/gnupg"
    return $rc
  fi
  for e in "$@"; do envs+=(-e "$e"); done
  $SIGN_PODMAN run --rm -i --network none --security-opt label=disable --tmpfs /gnupg:rw,mode=0700,size=32m \
    -v "$secret:/secret:ro" -v "$work:/work" -e SECRET=/secret -e WORK=/work -e GNUPGHOME=/gnupg "${envs[@]}" \
    "$SIGNER_IMAGE" bash -euc "$script"
}
if [[ "$SIGN_PODMAN" != none ]] && ! $SIGN_PODMAN image exists "$SIGNER_IMAGE"; then
  log "building $SIGNER_IMAGE"
  printf 'FROM %s\nRUN dnf -q -y install %s && dnf clean all\n' "$FEDORA_IMAGE" "$SIGNER_PKGS" |
    $SIGN_PODMAN build -q -t "$SIGNER_IMAGE" -f - >/dev/null 2>&1 || die "cannot build $SIGNER_IMAGE (packages: $SIGNER_PKGS)"
fi

# 4. The public key the signature is verified with (never a secret).
if [[ "$mode" != --test-key ]]; then
  if [[ "$OB_ISO_TEST_RUN" == 0 ]]; then
    curl -fsSL --proto '=https' -o "$work/published.asc" "$OB_PUBKEY_URL" || die "cannot fetch $OB_PUBKEY_URL"
    cmp -s "$work/published.asc" "$OB_RELEASE_PUBKEY" || die "$OB_RELEASE_PUBKEY differs from $OB_PUBKEY_URL"
    rm -f "$work/published.asc"
  fi
  chk="$(mktemp -d)"
  GNUPGHOME="$chk" gpg --batch --quiet --import "$OB_RELEASE_PUBKEY" 2>/dev/null || { rm -rf "$chk"; die "cannot import $OB_RELEASE_PUBKEY"; }
  GNUPGHOME="$chk" gpg --batch --with-colons --list-keys 2>/dev/null |
    awk -F: -v f="$fpr" '/^sub:/ {cap=$12} /^fpr:/ && $10 == f && cap ~ /s/ {ok=1} END {exit !ok}' ||
    { gpgconf --homedir "$chk" --kill all 2>/dev/null; rm -rf "$chk"; die "$OB_RELEASE_PUBKEY has no signing subkey $fpr"; }
  gpgconf --homedir "$chk" --kill all 2>/dev/null || true
  rm -rf "$chk"
  pubkey="$OB_RELEASE_PUBKEY"
fi

# 5. Key material into the tmpfs.
case "$mode" in
  --op)
    command -v op >/dev/null || die "op (1Password CLI) not installed"
    [[ "${OB_OP_PASSPHRASE_REF:-}" == op://* ]] || die "set OB_OP_PASSPHRASE_REF to an op:// reference"
    [[ "${OB_OP_KEY_REF:-}" == op://* || -n "${OB_OP_KEY_DOCUMENT:-}" ]] ||
      die "set OB_OP_KEY_REF (op:// reference) or OB_OP_KEY_DOCUMENT (document item in vault $OB_OP_VAULT)"
    log "reading the signing subkeys and their passphrase from 1Password ($OP_ACCOUNT); approve the request"
    if [[ "${OB_OP_KEY_REF:-}" == op://* ]]; then
      op read --no-newline --out-file "$secret/key.asc" "$OB_OP_KEY_REF" >/dev/null || die "op read of the key failed"
    else
      op document get "$OB_OP_KEY_DOCUMENT" --vault "$OB_OP_VAULT" --out-file "$secret/key.asc" >/dev/null ||
        die "op document get of the key failed"
    fi
    op read --no-newline --out-file "$secret/passphrase" "$OB_OP_PASSPHRASE_REF" >/dev/null || die "op read of the passphrase failed"
    chmod 600 "$secret/key.asc" "$secret/passphrase"
    ;;
  --key-file)
    key_file="${OB_SIGNING_KEY_FILE:?set OB_SIGNING_KEY_FILE}"
    pass_file="${OB_SIGNING_PASSPHRASE_FILE:?set OB_SIGNING_PASSPHRASE_FILE}"
    check_secret_file "$key_file"
    check_secret_file "$pass_file"
    cp "$key_file" "$secret/key.asc"
    cp "$pass_file" "$secret/passphrase"
    ;;
  --test-key)
    # Same shape as the release key: certify-only primary, a signing
    # subkey, export of the subkey only; the primary never leaves the run.
    log "generating a throwaway test key (dry run only)"
    head -c 24 /dev/urandom | base64 >"$secret/passphrase"
    signer '
      gpg --batch --pinentry-mode loopback --passphrase-file "$SECRET/passphrase" \
        --quick-generate-key "Basalt OS dry run (THROWAWAY, never published) <dry-run@invalid>" rsa3072 cert 1d >/dev/null 2>&1
      fpr=$(gpg --batch --with-colons --list-keys 2>/dev/null | awk -F: "/^fpr:/ {print \$10; exit}")
      gpg --batch --pinentry-mode loopback --passphrase-file "$SECRET/passphrase" \
        --quick-add-key "$fpr" rsa3072 sign 1d >/dev/null 2>&1
      sub=$(gpg --batch --with-colons --list-keys 2>/dev/null | awk -F: "/^fpr:/ {n++} n==2 && /^fpr:/ {print \$10; exit}")
      gpg --batch --pinentry-mode loopback --passphrase-file "$SECRET/passphrase" --armor \
        --export-secret-subkeys "$sub!" >"$WORK/key.asc" 2>/dev/null
      gpg --batch --armor --export "$fpr" >"$WORK/pub.asc" 2>/dev/null
      echo "$sub" >"$WORK/subkey"' || die "cannot make the test key"
    # The secret export moves into the secret directory; the public key and
    # the subkey's fingerprint stay with the work files.
    mv "$work/key.asc" "$secret/key.asc"
    fpr="$(cat "$work/subkey")"
    pubkey="$work/pub.asc"
    ;;
esac
grep -q 'BEGIN PGP PRIVATE KEY BLOCK' "$secret/key.asc" || die "the key material is not an armored secret key export"
[[ -s "$secret/passphrase" ]] || die "empty passphrase"

# 6. Sign SHA256SUMS with exactly the releases subkey.
cp "$out/$dest/SHA256SUMS" "$work/SHA256SUMS"
log "signing SHA256SUMS with subkey $fpr"
signer '
  gpg --batch --quiet --import "$SECRET/key.asc" 2>/dev/null || { echo "key import failed" >&2; exit 1; }
  # The primary secret key must be a stub (sec#), the subkey present (ssb).
  list=$(gpg --batch --with-colons --list-secret-keys)
  awk -F: "/^sec:/ && \$15 != \"#\" {bad=1} END {exit bad}" <<<"$list" ||
    { echo "the export contains the secret PRIMARY key; use the subkey export (--export-secret-subkeys)" >&2; exit 1; }
  awk -F: -v f="$FPR" "/^ssb:/ {s=\$15} /^fpr:/ && \$10 == f {found=1; ok=(s != \"#\")} END {exit !(found && ok)}" <<<"$list" ||
    { echo "secret subkey $FPR not in the export: this is not the key that signs image checksums" >&2; exit 1; }
  gpg --batch --pinentry-mode loopback --passphrase-file "$SECRET/passphrase" --local-user "$FPR!" \
    --detach-sign --armor -o "$WORK/SHA256SUMS.asc" "$WORK/SHA256SUMS"
  gpgconf --kill gpg-agent 2>/dev/null || true' FPR="$fpr" || die "signing failed; nothing to publish"
cp "$work/SHA256SUMS.asc" "$out/$dest/SHA256SUMS.asc"
if [[ "$mode" == --test-key ]]; then
  cp "$pubkey" "$out.test-pubkey.asc"
  pubkey="$out.test-pubkey.asc"
fi
cleanup
trap - EXIT
log "key material shredded"

# 7. Verify with the public key only (a fresh keyring that never saw a secret).
vhome="$(mktemp -d)"
trap 'gpgconf --homedir "$vhome" --kill all 2>/dev/null; rm -rf "$vhome"' EXIT
GNUPGHOME="$vhome" gpg --batch --quiet --import "$pubkey" 2>/dev/null || die "cannot import $pubkey"
st="$(GNUPGHOME="$vhome" gpg --batch --status-fd 1 --verify "$out/$dest/SHA256SUMS.asc" "$out/$dest/SHA256SUMS" 2>/dev/null || true)"
grep -q '^\[GNUPG:\] GOODSIG ' <<<"$st" && grep -q "^\[GNUPG:\] VALIDSIG $fpr " <<<"$st" ||
  die "SHA256SUMS.asc is not a good signature by $fpr; do not publish $out"
(cd "$out/$dest" && sha256sum -c --quiet SHA256SUMS) || die "the images do not match SHA256SUMS; do not publish $out"
test_mode="${mode#--}"
[[ "$OB_ISO_TEST_RUN" == 1 ]] && test_mode=test-run

# 8. Marker for upload.sh.
{
  echo "signed and verified $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "mode: $test_mode"
  echo "subkey: $fpr"
  echo "repo: iso"
  echo "path: $dest"
  echo "version: $version"
  (cd "$out" && find iso -type f | LC_ALL=C sort | xargs -d '\n' sha256sum)
} >"$out/SIGNED-OK"
log "signed: $out/$dest (${#images[@]} image(s), SHA256SUMS, SHA256SUMS.asc)"
log "next: scripts/release/verify-iso.sh $out/$dest, then scripts/release/upload.sh $out"
