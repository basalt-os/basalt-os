#!/usr/bin/env bash
# Installer lab test, VM side: the SELinux labels of a kept /home. Runs as
# root inside a Fedora container with /dev/kvm (started by
# tests/install-test.sh kept-home-labels | kept-home-repair | new-home-labels);
# do not run it on a host.
#
# Mounts:   /t (this directory, ro), /vm/live.iso (the lab live ISO, ro),
#           /repo (signed repository the installed system uses, ro),
#           /upgrade (kept-home-repair only, ro: the repository with the
#           update that repairs it), /keys (lab SSH key, ro), /work
#           (state, logs)
#
# MODE      kept-home-labels: install keeping a /home that a system without
#           SELinux labels wrote (FILES files under /home/olduser/Projetos,
#           an owner unknown to the new system), boot it, stop the
#           background pass once with a reboot and check that it carries on,
#           then check every label;
#           kept-home-repair: the same install from an ISO whose installer
#           does not ask for the pass (a system installed before), check the
#           unlabelled files and the denials, update basalt-release from
#           /upgrade and check that the update labels /home once;
#           new-home-labels: a normal install with a new /home: no pass,
#           nothing waits.
#
# QEMU q35 + KVM, OVMF with Secure Boot on, swtpm, two virtio disks (vda:
# target, serial basalt-disk; vdb: the kept /home, serial basalt-home), the
# live ISO for the installation, then the installed system with SSH on
# 127.0.0.1:SSH_PORT. tests/drive-kept-home-labels.py does the rest.
set -euo pipefail
export PYTHONDONTWRITEBYTECODE=1

: "${MODE:=kept-home-labels}"
: "${REPO_PORT:=8191}"
: "${UPGRADE_PORT:=8193}"
: "${SSH_PORT:=2293}"
: "${VM_MEMORY_MB:=4096}"
: "${VM_VCPUS:=4}"
: "${FILES:=250000}"
: "${HOME_GB:=16}"
# The kept /home: ext4, or btrfs on LUKS2 (the layout of an encrypted /home
# partition), with a subvolume and a read-only snapshot.
: "${HOME_FS:=ext4}"
: "${INSTALL_TIMEOUT:=3600}"
: "${RELABEL_TIMEOUT:=7200}"
: "${HOST_OWNER:=0:0}"
case "$MODE" in kept-home-labels | kept-home-repair | new-home-labels) ;; *) echo "error: MODE $MODE" >&2; exit 2 ;; esac

W=/work
S="$W/state"
LOGS="$W/logs"
OVMF_CODE=/usr/share/edk2/ovmf/OVMF_CODE_4M.secboot.qcow2
OVMF_VARS=/usr/share/edk2/ovmf/OVMF_VARS_4M.secboot.qcow2

