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
# The repomd.xml "obpkg.org" serves in these tests (an HTTP server on
# $tmp/pub in the upload part) and the provenance build-live.sh would
# write for an image built from it.
mkdir -p "$tmp/pub/basalt/44/x86_64/repodata"
echo "<repomd published/>" >"$tmp/pub/basalt/44/x86_64/repodata/repomd.xml"
pubsum="$(sha256sum "$tmp/pub/basalt/44/x86_64/repodata/repomd.xml" | cut -d' ' -f1)"
provenance() { # provenance DIR IMAGE: <image>.provenance (PROV_SOURCE, PROV_MODE, PROV_SUM)
  {
    echo "image: $2"
    echo "image-sha256: $(sha256sum "$1/$2" | cut -d' ' -f1)"
    echo "source: ${PROV_SOURCE:-staging}"
    echo "staging-mode: ${PROV_MODE:-op}"
    echo "repomd: basalt/44/x86_64/repodata/repomd.xml ${PROV_SUM:-$pubsum}"
  } >"$1/${2%.iso}.provenance"
}
images() { # images DIR NAME...: small fake images, each with its provenance
  local d="$1"
  shift
  rm -rf "$d" && mkdir -p "$d"
  for f in "$@"; do head -c 4096 /dev/urandom >"$d/$f"; provenance "$d" "$f"; done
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
eq "alpha goes to iso/testing/<version>, provenance along" "SHA256SUMS SHA256SUMS.asc $alpha ${alpha%.iso}.provenance $server ${server%.iso}.provenance" "$(cd "$d" 2>/dev/null && LC_ALL=C ls | tr '\n' ' ' | sed 's/ $//')"
eq "SHA256SUMS lists both images" 2 "$(grep -cE '^[0-9a-f]{64}  basalt-os-' "$d/SHA256SUMS" 2>/dev/null || echo 0)"
eq "the key files are shredded" "no no" "$([[ -e "$shm/key.asc" ]] && echo yes || echo no) $([[ -e "$shm/pass" ]] && echo yes || echo no)"
has "SIGNED-OK names the release directory" "path: iso/testing/44.0-alpha.1" "$(cat "$tmp/out1/SIGNED-OK" 2>/dev/null)"
has "SIGNED-OK marks a test run" "mode: test-run" "$(cat "$tmp/out1/SIGNED-OK" 2>/dev/null)"
eq "SIGNED-OK lists every file" 6 "$(grep -cE '^[0-9a-f]{64}  iso/' "$tmp/out1/SIGNED-OK" 2>/dev/null || echo 0)"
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

# Provenance: build-live.sh's record of what the image was built from.
images "$tmp/np" "$alpha"
rm "$tmp/np/${alpha%.iso}.provenance"
keyfiles rel
sign_run --key-file "$tmp/np" "$tmp/out-np"
eq "an image without provenance: refused" 1 "$rc"
has "names the provenance" "provenance missing" "$out"
images "$tmp/pm" "$alpha"
printf 'x' >>"$tmp/pm/$alpha"
keyfiles rel
sign_run --key-file "$tmp/pm" "$tmp/out-pm"
eq "provenance of another build of the image: refused" 1 "$rc"
has "says it does not match" "does not match" "$out"
PROV_SOURCE=local images "$tmp/pl" "$alpha"
keyfiles rel
sign_run --key-file "$tmp/pl" "$tmp/out-pl"
eq "an image built from a local repository: refused" 1 "$rc"
PROV_MODE=test-key images "$tmp/pt" "$alpha"
keyfiles rel
sign_run --key-file "$tmp/pt" "$tmp/out-pt"
eq "an image built from a test-key staging tree: refused" 1 "$rc"
has "says test key" "throwaway test key" "$out"

# A release directory carries its version in every image name.
cp -r "$d" "$tmp/44.0-alpha.2"
verify_run "$tmp/44.0-alpha.2"
eq "verify: sums of another version's directory fail" 1 "$rc"
has "verify names the version" "another version than the directory 44.0-alpha.2" "$out"
cp -r "$d" "$tmp/download"
verify_run "$tmp/download"
eq "verify: a directory not named after a version is not held to it" 0 "$rc"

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
  # The images and their provenance go in parallel (any order), then the
  # signature, then the sums; every object is created only (If-None-Match).
  c=" if-none-match"
  eq "upload: the images and provenance first" "PUT $rel/$alpha$c|PUT $rel/${alpha%.iso}.provenance$c|PUT $rel/$server$c|PUT $rel/${server%.iso}.provenance$c" \
    "$(grep '^PUT ' "$tmp/s3/requests" | head -4 | LC_ALL=C sort | paste -sd'|')"
  eq "upload: then the signature, the sums last" "PUT $rel/SHA256SUMS.asc$c|PUT $rel/SHA256SUMS$c" "$(grep '^PUT ' "$tmp/s3/requests" | tail -2 | paste -sd'|')"
  eq "upload: every PUT is create-only" "$(grep -c '^PUT ' "$tmp/s3/requests")" "$(grep -c '^PUT .* if-none-match$' "$tmp/s3/requests")"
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
  eq "only the missing sums are sent" "PUT $rel/SHA256SUMS$c" "$(grep '^PUT ' "$tmp/s3/requests" | paste -sd'|')"
  has "the refusal says to rerun the same OUT_DIR" "same OUT_DIR" "$(up "$tmp/out2"; echo "$out")"
  # Another upload created an object after this one looked (hidden from
  # LIST and HEAD): the create-only PUT fails, nothing is replaced.
  mkdir -p "$tmp/s3/objects/iso/44.0" "$tmp/s3/hidden/iso/44.0"
  echo "another upload" >"$tmp/s3/objects/iso/44.0/SHA256SUMS"
  touch "$tmp/s3/hidden/iso/44.0/SHA256SUMS"
  up "$tmp/out-final"
  eq "a racing upload: refused" 1 "$rc"
  has "says another upload created it" "created by another upload meanwhile" "$out"
  eq "the racing object is not replaced" "another upload" "$(cat "$tmp/s3/objects/iso/44.0/SHA256SUMS")"
  rm -rf "$tmp/s3/hidden"
  # Changed after signing, or a test signature for the real bucket.
  cp -r "$tmp/out1" "$tmp/out1c" && printf 'x' >>"$tmp/out1c/$rel/$alpha"
  up "$tmp/out1c"
  eq "a tree changed after signing: refused" 1 "$rc"
  up "$tmp/out-tk" obpkg
  eq "a test signature for the obpkg bucket: refused" 1 "$rc"
  has "says test key" "throwaway test key" "$out"

  # Publish checks (always for the obpkg bucket; OB_ISO_PUBLISH_CHECKS=1
  # here, with the test keys, against an HTTP server standing in for
  # obpkg.org): verify-iso.sh on the tree, then each image's provenance
  # against the repomd.xml the server publishes. --dry-run: checks only.
  python3 -u -m http.server 0 --bind 127.0.0.1 --directory "$tmp/pub" >"$tmp/pub.log" 2>&1 &
  pub_pid=$!
  for _ in $(seq 100); do grep -q "Serving HTTP" "$tmp/pub.log" && break; sleep 0.05; done
  puburl="http://127.0.0.1:$(sed -n 's/.*port \([0-9]*\).*/\1/p' "$tmp/pub.log" | head -1)"
  checks() { # checks TREE BUCKET [ENV...]
    local t="$1" b="$2"
    shift 2
    run env OB_R2_BUCKET="$b" OB_R2_ENDPOINT="$endpoint" OB_R2_ACCESS_KEY_ID_FILE="$tmp/key_id" OB_R2_SECRET_ACCESS_KEY_FILE="$tmp/secret" "$@" "$upload" --dry-run "$t"
  }
  testkeys=(OB_ISO_PUBLISH_CHECKS=1 OB_PUBLIC_URL="$puburl" OB_ISO_RELEASE_PUBKEY="$tmp/rel.pub.asc"
    OB_ISO_SIGNING_SUBKEY="$(cat "$tmp/rel.sub2")" OB_ISO_RELEASE_PRIMARY="$(cat "$tmp/rel.primary")")
  checks "$tmp/out1" testbucket "${testkeys[@]}"
  eq "checks: built from what is published, signed by the right key: passes" 0 "$rc"; [[ $rc == 0 ]] || printf '%s\n' "$out" >&2
  has "checks: names the provenance check" "built from the repositories" "$out"
  echo "<repomd newer/>" >"$tmp/pub/basalt/44/x86_64/repodata/repomd.xml"
  checks "$tmp/out1" testbucket "${testkeys[@]}"
  eq "checks: the published channel is not the one the image was built from: refused" 1 "$rc"
  has "checks: says to publish the packages first" "publish its packages first" "$out"
  rm "$tmp/pub/basalt/44/x86_64/repodata/repomd.xml"
  checks "$tmp/out1" testbucket "${testkeys[@]}"
  eq "checks: the channel is not published at all: refused" 1 "$rc"
  echo "<repomd published/>" >"$tmp/pub/basalt/44/x86_64/repodata/repomd.xml"
  checks "$tmp/out1" testbucket OB_ISO_PUBLISH_CHECKS=1 OB_PUBLIC_URL="$puburl"
  eq "checks: a tree not signed by the release key: refused" 1 "$rc"
  has "checks: says it does not verify" "does not verify with the release key" "$out"
  # A tree whose mode: line was edited (SIGNED-OK does not list itself):
  # the obpkg bucket verifies the signature instead of trusting the line.
  cp -r "$tmp/out1" "$tmp/out1m" && sed -i 's/^mode: test-run$/mode: op/' "$tmp/out1m/SIGNED-OK"
  checks "$tmp/out1m" obpkg "${testkeys[@]:1}"
  eq "checks: test keys for the obpkg bucket: refused" 1 "$rc"
  has "checks: says the overrides are for tests" "for tests against another bucket" "$out"
  checks "$tmp/out1m" obpkg
  eq "checks: a test tree marked as signed for real: refused for obpkg" 1 "$rc"
  has "checks: by the signature check" "does not verify with the release key" "$out"
  kill "$pub_pid" 2>/dev/null || true
  wait "$pub_pid" 2>/dev/null || true
fi

printf 'iso-release-test: %d passed, %d failed\n' "$pass" "$fails" >&2
[[ $fails == 0 ]]
