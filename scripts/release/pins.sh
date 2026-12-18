# obpkg/metadata-pins: the published repomd.xml files that metadata-renew.sh
# and renew-sign.sh may renew (docs/publishing.md, Metadata renewal).
# Source it after scripts/lib.sh, do not execute it.
# shellcheck shell=bash
#
# One line per repomd.xml:
#   <sha256>  <repo>/<releasever>/<arch or source>/repodata/repomd.xml  <revision>
# The revision is the <revision> of that repomd.xml (createrepo_c writes the
# time it made the metadata), so an older repomd.xml put back in the bucket
# shows up as older, not only as different.

PIN_PATH_RE='^(basalt|basalt-tools|basalt-testing|basalt-nonfree|basalt-nonfree-testing)/[0-9]+/(x86_64|aarch64|source)/repodata/repomd\.xml$'

# repomd_revision FILE: the <revision> of a repomd.xml, 0 without one or
# with one that is not a plain number without a leading zero (so it never
# counts as newer than a pin: fail closed).
repomd_revision() {
  local r
  r="$(sed -n 's:.*<revision>\([0-9]*\)</revision>.*:\1:p' "$1" | head -1)"
  [[ "$r" =~ ^[1-9][0-9]{0,11}$ ]] || r=0
  echo "$r"
}

# revision_date REVISION: the revision as a date (UTC).
revision_date() {
  if [[ "$1" =~ ^[1-9][0-9]*$ ]]; then date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; else echo "no revision"; fi
}

# pin_parse LINE: sets pin_sum, pin_path and pin_rev (empty when a pin made
# before revisions were recorded has none); 1 for a blank line or a comment;
# dies on a bad line.
pin_parse() {
  local extra
  pin_sum="" pin_path="" pin_rev="" extra=""
  read -r pin_sum pin_path pin_rev extra <<<"$1"
  [[ -z "$pin_sum" || "$pin_sum" == \#* ]] && return 1
  [[ "$pin_sum" =~ ^[0-9a-f]{64}$ && "$pin_path" =~ $PIN_PATH_RE && -z "$extra" ]] &&
    [[ -z "$pin_rev" || "$pin_rev" =~ ^(0|[1-9][0-9]{0,11})$ ]] || die "bad pin: $1"
  return 0
}

# pins_write FILE: lines "<sha256> <path> <revision>" on stdin, sorted by
# path, under the header.
pins_write() {
  {
    echo "# Published repomd.xml files that metadata-renew.sh and renew-sign.sh may"
    echo "# renew (docs/publishing.md, Metadata renewal): SHA-256, path, revision."
    echo "# Written by upload.sh after each publish and by pin-published.sh; commit every change."
    awk 'NF {printf "%s  %s  %s\n", $1, $2, $3}' | sort -k2,2
  } >"$1"
}
