#!/usr/bin/env bash
# Build the Basalt OS live installer ISO.
#
#   packages/basalt-installer/live/build-live.sh
#
# 1. mkosi (live/mkosi.conf) installs a Fedora 44 system with the Basalt
#    packages and the installer from the signed repository in REPO_DIR
#    (served to mkosi on the container's loopback; packages and metadata are
#    signature checked) into a directory tree.
# 2. The tree becomes LiveOS/squashfs.img, an EROFS image whose SELinux
#    labels come from the tree's own policy (mkfs.erofs --file-contexts;
#    the build host's labels and policy play no part). dracut's
#    dmsquash-live (initrd made in mkosi.finalize.chroot) copies it to
#    memory (rd.live.ram) and boots it under a tmpfs overlay, like Fedora's
#    live media: the medium can be removed, and the live system runs
#    SELinux enforcing. The build checks a few labels in the image.
# 3. The ISO holds Fedora's signed shim, GRUB and kernel (taken from the
#    tree, unmodified) in an EFI system partition image, so it boots with
#    Secure Boot on; the Basalt repository travels on it too (the "media"
#    repository of the installer). UEFI only, hybrid (CD or USB stick).
#
# LIVE_PROFILE=desktop builds the live desktop instead (live/desktop/: the
# Basalt desktop edition with a live user, the graphical installer as an
# app of the session; it needs basalt-desktop and its packages in REPO_DIR,
# and runs from the medium rather than from memory).
#
# LIVE_SOURCE selects where the Basalt packages come from:
# - local (default): the signed repository in REPO_DIR (a lab or CI build;
#   for the desktop profile it also holds the basalt-testing packages);
# - obpkg: the published repositories on https://obpkg.org, mirrored
#   byte-identical and verified by scripts/release/mirror-published.sh into
#   $BUILD_DIR/obpkg/ (basalt, and basalt-testing for a development
#   desktop): the image and its media repositories then hold only packages
#   signed with the OpenBasalt release key. The media carries basalt/repo
#   (basalt) and basalt/testing (basalt-testing), which the installer reads
#   for plans with repos.testing;
# - staging: a signed basalt tree that is not published yet
#   (LIVE_STAGING_DIR, the OUT_DIR of scripts/release/sign.sh, whose
#   SIGNED-OK lists every file), checked against SIGNED-OK and installed
#   with the keys in LIVE_STAGING_KEY (default the release key), so a
#   release candidate is built and tested before the channel is promoted
#   (docs/versioning.md, Releasing an image).
#
# Release builds: BASALT_STAGE other than dev (alpha.N, beta.N, rc.N,
# final; dev is the default, so a plain build is never a release). A
# release image installs from the official channel only: the live system
# and the installed system have basalt (and basalt-tools) on and
# basalt-testing off, the media carries no basalt/testing, and the
# desktop plan has repos.testing false. It must come from obpkg or staging
# (signed trees, never a local REPO_DIR), and the build stops unless the
# image's basalt-release says the same stage (/etc/os-release). A staging
# tree signed with a throwaway test key gets the name suffix "testkey"
# unless LIVE_NAME is set, and scripts/release/sign-iso.sh refuses any
# image with a suffix. A development desktop build keeps basalt-testing on
# (LIVE_TESTING=0 turns it off), because the desktop set was published
# there first.
#
# Variables: REPO_DIR (signed repository, required with LIVE_SOURCE=local),
# LIVE_STAGING_DIR and LIVE_STAGING_KEY (LIVE_SOURCE=staging), LIVE_TESTING
# (0 or 1, development builds only),
# LIVE_CMDLINE (extra kernel arguments, e.g. basalt.inst.repo=URL),
# LIVE_PLANS (directory of plan files copied to /basalt/plans on the media;
# the desktop profile defaults to live/desktop/plans), LIVE_NAME (ISO name
# suffix for test variants), LIVE_TIMEOUT (GRUB menu seconds, default 5).
# Version and stage come from scripts/lib.sh (VERSION, BASALT_STAGE,
# BASALT_BUILD; docs/versioning.md).
# Output: $BUILD_DIR/live/basalt-os-<version>-<edition>-<arch>[-<name>].iso
# (edition server for the installer image, desktop for the live desktop)
# and $BUILD_DIR/live/SHA256SUMS over the images of that version, and
# <image>.provenance next to each: the source mode, the sha256 of each
# repomd.xml the image was built from (and of the staging SIGNED-OK).
source "$(dirname "$0")/../../../scripts/lib.sh"
live="$REPO_ROOT/packages/basalt-installer/live"
: "${LIVE_CMDLINE:=}"
: "${LIVE_PLANS:=}"
: "${LIVE_NAME:=}"
: "${LIVE_TIMEOUT:=5}"
: "${LIVE_PROFILE:=}"
: "${LIVE_SOURCE:=local}"
label=BASALT-INST
case "$LIVE_PROFILE" in
  "") edition=server ;;
  desktop) edition=desktop ;;
  *) die "LIVE_PROFILE must be empty or desktop" ;;
