# Key material of the release signer, shared by sign.sh and renew-sign.sh.
# Source it after scripts/lib.sh, do not execute it.
# shellcheck shell=bash
#
# signing_key_init     a 0700 directory on a tmpfs ($secret) for the key
#                      material, shredded and removed by signing_key_cleanup
#                      (set as the EXIT trap here; callers that set their own
#                      trap call it from there)
# signing_key_read M   puts the export of the packages signing subkey and its
#                      passphrase into $secret/key.asc and $secret/passphrase:
#                      M is --op (1Password: OB_OP_KEY_REF or
#                      OB_OP_KEY_DOCUMENT in vault OB_OP_VAULT, and
#                      OB_OP_PASSPHRASE_REF) or --key-file
#                      (OB_SIGNING_KEY_FILE, OB_SIGNING_PASSPHRASE_FILE: 0600
#                      files of the caller on a tmpfs, shredded on exit)
# signing_key_check    the material is an armored secret key export with a
#                      passphrase
# signing_key_test D   a throwaway key of the same shape instead (--test-key
#                      dry runs), valid D days: sets OB_SIGNING_SUBKEY, its
#                      public key is $secret/pub.asc
# signer_image         builds the signer image when it does not exist yet
# signer ARGS          podman run of a network-less container with a tmpfs
#                      keyring (/gnupg)
# Nothing secret is passed on a command line or printed.

: "${SIGN_PODMAN:=podman}"
# The signer image's tools; the tag carries a digest of this list, so a
# change to it builds a new image instead of reusing an older one.
SIGNER_PKGS="rpm-sign createrepo_c gnupg2 coreutils appstream-compose python3 cpio tar"
SIGNER_IMAGE="localhost/basalt-signer:$FEDORA_RELEASE-$(printf '%s' "$SIGNER_PKGS" | sha256sum | cut -c1-8)"

signer_image() {
  $SIGN_PODMAN image exists "$SIGNER_IMAGE" && return 0
  log "building $SIGNER_IMAGE"
  printf 'FROM %s\nRUN dnf -q -y install %s && dnf clean all\n' "$FEDORA_IMAGE" "$SIGNER_PKGS" |
    $SIGN_PODMAN build -q -t "$SIGNER_IMAGE" -f - >/dev/null 2>&1 || die "cannot build $SIGNER_IMAGE (packages: $SIGNER_PKGS)"
}

signer() {
  $SIGN_PODMAN run --rm -i --network none --security-opt label=disable --tmpfs /gnupg:rw,mode=0700,size=32m \
    -e GNUPGHOME=/gnupg "$@"
}

signing_key_test() {
  local days="${1:-1}"
  [[ "$days" =~ ^[1-9][0-9]*$ ]] || die "signing_key_test: days must be a number"
  # Same shape as the release key: certify-only primary, signing subkey,
  # export of the subkey only. Made in a network-less container; the
  # primary key never leaves it.
  log "generating a throwaway test key (dry run only)"
  head -c 24 /dev/urandom | base64 >"$secret/passphrase"
  signer -v "$secret:/secret" -e DAYS="$days" "$SIGNER_IMAGE" bash -euc '
    gpg --batch --pinentry-mode loopback --passphrase-file /secret/passphrase \
      --quick-generate-key "Basalt OS dry run (THROWAWAY, never published) <dry-run@invalid>" rsa4096 cert "${DAYS}d" >/dev/null 2>&1
    fpr=$(gpg --batch --with-colons --list-keys 2>/dev/null | awk -F: "/^fpr:/ {print \$10; exit}")
    gpg --batch --pinentry-mode loopback --passphrase-file /secret/passphrase \
      --quick-add-key "$fpr" rsa4096 sign "${DAYS}d" >/dev/null 2>&1
    sub=$(gpg --batch --with-colons --list-keys 2>/dev/null | awk -F: "/^fpr:/ {n++} n==2 && /^fpr:/ {print \$10; exit}")
    gpg --batch --pinentry-mode loopback --passphrase-file /secret/passphrase --armor \
      --export-secret-subkeys "$sub!" >/secret/key.asc 2>/dev/null
    gpg --batch --armor --export "$fpr" >/secret/pub.asc 2>/dev/null
    echo "$sub" >/secret/subkey'
  # shellcheck disable=SC2034  # read by the scripts that source this file
  OB_SIGNING_SUBKEY="$(cat "$secret/subkey")"
}

