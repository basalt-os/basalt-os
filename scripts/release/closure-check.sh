#!/usr/bin/env bash
# Check that the desktop resolves from one Basalt repository tree plus
# Fedora: the live desktop image (the Packages of
# packages/basalt-installer/live/mkosi.conf and live/desktop/mkosi.conf.d)
# and an installed desktop (the installer's package set for the desktop
# edition on the standard profile,
# packages/basalt-installer/internal/steps/testdata/packages-desktop-standard.txt,
# which the installer's tests keep equal to what it asks dnf for).
#
#   scripts/release/closure-check.sh [--testing TESTING_TREE] [--key KEY]... [--expect LIST]... TREE
#
# TREE is a basalt repository tree, <releasever>/<arch>/repodata inside:
# sign.sh's OUT_DIR/basalt before an upload (a promotion), or a mirror
# (mirror-published.sh). dnf resolves both package sets in a Fedora
# container against Fedora, its updates and TREE only (basalt-testing
# off), with repo_gpgcheck=1: the metadata signature is checked with KEY
# (default the release key; give a dry run's test key and the release key
# for a tree signed with --test-key). Nothing is downloaded or installed
# (dnf --assumeno). Exit 0 when both resolve.
#
# Output: for each set, OK or the dnf problems, and every package dnf took
# from a Basalt repository, "<name> <version>-<release> <arch> <repo>".
# With --testing TESTING_TREE (basalt-testing as a second repository,
# for example a mirror of it) dnf takes the newest version of each
# package from either; the ones it takes from basalt-testing are what the
# basalt channel still lacks, printed at the end as the list for
# scripts/release/promote.sh. That run proves nothing about the basalt
# channel alone: check the promoted tree again without --testing.
#
# --expect LIST (repeatable; the promotion list and the list of the
# release's new builds, scripts/release/promotions/): resolving is not
# enough, because the basalt channel already holds older builds of many
# of these names. With --expect the check also fails when a listed
# package is not in TREE, when TREE's newest build of it is another
# version, or when dnf resolved another version for either desktop
# (scripts/release/closure-expect.sh).
source "$(dirname "$0")/../lib.sh"

keys=() testing="" expects=()
while [[ $# -gt 1 ]]; do
  case "$1" in
    --testing) testing="$2"; shift 2 ;;
    --key) keys+=("$2"); shift 2 ;;
    --expect) [[ -f "$2" ]] || die "no $2"; expects+=("$2"); shift 2 ;;
    *) break ;;
  esac
done
tree="${1:?usage: $0 [--testing TESTING_TREE] [--key KEY]... TREE}"
tree="$(cd "$tree" && pwd)" || die "no $tree"
[[ -f "$tree/$FEDORA_RELEASE/$ARCH/repodata/repomd.xml" ]] || die "no repository at $tree/$FEDORA_RELEASE/$ARCH"
[[ -f "$tree/$FEDORA_RELEASE/$ARCH/repodata/repomd.xml.asc" ]] || die "$tree is not signed (repomd.xml.asc)"
if [[ -n "$testing" ]]; then
  testing="$(cd "$testing" && pwd)" || die "no $testing"
  [[ -f "$testing/$FEDORA_RELEASE/$ARCH/repodata/repomd.xml" ]] || die "no repository at $testing/$FEDORA_RELEASE/$ARCH"