esac
# A release build (docs/versioning.md): any stage but dev.
release=0
[[ "$BASALT_STAGE" != dev ]] && release=1
# basalt-testing on the live and the installed system: a development
# desktop only (the desktop set was published there first).
if [[ "$LIVE_PROFILE" == desktop && $release == 0 ]]; then
  : "${LIVE_TESTING:=1}"
else
  : "${LIVE_TESTING:=0}"
fi
[[ "$LIVE_TESTING" == 0 || "$LIVE_TESTING" == 1 ]] || die "LIVE_TESTING must be 0 or 1"
[[ $release == 0 || "$LIVE_TESTING" == 0 ]] ||
  die "a release image ($BASALT_STAGE) installs from the official channel only: LIVE_TESTING=1 is for development builds"
[[ $release == 0 || "$LIVE_SOURCE" != local ]] ||
  die "a release image ($BASALT_STAGE) is built from signed trees: LIVE_SOURCE=obpkg, or LIVE_SOURCE=staging before a promotion"
# Nothing on the media or the boot line may point a release image
# elsewhere: no plan that turns basalt-testing on, no other repository.
if [[ $release == 1 ]]; then
  case " $LIVE_CMDLINE " in
    *" basalt.inst.repo="*) die "a release image ($BASALT_STAGE) installs from the media and the official channel: remove basalt.inst.repo= from LIVE_CMDLINE" ;;
  esac
  if [[ -n "$LIVE_PLANS" ]]; then
    [[ -d "$LIVE_PLANS" ]] || die "LIVE_PLANS=$LIVE_PLANS is not a directory"
    bad_plans="$(grep -lisE '(^|[[:space:]{,])["'"'"']?testing["'"'"']?[[:space:]]*:[[:space:]]*["'"'"']?(true|yes|on)\b' "$LIVE_PLANS"/* 2>/dev/null || true)"
    [[ -z "$bad_plans" ]] || die "a release image ($BASALT_STAGE) never turns basalt-testing on: repos.testing is true in ${bad_plans//$'\n'/ }"
  fi
