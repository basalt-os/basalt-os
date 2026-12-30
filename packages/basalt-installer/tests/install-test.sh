#!/usr/bin/env bash
# Installer lab test: build a lab live ISO, install it in a QEMU/KVM VM with
# Secure Boot and an emulated TPM through the text or the graphical
# installer, then run the kickstart boot test's checks on the result.
#
#   packages/basalt-installer/tests/install-test.sh iso        lab live ISO (plan on the media)
#   packages/basalt-installer/tests/install-test.sh tui        install via the text installer (serial)
#   packages/basalt-installer/tests/install-test.sh gui        install via the graphical installer (screenshots)
#   packages/basalt-installer/tests/install-test.sh gui2       the same with two displays: the installer takes one
#   packages/basalt-installer/tests/install-test.sh hold       boot the live ISO and keep it running (debugging)
#   packages/basalt-installer/tests/install-test.sh dualboot-home
#                                                            install next to another partition, adopting a LUKS
#                                                            /home with FILES (300000) small files: the /home is
#                                                            left as it was, the relabel takes seconds
#                                                            (OLD_WALK=FILE also times the pre-0.2.5 scan)
#   packages/basalt-installer/tests/install-test.sh othersys-sb
#                                                            Basalt OS on two disks, Secure Boot on: the second
#                                                            install's menu boots the first (REPRODUCE_OLD=1 runs
#                                                            the pre-0.2.6 entry instead and records the halt; OTHER_SHIM_RELEASE=41
#                                                            gives the other system Fedora 41's released shim, 15.8)
#   packages/basalt-installer/tests/install-test.sh clock      the hardware clock in local time next to a Windows
#                                                            layout: the installed system's clock is right
#   packages/basalt-installer/tests/install-test.sh reinstall  a first install cut off by a reset, then a second one
#                                                            over its leftovers (no free space, adopted /home);
#                                                            CUT_AT names the step it is cut at (CUT_NAME tags the run)
#   packages/basalt-installer/tests/install-test.sh kept-home-labels
#                                                            install keeping a /home a system without SELinux
#                                                            wrote (FILES, default 250000, files under an owner
#                                                            the new system does not have): the background pass
#                                                            labels it (stopped once by a reboot, carries on)
#   packages/basalt-installer/tests/install-test.sh kept-home-repair
#                                                            the same install from an ISO built before the pass
#                                                            existed (KEPT_HOME_OLD_ISO), then the update from
#                                                            REPO_DIR labels it; KEPT_HOME_FS=btrfs-luks makes the
#                                                            kept /home btrfs on LUKS2 (default ext4)
#   packages/basalt-installer/tests/install-test.sh new-home-labels
#                                                            a new /home: no pass, nothing waits
#   packages/basalt-installer/tests/install-test.sh kickstart  the same checks on a kickstart install of the same
#                                                            repository (scripts/iso.sh build with SITE_DIR), for comparison
#
# Needs: the signed repository in REPO_DIR with basalt-installer (build.sh,
# make repo), lab keys in LAB_DIR (make lab-keys; the SSH key for root on
# the VM). The lab ISO carries a plan (basalt/plans/default.yaml: the VM's
# disk, TPM unlock, root's lab SSH key, install from the media, power off)
# and a root shell on the second serial port (basalt.inst.debug-shell)
# that the GUI driver uses to read the installer's status; neither is in a
# release ISO. Outputs: $BUILD_DIR/installer-test/<mode>/logs (serial
# consoles, screenshots, summary). Loopback ports: SSH_PORT (2291), REPO_PORT
# (8191).
source "$(dirname "$0")/../../../scripts/lib.sh"
tests="$REPO_ROOT/packages/basalt-installer/tests"
: "${SSH_PORT:=2291}"
: "${REPO_PORT:=8191}"
# Container names start with this (a shared lab host keeps runs apart).
: "${TEST_NAME_PREFIX:=basalt-inst-test}"
iso="$BUILD_DIR/live/$(iso_name server lab).iso"

