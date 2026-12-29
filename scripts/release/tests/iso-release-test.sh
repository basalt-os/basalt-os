#!/usr/bin/env bash
# Tests for the image release steps: scripts/release/sign-iso.sh (signed
# SHA256SUMS, with throwaway keys only), scripts/release/verify-iso.sh and
# the image upload of scripts/release/upload.sh against the local fake S3
# endpoint (scripts/release/tests/fake-s3.py). No network, no real key, no
# bucket: gpg runs on this host in temporary keyrings (OB_ISO_TEST_RUN=1,
# SIGN_PODMAN=none).
#
#   scripts/release/tests/iso-release-test.sh
#
# Needs bash, gpg, python3, openssl; the upload part also the AWS CLI v2
# (skipped without it).
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
sign="$here/../sign-iso.sh"
verify="$here/../verify-iso.sh"
upload="$here/../upload.sh"
for c in gpg gpgconf python3 openssl sha256sum shred; do command -v "$c" >/dev/null || { echo "iso-release-test: $c not installed" >&2; exit 1; }; done

tmp="$(mktemp -d)"
# Key files must be on a tmpfs, like the real ones.
shm="$(mktemp -d /dev/shm/iso-release-test.XXXXXX)"
server_pid=
cleanup() {
  if [[ -n "$server_pid" ]]; then kill "$server_pid" 2>/dev/null || true; wait "$server_pid" 2>/dev/null || true; fi
  for h in "$tmp"/gnupg-*; do [[ -d "$h" ]] && gpgconf --homedir "$h" --kill all 2>/dev/null; done
  rm -rf "$tmp" "$shm"
}
trap cleanup EXIT
export ENV_FILE=/dev/null
fails=0 pass=0
eq() { # eq DESCRIPTION EXPECTED GOT
  if [[ "$2" == "$3" ]]; then pass=$((pass + 1)); else
    printf 'FAIL %s: expected [%s], got [%s]\n' "$1" "$2" "$3" >&2
    fails=$((fails + 1))
  fi
}
has() { # has DESCRIPTION NEEDLE HAYSTACK
  if [[ "$3" == *"$2"* ]]; then pass=$((pass + 1)); else
    printf 'FAIL %s: [%s] not in output\n' "$1" "$2" >&2
    printf '%s\n' "$3" | sed 's/^/    /' >&2
    fails=$((fails + 1))
  fi
}
run() { # run CMD...: output in $out, status in $rc
  rc=0
  out="$("$@" 2>&1)" || rc=$?
}