fi
[[ ${#keys[@]} -gt 0 ]] || keys=("$REPO_ROOT/packages/basalt-release/RPM-GPG-KEY-basalt")
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
chmod 755 "$work"
: >"$work/keys.asc"
for k in "${keys[@]}"; do
  grep -q 'BEGIN PGP PUBLIC KEY BLOCK' "$k" || die "$k is not an armored public key"
  cat "$k" >>"$work/keys.asc"
done

# The package lists: mkosi Packages= blocks (indented lines after the key,
# comments left out), and the installer's golden list.
mkosi_packages() {
  awk '/^Packages=/ {on=1; next} /^[^[:space:]#]/ {on=0} on && $1 !~ /^#/ && NF {print $1}' "$@"
}
live="$REPO_ROOT/packages/basalt-installer/live"
mkosi_packages "$live/mkosi.conf" "$live/desktop/mkosi.conf.d/"*.conf | sort -u >"$work/live.install"
mkosi_packages_remove() { awk '/^RemovePackages=/ {on=1; next} /^[^[:space:]#]/ {on=0} on && $1 !~ /^#/ && NF {print $1}' "$@"; }
mkosi_packages_remove "$live/mkosi.conf" | sort -u >"$work/live.exclude"
golden="$REPO_ROOT/packages/basalt-installer/internal/steps/testdata/packages-desktop-standard.txt"
[[ -f "$golden" ]] || die "$golden missing"
awk '$1 == "install" {print $2}' "$golden" >"$work/installed.install"
awk '$1 == "exclude" {print $2}' "$golden" >"$work/installed.exclude"
[[ -s "$work/live.install" && -s "$work/installed.install" ]] || die "empty package lists"
: >"$work/expect.list"
for e in "${expects[@]}"; do cat "$e" >>"$work/expect.list"; echo >>"$work/expect.list"; done
awk '$0 !~ /^[[:space:]]*(#|$)/ {print $1}' "$work/expect.list" | sort -u >"$work/expect.names"
chmod 644 "$work"/*

log "resolving the live desktop ($(wc -l <"$work/live.install") packages) and an installed desktop ($(wc -l <"$work/installed.install")) against $tree${testing:+ and basalt-testing $testing}"
in_fedora -v "$tree:/repo/basalt:ro" -v "${testing:-/dev/null}:/repo/testing:ro" -v "$work:/work" \
  -e REL="$FEDORA_RELEASE" -e ARCH="$ARCH" "$FEDORA_IMAGE" bash -euc '
  mkdir -p /tmp/repos
  cp /etc/yum.repos.d/fedora.repo /etc/yum.repos.d/fedora-updates.repo /tmp/repos/
  printf "[basalt]\nname=basalt (checked)\nbaseurl=file:///repo/basalt/\$releasever/\$basearch/\ngpgcheck=1\nrepo_gpgcheck=1\ngpgkey=file:///work/keys.asc\n" >/tmp/repos/basalt.repo
  if [ -d /repo/testing ]; then
    printf "[basalt-testing]\nname=basalt-testing\nbaseurl=file:///repo/testing/\$releasever/\$basearch/\ngpgcheck=1\nrepo_gpgcheck=1\ngpgkey=file:///work/keys.asc\n" >>/tmp/repos/basalt.repo
  fi
  # A wide table, one package per line (dnf wraps to the terminal width).
  export COLUMNS=400
  for set in live installed; do
    weak=False
    [ "$set" = installed ] && weak=True
    ex=()
    while read -r e; do ex+=("--exclude=$e"); done </work/$set.exclude
    rc=0
    opts=(--installroot=/tmp/root-$set --releasever=$REL --use-host-config --setopt=reposdir=/tmp/repos)
    # The metadata first, with -y: dnf imports the repository key for
    # repo_gpgcheck only after a yes, and --assumeno below would decline.
    dnf -y "${opts[@]}" makecache >/work/$set.out 2>&1 || rc=$?
    dnf --assumeno "${opts[@]}" --setopt=install_weak_deps=$weak "${ex[@]}" install $(cat /work/$set.install) >>/work/$set.out 2>&1 || rc=$?
    if grep -qE "^Transaction Summary|^Installing:" /work/$set.out && ! grep -qE "Failed to resolve|No match for argument|^Problem" /work/$set.out; then
      echo ok >/work/$set.status
    else
      echo fail >/work/$set.status
    fi
    # Packages from the Basalt repositories: name arch evr repo in the table.
    # (dnf prints the epoch, 0: included; rpm file names leave 0 out).
    awk "\$4 == \"basalt\" || \$4 == \"basalt-testing\" {v = \$3; sub(/^0:/, \"\", v); print \$1, v, \$2, \$4}" /work/$set.out | sort -u >/work/$set.basalt
    echo "dnf exit $rc" >>/work/$set.status
  done
  # The newest build of each expected name in the tree (--expect).
  : >/work/latest
  if [ -s /work/expect.names ]; then
    dnf -q --installroot=/tmp/root-live --releasever=$REL --use-host-config --setopt=reposdir=/tmp/repos --repo basalt \
      repoquery --latest-limit=1 --qf "%{name} %{version}-%{release} %{arch}\n" $(cat /work/expect.names) >/work/latest 2>/work/latest.err ||
      { echo "repoquery failed" >&2; cat /work/latest.err >&2; exit 1; }
  fi'
bad=0
for set in live installed; do
  label="live desktop image"
  [[ "$set" == installed ]] && label="installed desktop (standard profile)"
  if [[ "$(head -1 "$work/$set.status")" == ok ]]; then
    log "$label: resolves ($(wc -l <"$work/$set.basalt") Basalt packages)"
  else
    bad=1
    log "$label: does NOT resolve"
    grep -E "Problem|No match|nothing provides|conflicts|Failed|cannot|error" "$work/$set.out" | head -40 >&2 || tail -40 "$work/$set.out" >&2
  fi
  sed "s/^/  $set: /" "$work/$set.basalt"
done
if [[ -n "$testing" ]]; then
  echo "# to promote from basalt-testing (name version-release arch):"
  cat "$work/live.basalt" "$work/installed.basalt" | awk '$4 == "basalt-testing" {print $1, $2, $3}' | sort -u
fi
[[ $bad == 0 ]] || die "the desktop does not resolve from $tree and Fedora"
if [[ ${#expects[@]} -gt 0 ]]; then
  cat "$work/live.basalt" "$work/installed.basalt" >"$work/resolved"
  "$REPO_ROOT/scripts/release/closure-expect.sh" "$work/expect.list" "$work/latest" "$work/resolved" >&2 ||
    die "$tree does not hold the versions the release expects (${expects[*]})"
  log "every expected package ($(wc -l <"$work/expect.names") names) is the newest build in $tree and the one resolved"
fi
if [[ -n "$testing" ]]; then
  log "the desktop resolves from $tree, basalt-testing and Fedora; check the promoted tree again without --testing"
else
  log "the desktop resolves from $tree and Fedora alone"
fi