: "${OP_ACCOUNT:=my.1password.com}"
: "${OB_OP_VAULT:=OpenBasalt}"
export OP_ACCOUNT

secret="" key_file="" pass_file=""

signing_key_cleanup() {
  local f
  [[ -n "$secret" ]] || return 0
  for f in "$secret"/* "$key_file" "$pass_file"; do
    [[ -n "$f" && -f "$f" ]] && shred -u "$f" 2>/dev/null
  done
  rm -rf "$secret"
}

on_tmpfs() { [[ "$(stat -f -c %T "$1")" == tmpfs ]]; }

check_secret_file() {
  local f="$1"
  [[ -f "$f" && ! -L "$f" ]] || die "$f: not a regular file"
  on_tmpfs "$f" || die "$f: not on a tmpfs"
  [[ "$(stat -c '%a %u' "$f")" == "600 $(id -u)" ]] || die "$f: must be mode 0600 and owned by $(id -un)"
}

signing_key_init() {
  local base="${XDG_RUNTIME_DIR:-/dev/shm}"
  on_tmpfs "$base" || base=/dev/shm
  on_tmpfs "$base" || die "no tmpfs for the key material"
  umask 077
  secret="$(mktemp -d "$base/basalt-sign.XXXXXX")"
  trap signing_key_cleanup EXIT
}

signing_key_read() {
  case "$1" in
    --op)
      command -v op >/dev/null || die "op (1Password CLI) not installed"
      [[ "${OB_OP_PASSPHRASE_REF:-}" == op://* ]] || die "set OB_OP_PASSPHRASE_REF to an op:// reference"
      [[ "${OB_OP_KEY_REF:-}" == op://* || -n "${OB_OP_KEY_DOCUMENT:-}" ]] ||
        die "set OB_OP_KEY_REF (op:// reference) or OB_OP_KEY_DOCUMENT (document item in vault $OB_OP_VAULT)"
      log "reading the signing subkey and its passphrase from 1Password ($OP_ACCOUNT); approve the request"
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
    *) die "signing_key_read: unknown mode $1" ;;
  esac
}

signing_key_check() {
  grep -q 'BEGIN PGP PRIVATE KEY BLOCK' "$secret/key.asc" || die "the key material is not an armored secret key export"
  [[ -s "$secret/passphrase" ]] || die "empty passphrase"
}

# renewal_key_fpr FILE: the fingerprint of the public renewal key in FILE
# (the key metadata signature schedules are encrypted to). Dies unless FILE
# holds exactly one public key with a usable encryption subkey, and no
# secret key.
renewal_key_fpr() {
  local f="$1" h out
  [[ -f "$f" ]] || die "$f: no such renewal key"
  grep -q 'PRIVATE KEY' "$f" && die "$f holds a secret key; only the public renewal key belongs there"
  command -v gpg >/dev/null || die "gpg not installed"
  h="$(mktemp -d)"
  out="$(GNUPGHOME="$h" gpg --batch --with-colons --show-keys "$f" 2>/dev/null)" || true
  rm -rf "$h"
  [[ "$(grep -c '^pub:' <<<"$out")" == 1 ]] || die "$f must hold exactly one public key"
  awk -F: '$1 == "pub" && $12 ~ /E/ {ok=1} END {exit !ok}' <<<"$out" || die "$f has no usable encryption key"
  awk -F: '/^fpr:/ {print $10; exit}' <<<"$out"
}

# renewal_key_ids FILE: the long key ids of its encryption subkeys, one per line.
renewal_key_ids() {
  local h
  h="$(mktemp -d)"
  GNUPGHOME="$h" gpg --batch --with-colons --show-keys "$1" 2>/dev/null | awk -F: '$1 == "sub" && $12 ~ /e/ {print $5}'
  rm -rf "$h"
}
