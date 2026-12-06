#!/usr/bin/env bash
# Does every Fedora kernel a Basalt OS system can have today have its
# signed NVIDIA module published? A fresh install takes the newest kernel
# of Fedora's updates repository, and nothing holds kernels before the
# driver is installed, so a kernel without its module in basalt-nonfree
# means `basalt drivers` cannot offer the driver on new installs, and
# machines that have it hold the kernel update (docs/nvidia.md, Kernel
# updates). This check needs no key material and no credentials: it reads
# Fedora's repositories and the published basalt-nonfree channels, with
# the public release key, in a Fedora container.
#
#   scripts/release/nonfree-kernels.sh [REPO...]
#
# REPO: basalt-nonfree-testing, basalt-nonfree (default: both), under
# OB_PUBLIC_URL (default https://obpkg.org), for FEDORA_RELEASE and ARCH.
# A channel that is not published (404) is reported and skipped.
#
# It fails when, in a published channel, the newest kernel of Fedora's
# fedora and updates repositories has no module, or kmod-nvidia-open
# follows an older kernel (machines with the driver hold that kernel); and
# when the check cannot run. A kernel of updates-testing without a module
# is a warning: build it before it reaches updates (build-nonfree.sh
# modules with NONFREE_TESTING_KERNELS=1). Run it on a schedule (it is
# meant for a scheduled workflow, like metadata-expiry.sh); under GitHub
# Actions both show as annotations and as lines of the job summary.
source "$(dirname "$0")/../lib.sh"

: "${OB_PUBLIC_URL:=https://obpkg.org}"
: "${OB_RELEASE_PUBKEY:=$REPO_ROOT/packages/basalt-release/RPM-GPG-KEY-basalt}"
repos=()
for a in "$@"; do
  case "$a" in
    basalt-nonfree | basalt-nonfree-testing) repos+=("$a") ;;
    -h | --help) sed -n '2,24p' "$0"; exit 0 ;;
    *) die "unknown argument $a (see --help)" ;;
  esac
done
[[ ${#repos[@]} -gt 0 ]] || repos=(basalt-nonfree-testing basalt-nonfree)
[[ -s "$OB_RELEASE_PUBKEY" ]] || die "no release key at $OB_RELEASE_PUBKEY"

# One container: Fedora's kernels, then each channel's modules and the
# kernel kmod-nvidia-open follows (from its release, see
# packages/nvidia/kmod-nvidia-open.spec). Lines: "fedora K", "testing K",
# "module REPO K", "follows REPO K", "absent REPO", "error REPO TEXT".
out="$(in_fedora -v "$OB_RELEASE_PUBKEY:/release-key.asc:ro" -e URL="$OB_PUBLIC_URL" -e REL="$FEDORA_RELEASE" -e ARCH="$ARCH" \
  -e REPOS="${repos[*]}" "$FEDORA_IMAGE" bash -euc '
  q() { dnf -q -y repoquery --disablerepo="*" "$@" 2>&1; }
  q --enablerepo=fedora --enablerepo=updates --arch "$ARCH" --qf "fedora %{version}-%{release}.%{arch}\n" kernel-core | grep "^fedora " || { echo "error fedora cannot read Fedora kernels"; exit 0; }
  q --enablerepo=updates-testing --arch "$ARCH" --qf "testing %{version}-%{release}.%{arch}\n" kernel-core | grep "^testing " || true
  for r in $REPOS; do
    # Not quiet: only then does dnf print the HTTP status of a repository
    # that does not answer.
    res="$(dnf -y repoquery --repofrompath="$r,$URL/$r/$REL/$ARCH/" --repo="$r" --setopt="$r.gpgcheck=1" --setopt="$r.repo_gpgcheck=1" \
      --setopt="$r.gpgkey=file:///release-key.asc" --setopt="$r.skip_if_unavailable=0" \
      --qf "BASALT-PKG %{name}|%{release}\n" "kmod-nvidia-open" "kmod-nvidia-open-*" 2>&1)" || {
      if grep -q "Status code: 404" <<<"$res"; then echo "absent $r"; else echo "error $r $(grep -m1 -E "Curl error|Status code|signature|Failed" <<<"$res" || echo "dnf failed")"; fi
      continue
    }
    while IFS="|" read -r name rel; do
      [[ "$name" == "BASALT-PKG "* ]] || continue
      name="${name#BASALT-PKG }"
      case "$name" in
        kmod-nvidia-open) echo "follows $r $rel" ;;
        kmod-nvidia-open-*) echo "module $r ${name#kmod-nvidia-open-}" ;;
      esac
    done <<<"$res"
  done')" || die "the check could not run"

annotate() { # annotate error|warning TEXT
  printf '%s: %s\n' "$1" "$2" >&2
  if [[ -n "${GITHUB_ACTIONS:-}" ]]; then
    printf '::%s::%s\n' "$1" "$2"
    [[ -n "${GITHUB_STEP_SUMMARY:-}" ]] && printf -- '- %s: %s\n' "$1" "$2" >>"$GITHUB_STEP_SUMMARY"
  fi
  return 0
}

fail=0
if grep -q '^error fedora' <<<"$out"; then die "cannot read Fedora's kernels"; fi
newest="$(sed -n 's/^fedora //p' <<<"$out" | sort -V | tail -1)"
testing="$(sed -n 's/^testing //p' <<<"$out" | sort -V | tail -1)"
[[ -n "$newest" ]] || die "no Fedora $FEDORA_RELEASE kernel found"
log "Fedora $FEDORA_RELEASE: newest kernel $newest${testing:+, updates-testing $testing}"
for r in "${repos[@]}"; do
  if grep -qx "absent $r" <<<"$out"; then
    log "$r: not published"
    continue
  fi
  if e="$(grep -m1 "^error $r " <<<"$out")"; then
    annotate error "$r: the check could not read it (${e#error "$r" })"; fail=1
    continue
  fi
  mods="$(sed -n "s/^module $r //p" <<<"$out" | sort -V | tr '\n' ' ')"
  # The newest follower: its release is <version>.<release>.<counter>.fcNN.
  follows="$(sed -n "s/^follows $r //p" <<<"$out" | sed -E 's/^(.*)\.([0-9]+)\.[0-9]+\.(fc[0-9]+)$/\1-\2.\3/' | sort -V | tail -1)"
  [[ -n "$follows" ]] && follows="$follows.$ARCH"
  log "$r: modules for ${mods:-no kernel}; kmod-nvidia-open follows ${follows:-nothing}"
  if ! grep -qx "module $r $newest" <<<"$out"; then
    annotate error "$r has no NVIDIA module for $newest, the kernel of Fedora's updates: new installs cannot get the driver (build, sign and publish it, docs/publishing.md)"
    fail=1
  elif [[ "$follows" != "$newest" ]]; then
    annotate error "$r: kmod-nvidia-open follows ${follows:-nothing}, not $newest: machines with the driver hold that kernel update (build-nonfree.sh follower, docs/publishing.md)"
    fail=1
  fi
  if [[ -n "$testing" ]] && ! grep -qx "module $r $testing" <<<"$out"; then
    annotate warning "$r has no NVIDIA module for $testing (updates-testing): build it before that kernel reaches updates"
  fi
done
exit "$fail"