# keyring NAME: a release-shaped throwaway key (certify-only primary, two
# signing subkeys standing in for the packages and the releases subkeys).
# Leaves NAME.pub.asc, NAME.sec.asc (export of the subkeys only),
# NAME.pass and the fingerprints in NAME.primary, NAME.sub1, NAME.sub2.
keyring() {
  local n="$1" h="$tmp/gnupg-$1" fpr
  mkdir -m 700 "$h"
  head -c 18 /dev/urandom | base64 >"$shm/$n.pass"
  GNUPGHOME="$h" gpg --batch --pinentry-mode loopback --passphrase-file "$shm/$n.pass" \
    --quick-generate-key "iso test $n <iso-test@invalid>" rsa2048 cert 1d >/dev/null 2>&1
  fpr="$(GNUPGHOME="$h" gpg --batch --with-colons --list-keys 2>/dev/null | awk -F: '/^fpr:/ {print $10; exit}')"
  for _ in 1 2; do
    GNUPGHOME="$h" gpg --batch --pinentry-mode loopback --passphrase-file "$shm/$n.pass" \
      --quick-add-key "$fpr" rsa2048 sign 1d >/dev/null 2>&1
  done
  GNUPGHOME="$h" gpg --batch --with-colons --list-keys 2>/dev/null | awk -F: '/^fpr:/ {print $10}' >"$tmp/$n.fprs"
  sed -n 1p "$tmp/$n.fprs" >"$tmp/$n.primary"
  sed -n 2p "$tmp/$n.fprs" >"$tmp/$n.sub1"
  sed -n 3p "$tmp/$n.fprs" >"$tmp/$n.sub2"
  GNUPGHOME="$h" gpg --batch --armor --export "$fpr" >"$tmp/$n.pub.asc"
  GNUPGHOME="$h" gpg --batch --pinentry-mode loopback --passphrase-file "$shm/$n.pass" --armor \
    --export-secret-subkeys "$(cat "$tmp/$n.sub1")!" "$(cat "$tmp/$n.sub2")!" >"$tmp/$n.sec.asc" 2>/dev/null
  # A second export without the releases-like subkey (sub1 only, like the packages subkey).
  GNUPGHOME="$h" gpg --batch --pinentry-mode loopback --passphrase-file "$shm/$n.pass" --armor \
    --export-secret-subkeys "$(cat "$tmp/$n.sub1")!" >"$tmp/$n.sec-sub1.asc" 2>/dev/null
}
# keyfiles NAME [EXPORT]: copy a secret export and its passphrase to the
# tmpfs as the 0600 files --key-file wants.
keyfiles() {
  local n="$1" e="${2:-$1.sec.asc}"
  cp "$tmp/$e" "$shm/key.asc"
  cp "$shm/$n.pass" "$shm/pass"
  chmod 600 "$shm/key.asc" "$shm/pass"
}
images() { # images DIR NAME...: small fake images
  local d="$1"
  shift
  rm -rf "$d" && mkdir -p "$d"
  for f in "$@"; do head -c 4096 /dev/urandom >"$d/$f"; done
}
sign_run() { # sign_run MODE IN OUT [ENV...]
  local mode="$1" in="$2" o="$3"
  shift 3
  run env OB_ISO_TEST_RUN=1 SIGN_PODMAN=none OB_RELEASE_PUBKEY="$tmp/rel.pub.asc" \
    OB_ISO_SIGNING_SUBKEY="$(cat "$tmp/rel.sub2")" OB_SIGNING_KEY_FILE="$shm/key.asc" OB_SIGNING_PASSPHRASE_FILE="$shm/pass" \
    "$@" "$sign" "$mode" "$in" "$o"
}
verify_run() { # verify_run DIR [ENV...]
  local d="$1"
  shift
  run env OB_RELEASE_PUBKEY="$tmp/rel.pub.asc" OB_ISO_SIGNING_SUBKEY="$(cat "$tmp/rel.sub2")" \
    OB_RELEASE_PRIMARY="$(cat "$tmp/rel.primary")" "$@" "$verify" "$d"
}

keyring rel
keyring other
alpha=basalt-os-44.0-alpha.1-desktop-x86_64.iso
server=basalt-os-44.0-alpha.1-server-x86_64.iso