build_iso() {
  [[ -f "$LAB_DIR/keys/vm_ed25519.pub" ]] || die "no lab SSH key (make lab-keys)"
  local plans
  plans="$(mktemp -d)"
  cat >"$plans/default.yaml" <<EOF
# Lab plan (install-test.sh): the person still reviews it and types the
# disk name; the recovery key is still shown once and acknowledged.
apiVersion: basalt-install-plan/v1
target: {disk: /dev/vda, wipe: true}
encryption: {enabled: true, unlock: tpm2}
hostname: basalt-inst
accounts:
  root:
    ssh_keys: ["$(cat "$LAB_DIR/keys/vm_ed25519.pub")"]
repos:
  basalt:
    url: media
    installed_url: http://10.0.2.2:$REPO_PORT
finish: poweroff
EOF
  # video=Virtual-2:e: the second head of a two-head virtio GPU (gui2) is
  # connected (QEMU reports it only to a display that asks); no such
  # connector exists in the other tests.
  LIVE_PLANS="$plans" LIVE_NAME=lab LIVE_TIMEOUT=3 LIVE_CMDLINE="basalt.inst.debug-shell video=Virtual-2:e" \
    "$REPO_ROOT/packages/basalt-installer/live/build-live.sh"
  rm -rf "$plans"
}

run_vm() {
  local mode="$1" vmdir="$BUILD_DIR/installer-test/$1" rc=0
  [[ -f "$iso" ]] || die "no lab ISO at $iso (install-test.sh iso)"
  [[ -c /dev/kvm ]] || die "no /dev/kvm"
  sudo rm -rf "$vmdir"
  mkdir -p "$vmdir"
  log "installer test ($mode) in $FEDORA_IMAGE (logs: $vmdir/logs)"
  $PODMAN run --rm --name "$TEST_NAME_PREFIX-$mode" --network=host --security-opt label=disable --device /dev/kvm \
    -v "$tests:/t:ro" -v "$REPO_ROOT/scripts/ci:/ci:ro" -v "$iso:/vm/live.iso:ro" -v "$REPO_DIR:/repo:ro" \
    -v "$LAB_DIR/keys:/keys:ro" -v "$vmdir:/work" \
    -e MODE="$mode" -e SSH_PORT="$SSH_PORT" -e REPO_PORT="$REPO_PORT" -e HOST_OWNER="$(id -u):$(id -g)" \
    -e VM_MEMORY_MB="${VM_MEMORY_MB:-4096}" -e VM_VCPUS="${VM_VCPUS:-4}" -e INSTALL_TIMEOUT="${INSTALL_TIMEOUT:-3600}" \
    -e EXPECT_FEDORA_RELEASE="$FEDORA_RELEASE" -e EXPECT_BASALT_VERSION="$BASALT_VERSION" \
    "$FEDORA_IMAGE" /t/vm-install-test.sh || rc=$?
  # The disk and the TPM state hold the lab install and its recovery key.
  sudo rm -rf "$vmdir/state"
  [[ -f "$vmdir/logs/summary.txt" ]] && cat "$vmdir/logs/summary.txt" >&2
  return "$rc"
}

run_dualboot_home() {
  local vmdir="$BUILD_DIR/installer-test/dualboot-home" rc=0 extra=()
  [[ -f "$iso" ]] || die "no lab ISO at $iso (install-test.sh iso)"
  [[ -c /dev/kvm ]] || die "no /dev/kvm"
  sudo rm -rf "$vmdir"
  mkdir -p "$vmdir"
  if [[ -n "${OLD_WALK:-}" ]]; then
    mkdir -p "$vmdir/extra" && cp "$OLD_WALK" "$vmdir/extra/oldwalk" && chmod 0755 "$vmdir/extra/oldwalk"
    extra=(-v "$vmdir/extra:/extra:ro")
  fi
  log "installer dual boot /home test in $FEDORA_IMAGE (logs: $vmdir/logs)"
  $PODMAN run --rm --name "$TEST_NAME_PREFIX-dualboot-home" --network=host --security-opt label=disable --device /dev/kvm \
    -v "$tests:/t:ro" -v "$iso:/vm/live.iso:ro" -v "$REPO_DIR:/repo:ro" -v "$LAB_DIR/keys:/keys:ro" "${extra[@]}" \
    -v "$vmdir:/work" -e REPO_PORT="$REPO_PORT" -e HOST_OWNER="$(id -u):$(id -g)" \
    -e FILES="${FILES:-300000}" -e MAX_RELABEL="${MAX_RELABEL:-120}" -e INSTALL_TIMEOUT="${INSTALL_TIMEOUT:-3600}" \
    -e VM_MEMORY_MB="${VM_MEMORY_MB:-4096}" -e VM_VCPUS="${VM_VCPUS:-4}" \
    "$FEDORA_IMAGE" /t/vm-dualboot-home-test.sh || rc=$?
  # The disks hold the lab install.
  sudo rm -rf "$vmdir/state"
  return "$rc"
}

