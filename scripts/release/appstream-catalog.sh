#!/usr/bin/env bash
# AppStream catalog of an RPM repository directory, added to its repodata so
# that software centers (GNOME Software, KDE Discover, appstreamcli) list the
# components its packages describe.
#
#   appstream-catalog.sh REPO_DIR ORIGIN
#
# REPO_DIR holds binary RPMs and a repodata/ made by createrepo_c; ORIGIN
# names the repository in the catalog (basalt, basalt-testing, ...; clients
# install the catalog under their own repository id). Run it after
# createrepo_c and BEFORE repomd.xml is signed: it rewrites repomd.xml.
#
# For the newest version of each package that ships AppStream metadata
# (/usr/share/metainfo), it unpacks that metadata with the package's desktop
# files and icons, runs appstreamcli compose on it (validation, cached icons
# at 64x64 and 128x128) and adds the package name to each component. The
# result goes into repodata/ with modifyrepo_c, under checksum-named files
# (so a CDN may cache them like every other repodata blob):
#   appstream        <sha256>-appstream.xml.gz         the catalog
#   appstream-icons  <sha256>-appstream-icons.tar.gz   64x64/ and 128x128/ icons
# Records of an earlier run are replaced, so the step can run again on an
# updated repository. A repository without AppStream metadata gets no
# records. A component that fails validation is left out of the catalog and
# reported; the packages themselves are not affected.
#
# Needs rpm, rpm2cpio, cpio, dnf, python3, appstreamcli compose
# (appstream-compose) and modifyrepo_c (createrepo_c); no network.
# scripts/release/sign.sh and scripts/repo.sh run it in their Fedora
# containers. docs/appstream.md describes the whole flow.
set -euo pipefail

dir="${1:?usage: $0 REPO_DIR ORIGIN}"
origin="${2:?usage: $0 REPO_DIR ORIGIN}"
[[ "$origin" =~ ^[a-z0-9][a-z0-9._-]*$ ]] || { echo "appstream: bad origin $origin" >&2; exit 1; }
[[ -f "$dir/repodata/repomd.xml" ]] || { echo "appstream: no repodata in $dir (run createrepo_c first)" >&2; exit 1; }
dir="$(cd "$dir" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# Drop the records of an earlier run, then any file no record names.
for t in appstream appstream-icons; do
  if grep -q "<data type=\"$t\">" "$dir/repodata/repomd.xml"; then
    modifyrepo_c --remove "$t" "$dir/repodata" >/dev/null
  fi
done
find "$dir/repodata" -maxdepth 1 -name '*-appstream*' -exec sh -c \
  'grep -qF "$(basename "$1")" "$2" || rm -f "$1"' _ {} "$dir/repodata/repomd.xml" \;

# The newest version of each package, from the repository's own metadata
# (dnf prints each location as a URL under the repository).
mapfile -t locs < <(dnf -q repoquery --setopt=reposdir=/nonexistent --setopt=cachedir="$work/dnf" \
  --repofrompath="catalog,file://$dir" --repo=catalog --latest-limit=1 --qf '%{location}\n' 2>/dev/null |
  sed "s|^file://$dir/||" | sort -u)
