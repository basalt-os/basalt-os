#!/usr/bin/env bash
# Installer lab test, VM side: dual boot with an adopted, populated LUKS
# /home. Runs as root inside a Fedora container with /dev/kvm (started by
# tests/install-test.sh dualboot-home); do not run it on a host.
#
# Mounts:   /t (this directory, ro), /vm/live.iso (the lab live ISO, ro),
#           /repo (signed repository, ro), /keys (lab SSH key, ro),
#           /extra (optional, ro: oldwalk, the pre-0.2.5 attribute scan for
#           the timing comparison), /work (state, logs)
#
# QEMU q35 + KVM, OVMF with Secure Boot on, swtpm, two blank virtio disks
# (vda: target, serial basalt-disk; vdb: the /home, serial basalt-home) and
# the live ISO. tests/drive-dualboot-home.py does the rest through the live
# system's root shell (basalt.inst.debug-shell): it partitions vda with
# another system's partition and free space, makes vdb a LUKS2 /home with
# FILES small files (one immutable, one append-only), installs next to it
# adopting that /home, and checks that the /home is left as it was and that
# the relabel step takes seconds.
set -euo pipefail
export PYTHONDONTWRITEBYTECODE=1

: "${REPO_PORT:=8191}"
: "${EXTRA_PORT:=8192}"
: "${VM_MEMORY_MB:=4096}"
: "${VM_VCPUS:=4}"
: "${FILES:=300000}"
: "${MAX_RELABEL:=120}"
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
rm -f "$S/disk.qcow2" "$S/home.qcow2"
qemu-img create -q -f qcow2 "$S/disk.qcow2" 40G
qemu-img create -q -f qcow2 "$S/home.qcow2" 12G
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
old_walk=()
if [[ -x /extra/oldwalk ]]; then
  python3 -m http.server "$EXTRA_PORT" --bind 127.0.0.1 --directory /extra >"$LOGS/http-extra.log" 2>&1 &
  extra_pid=$!
  old_walk=(--old-walk "http://10.0.2.2:$EXTRA_PORT/oldwalk")
fi

# QEMU options are comma separated by design.
# shellcheck disable=SC2054
args=(
  -name basalt-inst-dualboot-home -machine q35,smm=on,accel=kvm -cpu host -smp "$VM_VCPUS" -m "$VM_MEMORY_MB"
  -global driver=cfi.pflash01,property=secure,value=on -global ICH9-LPC.disable_s3=1
  -blockdev "node-name=fw-code,driver=qcow2,read-only=on,file.driver=file,file.filename=$OVMF_CODE"
  -blockdev "node-name=fw-vars,driver=qcow2,file.driver=file,file.filename=$S/vars.qcow2"
  -machine pflash0=fw-code,pflash1=fw-vars
  -chardev "socket,id=chrtpm,path=$S/tpm.sock" -tpmdev emulator,id=tpm0,chardev=chrtpm -device tpm-crb,tpmdev=tpm0
  -drive "if=none,id=disk0,file=$S/disk.qcow2,format=qcow2,cache=unsafe,discard=unmap"
  -device virtio-blk-pci,drive=disk0,serial=basalt-disk,bootindex=2
  -drive "if=none,id=disk1,file=$S/home.qcow2,format=qcow2,cache=unsafe,discard=unmap"
  -device virtio-blk-pci,drive=disk1,serial=basalt-home
  -drive "if=none,id=cd0,media=cdrom,readonly=on,file=/vm/live.iso" -device ide-cd,bus=ide.0,drive=cd0,bootindex=1
  -netdev user,id=net0 -device virtio-net-pci,netdev=net0
  -object rng-random,id=rng0,filename=/dev/urandom -device virtio-rng-pci,rng=rng0
  -chardev "socket,id=ser0,path=$S/serial.sock,server=on,wait=off,logfile=$LOGS/serial-install.log"
  -serial chardev:ser0
  -chardev "socket,id=ser1,path=$S/shell.sock,server=on,wait=off,logfile=$LOGS/serial-shell.log"
  -serial chardev:ser1
  -qmp "unix:$S/qmp.sock,server=on,wait=off"
  -display none -monitor none -vga none
)

log "booting the live installer: ${VM_VCPUS} vCPU, ${VM_MEMORY_MB} MiB, target 40 GiB, /home 12 GiB"
qemu-system-x86_64 "${args[@]}" >"$LOGS/qemu-install.log" 2>&1 &
qemu_pid=$!
sleep 2
kill -0 "$qemu_pid" 2>/dev/null || { cat "$LOGS/qemu-install.log" >&2; die "QEMU did not start"; }

rc=0
python3 /t/drive-dualboot-home.py --shell "$S/shell.sock" --out "$LOGS" --ssh-pubkey /keys/vm_ed25519.pub \
  --files "$FILES" --max-relabel "$MAX_RELABEL" --install-timeout "$INSTALL_TIMEOUT" \
  --repo-url "http://10.0.2.2:$REPO_PORT" "${old_walk[@]}" 2>&1 | tee "$LOGS/driver.log" || rc=$?
[[ -f "$LOGS/summary.txt" ]] && cat "$LOGS/summary.txt" >&2
[[ $rc == 0 ]] || die "dual boot /home test failed (exit $rc)"
log "dual boot /home test passed"
