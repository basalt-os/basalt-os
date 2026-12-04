#!/usr/bin/env bash
# Build basalt-voice-piper in a Fedora container: piper1-gpl from its
# release archive, pinned by version and SHA-256 (the same version as the
# spec), compiled against Fedora's onnxruntime and espeak-ng, into OUT_DIR
# (default $BUILD_DIR/rpms/<fedora>/testing/: the desktop's voice ships in
# basalt-testing while it is pre-release). Built by the release script
# scripts/release/build-testing.sh (and `make rpm-voice-piper`), not by CI.
# No voice is downloaded here.
#
#   packages/basalt-voice-piper/build.sh [OUT_DIR]
source "$(dirname "$0")/../../scripts/lib.sh"
pkg="$REPO_ROOT/packages/basalt-voice-piper"
out="${1:-$RPM_DIR/testing}"
PIPER_VERSION=1.8.0
PIPER_SHA256=0a22987a6157f14e2fb7cf4aa702b547467fd0448bea9f233abd503c3ff4a0e1
[[ "$(awk '/^%global piper_version/ {print $3}' "$pkg/basalt-voice-piper.spec")" == "$PIPER_VERSION" ]] ||
  die "piper1-gpl version in build.sh and basalt-voice-piper.spec differ"

work="$(mktemp -d)"
trap 'sudo rm -rf "$work"' EXIT
mkdir -p "$work/SOURCES" "$work/SPECS"
tarball="$work/SOURCES/piper1-gpl-$PIPER_VERSION.tar.gz"
curl -fsSL --proto '=https' -o "$tarball" "https://github.com/OHF-Voice/piper1-gpl/archive/refs/tags/v$PIPER_VERSION.tar.gz" ||
  die "download of piper1-gpl $PIPER_VERSION failed"
echo "$PIPER_SHA256  $tarball" | sha256sum -c --quiet - || die "piper1-gpl archive checksum mismatch"
cp -p "$pkg"/README.md "$pkg"/piper-json-input-flush.patch "$work/SOURCES/"
cp -p "$pkg/basalt-voice-piper.spec" "$work/SPECS/"

log "basalt-voice-piper: build in $FEDORA_IMAGE"
in_fedora -v "$work:/rpmbuild" "$FEDORA_IMAGE" bash -euc '
  dnf -q -y install rpm-build dnf5-plugins >/dev/null 2>&1 && dnf -q -y builddep /rpmbuild/SPECS/basalt-voice-piper.spec >/dev/null 2>&1 ||
    { echo "dnf install failed"; exit 1; }
  rpmbuild --define "_topdir /rpmbuild" -ba /rpmbuild/SPECS/basalt-voice-piper.spec >/rpmbuild/build.log 2>&1 ||
    { tail -60 /rpmbuild/build.log; exit 1; }
'
mkdir -p "$out"
sudo find "$work/RPMS" "$work/SRPMS" -name "basalt-voice-piper*.rpm" -exec cp {} "$out/" \;
sudo chown -R "$(id -u):$(id -g)" "$out"
find "$out" -name "basalt-voice-piper*.rpm" -printf "%P  %s bytes\n" | sort