log() { printf '==> [%s] %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

qemu_pid="" http_pid="" upgrade_pid="" swtpm_pid=""
cleanup() {
  for p in "$qemu_pid" "$http_pid" "$upgrade_pid" "$swtpm_pid"; do
    [[ -n "$p" ]] && kill "$p" 2>/dev/null || true
  done
  chown -R "$HOST_OWNER" "$W" 2>/dev/null || true
}
trap cleanup EXIT
mkdir -p "$S" "$LOGS"

log "installing QEMU, OVMF, swtpm, ssh"
dnf -q -y install qemu-system-x86-core qemu-img edk2-ovmf swtpm swtpm-tools openssh-clients python3 procps-ng >/dev/null 2>&1 ||
  die "dnf install failed"
[[ -c /dev/kvm ]] || die "no /dev/kvm in the container"

cp "$OVMF_VARS" "$S/vars.qcow2"
rm -f "$S/disk.qcow2" "$S/home.qcow2"
qemu-img create -q -f qcow2 "$S/disk.qcow2" 40G
qemu-img create -q -f qcow2 "$S/home.qcow2" "${HOME_GB}G"
rm -rf "$S/tpm" && mkdir -p "$S/tpm"
swtpm_setup --tpm2 --tpmstate "$S/tpm" --createek --create-ek-cert --create-platform-cert \
  --lock-nvram --pcr-banks sha256 --overwrite >"$LOGS/swtpm-setup.log" 2>&1 ||
  { cat "$LOGS/swtpm-setup.log" >&2; die "swtpm_setup failed"; }

start_swtpm() {
  rm -f "$S/tpm.sock"
  swtpm socket --tpm2 --tpmstate dir="$S/tpm" --ctrl type=unixio,path="$S/tpm.sock" \
    --log file="$LOGS/swtpm.log",level=1 --terminate &
  swtpm_pid=$!
  for _ in $(seq 1 50); do [[ -S "$S/tpm.sock" ]] && break; sleep 0.1; done
}

python3 -m http.server "$REPO_PORT" --bind 127.0.0.1 --directory /repo >"$LOGS/http-repo.log" 2>&1 &
http_pid=$!
if [[ "$MODE" == kept-home-repair ]]; then
  [[ -d /upgrade ]] || die "kept-home-repair needs /upgrade"
  python3 -m http.server "$UPGRADE_PORT" --bind 127.0.0.1 --directory /upgrade >"$LOGS/http-upgrade.log" 2>&1 &
  upgrade_pid=$!
fi

# QEMU options are comma separated by design.
# shellcheck disable=SC2054
base=(
  -machine q35,smm=on,accel=kvm -cpu host -smp "$VM_VCPUS" -m "$VM_MEMORY_MB"
  -global driver=cfi.pflash01,property=secure,value=on -global ICH9-LPC.disable_s3=1
  -blockdev "node-name=fw-code,driver=qcow2,read-only=on,file.driver=file,file.filename=$OVMF_CODE"
  -blockdev "node-name=fw-vars,driver=qcow2,file.driver=file,file.filename=$S/vars.qcow2"
  -machine pflash0=fw-code,pflash1=fw-vars
  -chardev "socket,id=chrtpm,path=$S/tpm.sock" -tpmdev emulator,id=tpm0,chardev=chrtpm -device tpm-crb,tpmdev=tpm0
  -drive "if=none,id=disk0,file=$S/disk.qcow2,format=qcow2,cache=unsafe,discard=unmap"
  -device virtio-blk-pci,drive=disk0,serial=basalt-disk,bootindex=2
  -drive "if=none,id=disk1,file=$S/home.qcow2,format=qcow2,cache=unsafe,discard=unmap"
  -device virtio-blk-pci,drive=disk1,serial=basalt-home
  -object rng-random,id=rng0,filename=/dev/urandom -device virtio-rng-pci,rng=rng0
  -qmp "unix:$S/qmp.sock,server=on,wait=off"
  -display none -monitor none -vga none
)

# 1. The live system: the fixture and the installation, then power off.
start_swtpm
# shellcheck disable=SC2054
live=(-name basalt-inst-kept-home "${base[@]}"
  -drive "if=none,id=cd0,media=cdrom,readonly=on,file=/vm/live.iso" -device ide-cd,bus=ide.0,drive=cd0,bootindex=1
  -netdev user,id=net0 -device virtio-net-pci,netdev=net0
  -chardev "socket,id=ser0,path=$S/serial.sock,server=on,wait=off,logfile=$LOGS/serial-install.log" -serial chardev:ser0
  -chardev "socket,id=ser1,path=$S/shell.sock,server=on,wait=off,logfile=$LOGS/serial-shell.log" -serial chardev:ser1)
log "$MODE: booting the live installer: ${VM_VCPUS} vCPU, ${VM_MEMORY_MB} MiB, /home ${HOME_GB} GiB $HOME_FS, $FILES files"
qemu-system-x86_64 "${live[@]}" >"$LOGS/qemu-install.log" 2>&1 &
qemu_pid=$!
sleep 2
kill -0 "$qemu_pid" 2>/dev/null || { cat "$LOGS/qemu-install.log" >&2; die "QEMU did not start"; }
python3 /t/drive-kept-home-labels.py install --mode "$MODE" --shell "$S/shell.sock" --out "$LOGS" \
  --ssh-pubkey /keys/vm_ed25519.pub --files "$FILES" --home-fs "$HOME_FS" --install-timeout "$INSTALL_TIMEOUT" \
  --repo-url "http://10.0.2.2:$REPO_PORT" 2>&1 | tee "$LOGS/driver-install.log" || die "the installation phase failed"
for _ in $(seq 1 180); do kill -0 "$qemu_pid" 2>/dev/null || break; sleep 1; done
if kill -0 "$qemu_pid" 2>/dev/null; then kill "$qemu_pid"; die "the live system did not power off"; fi
qemu_pid=""
wait "$swtpm_pid" 2>/dev/null || true

# 2. The installed system, reached over SSH. The driver reboots it through
# SSH; QEMU keeps running across those reboots (-no-shutdown is not set, a
# reboot is a reset).
start_swtpm
# shellcheck disable=SC2054
inst=(-name basalt-kept-home-installed "${base[@]}"
  -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:$SSH_PORT-:22" -device virtio-net-pci,netdev=net0
  -chardev "socket,id=ser0,path=$S/serial2.sock,server=on,wait=off,logfile=$LOGS/serial-installed.log" -serial chardev:ser0)
log "$MODE: booting the installed system"
qemu-system-x86_64 "${inst[@]}" >"$LOGS/qemu-installed.log" 2>&1 &
qemu_pid=$!
sleep 2
kill -0 "$qemu_pid" 2>/dev/null || { cat "$LOGS/qemu-installed.log" >&2; die "QEMU did not start"; }
rc=0
python3 /t/drive-kept-home-labels.py check --mode "$MODE" --ssh-port "$SSH_PORT" --ssh-key /keys/vm_ed25519 \
  --out "$LOGS" --relabel-timeout "$RELABEL_TIMEOUT" --upgrade-url "http://10.0.2.2:$UPGRADE_PORT" 2>&1 |
  tee "$LOGS/driver-check.log" || rc=$?
[[ -f "$LOGS/summary.txt" ]] && cat "$LOGS/summary.txt" >&2
[[ $rc == 0 ]] || die "$MODE test failed (exit $rc)"
log "$MODE test passed"