fi
# The repositories the image is built from, for the provenance file next
# to the ISO (sign-iso.sh and upload.sh check it against obpkg.org).
prov=()
# basalt-testing, as its own repository (obpkg); empty when REPO_DIR holds it.
testing_dir=""
source_mode="$LIVE_SOURCE"
case "$LIVE_SOURCE" in
  local) ;;
  obpkg)
    REPO_DIR="$BUILD_DIR/obpkg/basalt"
    OB_REPO=basalt "$REPO_ROOT/scripts/release/mirror-published.sh" "$REPO_DIR"
    # The mirror is byte-identical: this is the published repomd.xml.
    prov+=("repomd: basalt/$FEDORA_RELEASE/$ARCH/repodata/repomd.xml $(sha256sum "$REPO_DIR/$FEDORA_RELEASE/$ARCH/repodata/repomd.xml" | cut -d' ' -f1)")
    if [[ "$LIVE_PROFILE" == desktop && "$LIVE_TESTING" == 1 ]]; then
      testing_dir="$BUILD_DIR/obpkg/basalt-testing"
      OB_REPO=basalt-testing "$REPO_ROOT/scripts/release/mirror-published.sh" "$testing_dir"
      prov+=("repomd: basalt-testing/$FEDORA_RELEASE/$ARCH/repodata/repomd.xml $(sha256sum "$testing_dir/$FEDORA_RELEASE/$ARCH/repodata/repomd.xml" | cut -d' ' -f1)")
    fi ;;
  staging)
    # A signed basalt tree (scripts/release/sign.sh OUT_DIR), exactly as
    # SIGNED-OK lists it; dnf checks every signature again in mkosi.
    : "${LIVE_STAGING_DIR:?LIVE_SOURCE=staging needs LIVE_STAGING_DIR (the OUT_DIR of scripts/release/sign.sh)}"
    : "${LIVE_STAGING_KEY:=$REPO_ROOT/packages/basalt-release/RPM-GPG-KEY-basalt}"
    staged="$(cd "$LIVE_STAGING_DIR" && pwd)" || die "no $LIVE_STAGING_DIR"
    [[ -f "$staged/SIGNED-OK" ]] || die "$staged/SIGNED-OK missing: sign the staging tree with scripts/release/sign.sh"
    [[ "$(awk '/^repo: / {print $2}' "$staged/SIGNED-OK")" == basalt ]] ||
      die "$staged is not a basalt tree (SIGNED-OK repo: line): a release image installs from the official channel"
    listed="$(grep -E '^[0-9a-f]{64}  basalt/' "$staged/SIGNED-OK")"
    (cd "$staged" && sha256sum -c --quiet <<<"$listed") || die "the staging tree changed after it was signed"
    [[ "$(awk '{print $2}' <<<"$listed" | sort)" == "$(cd "$staged" && find basalt -type f | sort)" ]] ||
      die "files in $staged/basalt and SIGNED-OK differ"
    grep -q 'BEGIN PGP PUBLIC KEY BLOCK' "$LIVE_STAGING_KEY" || die "$LIVE_STAGING_KEY is not an armored public key"
    if [[ "$(awk '/^mode: / {print $2}' "$staged/SIGNED-OK")" == test-key ]]; then
      source_mode="staging (throwaway test key)"
      [[ -n "$LIVE_NAME" ]] || LIVE_NAME=testkey
    fi
    REPO_DIR="$BUILD_DIR/staging/basalt"
    rm -rf "$REPO_DIR" && mkdir -p "$REPO_DIR"
    cp -al "$staged/basalt/$FEDORA_RELEASE" "$REPO_DIR/" 2>/dev/null || cp -a "$staged/basalt/$FEDORA_RELEASE" "$REPO_DIR/"
    cp "$LIVE_STAGING_KEY" "$REPO_DIR/RPM-GPG-KEY-basalt"
    prov+=("staging-signed-ok: $(sha256sum "$staged/SIGNED-OK" | cut -d' ' -f1)"
      "staging-mode: $(awk '/^mode: / {print $2}' "$staged/SIGNED-OK")"
      "repomd: basalt/$FEDORA_RELEASE/$ARCH/repodata/repomd.xml $(sha256sum "$staged/basalt/$FEDORA_RELEASE/$ARCH/repodata/repomd.xml" | cut -d' ' -f1)")
    log "staging tree $staged (signed: $(awk '/^mode: / {print $2}' "$staged/SIGNED-OK"), key $LIVE_STAGING_KEY)" ;;
  *) die "LIVE_SOURCE must be local, obpkg or staging" ;;