# --- 1. --key-file with the right subkey: sums, signature, layout, SIGNED-OK -----------
images "$tmp/live" "$alpha" "$server"
(cd "$tmp/live" && sha256sum "$alpha" "$server" >SHA256SUMS)
keyfiles rel
sign_run --key-file "$tmp/live" "$tmp/out1"
eq "sign exits 0" 0 "$rc"; [[ $rc == 0 ]] || printf '%s\n' "$out" >&2
d="$tmp/out1/iso/testing/44.0-alpha.1"
eq "alpha goes to iso/testing/<version>" "SHA256SUMS SHA256SUMS.asc $alpha $server" "$(cd "$d" 2>/dev/null && LC_ALL=C ls | tr '\n' ' ' | sed 's/ $//')"
eq "SHA256SUMS lists both images" 2 "$(grep -cE '^[0-9a-f]{64}  basalt-os-' "$d/SHA256SUMS" 2>/dev/null || echo 0)"
eq "the key files are shredded" "no no" "$([[ -e "$shm/key.asc" ]] && echo yes || echo no) $([[ -e "$shm/pass" ]] && echo yes || echo no)"
has "SIGNED-OK names the release directory" "path: iso/testing/44.0-alpha.1" "$(cat "$tmp/out1/SIGNED-OK" 2>/dev/null)"
has "SIGNED-OK marks a test run" "mode: test-run" "$(cat "$tmp/out1/SIGNED-OK" 2>/dev/null)"
eq "SIGNED-OK lists every file" 4 "$(grep -cE '^[0-9a-f]{64}  iso/' "$tmp/out1/SIGNED-OK" 2>/dev/null || echo 0)"
st="$(GNUPGHOME="$tmp/gnupg-rel" gpg --batch --status-fd 1 --verify "$d/SHA256SUMS.asc" "$d/SHA256SUMS" 2>/dev/null || true)"
has "signed by exactly the releases-like subkey" "VALIDSIG $(cat "$tmp/rel.sub2") " "$st"
has "the signature does not expire" "VALIDSIG $(cat "$tmp/rel.sub2") $(date -u +%F)" "$st"
grep -q "VALIDSIG $(cat "$tmp/rel.sub2") [^ ]* [0-9]* 0 " <<<"$st" && pass=$((pass + 1)) || { echo "FAIL the signature has an expiration" >&2; fails=$((fails + 1)); }

# --- 2. verify-iso.sh -------------------------------------------------------------------
verify_run "$d"
eq "verify: good release exits 0" 0 "$rc"; [[ $rc == 0 ]] || printf '%s\n' "$out" >&2
has "verify names each image" "$alpha: OK" "$out"
cp -r "$d" "$tmp/partial" && rm "$tmp/partial/$server"
verify_run "$tmp/partial"
eq "verify: a partial download passes for what is there" 0 "$rc"
has "verify names the skipped image" "$server: not downloaded, skipped" "$out"
cp -r "$d" "$tmp/tampered" && printf 'x' >>"$tmp/tampered/$alpha"
verify_run "$tmp/tampered"
eq "verify: a changed image fails" 1 "$rc"
has "verify says mismatch" "checksum MISMATCH" "$out"
cp -r "$d" "$tmp/tsums" && sed -i '1s/^./0/' "$tmp/tsums/SHA256SUMS"
verify_run "$tmp/tsums"
eq "verify: changed sums fail" 1 "$rc"
has "verify says bad signature" "BAD signature" "$out"
verify_run "$d" OB_RELEASE_PUBKEY="$tmp/other.pub.asc" OB_RELEASE_PRIMARY="$(cat "$tmp/other.primary")" OB_ISO_SIGNING_SUBKEY="$(cat "$tmp/other.sub2")"
eq "verify: another key fails" 1 "$rc"
verify_run "$d" OB_ISO_SIGNING_SUBKEY="$(cat "$tmp/rel.sub1")"
eq "verify: a signature by the other subkey of the same key fails" 1 "$rc"
has "verify names the subkey" "not by the releases subkey" "$out"
verify_run "$d" OB_RELEASE_PRIMARY="$(cat "$tmp/other.primary")"
eq "verify: a subkey of another primary key fails" 1 "$rc"

