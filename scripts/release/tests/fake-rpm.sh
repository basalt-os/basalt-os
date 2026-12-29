# Build small fake RPMs for the release tests (sourced, not executed).
# shellcheck shell=bash
#
#   fake_rpm OUT_DIR NAME VERSION RELEASE [PATH CONTENT]
#
# rpmbuild -ba of a noarch package NAME-VERSION-RELEASE that holds one
# file (PATH with CONTENT, default /usr/share/NAME/README); the binary and
# the source RPM land in OUT_DIR. Needs rpmbuild (rpm-build).
fake_rpm() {
  local out="$1" name="$2" ver="$3" rel="$4" path="${5:-/usr/share/$2/README}" content="${6:-$2}"
  local top
  top="$(mktemp -d)"
  mkdir -p "$top"/{SPECS,SOURCES,BUILD,RPMS,SRPMS}
  printf '%s\n' "$content" >"$top/SOURCES/payload"
  cat >"$top/SPECS/$name.spec" <<SPEC
Name: $name
Version: $ver
Release: $rel
Summary: test package
License: Apache-2.0
BuildArch: noarch
Source0: payload
%description
Test package.
%prep
%build
%install
install -Dm0644 %{SOURCE0} %{buildroot}$path
%files
$path
SPEC
  rpmbuild --quiet --define "_topdir $top" --define "dist %{nil}" -ba "$top/SPECS/$name.spec" >/dev/null 2>&1 ||
    { echo "rpmbuild of $name failed" >&2; rm -rf "$top"; return 1; }
  mkdir -p "$out"
  find "$top/RPMS" "$top/SRPMS" -name '*.rpm' -exec cp {} "$out/" \;
  rm -rf "$top"
}
