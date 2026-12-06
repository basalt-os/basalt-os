#!/usr/bin/env bash
# Installer lab test, VM side: boot another Linux from Basalt's GRUB menu
# with Secure Boot on. Runs as root inside a Fedora container with /dev/kvm
# (started by tests/install-test.sh othersys-sb); do not run it on a host.
#
# Mounts:   /t (this directory, ro), /vm/live.iso (the lab live ISO, ro),
#           /repo (signed repository, ro), /keys (lab SSH key, ro),
#           /work (state, logs)
#
# QEMU q35 + KVM, OVMF with Secure Boot on (Microsoft and Red Hat keys),
# swtpm, two blank virtio disks (vda: serial basalt-disk; vdb: serial
# basalt-other), the live ISO (ejected by the driver before the reboot
# into vda) and a VGA display for screendumps; -no-shutdown keeps the VM
# when the firmware is asked to power off (what shim does when it halts).
# tests/drive-othersys-sb.py installs Basalt OS on vdb (the other Linux),
# then on vda, reboots into vda and boots vdb's system from vda's menu.
set -euo pipefail
export PYTHONDONTWRITEBYTECODE=1

: "${REPO_PORT:=8191}"
: "${EXTRA_PORT:=8192}"
: "${VM_MEMORY_MB:=4096}"
: "${VM_VCPUS:=4}"
: "${REPRODUCE_OLD:=0}"
: "${INSTALL_TIMEOUT:=3600}"
: "${HOST_OWNER:=0:0}"

W=/work
S="$W/state"
LOGS="$W/logs"
OVMF_CODE=/usr/share/edk2/ovmf/OVMF_CODE_4M.secboot.qcow2
OVMF_VARS=/usr/share/edk2/ovmf/OVMF_VARS_4M.secboot.qcow2

