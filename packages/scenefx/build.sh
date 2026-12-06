#!/usr/bin/env bash
# Build scenefx in a Fedora container: scenefx from its release archive,
# pinned by version and SHA-256 (the version is the spec's), with the
# upstream fixes in this directory as patches. Not part of `make rpms` or
# CI (a C build with its own dependencies); scripts/release/build.sh
# includes it, before swayfx (which requires this build).
#
#   packages/scenefx/build.sh
source "$(dirname "$0")/../../scripts/lib.sh"
pkg="$REPO_ROOT/packages/scenefx"
SCENEFX_VERSION=0.5
SCENEFX_SHA256=0fa8ecca0e310f813efd052624c5ed7d9153d6a0fdead5cc957d34c07f9a86c6
[[ "$(awk '/^Version:/ {print $2}' "$pkg/scenefx.spec")" == "$SCENEFX_VERSION" ]] ||
  die "scenefx version in build.sh and scenefx.spec differ"

work="$(mktemp -d)"
trap 'sudo rm -rf "$work"' EXIT
mkdir -p "$work/SOURCES" "$work/SPECS"
tarball="$work/SOURCES/scenefx-$SCENEFX_VERSION.tar.gz"
curl -fsSL --proto '=https' -o "$tarball" "https://github.com/wlrfx/scenefx/archive/refs/tags/$SCENEFX_VERSION/scenefx-$SCENEFX_VERSION.tar.gz" ||
  die "download of scenefx $SCENEFX_VERSION failed"
echo "$SCENEFX_SHA256  $tarball" | sha256sum -c --quiet - || die "scenefx archive checksum mismatch"
cp -p "$pkg"/*.patch "$work/SOURCES/"
cp -p "$pkg/scenefx.spec" "$work/SPECS/"

log "scenefx: build in $FEDORA_IMAGE"
in_fedora -v "$work:/rpmbuild" "$FEDORA_IMAGE" bash -euc '
  dnf -q -y install rpm-build dnf5-plugins >/dev/null 2>&1 && dnf -q -y builddep /rpmbuild/SPECS/scenefx.spec >/dev/null 2>&1 ||
    { echo "dnf install failed"; exit 1; }
  rpmbuild --define "_topdir /rpmbuild" -ba /rpmbuild/SPECS/scenefx.spec >/rpmbuild/build.log 2>&1 ||
    { tail -60 /rpmbuild/build.log; exit 1; }
'
mkdir -p "$RPM_DIR"
sudo find "$work/RPMS" "$work/SRPMS" -name "scenefx-*.rpm" -exec cp {} "$RPM_DIR/" \;
sudo chown -R "$(id -u):$(id -g)" "$RPM_DIR"
find "$RPM_DIR" -name "scenefx-*.rpm" -printf "%P  %s bytes\n" | sort
