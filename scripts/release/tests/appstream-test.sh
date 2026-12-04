#!/usr/bin/env bash
# Tests for scripts/release/appstream-catalog.sh and the AppStream metadata
# of the packages in this tree:
# - every packages/**/*.metainfo.xml.in, filled in as its spec fills it,
#   passes appstreamcli validate (warnings fail too);
# - the catalog of a small repository: a desktop application with its icon
#   and a console application, from the newest version of each package
#   only, with the package name on each component; a second run gives the
#   same checksum-named files; a repository without metadata gets no
#   records; dnf fetches the catalog through the repository metadata.
#
#   scripts/release/tests/appstream-test.sh
#
# Needs rpm-build, createrepo_c, appstream-compose (appstreamcli), python3,
# cpio and dnf: the CI lint container has them. No network.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/../../.." && pwd)"
catalog="$here/../appstream-catalog.sh"
for t in appstreamcli rpmbuild createrepo_c python3 cpio dnf; do
  command -v "$t" >/dev/null || { echo "appstream-test: $t not installed" >&2; exit 1; }
done

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fails=0 pass=0
ok() { pass=$((pass + 1)); }
fail() { printf 'FAIL %s\n' "$*" >&2; fails=$((fails + 1)); }

# 1. The metadata in the tree. The operating system's id keeps the hyphen of
# basalt-os.org (AppStream derives it from os-release): that warning, and
# only that one, is accepted, as in basalt-release.spec.
while IFS= read -r f; do
  out="$tmp/$(basename "${f%.in}")"
  sed -e 's/@VERSION@/1.0/' -e 's/@DATE@/2026-01-01/' -e 's/@TYPE@/development/' "$f" >"$out"
  if appstreamcli validate --no-net --no-color "$out" >"$tmp/validate.log" 2>&1 ||
    { ! grep -E '^[EW]: ' "$tmp/validate.log" | grep -qv ' cid-rdns-contains-hyphen ' &&
      grep -qE '^W: .* cid-rdns-contains-hyphen ' "$tmp/validate.log"; }; then
    ok
  else
    fail "$f does not validate:"
    cat "$tmp/validate.log" >&2
  fi
done < <(find "$root/packages" -name '*.metainfo.xml.in' | sort)

# 2. A small repository.
svg='<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64" viewBox="0 0 64 64"><rect width="64" height="64" fill="#A3472E"/></svg>'
meta() { # id type extra [summary]
  cat <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<component type="$2">
  <id>$1</id>
  <metadata_license>CC0-1.0</metadata_license>
  <project_license>Apache-2.0</project_license>
  <name>Test $1</name>
  <summary>${4:-A component of the catalog test}</summary>
  <description><p>A component that only exists for the catalog test of the release scripts.</p></description>
  <developer id="org.example"><name>Example</name></developer>
  <url type="homepage">https://example.invalid/</url>
  <categories><category>System</category></categories>
  $3
  <content_rating type="oars-1.1"/>
  <releases><release version="1.0" date="2026-01-01"/></releases>
</component>
EOF
}
mkspec() { # name version body-of-install files
  cat >"$tmp/$1-$2.spec" <<EOF
Name: $1
Version: $2
Release: 1
Summary: catalog test package
License: CC0-1.0
BuildArch: noarch
%description
catalog test package
%install
$3
%files
$4
EOF
  rpmbuild -bb --quiet --define "_topdir $tmp/rpmbuild" "$tmp/$1-$2.spec" >/dev/null 2>&1 || fail "rpmbuild $1-$2"
}
mkdir -p "$tmp/src"
meta org.example.Gui desktop-application '<launchable type="desktop-id">org.example.Gui.desktop</launchable>' 'The old version' >"$tmp/src/gui-1.0.xml"
meta org.example.Gui desktop-application '<launchable type="desktop-id">org.example.Gui.desktop</launchable>' 'The new version' >"$tmp/src/gui-2.0.xml"
meta org.example.cli console-application '<provides><binary>example-cli</binary></provides>' >"$tmp/src/cli.xml"
printf '[Desktop Entry]\nType=Application\nName=Gui\nComment=Test\nExec=true\nIcon=org.example.Gui\nCategories=System;\n' >"$tmp/src/gui.desktop"
printf '%s\n' "$svg" >"$tmp/src/gui.svg"
gui_install="install -Dm644 $tmp/src/gui-%{version}.xml %{buildroot}/usr/share/metainfo/org.example.Gui.metainfo.xml
install -Dm644 $tmp/src/gui.desktop %{buildroot}/usr/share/applications/org.example.Gui.desktop
install -Dm644 $tmp/src/gui.svg %{buildroot}/usr/share/icons/hicolor/scalable/apps/org.example.Gui.svg"
gui_files="/usr/share/metainfo/org.example.Gui.metainfo.xml
/usr/share/applications/org.example.Gui.desktop
/usr/share/icons/hicolor/scalable/apps/org.example.Gui.svg"
mkspec example-gui 1.0 "$gui_install" "$gui_files"
mkspec example-gui 2.0 "$gui_install" "$gui_files"
mkspec example-cli 1.0 "install -Dm644 $tmp/src/cli.xml %{buildroot}/usr/share/metainfo/org.example.cli.metainfo.xml" \
  "/usr/share/metainfo/org.example.cli.metainfo.xml"