# --- 3. Refusals of sign-iso.sh ----------------------------------------------------------
keyfiles rel rel.sec-sub1.asc
sign_run --key-file "$tmp/live" "$tmp/out-wrong"
eq "export without the releases subkey: refused" 1 "$rc"
has "names the missing subkey" "not in the export" "$out"
eq "refused run writes no signature" no "$([[ -e "$tmp/out-wrong/iso/testing/44.0-alpha.1/SHA256SUMS.asc" ]] && echo yes || echo no)"
eq "refused run shreds the key files" no "$([[ -e "$shm/key.asc" ]] && echo yes || echo no)"
keyfiles other
sign_run --key-file "$tmp/live" "$tmp/out-other"
eq "export of another key: refused" 1 "$rc"
keyfiles rel
run env SIGN_PODMAN=none OB_SIGNING_KEY_FILE="$shm/key.asc" OB_SIGNING_PASSPHRASE_FILE="$shm/pass" "$sign" --key-file "$tmp/live" "$tmp/out-nc"
eq "no container outside a test run: refused" 1 "$rc"
has "says why" "tests only" "$out"
run env OB_ISO_SIGNING_SUBKEY="$(cat "$tmp/rel.sub1")" "$sign" --key-file "$tmp/live" "$tmp/out-fpr"
eq "another subkey outside a test run: refused" 1 "$rc"
has "names the releases subkey" "2F99675812FB851DCF037753FF36A935DF30DC8F" "$out"
keyfiles rel
chmod 644 "$shm/key.asc"
sign_run --key-file "$tmp/live" "$tmp/out-mode"
eq "key file not 0600: refused" 1 "$rc"
images "$tmp/dev" basalt-os-44.0-dev.20261229-desktop-x86_64.iso
keyfiles rel
sign_run --key-file "$tmp/dev" "$tmp/out-dev"
eq "a development image: refused" 1 "$rc"
has "says development" "development builds are never published" "$out"
images "$tmp/suffix" basalt-os-44.0-alpha.1-desktop-x86_64-testkey.iso
sign_run --key-file "$tmp/suffix" "$tmp/out-suffix"
eq "a test variant: refused" 1 "$rc"
images "$tmp/mixed" "$alpha" basalt-os-44.0-alpha.2-server-x86_64.iso
sign_run --key-file "$tmp/mixed" "$tmp/out-mixed"
eq "two versions: refused" 1 "$rc"
images "$tmp/badsum" "$alpha"
echo "0000000000000000000000000000000000000000000000000000000000000000  $alpha" >"$tmp/badsum/SHA256SUMS"
sign_run --key-file "$tmp/badsum" "$tmp/out-badsum"
eq "image not matching the build's SHA256SUMS: refused" 1 "$rc"
sign_run --key-file "$tmp/live" "$tmp/out1"
eq "an existing output directory: refused" 1 "$rc"
images "$tmp/final" basalt-os-44.0-desktop-x86_64.iso
keyfiles rel
sign_run --key-file "$tmp/final" "$tmp/out-final"
eq "a final release goes to iso/<version>" 0 "$rc"
eq "final layout" yes "$([[ -f "$tmp/out-final/iso/44.0/SHA256SUMS.asc" ]] && echo yes || echo no)"

# --- 4. --test-key: suffixed test variants are fine, the public key is kept --------------
images "$tmp/tk" basalt-os-44.0-alpha.1-desktop-x86_64-testkey.iso
sign_run --test-key "$tmp/tk" "$tmp/out-tk"
eq "test key run exits 0" 0 "$rc"; [[ $rc == 0 ]] || printf '%s\n' "$out" >&2
has "test key run is marked" "mode: test-run" "$(cat "$tmp/out-tk/SIGNED-OK" 2>/dev/null)"
eq "test public key next to the tree" yes "$([[ -s "$tmp/out-tk.test-pubkey.asc" ]] && echo yes || echo no)"

# --- 5. upload.sh: order, cache, never replacing a published release ---------------------
if ! command -v aws >/dev/null; then
  echo "iso-release-test: aws (AWS CLI v2) not installed, upload part skipped" >&2
