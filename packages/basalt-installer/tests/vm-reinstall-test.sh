#!/usr/bin/env bash
# Installer lab test, VM side: reinstall over an interrupted installation. Runs as
# root inside a Fedora container with /dev/kvm (started by
# tests/install-test.sh reinstall); do not run it on a host.
#
# Mounts:   /t (this directory, ro), /vm/live.iso (the lab live ISO, ro),
#           /repo (signed repository, ro), /keys (lab SSH key, ro),
#           /work (state, logs)
#
# QEMU q35 + KVM, OVMF with Secure Boot on, swtpm, two blank virtio disks
# (vda: serial basalt-disk, the target; vdb: serial basalt-home, the
# adopted /home) and the live ISO. tests/drive-reinstall.py cuts a first
# installation off with a reset, installs again over its leftovers, then
# boots the result and checks it over SSH (SSH_PORT on the host's loopback).
set -euo pipefail
export PYTHONDONTWRITEBYTECODE=1

: "${REPO_PORT:=8191}"
: "${SSH_PORT:=2291}"
: "${VM_MEMORY_MB:=4096}"
: "${VM_VCPUS:=4}"
: "${INSTALL_TIMEOUT:=3600}"
: "${HOST_OWNER:=0:0}"
: "${CUT_AT:=Build the initramfs}"

W=/work
S="$W/state"
LOGS="$W/logs"
OVMF_CODE=/usr/share/edk2/ovmf/OVMF_CODE_4M.secboot.qcow2
OVMF_VARS=/usr/share/edk2/ovmf/OVMF_VARS_4M.secboot.qcow2

log() { printf '==> [%s] %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

qemu_pid="" http_pid="" swtpm_pid=""
cleanup() {
  for p in "$qemu_pid" "$http_pid" "$swtpm_pid"; do
    [[ -n "$p" ]] && kill "$p" 2>/dev/null || true
  done
  chown -R "$HOST_OWNER" "$W" 2>/dev/null || true
}
trap cleanup EXIT
mkdir -p "$S" "$LOGS"

log "installing QEMU, OVMF, swtpm"
dnf -q -y install qemu-system-x86-core qemu-img edk2-ovmf swtpm swtpm-tools python3 procps-ng openssh-clients >/dev/null 2>&1 ||
  die "dnf install failed"
[[ -c /dev/kvm ]] || die "no /dev/kvm in the container"

cp "$OVMF_VARS" "$S/vars.qcow2"
rm -f "$S/disk.qcow2" "$S/home.qcow2"
qemu-img create -q -f qcow2 "$S/disk.qcow2" 30G
qemu-img create -q -f qcow2 "$S/home.qcow2" 8G
rm -rf "$S/tpm" && mkdir -p "$S/tpm"
swtpm_setup --tpm2 --tpmstate "$S/tpm" --createek --create-ek-cert --create-platform-cert \
  --lock-nvram --pcr-banks sha256 --overwrite >"$LOGS/swtpm-setup.log" 2>&1 ||
  { cat "$LOGS/swtpm-setup.log" >&2; die "swtpm_setup failed"; }
rm -f "$S/tpm.sock"
swtpm socket --tpm2 --tpmstate dir="$S/tpm" --ctrl type=unixio,path="$S/tpm.sock" \
  --log file="$LOGS/swtpm.log",level=1 &
swtpm_pid=$!
for _ in $(seq 1 50); do [[ -S "$S/tpm.sock" ]] && break; sleep 0.1; done

python3 -m http.server "$REPO_PORT" --bind 127.0.0.1 --directory /repo >"$LOGS/http-install.log" 2>&1 &
http_pid=$!

# QEMU options are comma separated by design.
# shellcheck disable=SC2054
args=(
  -name basalt-inst-reinstall -machine q35,smm=on,accel=kvm -cpu host -smp "$VM_VCPUS" -m "$VM_MEMORY_MB"
  -global driver=cfi.pflash01,property=secure,value=on -global ICH9-LPC.disable_s3=1
  -blockdev "node-name=fw-code,driver=qcow2,read-only=on,file.driver=file,file.filename=$OVMF_CODE"
  -blockdev "node-name=fw-vars,driver=qcow2,file.driver=file,file.filename=$S/vars.qcow2"
  -machine pflash0=fw-code,pflash1=fw-vars
  -chardev "socket,id=chrtpm,path=$S/tpm.sock" -tpmdev emulator,id=tpm0,chardev=chrtpm -device tpm-crb,tpmdev=tpm0
  -drive "if=none,id=disk0,file=$S/disk.qcow2,format=qcow2,cache=unsafe,discard=unmap"
  -device virtio-blk-pci,drive=disk0,serial=basalt-disk,bootindex=2
  -drive "if=none,id=disk1,file=$S/home.qcow2,format=qcow2,cache=unsafe,discard=unmap"
  -device virtio-blk-pci,drive=disk1,serial=basalt-home
  -drive "if=none,id=cd0,media=cdrom,readonly=on,file=/vm/live.iso" -device ide-cd,id=cdrom0,bus=ide.0,drive=cd0,bootindex=1
  -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:$SSH_PORT-:22" -device virtio-net-pci,netdev=net0
  -object rng-random,id=rng0,filename=/dev/urandom -device virtio-rng-pci,rng=rng0
  -chardev "socket,id=ser0,path=$S/serial.sock,server=on,wait=off,logfile=$LOGS/serial-install.log"
  -serial chardev:ser0
  -chardev "socket,id=ser1,path=$S/shell.sock,server=on,wait=off,logfile=$LOGS/serial-shell.log"
  -serial chardev:ser1
  -qmp "unix:$S/qmp.sock,server=on,wait=off"
  -display none -monitor none -vga std
)

log "booting the live installer"
qemu-system-x86_64 "${args[@]}" >"$LOGS/qemu-install.log" 2>&1 &
qemu_pid=$!
sleep 2
kill -0 "$qemu_pid" 2>/dev/null || { cat "$LOGS/qemu-install.log" >&2; die "QEMU did not start"; }

rc=0
python3 /t/drive-reinstall.py --shell "$S/shell.sock" --qmp "$S/qmp.sock" --out "$LOGS" --repo-url "http://10.0.2.2:$REPO_PORT" \
  --cut-at "$CUT_AT" --ssh-key /keys/vm_ed25519 --ssh-port "$SSH_PORT" --install-timeout "$INSTALL_TIMEOUT" 2>&1 | tee "$LOGS/driver.log" || rc=$?
[[ -f "$LOGS/summary.txt" ]] && cat "$LOGS/summary.txt" >&2
[[ $rc == 0 ]] || die "reinstall test failed (exit $rc)"
log "reinstall test passed"