run_othersys_sb() {
  local vmdir="$BUILD_DIR/installer-test/othersys-sb" rc=0
  [[ -f "$iso" ]] || die "no lab ISO at $iso (install-test.sh iso)"
  [[ -c /dev/kvm ]] || die "no /dev/kvm"
  sudo rm -rf "$vmdir"
  mkdir -p "$vmdir"
  # The sed line docs/secure-boot.md gives for systems installed by 0.2.5.
  sed -n 's/^sudo \(sed -i .*35_basalt_other_systems\)$/\1/p' "$REPO_ROOT/docs/secure-boot.md" >"$vmdir/fix-command.txt"
  log "installer other system under Secure Boot test in $FEDORA_IMAGE (logs: $vmdir/logs)"
  $PODMAN run --rm --name "$TEST_NAME_PREFIX-othersys-sb" --network=host --security-opt label=disable --device /dev/kvm \
    -v "$tests:/t:ro" -v "$iso:/vm/live.iso:ro" -v "$REPO_DIR:/repo:ro" -v "$LAB_DIR/keys:/keys:ro" \
    -v "$vmdir:/work" -e REPO_PORT="$REPO_PORT" -e HOST_OWNER="$(id -u):$(id -g)" \
    -e REPRODUCE_OLD="${REPRODUCE_OLD:-0}" -e EXTRA_PORT="${EXTRA_PORT:-8192}" -e OTHER_SHIM_RELEASE="${OTHER_SHIM_RELEASE:-}" -e INSTALL_TIMEOUT="${INSTALL_TIMEOUT:-3600}" \
    -e VM_MEMORY_MB="${VM_MEMORY_MB:-4096}" -e VM_VCPUS="${VM_VCPUS:-4}" \
    "$FEDORA_IMAGE" /t/vm-othersys-sb-test.sh || rc=$?
  sudo rm -rf "$vmdir/state"
  return "$rc"
}

# run_lab NAME SCRIPT: a VM test with its own script (clock, reinstall),
# SSH to the installed system on SSH_PORT.
run_lab() {
  local name="$1" script="$2" vmdir="$BUILD_DIR/installer-test/$1" rc=0
  [[ -f "$iso" ]] || die "no lab ISO at $iso (install-test.sh iso)"
  [[ -c /dev/kvm ]] || die "no /dev/kvm"
  sudo rm -rf "$vmdir"
  mkdir -p "$vmdir"
  log "installer $name test in $FEDORA_IMAGE (logs: $vmdir/logs)"
  $PODMAN run --rm --name "$TEST_NAME_PREFIX-$name" --network=host --security-opt label=disable --device /dev/kvm \
    -v "$tests:/t:ro" -v "$iso:/vm/live.iso:ro" -v "$REPO_DIR:/repo:ro" -v "$LAB_DIR/keys:/keys:ro" \
    -v "$vmdir:/work" -e REPO_PORT="$REPO_PORT" -e SSH_PORT="$SSH_PORT" -e HOST_OWNER="$(id -u):$(id -g)" \
    -e INSTALL_TIMEOUT="${INSTALL_TIMEOUT:-3600}" -e VM_MEMORY_MB="${VM_MEMORY_MB:-4096}" -e VM_VCPUS="${VM_VCPUS:-4}" \
    -e CUT_AT="${CUT_AT:-Build the initramfs}" "$FEDORA_IMAGE" "/t/$script" || rc=$?
  # The disks and the TPM state hold the lab install and its recovery keys.
  sudo rm -rf "$vmdir/state"
  return "$rc"
}