mkspec example-plain 1.0 "install -Dm644 /dev/null %{buildroot}/usr/share/example-plain/empty" "/usr/share/example-plain/empty"

repo="$tmp/repo"
mkdir -p "$repo"
cp "$tmp"/rpmbuild/RPMS/noarch/*.rpm "$repo/"
createrepo_c -q "$repo"
if bash "$catalog" "$repo" test-origin >"$tmp/run1.log" 2>&1; then ok; else fail "catalog run"; cat "$tmp/run1.log" >&2; fi
xml="$(find "$repo/repodata" -name '*-appstream.xml.gz' | head -1)"
icons="$(find "$repo/repodata" -name '*-appstream-icons.tar.gz' | head -1)"
if [[ -n "$xml" && -n "$icons" ]]; then ok; else fail "no appstream or appstream-icons file in repodata"; fi
grep -q '<data type="appstream">' "$repo/repodata/repomd.xml" && ok || fail "repomd.xml has no appstream record"
grep -q '<data type="appstream-icons">' "$repo/repodata/repomd.xml" && ok || fail "repomd.xml has no appstream-icons record"
if [[ -n "$xml" ]]; then
  python3 - "$xml" >"$tmp/components" <<'PY' || fail "cannot read the catalog"
import gzip, sys
import xml.etree.ElementTree as ET
root = ET.parse(gzip.open(sys.argv[1])).getroot()
assert root.get("origin") == "test-origin", root.get("origin")
for c in root.findall("component"):
    print(c.get("type"), c.findtext("id"), c.findtext("pkgname"), c.find("icon[@type='cached']") is not None,
          c.findtext("summary"))
PY
  [[ "$(wc -l <"$tmp/components")" == 2 ]] && ok || fail "the catalog does not hold exactly two components: $(cat "$tmp/components")"
  # The desktop application from version 2.0 only (dnf's newest), with its
  # package and its icon.
  grep -qx 'desktop-application org.example.Gui example-gui True The new version' "$tmp/components" && ok ||
    fail "desktop application missing, old, or without its package or icon: $(cat "$tmp/components")"
  grep -qx 'console-application org.example.cli example-cli False A component of the catalog test' "$tmp/components" && ok ||
    fail "console application missing or without its package: $(cat "$tmp/components")"
fi
[[ -n "$icons" ]] && tar -tzf "$icons" | grep -q '^\./64x64/org\.example\.Gui\.png$' && ok || fail "no 64x64 icon in the icons archive"

# A second run replaces the records with identical, identically named files.
before="$(grep -o 'href="[^"]*appstream[^"]*"' "$repo/repodata/repomd.xml" | sort)"
bash "$catalog" "$repo" test-origin >/dev/null 2>&1 || fail "second catalog run"
after="$(grep -o 'href="[^"]*appstream[^"]*"' "$repo/repodata/repomd.xml" | sort)"
[[ -n "$before" && "$before" == "$after" ]] && ok || fail "a second run changed the catalog files: $before / $after"
[[ "$(find "$repo/repodata" -name '*appstream*' | wc -l)" == 2 ]] && ok || fail "stale appstream files left in repodata"

# dnf fetches the catalog through repomd.xml (checksums checked) when asked.
if dnf -q --setopt=reposdir=/nonexistent --setopt=cachedir="$tmp/dnf" --repofrompath="t,file://$repo" --repo=t \
  --setopt=optional_metadata_types=comps,updateinfo,appstream makecache >/dev/null 2>&1 &&
  find "$tmp/dnf" -name '*-appstream.xml.gz' | grep -q .; then
  ok
else
  fail "dnf did not fetch the catalog"
fi

# A repository without AppStream metadata gets no records.
plain="$tmp/plain"
mkdir -p "$plain"
cp "$tmp"/rpmbuild/RPMS/noarch/example-plain-*.rpm "$plain/"
createrepo_c -q "$plain"
bash "$catalog" "$plain" test-origin >/dev/null 2>&1 || fail "catalog run without metadata"
grep -q 'appstream' "$plain/repodata/repomd.xml" && fail "records added to a repository without metadata" || ok

echo "appstream-test: $pass passed, $fails failed"
[[ "$fails" == 0 ]]