[[ ${#locs[@]} -gt 0 ]] || { echo "appstream: cannot list the packages of $dir" >&2; exit 1; }

: >"$work/units"
for loc in "${locs[@]}"; do
  f="$dir/$loc"
  [[ -f "$f" ]] || { echo "appstream: $loc is in the metadata but not in $dir" >&2; exit 1; }
  rpm -qp --nosignature --qf '[%{FILENAMES}\n]' "$f" 2>/dev/null |
    grep -qE '^/usr/share/(metainfo|appdata)/[^/]+\.xml$' || continue
  name="$(rpm -qp --nosignature --qf '%{NAME}' "$f" 2>/dev/null)"
  unit="$work/unit/$name"
  mkdir -p "$unit"
  # Only the files compose reads; cpio exits 2 when a pattern matches nothing.
  (cd "$unit" && rpm2cpio "$f" | cpio -idm --quiet --no-absolute-filenames \
    './usr/share/metainfo/*' './usr/share/appdata/*' './usr/share/applications/*' \
    './usr/share/icons/*' './usr/share/pixmaps/*' 2>/dev/null) || true
  [[ -n "$(find "$unit/usr/share" -path '*/share/metainfo/*.xml' -o -path '*/share/appdata/*.xml' 2>/dev/null)" ]] ||
    { echo "appstream: cannot unpack the metadata of $(basename "$f")" >&2; exit 1; }
  # Symbolic links (to files of other packages) are not followed.
  find "$unit" -type l -delete
  printf '%s\n' "$name" >>"$work/units"
done

if [[ ! -s "$work/units" ]]; then
  echo "appstream: no package in $dir ships AppStream metadata; no catalog"
  exit 0
fi

# Compose each package on its own, so every component maps to its package.
mkdir -p "$work/icons"
while read -r name; do
  rc=0
  appstreamcli compose --no-net --no-color --print-report=short --origin="$origin" \
    --result-root="$work/out/$name" --data-dir="$work/out/$name/xml" --icons-dir="$work/icons" \
    --hints-dir="$work/out/$name/hints" "$work/unit/$name" 2>&1 |
    sed 's/\x1b\[[0-9;]*m//g' >"$work/compose.log" || rc=$?
  # Warnings and errors are shown (an error means a component was left
  # out); notes (I:) and progress lines are not, nor the hyphen in the
  # operating system's id, which AppStream derives from basalt-os.org.
  if [[ $rc != 0 ]] || grep -E '^ *[EW]: ' "$work/compose.log" | grep -qv 'asv-cid-rdns-contains-hyphen'; then
    echo "appstream: $name: compose reported problems (exit $rc):" >&2
    grep -vE '^(Processing directory|Composing metadata|Success!|Overview of generated hints)' "$work/compose.log" |
      sed 's/^/  /' >&2
    # The hints say which file and why (the report above names only the
    # tags): the lines around each error or warning tag it raised. Only
    # shown: finding nothing never stops the catalog.
    tags="$(grep -oE '^ *[EW]: [a-z0-9-]+' "$work/compose.log" | awk '{print $2}' | sort -u | paste -sd'|' || true)"
    if [[ -n "$tags" ]]; then
      find "$work/out/$name/hints" -type f -name '*.yaml*' 2>/dev/null | while read -r h; do
        zcat -f "$h" | grep -E -A6 "($tags)" | grep -v 'Explanation:' | head -40 | sed 's/^/    /' >&2 || true
      done || true
    fi
  fi
done <"$work/units"

# One catalog: every composed component, with its package name.
python3 - "$work" "$origin" <<'PY'
import glob, gzip, os, sys
import xml.etree.ElementTree as ET

work, origin = sys.argv[1], sys.argv[2]
root = ET.Element("components", {"version": "1.0", "origin": origin})
count = 0
with open(os.path.join(work, "units")) as fh:
    names = [n.strip() for n in fh if n.strip()]
for name in names:
    for path in sorted(glob.glob(os.path.join(work, "out", name, "xml", "*.xml*"))):
        opener = gzip.open if path.endswith(".gz") else open
        with opener(path, "rb") as fh:
            tree = ET.parse(fh)
        for cpt in tree.getroot().findall("component"):
            for old in cpt.findall("pkgname"):
                cpt.remove(old)
            pkg = ET.Element("pkgname")
            pkg.text = name
            # Right after the id, where catalog readers expect it.
            idx = next((i + 1 for i, c in enumerate(cpt) if c.tag == "id"), 0)
            cpt.insert(idx, pkg)
            root.append(cpt)
            count += 1
ET.indent(root, space="  ")
with open(os.path.join(work, "appstream.xml"), "wb") as out:
    out.write(b'<?xml version="1.0" encoding="UTF-8"?>\n' + ET.tostring(root, encoding="utf-8") + b"\n")
with open(os.path.join(work, "count"), "w") as out:
    out.write("%d\n" % count)
PY
count="$(cat "$work/count")"
if [[ "$count" == 0 ]]; then
  echo "appstream: no valid component in $dir; no catalog" >&2
  exit 0
fi

# Icons by size directory (64x64/NAME.png, 128x128/NAME.png), reproducible:
# the same icons give the same file, so the same checksum name.
tar -C "$work/icons" --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 -cf "$work/appstream-icons.tar" .

# modifyrepo_c compresses both (gz, which every reader handles) and names
# them by checksum.
modifyrepo_c --mdtype=appstream --compress-type=gz "$work/appstream.xml" "$dir/repodata" >/dev/null
modifyrepo_c --mdtype=appstream-icons --compress-type=gz "$work/appstream-icons.tar" "$dir/repodata" >/dev/null
echo "appstream: $count components from $(wc -l <"$work/units") packages in the catalog of $origin"