# run_kept_home MODE: the SELinux labels of a kept /home
# (vm-kept-home-labels-test.sh). kept-home-repair installs from
# KEPT_HOME_OLD_ISO and its repository KEPT_HOME_OLD_REPO (a build from
# before the pass existed), then updates from REPO_DIR.
run_kept_home() {
  local mode="$1" vmdir="$BUILD_DIR/installer-test/$1" rc=0 use_iso="$iso" use_repo="$REPO_DIR" extra=()
  if [[ "$mode" == kept-home-repair ]]; then
    : "${KEPT_HOME_OLD_ISO:?set KEPT_HOME_OLD_ISO (a lab ISO built before basalt-home-relabel)}"
    : "${KEPT_HOME_OLD_REPO:?set KEPT_HOME_OLD_REPO (the repository of that ISO)}"
    use_iso="$KEPT_HOME_OLD_ISO" use_repo="$KEPT_HOME_OLD_REPO"
    extra=(-v "$REPO_DIR:/upgrade:ro")
  fi
  [[ -f "$use_iso" ]] || die "no lab ISO at $use_iso (install-test.sh iso)"
  [[ -c /dev/kvm ]] || die "no /dev/kvm"
  sudo rm -rf "$vmdir"
  mkdir -p "$vmdir"
  log "installer $mode test in $FEDORA_IMAGE (logs: $vmdir/logs)"
  $PODMAN run --rm --name "$TEST_NAME_PREFIX-$mode" --network=host --security-opt label=disable --device /dev/kvm \
    -v "$tests:/t:ro" -v "$use_iso:/vm/live.iso:ro" -v "$use_repo:/repo:ro" -v "$LAB_DIR/keys:/keys:ro" "${extra[@]}" \
    -v "$vmdir:/work" -e MODE="$mode" -e REPO_PORT="$REPO_PORT" -e SSH_PORT="${KEPT_HOME_SSH_PORT:-2293}" \
    -e HOST_OWNER="$(id -u):$(id -g)" -e FILES="${FILES:-250000}" -e HOME_GB="${HOME_GB:-16}" -e HOME_FS="${KEPT_HOME_FS:-ext4}" -e INSTALL_TIMEOUT="${INSTALL_TIMEOUT:-3600}" \
    -e RELABEL_TIMEOUT="${RELABEL_TIMEOUT:-7200}" -e VM_MEMORY_MB="${VM_MEMORY_MB:-4096}" -e VM_VCPUS="${VM_VCPUS:-4}" \
    "$FEDORA_IMAGE" /t/vm-kept-home-labels-test.sh || rc=$?
  # The disks hold the lab install.
  sudo rm -rf "$vmdir/state"
  [[ -f "$vmdir/logs/summary.txt" ]] && cat "$vmdir/logs/summary.txt" >&2
  return "$rc"
}

run_kickstart() {
  local vmdir="$BUILD_DIR/installer-test/kickstart" ks_iso rc=0
  ks_iso="$BUILD_DIR/iso/$(iso_name server "netinst-$SITE_NAME").iso"
  [[ -f "$ks_iso" ]] || die "no kickstart ISO at $ks_iso (scripts/iso.sh build with SITE_DIR set)"
  sudo rm -rf "$vmdir"
  mkdir -p "$vmdir"
  log "kickstart comparison in $FEDORA_IMAGE (logs: $vmdir/logs)"
  $PODMAN run --rm --name "$TEST_NAME_PREFIX-kickstart" --network=host --security-opt label=disable --device /dev/kvm \
    -v "$REPO_ROOT/scripts/ci:/ci:ro" -v "$ks_iso:/vm/installer.iso:ro" -v "$REPO_DIR:/repo:ro" \
    -v "$LAB_DIR/keys:/keys:ro" -v "$vmdir:/work" \
    -e SSH_PORT="$SSH_PORT" -e REPO_PORT="$REPO_PORT" -e HOST_OWNER="$(id -u):$(id -g)" \
    -e VM_MEMORY_MB="${VM_MEMORY_MB:-4096}" -e VM_VCPUS="${VM_VCPUS:-4}" \
    -e EXPECT_FEDORA_RELEASE="$FEDORA_RELEASE" -e EXPECT_BASALT_VERSION="$BASALT_VERSION" \
    "$FEDORA_IMAGE" /ci/vm-test.sh || rc=$?
  sudo rm -rf "$vmdir/state"
  [[ -f "$vmdir/logs/summary.txt" ]] && cat "$vmdir/logs/summary.txt" >&2
  return "$rc"
}

case "${1:-}" in
  kickstart) run_kickstart ;;
  iso) build_iso ;;
  tui | gui | gui2 | hold) run_vm "$1" ;;
  dualboot-home) run_dualboot_home ;;
  othersys-sb) run_othersys_sb ;;
  clock) run_lab clock vm-clock-test.sh ;;
  reinstall) run_lab "reinstall${CUT_NAME:+-$CUT_NAME}" vm-reinstall-test.sh ;;
  kept-home-labels | kept-home-repair | new-home-labels) run_kept_home "$1" ;;
  *) sed -n '2,49p' "$0"; exit 2 ;;
esac