log() { printf '==> [%s] %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

qemu_pid="" http_pid="" extra_pid="" swtpm_pid=""
cleanup() {
  for p in "$qemu_pid" "$http_pid" "$extra_pid" "$swtpm_pid"; do
    [[ -n "$p" ]] && kill "$p" 2>/dev/null || true
  done
  chown -R "$HOST_OWNER" "$W" 2>/dev/null || true
}
trap cleanup EXIT
mkdir -p "$S" "$LOGS"

log "installing QEMU, OVMF, swtpm"
dnf -q -y install qemu-system-x86-core qemu-img edk2-ovmf swtpm swtpm-tools python3 procps-ng >/dev/null 2>&1 ||
  die "dnf install failed"
[[ -c /dev/kvm ]] || die "no /dev/kvm in the container"

cp "$OVMF_VARS" "$S/vars.qcow2"
rm -f "$S/disk.qcow2" "$S/other.qcow2"
qemu-img create -q -f qcow2 "$S/disk.qcow2" 30G
qemu-img create -q -f qcow2 "$S/other.qcow2" 30G
rm -rf "$S/tpm" && mkdir -p "$S/tpm"
swtpm_setup --tpm2 --tpmstate "$S/tpm" --createek --create-ek-cert --create-platform-cert \
  --lock-nvram --pcr-banks sha256 --overwrite >"$LOGS/swtpm-setup.log" 2>&1 ||
  { cat "$LOGS/swtpm-setup.log" >&2; die "swtpm_setup failed"; }
rm -f "$S/tpm.sock"
swtpm socket --tpm2 --tpmstate dir="$S/tpm" --ctrl type=unixio,path="$S/tpm.sock" \
  --log file="$LOGS/swtpm.log",level=1 --terminate &
swtpm_pid=$!
for _ in $(seq 1 50); do [[ -S "$S/tpm.sock" ]] && break; sleep 0.1; done

python3 -m http.server "$REPO_PORT" --bind 127.0.0.1 --directory /repo >"$LOGS/http-install.log" 2>&1 &
http_pid=$!
other_shim=()
if [[ -n "${OTHER_SHIM_RELEASE:-}" ]]; then
  # The other system with the shim of another Fedora release as released
  # (its "fedora" repository, not the updates: Fedora 41 shipped 15.8),
  # signed by Microsoft, as a second Fedora installed from older media may
  # have: served to the live system, which puts it on vdb's ESP.
  log "fetching shim-x64 of Fedora $OTHER_SHIM_RELEASE (as released)"
  mkdir -p "$S/extra" "$S/shimrpm"
  dnf -q -y install cpio >/dev/null 2>&1 || die "dnf install cpio failed"
  dnf -q download --releasever="$OTHER_SHIM_RELEASE" --repo=fedora --destdir "$S/shimrpm" shim-x64 >/dev/null 2>&1 ||
    die "shim-x64 of Fedora $OTHER_SHIM_RELEASE could not be downloaded"
  (cd "$S/shimrpm" && rpm2cpio shim-x64-*.rpm | cpio -idm --quiet ./boot/efi/EFI/fedora/shimx64.efi)
  cp "$S/shimrpm/boot/efi/EFI/fedora/shimx64.efi" "$S/extra/shimx64.efi"
  ls "$S/shimrpm" >"$LOGS/other-shim.txt"
  python3 -m http.server "$EXTRA_PORT" --bind 127.0.0.1 --directory "$S/extra" >"$LOGS/http-extra.log" 2>&1 &
  extra_pid=$!
  other_shim=(--other-shim "http://10.0.2.2:$EXTRA_PORT/shimx64.efi")
fi
reproduce=()
[[ "$REPRODUCE_OLD" == 1 ]] && reproduce=(--reproduce-old)
# The documented fix for 0.2.5 installs (docs/secure-boot.md), if given.
[[ -s "$W/fix-command.txt" ]] && reproduce+=(--fix-command "$W/fix-command.txt")

# QEMU options are comma separated by design.
# shellcheck disable=SC2054
args=(
  -name basalt-inst-othersys-sb -machine q35,smm=on,accel=kvm -cpu host -smp "$VM_VCPUS" -m "$VM_MEMORY_MB"
  -global driver=cfi.pflash01,property=secure,value=on -global ICH9-LPC.disable_s3=1
  -blockdev "node-name=fw-code,driver=qcow2,read-only=on,file.driver=file,file.filename=$OVMF_CODE"
  -blockdev "node-name=fw-vars,driver=qcow2,file.driver=file,file.filename=$S/vars.qcow2"
  -machine pflash0=fw-code,pflash1=fw-vars
  -chardev "socket,id=chrtpm,path=$S/tpm.sock" -tpmdev emulator,id=tpm0,chardev=chrtpm -device tpm-crb,tpmdev=tpm0
  -drive "if=none,id=disk0,file=$S/disk.qcow2,format=qcow2,cache=unsafe,discard=unmap"
  -device virtio-blk-pci,drive=disk0,serial=basalt-disk,bootindex=2
  -drive "if=none,id=disk1,file=$S/other.qcow2,format=qcow2,cache=unsafe,discard=unmap"
  -device virtio-blk-pci,drive=disk1,serial=basalt-other,bootindex=3
  -drive "if=none,id=cd0,media=cdrom,readonly=on,file=/vm/live.iso" -device ide-cd,id=cdrom0,bus=ide.0,drive=cd0,bootindex=1
  -netdev user,id=net0 -device virtio-net-pci,netdev=net0
  -object rng-random,id=rng0,filename=/dev/urandom -device virtio-rng-pci,rng=rng0
  -chardev "socket,id=ser0,path=$S/serial.sock,server=on,wait=off,logfile=$LOGS/serial-install.log"
  -serial chardev:ser0
  -chardev "socket,id=ser1,path=$S/shell.sock,server=on,wait=off,logfile=$LOGS/serial-shell.log"
  -serial chardev:ser1
  -qmp "unix:$S/qmp.sock,server=on,wait=off"
  -display none -monitor none -vga std -no-shutdown
)

log "booting the live installer: ${VM_VCPUS} vCPU, ${VM_MEMORY_MB} MiB, two 30 GiB disks"
qemu-system-x86_64 "${args[@]}" >"$LOGS/qemu-install.log" 2>&1 &
qemu_pid=$!
sleep 2
kill -0 "$qemu_pid" 2>/dev/null || { cat "$LOGS/qemu-install.log" >&2; die "QEMU did not start"; }

rc=0
python3 /t/drive-othersys-sb.py --shell "$S/shell.sock" --console "$S/serial.sock" --qmp "$S/qmp.sock" --out "$LOGS" \
  --ssh-pubkey /keys/vm_ed25519.pub --install-timeout "$INSTALL_TIMEOUT" "${reproduce[@]}" "${other_shim[@]}" 2>&1 | tee "$LOGS/driver.log" || rc=$?
[[ -f "$LOGS/summary.txt" ]] && cat "$LOGS/summary.txt" >&2
[[ $rc == 0 ]] || die "other system under Secure Boot test failed (exit $rc)"
log "other system under Secure Boot test passed"