esac
if [[ "$LIVE_PROFILE" == desktop ]]; then
  compgen -G "$REPO_DIR/$FEDORA_RELEASE/$ARCH/basalt-desktop-*.rpm" >/dev/null ||
    { [[ -n "$testing_dir" ]] && compgen -G "$testing_dir/$FEDORA_RELEASE/$ARCH/basalt-desktop-*.rpm" >/dev/null; } ||
    die "basalt-desktop is not in $REPO_DIR${testing_dir:+ or $testing_dir} (the desktop profile needs it)"
  if [[ -z "$LIVE_PLANS" ]]; then
    # The desktop plan: repos.testing follows LIVE_TESTING. The file in the
    # tree is the release one (testing: false); a development build gets a
    # copy with testing: true.
    LIVE_PLANS="$live/desktop/plans"
    if [[ "$LIVE_TESTING" == 1 ]]; then
      plans_tmp="$(mktemp -d)"
      trap 'rm -rf "$plans_tmp"' EXIT
      cp "$LIVE_PLANS"/* "$plans_tmp/"
      sed -i 's/^  testing: false$/  testing: true/' "$plans_tmp/default.yaml"
      grep -qx '  testing: true' "$plans_tmp/default.yaml" || die "cannot turn repos.testing on in $LIVE_PLANS/default.yaml"
      chmod 755 "$plans_tmp" && chmod 644 "$plans_tmp"/*
      LIVE_PLANS="$plans_tmp"
    fi
  fi
fi
log "$([[ $release == 1 ]] && echo "release build, stage $BASALT_STAGE" || echo "development build"): packages from $source_mode, basalt-testing $([[ $LIVE_TESTING == 1 ]] && echo on || echo off)"
[[ -d "$REPO_DIR/$FEDORA_RELEASE/$ARCH/repodata" ]] || die "no repository at $REPO_DIR (make repo)"
[[ -f "$REPO_DIR/RPM-GPG-KEY-basalt" ]] || die "no RPM-GPG-KEY-basalt in $REPO_DIR"
ls "$REPO_DIR/$FEDORA_RELEASE/$ARCH"/basalt-installer-gui-*.rpm >/dev/null 2>&1 ||
  die "basalt-installer is not in $REPO_DIR (packages/basalt-installer/build.sh, then make repo)"

out="$BUILD_DIR/live"
name="$(iso_name "$edition" "$LIVE_NAME")"
mkdir -p "$out" "$BUILD_DIR/cache/mkosi"
plans=/dev/null
[[ -n "$LIVE_PLANS" ]] && plans="$LIVE_PLANS"

tools="localhost/basalt-live-tools:$FEDORA_RELEASE-2"
if ! $PODMAN image exists "$tools"; then
  log "building $tools"
  printf 'FROM %s\nRUN dnf -y install mkosi xorriso dosfstools mtools erofs-utils attr python3 dnf5 rpm systemd-container util-linux && dnf clean all\n' "$FEDORA_IMAGE" |
    $PODMAN build --network=host -q -t "$tools" -f - >/dev/null
fi

log "building $name.iso"
$PODMAN run --rm --privileged --network=host --security-opt label=disable \
  -v "$live:/live:ro" -v "$REPO_DIR:/repo:ro" -v "$out:/out" -v "$BUILD_DIR/cache/mkosi:/cache" \
  -v "$plans:/plans:ro" -v "${testing_dir:-/dev/null}:/testing:ro" \
  -e NAME="$name" -e LABEL="$label" -e VERSION="$BASALT_FULL_VERSION" -e RELEASE="$FEDORA_RELEASE" \
  -e CMDLINE_EXTRA="$LIVE_CMDLINE" -e TIMEOUT="$LIVE_TIMEOUT" -e PROFILE="$LIVE_PROFILE" \
  -e TESTING="$LIVE_TESTING" -e RELEASE_BUILD="$release" -e STAGE="$BASALT_STAGE" \
  "$tools" bash -euo pipefail -c '
    # A free port: other builds on the same host share the network namespace.
    port=$(python3 -c "import socket; s=socket.socket(); s.bind((\"127.0.0.1\", 0)); print(s.getsockname()[1])")
    # /basalt is the Basalt repository, /testing basalt-testing when it is a
    # repository of its own (LIVE_SOURCE=obpkg).
    mkdir -p /tmp/www && ln -s /repo /tmp/www/basalt
    [ -d /testing ] && ln -s /testing /tmp/www/testing
    python3 -m http.server "$port" --bind 127.0.0.1 --directory /tmp/www >/tmp/http.log 2>&1 &
    trap "kill $! 2>/dev/null || true" EXIT

    # Repositories for mkosi: Fedora (from this container) and Basalt.
    sb=/tmp/sandbox
    mkdir -p "$sb/etc/yum.repos.d" "$sb/etc/pki/rpm-gpg"
    cp /etc/yum.repos.d/fedora.repo /etc/yum.repos.d/fedora-updates.repo "$sb/etc/yum.repos.d/"
    cp /etc/pki/rpm-gpg/RPM-GPG-KEY-fedora-* "$sb/etc/pki/rpm-gpg/"
    cp /repo/RPM-GPG-KEY-basalt "$sb/etc/pki/rpm-gpg/RPM-GPG-KEY-basalt"
    printf "[basalt]\nname=Basalt OS\nbaseurl=http://127.0.0.1:%s/basalt/\$releasever/\$basearch/\ngpgcheck=1\nrepo_gpgcheck=1\ngpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-basalt\n" "$port" \
      >"$sb/etc/yum.repos.d/basalt.repo"
    if [ -d /testing ]; then
      # Same key: one packages subkey signs every Basalt repository.
      cmp -s /testing/RPM-GPG-KEY-basalt /repo/RPM-GPG-KEY-basalt || { echo "basalt-testing has another key" >&2; exit 1; }
      printf "[basalt-testing]\nname=Basalt OS testing\nbaseurl=http://127.0.0.1:%s/testing/\$releasever/\$basearch/\ngpgcheck=1\nrepo_gpgcheck=1\ngpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-basalt\n" "$port" \
        >>"$sb/etc/yum.repos.d/basalt.repo"
    fi

    # The Basalt repository changes between builds (re-signed packages):
    # never reuse its cached metadata or packages.
    find /cache -path "*libdnf5/basalt*" -prune -exec rm -rf {} + 2>/dev/null || true
    rm -rf /tmp/build && mkdir -p /tmp/build && cp -a /live/. /tmp/build/ && cd /tmp/build
    rm -rf /tmp/build/desktop
    if [ "$PROFILE" = desktop ]; then
      # The desktop profile: more packages (mkosi.conf.d) and files on top
      # of the installer image (finalize-desktop runs from mkosi.finalize.chroot).
      mkdir -p mkosi.conf.d && cp -a /live/desktop/mkosi.conf.d/. mkosi.conf.d/
      cp -a /live/desktop/mkosi.extra/. mkosi.extra/
      # basalt-testing on the live system: development builds only.
      [ "$TESTING" = 1 ] || rm -f mkosi.extra/etc/dnf/repos.override.d/50-basalt-live-desktop.repo
    fi
    mkosi --sandbox-tree="$sb" --output-directory=/tmp/out --cache-directory=/cache --workspace-directory=/tmp \
      --force build >/tmp/mkosi.log 2>&1 || { tail -60 /tmp/mkosi.log; cp /tmp/mkosi.log "/out/$NAME.mkosi.log"; exit 1; }
    cp /tmp/mkosi.log "/out/$NAME.mkosi.log"
    tree=/tmp/out/basalt-live
    cp /tmp/out/basalt-live.manifest /out/$NAME.manifest.json 2>/dev/null || true
    # A release image says its stage (basalt-release built with the same
    # BASALT_STAGE) and has only the official channel on.
    if [ "$RELEASE_BUILD" = 1 ]; then
      for f in "$tree"/usr/lib/os-release.d/os-release-*; do
        grep -qx "BASALT_STAGE=$STAGE" "$f" ||
          { echo "$(basename "$f"): $(grep "^BASALT_STAGE=" "$f"), not $STAGE: build basalt-release with BASALT_STAGE=$STAGE and publish it first" >&2; exit 1; }
      done
      ls "$tree"/etc/dnf/repos.override.d/*.repo >/dev/null 2>&1 && grep -l "^enabled=1" "$tree"/etc/dnf/repos.override.d/*.repo >&2 &&
        { echo "a release image turns on no extra repository" >&2; exit 1; }
      grep -h "^PRETTY_NAME=" "$tree/usr/lib/os-release"
    fi

    kver="$(ls "$tree/usr/lib/modules" | sort -V | tail -1)"
    iso=/tmp/iso
    rm -rf "$iso" && mkdir -p "$iso/images" "$iso/LiveOS" "$iso/basalt/repo"
    cp "$tree/usr/lib/modules/$kver/vmlinuz" "$iso/images/vmlinuz"
    [ -s "$tree/boot/initrd-live.img" ] || { echo "no live initrd (mkosi.finalize.chroot)" >&2; exit 1; }
    cp "$tree/boot/initrd-live.img" "$iso/images/initrd.img"

    # Fedora signed boot chain, unmodified: shim as the removable-media
    # loader, GRUB and MokManager next to it, our menu.
    efisrc="$tree/boot/efi/EFI"
    [ -f "$efisrc/BOOT/BOOTX64.EFI" ] && [ -f "$efisrc/fedora/grubx64.efi" ] || { echo "signed shim/GRUB not found in the tree" >&2; exit 1; }
    # enforcing=1: a live system that cannot load the policy does not boot.
    # The desktop runs from the medium (a desktop image is too large to
    # copy to memory on modest machines); the installer image from memory.
    live_args="rd.live.ram=1" menu=/live/grub.cfg.in
    # fbcon=nodefer on the desktop: the framebuffer console takes over the
    # screen as soon as the GPU driver loads, not at the first text written
    # to it. Deferred, that text was the start of the live session on tty1
    # (the live user logs in automatically), and the takeover then reran
    # systemd-vconsole-setup after tty1 already belonged to the live user:
    # loadkeys, which may not override file permissions, could not open it
    # and SELinux logged two dac_override denials at every boot.
    [ "$PROFILE" = desktop ] && live_args="fbcon=nodefer" menu=/live/desktop/grub.cfg.in
    cmdline="root=live:CDLABEL=$LABEL quiet rd.live.image $live_args rd.live.overlay.overlayfs=1 enforcing=1 systemd.firstboot=off systemd.getty_auto=0 console=tty0 console=ttyS0,115200n8 $CMDLINE_EXTRA"
    cmdline="$(echo "$cmdline" | tr -s " ")"
    # The GRUB theme from the tree (basalt-grub2-theme) goes on the ISO, and
    # its block into the menu: GRUB reads it from the ISO file system (root).
    # basalt-grub2-theme 0.2.0 or later: its basalt-theme.cfg is a template
    # with @THEME_DIR@ and draws its text with the font inside Fedora'"'"'s
    # signed GRUB. An older one (0.1.0 looked for the theme next to GRUB on
    # the EFI image and loaded font files, which Secure Boot refuses) left
    # the live menu as plain text, so the build stops instead.
    themes="$tree/usr/share/basalt/grub2"
    [ -f "$themes/basalt-theme.cfg" ] && [ -f "$themes/themes/basalt/theme.txt" ] ||
      { echo "the GRUB theme is missing from the image (basalt-grub2-theme)" >&2; exit 1; }
    grep -q "@THEME_DIR@" "$themes/basalt-theme.cfg" ||
      { echo "basalt-grub2-theme in the repository is older than 0.2.0: the live menu would have no theme" >&2; exit 1; }
    mkdir -p "$iso/boot/grub2/themes"
    cp -r "$themes/themes/basalt" "$iso/boot/grub2/themes/"
    sed -e "s|@THEME_DIR@|(\$root)/boot/grub2/themes/basalt|" "$themes/basalt-theme.cfg" | grep -v "^#" >/tmp/theme.cfg
    sed -e "s|@LABEL@|$LABEL|" -e "s|@VERSION@|$VERSION|g" -e "s|@CMDLINE@|$cmdline|g" -e "s|@TIMEOUT@|$TIMEOUT|" \
      -e "/^@THEME@\$/{r /tmp/theme.cfg" -e "d}" "$menu" >/tmp/grub.cfg
    img="$iso/images/efiboot.img"
    mkfs.vfat -C -n BASALTEFI "$img" 8192 >/dev/null
    mmd -i "$img" ::/EFI ::/EFI/BOOT
    mcopy -i "$img" "$efisrc/BOOT/BOOTX64.EFI" ::/EFI/BOOT/BOOTX64.EFI
    mcopy -i "$img" "$efisrc/fedora/grubx64.efi" ::/EFI/BOOT/grubx64.efi
    [ -f "$efisrc/fedora/mmx64.efi" ] && mcopy -i "$img" "$efisrc/fedora/mmx64.efi" ::/EFI/BOOT/mmx64.efi
    mcopy -i "$img" /tmp/grub.cfg ::/EFI/BOOT/grub.cfg
    mkdir -p "$iso/EFI/BOOT" && cp /tmp/grub.cfg "$iso/EFI/BOOT/grub.cfg"

    # The live system: everything but what only the ISO needs, labeled
    # with the policy of the image itself (file_contexts plus the live-only
    # file_contexts.local: the installer runs in install_t).
    rm -rf "$tree/boot/efi"/* "$tree/boot/initrd-live.img" "$tree/usr/lib/modules/$kver/vmlinuz" \
      "$tree/var/cache/"* "$tree/var/lib/dnf" 2>/dev/null || true
    fc="$tree/etc/selinux/targeted/contexts/files"
    [ -f "$tree/etc/selinux/targeted/policy/policy.$(ls "$tree/etc/selinux/targeted/policy" | sed -n "s/^policy\.//p" | sort -n | tail -1)" ] ||
      { echo "no compiled SELinux policy in the tree" >&2; exit 1; }
    # file_contexts.homedirs: the home of the live desktop user.
    cat "$fc/file_contexts" "$fc/file_contexts.local" $([ -f "$fc/file_contexts.homedirs" ] && echo "$fc/file_contexts.homedirs") >/tmp/file_contexts
    mkfs.erofs --quiet -zlzma -C1048576 --all-root --file-contexts=/tmp/file_contexts \
      "$iso/LiveOS/squashfs.img" "$tree" >/tmp/erofs.log 2>&1 || { cat /tmp/erofs.log >&2; exit 1; }

    # The labels the live system depends on, read back from the image.
    # Read through the build host kernel, so only types the host policy
    # knows (Fedora ones) read back as written; a type of a Basalt module
    # shows as unlabeled_t here and is checked on the booted image instead.
    mkdir -p /tmp/check && mount -t erofs -o ro,loop "$iso/LiveOS/squashfs.img" /tmp/check
    bad=0
    for want in /:root_t /usr/lib/systemd/systemd:init_exec_t /usr/bin/bash:shell_exec_t \
                /etc/shadow:shadow_t /usr/bin/basalt-installer:install_exec_t /usr/bin/cage:bin_t \
                $([ "$PROFILE" = desktop ] && echo /home/basalt:user_home_dir_t /usr/bin/sway:bin_t); do
      f="${want%%:*}" t="${want##*:}"
      got="$(getfattr --absolute-names --only-values -h -n security.selinux "/tmp/check$f" 2>&1 | tr -d "\\0")"
      case "$got" in *":$t:"*) echo "label $f: $got" ;; *) echo "label $f: $got (expected $t)" >&2; bad=1 ;; esac
    done
    # The live desktop must carry the GPU firmware real hardware needs
    # (intel-gpu-firmware, amd-gpu-firmware, nvidia-gpu-firmware): without
    # it i915 declares recent Intel GPUs wedged and the session never
    # starts, while virtual GPUs need none, so no VM test notices. One file
    # per family, compressed or not: Intel GuC and Alder/Raptor Lake-S DMC,
    # any amdgpu file, nouveau GSP for Turing, Ampere and Ada (the Ada one
    # is a symbolic link to the Ampere file, followed here).
    fwbad=0
    if [ "$PROFILE" = desktop ]; then
      fwdir=/tmp/check/usr/lib/firmware
      for fw in i915/tgl_guc_70.bin i915/adls_dmc_ver2_01.bin "amdgpu/*.bin" \
                "nvidia/tu102/gsp/gsp-*.bin" "nvidia/ga102/gsp/gsp-*.bin" "nvidia/ad102/gsp/gsp-*.bin"; do
        got=""
        for f in $fwdir/$fw $fwdir/$fw.*; do [ -s "$f" ] && { got="${f#$fwdir/}"; break; }; done
        if [ -n "$got" ]; then echo "firmware $fw: $got"; else echo "firmware $fw: missing" >&2; fwbad=1; fi
      done
    fi
    umount /tmp/check
    [ "$bad" = 0 ] || { echo "SELinux labels missing in the live image" >&2; exit 1; }
    [ "$fwbad" = 0 ] || { echo "GPU firmware missing in the live desktop image (live/desktop/mkosi.conf.d)" >&2; exit 1; }

    # The Basalt repository (the installer reads it as "media") and plans.
    cp -a "/repo/$RELEASE" "$iso/basalt/repo/"
    cp /repo/RPM-GPG-KEY-basalt "$iso/basalt/"
    if [ -d /testing ]; then mkdir -p "$iso/basalt/testing" && cp -a "/testing/$RELEASE" "$iso/basalt/testing/"; fi
    if [ -d /plans ] && [ -n "$(ls -A /plans 2>/dev/null)" ]; then mkdir -p "$iso/basalt/plans" && cp /plans/* "$iso/basalt/plans/"; fi

    xorriso -as mkisofs -quiet -iso-level 3 -full-iso9660-filenames -joliet -joliet-long -rational-rock \
      -volid "$LABEL" -partition_offset 16 \
      -append_partition 2 C12A7328-F81F-11D2-BA4B-00A0C93EC93B "$img" -appended_part_as_gpt \
      -e --interval:appended_partition_2:all:: -no-emul-boot \
      -output "/out/$NAME.iso" "$iso"
    du -m "$iso/LiveOS/squashfs.img" "$iso/images/initrd.img" "$iso/images/vmlinuz" | sed "s|$iso/||"
  '
sudo chown "$(id -u):$(id -g)" "$out/$name".* 2>/dev/null || true
# SHA256SUMS over every image of this version in the output directory
# (docs/versioning.md; the release signer signs that file).
(cd "$out" && find . -maxdepth 1 -name "basalt-os-$BASALT_FULL_VERSION-*.iso" -printf '%P\n' | sort | xargs -d '\n' sha256sum >SHA256SUMS)
# Provenance: which signed repositories this image was built from.
# sign-iso.sh carries it to the release tree and upload.sh refuses to
# publish the image while obpkg.org serves another repomd.xml for any of
# them (docs/publishing.md, Order of a release).
[[ "$LIVE_SOURCE" == local ]] &&
  prov+=("repomd: local $(sha256sum "$REPO_DIR/$FEDORA_RELEASE/$ARCH/repodata/repomd.xml" | cut -d' ' -f1)")
{
  echo "# Basalt OS image provenance (packages/basalt-installer/live/build-live.sh)"
  echo "image: $name.iso"
  echo "image-sha256: $(sha256sum "$out/$name.iso" | cut -d' ' -f1)"
  echo "version: $BASALT_FULL_VERSION"
  echo "stage: $BASALT_STAGE"
  echo "source: $LIVE_SOURCE"
  echo "testing: $LIVE_TESTING"
  echo "commit: $(git -C "$REPO_ROOT" rev-parse HEAD 2>/dev/null || echo unknown)"
  echo "built: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  printf '%s\n' "${prov[@]}"
} >"$out/$name.provenance"
log "ISO: $out/$name.iso ($(du -m "$out/$name.iso" | cut -f1) MiB), listed in $out/SHA256SUMS"
