#!/usr/bin/env bash
# Build basalt-voice in a Fedora container: whisper.cpp from its release
# archive, pinned by version and SHA-256 (the same pin as the spec), and
# the files in this directory, into OUT_DIR (default
# $BUILD_DIR/rpms/<fedora>/testing/: basalt-voice ships in basalt-testing
# while the desktop is pre-release). Built by the release script
# scripts/release/build-testing.sh (and `make rpm-voice`), not by CI:
# compiling whisper.cpp takes a few minutes. No model is downloaded here;
# the Piper voice catalog's index and model cards (text, no voice) are,
# at a pinned revision (piper-catalog).
#
#   packages/basalt-voice/build.sh [OUT_DIR]
source "$(dirname "$0")/../../scripts/lib.sh"
pkg="$REPO_ROOT/packages/basalt-voice"
out="${1:-$RPM_DIR/testing}"
WHISPER_VERSION=1.9.4
WHISPER_SHA256=57e280cee375ab02425b806ad5146b99f6eb9357e3c2b31357c8a6af2e2e44ae
# The Piper voice catalog snapshot: rhasspy/piper-voices at this revision,
# its voices.json checked against this SHA-256 (piper-catalog).
PIPER_VOICES_REV=0e65c26a78e9a841beb05f417d0240aca74d38cb
PIPER_VOICES_SHA256=e92b6579068b963798116f5c880b280388444d792d6c140fc95f6edc29d9898b
[[ "$(awk '/^%global whisper_version/ {print $3}' "$pkg/basalt-voice.spec")" == "$WHISPER_VERSION" ]] ||
  die "whisper.cpp version in build.sh and basalt-voice.spec differ"
[[ "$(awk '/^%global piper_voices_rev/ {print $3}' "$pkg/basalt-voice.spec")" == "$PIPER_VOICES_REV" ]] ||
  die "piper-voices revision in build.sh and basalt-voice.spec differ"

work="$(mktemp -d)"
trap 'sudo rm -rf "$work"' EXIT
mkdir -p "$work/SOURCES" "$work/SPECS"
tarball="$work/SOURCES/whisper.cpp-$WHISPER_VERSION.tar.gz"
curl -fsSL --proto '=https' -o "$tarball" "https://github.com/ggml-org/whisper.cpp/archive/refs/tags/v$WHISPER_VERSION.tar.gz" ||
  die "download of whisper.cpp $WHISPER_VERSION failed"
echo "$WHISPER_SHA256  $tarball" | sha256sum -c --quiet - || die "whisper.cpp archive checksum mismatch"
cp -p "$pkg"/basalt-voice-fetch "$pkg"/models.manifest "$pkg"/LICENSE "$pkg"/piper-catalog "$work/SOURCES/"
cp -p "$pkg/basalt-voice.spec" "$work/SPECS/"

log "basalt-voice: build in $FEDORA_IMAGE"
in_fedora -v "$work:/rpmbuild" -e "PIPER_VOICES_REV=$PIPER_VOICES_REV" -e "PIPER_VOICES_SHA256=$PIPER_VOICES_SHA256" "$FEDORA_IMAGE" bash -euc '
  dnf -q -y install rpm-build dnf5-plugins python3 >/dev/null 2>&1 && dnf -q -y builddep /rpmbuild/SPECS/basalt-voice.spec >/dev/null 2>&1 ||
    { echo "dnf install failed"; exit 1; }
  python3 -I /rpmbuild/SOURCES/piper-catalog "$PIPER_VOICES_REV" "$PIPER_VOICES_SHA256" /rpmbuild/catalog/piper-voices-catalog
  tar -czf /rpmbuild/SOURCES/piper-voices-catalog.tar.gz -C /rpmbuild/catalog --owner=0 --group=0 --sort=name piper-voices-catalog
  rpmbuild --define "_topdir /rpmbuild" -ba /rpmbuild/SPECS/basalt-voice.spec >/rpmbuild/build.log 2>&1 ||
    { tail -60 /rpmbuild/build.log; exit 1; }
'
mkdir -p "$out"
sudo find "$work/RPMS" "$work/SRPMS" -name "basalt-voice*.rpm" -exec cp {} "$out/" \;
sudo chown -R "$(id -u):$(id -g)" "$out"
find "$out" -name "basalt-voice*.rpm" -printf "%P  %s bytes\n" | sort