else
  umask 077
  printf 'AKIDTEST\n' >"$tmp/key_id"
  printf 'secret-test\n' >"$tmp/secret"
  chmod 600 "$tmp/key_id" "$tmp/secret"
  umask 022
  mkdir -p "$tmp/s3/objects" "$tmp/s3/meta"
  : >"$tmp/s3/requests"
  python3 "$here/fake-s3.py" "$tmp/s3" "$tmp/s3/port" &
  server_pid=$!
  for _ in $(seq 100); do [[ -s "$tmp/s3/port" ]] && break; sleep 0.05; done
  endpoint="http://127.0.0.1:$(cat "$tmp/s3/port")"
  up() { # up TREE [BUCKET]
    run env OB_R2_BUCKET="${2:-testbucket}" OB_R2_ENDPOINT="$endpoint" \
      OB_R2_ACCESS_KEY_ID_FILE="$tmp/key_id" OB_R2_SECRET_ACCESS_KEY_FILE="$tmp/secret" "$upload" "$1"
  }
  up "$tmp/out1"
  eq "upload exits 0" 0 "$rc"; [[ $rc == 0 ]] || printf '%s\n' "$out" >&2
  rel=iso/testing/44.0-alpha.1
  # The two images go in parallel (any order), then the signature, then the sums.
  eq "upload: the images first" "PUT $rel/$alpha|PUT $rel/$server" "$(grep '^PUT ' "$tmp/s3/requests" | head -2 | LC_ALL=C sort | paste -sd'|')"
  eq "upload: then the signature, the sums last" "PUT $rel/SHA256SUMS.asc|PUT $rel/SHA256SUMS" "$(grep '^PUT ' "$tmp/s3/requests" | tail -2 | paste -sd'|')"
  meta() { python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["headers"].get(sys.argv[2], ""))' "$tmp/s3/meta/$1.json" "$2"; }
  eq "image cache" "public, max-age=2592000, immutable" "$(meta "$rel/$alpha" Cache-Control)"
  eq "image type" "application/x-iso9660-image" "$(meta "$rel/$alpha" Content-Type)"
  eq "sums cache" "public, max-age=60" "$(meta "$rel/SHA256SUMS" Cache-Control)"
  eq "signature type" "application/pgp-signature" "$(meta "$rel/SHA256SUMS.asc" Content-Type)"
  eq "objects byte-identical" yes "$(cmp -s "$tmp/out1/$rel/SHA256SUMS" "$tmp/s3/objects/$rel/SHA256SUMS" && cmp -s "$tmp/out1/$rel/$alpha" "$tmp/s3/objects/$rel/$alpha" && echo yes || echo no)"
  : >"$tmp/s3/requests"
  up "$tmp/out1"
  eq "uploading the same release again exits 0" 0 "$rc"
  eq "and sends nothing" 0 "$(grep -c '^PUT ' "$tmp/s3/requests" || true)"
  # Another signing of the same release (new sums content): refused, nothing sent.
  images "$tmp/live2" "$alpha"
  keyfiles rel
  sign_run --key-file "$tmp/live2" "$tmp/out2"
  : >"$tmp/s3/requests"
  up "$tmp/out2"
  eq "a different build of a published release: refused" 1 "$rc"
  has "says it is never replaced" "never replaced" "$out"
  eq "refused upload sends nothing" 0 "$(grep -c '^PUT ' "$tmp/s3/requests" || true)"
  # An interrupted upload (the images there, no sums yet) completes.
  rm -f "$tmp/s3/objects/$rel/SHA256SUMS" "$tmp/s3/meta/$rel/SHA256SUMS.json"
  : >"$tmp/s3/requests"
  up "$tmp/out1"
  eq "an interrupted upload completes" 0 "$rc"
  eq "only the missing sums are sent" "PUT $rel/SHA256SUMS" "$(grep '^PUT ' "$tmp/s3/requests" | paste -sd'|')"
  # Changed after signing, or a test signature for the real bucket.
  cp -r "$tmp/out1" "$tmp/out1c" && printf 'x' >>"$tmp/out1c/$rel/$alpha"
  up "$tmp/out1c"
  eq "a tree changed after signing: refused" 1 "$rc"
  up "$tmp/out-tk" obpkg
  eq "a test signature for the obpkg bucket: refused" 1 "$rc"
  has "says test key" "throwaway test key" "$out"
fi

printf 'iso-release-test: %d passed, %d failed\n' "$pass" "$fails" >&2
[[ $fails == 0 ]]
