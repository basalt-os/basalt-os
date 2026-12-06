#!/usr/bin/env bash
# Build the basalt-agent RPMs (binary, -selinux, source) in a Fedora
# container and copy them next to the other packages ($BUILD_DIR/rpms/<fedora>/),
# where `make repo` signs and publishes them.
#
#   packages/basalt-agent/build.sh          build
#   packages/basalt-agent/build.sh test     go vet + go test in the container only
source "$(dirname "$0")/../../scripts/lib.sh"
pkg="$REPO_ROOT/packages/basalt-agent"
ver="$(awk '/^Version:/ {print $2}' "$pkg/basalt-agent.spec")"
# Go: the official release pinned in scripts/go-toolchain.conf (checksum
# verified, scripts/lib.sh go_toolchain), not Fedora's golang, which can lag
# behind Go's security releases. go.mod must name the same version.
go_mod_check "$pkg"
tarball="$(go_toolchain)"

work="$(mktemp -d)"
trap 'sudo rm -rf "$work"' EXIT
mkdir -p "$work/SOURCES" "$work/SPECS"
tar -C "$pkg" --owner=0 --group=0 --sort=name --exclude=./bin --exclude='*.pp' --exclude='*.pp.bz2' \
  --exclude=./selinux/tmp -czf "$work/SOURCES/basalt-agent-$ver.tar.gz" .
cp -p "$pkg/basalt-agent.spec" "$work/SPECS/"

mode="${1:-build}"
log "basalt-agent $ver: $mode in $FEDORA_IMAGE (Go $GO_VERSION)"
in_fedora -v "$work:/rpmbuild" -v "$tarball:/go.tar.gz:ro" -e MODE="$mode" -e VER="$ver" "$FEDORA_IMAGE" bash -euc '
  dnf -q -y install rpm-build systemd systemd-rpm-macros systemd-devel gcc selinux-policy-devel make bzip2 appstream >/dev/null 2>&1 ||
    { echo "dnf install failed"; exit 1; }
  tar -C /opt -xzf /go.tar.gz
  export PATH=/opt/go/bin:$PATH GOTOOLCHAIN=local
  if [ "$MODE" = test ]; then
    mkdir -p /src && tar -C /src -xzf /rpmbuild/SOURCES/basalt-agent-$VER.tar.gz && cd /src
    GOFLAGS=-mod=mod GOTOOLCHAIN=local GOPROXY=off go vet ./... && GOFLAGS=-mod=mod GOTOOLCHAIN=local GOPROXY=off go test ./...
    exit
  fi
  rpmbuild --define "_topdir /rpmbuild" -ba /rpmbuild/SPECS/basalt-agent.spec >/rpmbuild/build.log 2>&1 || exit 1
  grep -E "^ok|^---|FAIL" /rpmbuild/build.log || true
' || rpmbuild_failed basalt-agent "$work/build.log"
[[ "$mode" == test ]] && exit 0
mkdir -p "$RPM_DIR"
sudo find "$work/RPMS" "$work/SRPMS" -name "basalt-agent*.rpm" -exec cp {} "$RPM_DIR/" \;
sudo chown -R "$(id -u):$(id -g)" "$RPM_DIR"
find "$RPM_DIR" -name "basalt-agent*.rpm" -printf "%P  %s bytes\n" | sort
