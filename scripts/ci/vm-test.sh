#!/usr/bin/env bash
# Boot test, VM side. Runs as root inside a Fedora container with /dev/kvm
# (started by scripts/ci/boot-test.sh run); do not run it on a host.
#
# Mounts:   /ci (this directory, ro), /vm/installer.iso (ro), /repo (signed
#           test repository, ro), /keys (lab SSH key, ro), /work (state, logs)
#
# 1. Install: QEMU q35 + KVM, OVMF with Secure Boot on and the Microsoft and
#    Red Hat keys enrolled, swtpm TPM 2.0 (CRB), a blank virtio disk and the
#    ISO. The ISO's site file makes the kickstart install unattended and
#    power the VM off at the end.
# 2. First boot from the disk: the LUKS2 volume must unlock through the TPM
#    (nobody types anything; a passphrase prompt on the serial console fails
#    the test), then SSH.
# 3. Smoke checks over SSH: identity (os-release: VERSION_ID is the Basalt
#    version <fedora>.<n>, PLATFORM_ID the Fedora release, the stage in
#    VERSION and BASALT_STAGE, BUILD_ID set),
#    the minimal profile picked on a VM, Secure Boot on, SELinux enforcing
#    with 0 AVC denials, 0 failed units, TPM2 and recovery key slots, snapper
#    pre/post snapshots around a dnf install, basalt-rollback dry run, the
#    system assistant installed with its daemon enabled and confined, and a
#    sealed audit log rotation.
# 4. Reboot: TPM unlock again, package still installed, 0 denials, the
#    audit chain still verifies across the rotated files.
# The guest reaches the test repository on 10.0.2.2 (QEMU user networking
# maps it to this container's loopback, where a small HTTP server runs).
#
# INSTALL_MODE=external skips step 1: the disk, firmware variables and TPM
# state in /work/state were written by another installer (the Basalt
# installer's lab test, packages/basalt-installer/tests/vm-install-test.sh),
# and the same checks then run against that installation.
set -euo pipefail

: "${SSH_PORT:=2222}"
: "${REPO_PORT:=8098}"
: "${VM_MEMORY_MB:=4096}"
: "${VM_VCPUS:=2}"
: "${VM_DISK_GB:=30}"
: "${INSTALL_TIMEOUT:=3600}"
: "${BOOT_TIMEOUT:=600}"
: "${TEST_PACKAGE:=tmux}"
: "${HOST_OWNER:=0:0}"
# os-release values the build must produce (boot-test.sh passes them).
: "${EXPECT_FEDORA_RELEASE:=44}"
: "${EXPECT_BASALT_VERSION:=}"
: "${EXPECT_BASALT_STAGE:=}"
: "${INSTALL_MODE:=kickstart}"

W=/work
S="$W/state"
LOGS="$W/logs"
ISO=/vm/installer.iso
OVMF_CODE=/usr/share/edk2/ovmf/OVMF_CODE_4M.secboot.qcow2
OVMF_VARS=/usr/share/edk2/ovmf/OVMF_VARS_4M.secboot.qcow2
SUMMARY="$LOGS/summary.txt"

log() { printf '==> [%s] %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

failures=0
result() {
  # result PASS|FAIL name detail
  printf '%-4s  %-34s %s\n' "$1" "$2" "${3:-}" | tee -a "$SUMMARY" >&2
  [[ "$1" == PASS ]] || failures=$((failures + 1))
}

qemu_pid=""
http_pid=""
cleanup() {
  [[ -n "$qemu_pid" ]] && kill "$qemu_pid" 2>/dev/null || true
  [[ -n "$http_pid" ]] && kill "$http_pid" 2>/dev/null || true
  pkill -x swtpm 2>/dev/null || true
  chown -R "$HOST_OWNER" "$W" 2>/dev/null || true
}
trap cleanup EXIT

mkdir -p "$S" "$LOGS"
: >"$SUMMARY"

log "installing QEMU, OVMF, swtpm"
dnf -q -y install qemu-system-x86-core qemu-img edk2-ovmf swtpm swtpm-tools \
  openssh-clients python3 procps-ng >/dev/null 2>&1 || die "dnf install failed"
[[ -f "$OVMF_CODE" && -f "$OVMF_VARS" ]] || die "Secure Boot OVMF images not found"
[[ -c /dev/kvm ]] || die "no /dev/kvm in the container"

# The SSH key stays inside the container (the work directory is uploaded
# as a CI artifact).
install -d -m 0700 /root/.ssh
install -m 0600 /keys/vm_ed25519 /root/.ssh/vm
SSH_OPTS=(-p "$SSH_PORT" -i /root/.ssh/vm -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null
  -o LogLevel=ERROR -o ConnectTimeout=5 -o BatchMode=yes -o ServerAliveInterval=5 -o ServerAliveCountMax=3)
vm() { ssh "${SSH_OPTS[@]}" root@127.0.0.1 "$@"; }

# --- emulated hardware ------------------------------------------------------------

if [[ "$INSTALL_MODE" == external ]]; then
  for f in vars.qcow2 disk.qcow2 tpm; do [[ -e "$S/$f" ]] || die "INSTALL_MODE=external: no $S/$f"; done
else
cp "$OVMF_VARS" "$S/vars.qcow2"
rm -f "$S/disk.qcow2"
qemu-img create -q -f qcow2 "$S/disk.qcow2" "${VM_DISK_GB}G"
rm -rf "$S/tpm"
mkdir -p "$S/tpm"
swtpm_setup --tpm2 --tpmstate "$S/tpm" --createek --create-ek-cert --create-platform-cert \
  --lock-nvram --pcr-banks sha256 --overwrite >"$LOGS/swtpm-setup.log" 2>&1 ||
  { cat "$LOGS/swtpm-setup.log" >&2; die "swtpm_setup failed"; }
fi

# swtpm ends when QEMU exits, so each QEMU process gets a fresh one (same state).
tpm_start() {
  pkill -x swtpm 2>/dev/null || true
  rm -f "$S/tpm.sock"
  swtpm socket --tpm2 --tpmstate dir="$S/tpm" --ctrl type=unixio,path="$S/tpm.sock" \
    --log file="$LOGS/swtpm.log",level=1 --terminate --daemon
  for _ in $(seq 1 50); do [[ -S "$S/tpm.sock" ]] && return 0; sleep 0.1; done
  die "swtpm did not start"
}

# qemu_start PHASE WITH_ISO(0|1): start QEMU in the background, serial
# console written to $LOGS/serial-PHASE.log.
qemu_start() {
  local phase="$1" with_iso="$2"
  tpm_start
  # QEMU options are comma separated by design.
  # shellcheck disable=SC2054
  local args=(
    -name basalt-ci -machine q35,smm=on,accel=kvm -cpu host -smp "$VM_VCPUS" -m "$VM_MEMORY_MB"
    -global driver=cfi.pflash01,property=secure,value=on
    -global ICH9-LPC.disable_s3=1
    -blockdev "node-name=fw-code,driver=qcow2,read-only=on,file.driver=file,file.filename=$OVMF_CODE"
    -blockdev "node-name=fw-vars,driver=qcow2,file.driver=file,file.filename=$S/vars.qcow2"
    -machine pflash0=fw-code,pflash1=fw-vars
    -chardev "socket,id=chrtpm,path=$S/tpm.sock" -tpmdev emulator,id=tpm0,chardev=chrtpm -device tpm-crb,tpmdev=tpm0
    -drive "if=none,id=disk0,file=$S/disk.qcow2,format=qcow2,cache=unsafe,discard=unmap"
    -device virtio-blk-pci,drive=disk0,serial=basalt-disk,bootindex=2
    -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:$SSH_PORT-:22" -device virtio-net-pci,netdev=net0
    -object rng-random,id=rng0,filename=/dev/urandom -device virtio-rng-pci,rng=rng0
    -display none -monitor none
    # The serial console goes to a log file and to a socket nobody reads
    # unless the installer fails (installer_dump writes to it then).
    -chardev "socket,id=ser0,path=$S/serial-$phase.sock,server=on,wait=off,logfile=$LOGS/serial-$phase.log"
    -serial chardev:ser0
  )
  if [[ "$with_iso" == 1 ]]; then
    # shellcheck disable=SC2054
    args+=(-drive "if=none,id=cd0,media=cdrom,readonly=on,file=$ISO" -device ide-cd,bus=ide.0,drive=cd0,bootindex=1)
    # Anaconda copies its logs (anaconda, packaging, program) to this
    # virtio port by default: the installer's own reason for a failure,
    # also when its text UI waits at the hub with no shell to answer.
    # shellcheck disable=SC2054
    args+=(-device virtio-serial-pci -chardev "file,id=alog,path=$LOGS/anaconda-$phase.log"
      -device virtserialport,chardev=alog,name=org.fedoraproject.anaconda.log.0)
  fi
  qemu-system-x86_64 "${args[@]}" >"$LOGS/qemu-$phase.log" 2>&1 &
  qemu_pid=$!
  sleep 2
  kill -0 "$qemu_pid" 2>/dev/null || { cat "$LOGS/qemu-$phase.log" >&2; die "QEMU did not start"; }
}

# Last readable line of a serial log, for progress output.
serial_tail() {
  sed -e 's/\x1b\[[0-9;?]*[A-Za-z]//g' -e 's/\r/\n/g' "$1" 2>/dev/null | grep -a '[[:alnum:]]' | tail -1 | cut -c1-150
}

PROMPT_RE='Please enter passphrase for disk|Enter passphrase for|recovery key for disk'

# Anaconda's text UI after a fatal error: it waits for an answer forever.
# A repository it cannot set up (the Basalt repository's metadata signature
# does not verify, for example) stops it at the hub instead, which also
# waits forever.
INSTALLER_ERROR_RE='An unknown error has occurred|What do you want to do now\?|Error setting up repositories|Error checking software selection'

# installer_dump SOCKET LOGFILE: answer Anaconda's error menu with "Run
# shell" over the serial socket and print the installer's own error lines
# (dnf and rpm scriptlet errors, tracebacks) to the serial console, so the
# real cause lands in the job log instead of only Anaconda's summary.
installer_dump() {
  local sock="$1" logf="$2"
  python3 - "$sock" <<'PY' || true
import socket, sys, time
s = socket.socket(socket.AF_UNIX)
s.connect(sys.argv[1])
s.settimeout(1)
s.sendall(b"2\n")
time.sleep(3)
# The end marker is computed by the shell, so it only shows up in the
# output, never in the echo of the command line.
s.sendall(b"grep -a ERROR /tmp/dnf.log | tail -n 30;"
          b" grep -aE 'ERROR|Error' /tmp/packaging.log | tail -n 15;"
          b" echo BASALT-DUMP-$((40+2))-END\n")
seen, end = b"", time.time() + 90
while b"BASALT-DUMP-42-END" not in seen and time.time() < end:
    try:
        seen += s.recv(65536)
    except socket.timeout:
        pass
PY
  log "installer error; Anaconda's dnf and packaging errors:"
  sed -e 's/\x1b\[[0-9;?]*[A-Za-z]//g' -e 's/\r//g' "$logf" | grep -a '[[:alnum:]]' | tail -60 >&2
  if [[ -s "$LOGS/anaconda-install.log" ]]; then
    log "errors in Anaconda's log ($LOGS/anaconda-install.log):"
    grep -aE 'ERROR|Error|error:|Signature|signature' "$LOGS/anaconda-install.log" |
      grep -avE 'Image packages|brltty' | tail -30 | cut -c1-400 >&2 || true
  fi
}

# wait_qemu_exit TIMEOUT LOGFILE [installer]: wait for QEMU to exit.
# Returns 1 on timeout and, with "installer", 3 as soon as Anaconda reports
# a fatal error (instead of waiting out the whole timeout at its menu).
wait_qemu_exit() {
  local timeout="$1" logf="$2" mode="${3:-}" t0 last=0 now
  t0=$(date +%s)
  while kill -0 "$qemu_pid" 2>/dev/null; do
    now=$(date +%s)
    if [[ "$mode" == installer ]] && grep -aqE "$INSTALLER_ERROR_RE" "$logf" 2>/dev/null; then
      installer_dump "$S/serial-install.sock" "$logf"
      kill "$qemu_pid" 2>/dev/null || true
      qemu_pid=""
      return 3
    fi
    if (( now - t0 > timeout )); then
      kill "$qemu_pid" 2>/dev/null || true
      log "QEMU still running after ${timeout}s; last serial lines:"
      sed -e 's/\x1b\[[0-9;?]*[A-Za-z]//g' "$logf" | tail -40 >&2
      qemu_pid=""
      return 1
    fi
    if (( now - last >= 120 )); then
      log "  $(( now - t0 ))s: $(serial_tail "$logf")"
      last=$now
    fi
    sleep 5
  done
  wait "$qemu_pid" 2>/dev/null || true
  qemu_pid=""
}

wait_ssh() {
  local timeout="$1" logf="$2" t0
  t0=$(date +%s)
  while (( $(date +%s) - t0 < timeout )); do
    if vm true 2>/dev/null; then
      log "SSH up after $(( $(date +%s) - t0 ))s"; return 0
    fi
    if grep -aqE "$PROMPT_RE" "$logf" 2>/dev/null; then
      log "last serial lines:"; sed -e 's/\x1b\[[0-9;?]*[A-Za-z]//g' "$logf" | tail -30 >&2
      return 2
    fi
    kill -0 "$qemu_pid" 2>/dev/null || { log "QEMU exited"; return 1; }
    sleep 3
  done
  log "last serial lines:"; sed -e 's/\x1b\[[0-9;?]*[A-Za-z]//g' "$logf" | tail -30 >&2
  return 1
}

denials() { vm 'ausearch --input-logs -m AVC,USER_AVC,SELINUX_ERR -ts boot 2>/dev/null | grep -c "^type=" || true'; }
failed_units() { vm 'systemctl --failed --no-legend --plain | wc -l'; }

# Checks that every boot must pass.
boot_checks() {
  local tag="$1" n
  local enf; enf="$(vm getenforce)"
  [[ "$enf" == Enforcing ]] && result PASS "$tag selinux" "$enf" || result FAIL "$tag selinux" "$enf"
  n="$(denials)"
  if [[ "$n" == 0 ]]; then result PASS "$tag avc denials" "0"; else
    result FAIL "$tag avc denials" "$n"
    vm 'ausearch --input-logs -m AVC,USER_AVC,SELINUX_ERR -ts boot 2>/dev/null | tail -20' >&2 || true
  fi
  n="$(failed_units)"
  if [[ "$n" == 0 ]]; then result PASS "$tag failed units" "0"; else
    result FAIL "$tag failed units" "$n: $(vm 'systemctl --failed --no-legend --plain' | awk '{print $1}' | paste -sd' ')"
  fi
  if grep -aqE "$PROMPT_RE" "$LOGS/serial-boot.log"; then
    result FAIL "$tag tpm unlock" "passphrase prompt on the console"
  else
    result PASS "$tag tpm unlock" "no prompt, unlocked unattended"
  fi
}

# --- 1. install -----------------------------------------------------------------

log "serving the test repository on 127.0.0.1:$REPO_PORT (guest: 10.0.2.2)"
python3 -m http.server "$REPO_PORT" --bind 127.0.0.1 --directory /repo >"$LOGS/http.log" 2>&1 &
http_pid=$!

if [[ "$INSTALL_MODE" == external ]]; then
  result PASS "install" "${INSTALL_NOTE:-installed by an external installer}"
else
log "install: ${VM_VCPUS} vCPU, ${VM_MEMORY_MB} MiB, ${VM_DISK_GB} GiB disk, timeout ${INSTALL_TIMEOUT}s"
t0=$(date +%s)
qemu_start install 1
rc=0; wait_qemu_exit "$INSTALL_TIMEOUT" "$LOGS/serial-install.log" installer || rc=$?
if [[ $rc == 3 ]]; then result FAIL "install" "Anaconda error after $(( $(date +%s) - t0 ))s"; die "install failed (installer errors above)"; fi
[[ $rc == 0 ]] || { result FAIL "install" "not finished in ${INSTALL_TIMEOUT}s"; die "install timed out"; }
t_install=$(( $(date +%s) - t0 ))
log "TIMING install: ${t_install}s"
grep -aq 'basalt-post: done' "$LOGS/serial-install.log" ||
  log "note: the %post completion line is not on the serial console (Anaconda logs it in the target)"
result PASS "install" "${t_install}s, VM powered off by the kickstart"
fi

# --- 2. first boot ----------------------------------------------------------------

t0=$(date +%s)
qemu_start boot 0
rc=0; wait_ssh "$BOOT_TIMEOUT" "$LOGS/serial-boot.log" || rc=$?
if [[ $rc == 2 ]]; then result FAIL "first boot" "LUKS passphrase prompt: TPM unlock failed"; die "first boot stopped at the passphrase prompt"; fi
[[ $rc == 0 ]] || { result FAIL "first boot" "no SSH within ${BOOT_TIMEOUT}s"; die "first boot failed"; }
t_boot=$(( $(date +%s) - t0 ))
result PASS "first boot to ssh" "${t_boot}s"

# Give first-boot units (initial snapshot, theme) time to settle.
vm 'systemctl is-system-running --wait >/dev/null 2>&1 || true'

# --- 3. smoke checks ------------------------------------------------------------------

osr="$(vm '. /etc/os-release; printf "%s|%s|%s|%s|%s|%s|%s|%s\n" "$ID" "$ID_LIKE" "$VERSION_ID" "$VERSION" "$BASALT_VERSION" "$BUILD_ID" "$PLATFORM_ID" "$BASALT_STAGE"')"
IFS='|' read -r o_id o_like o_vid o_ver o_bver o_build o_plat o_stage <<<"$osr"
# docs/versioning.md: VERSION_ID = BASALT_VERSION = <fedora>.<n>, VERSION
# "<version> (<stage>)" before a final release.
want_bver="${EXPECT_BASALT_VERSION:-$o_bver}" want_stage="${EXPECT_BASALT_STAGE:-$o_stage}"
want_ver="$want_bver ($want_stage)"
[[ "$want_stage" == final ]] && want_ver="$want_bver"
if [[ "$o_id" == basalt && "$o_like" == fedora && "$o_vid" == "$want_bver" && "${o_vid%%.*}" == "$EXPECT_FEDORA_RELEASE" &&
      "$o_ver" == "$want_ver" && "$o_plat" == "platform:f$EXPECT_FEDORA_RELEASE" && -n "$o_stage" && -n "$o_build" ]]; then
  result PASS "os-release" "ID=$o_id VERSION_ID=$o_vid VERSION=\"$o_ver\" BASALT_STAGE=$o_stage PLATFORM_ID=$o_plat BUILD_ID=$o_build"
else
  result FAIL "os-release" "$osr (want VERSION_ID=$want_bver with major $EXPECT_FEDORA_RELEASE, VERSION=\"$want_ver\", PLATFORM_ID=platform:f$EXPECT_FEDORA_RELEASE, BUILD_ID set)"
fi
# The installer picks the minimal profile on a virtual machine by itself.
# The kickstart writes the line to /root/basalt-install-pre.log, the Basalt
# installer to /var/log/basalt-installer/summary.log (same format).
prof="$(vm 'sed -n "s/^basalt: .* profile=\([a-z]*\) (\([^)]*\)).*/\1 (\2)/p" /root/basalt-install-pre.log /var/log/basalt-installer/summary.log 2>/dev/null | head -1' || true)"
if [[ "$prof" == "minimal (auto, virtual machine:"* ]] && ! vm 'rpm -q linux-firmware >/dev/null 2>&1'; then
  result PASS "install profile" "$prof, no linux-firmware"
else
  result FAIL "install profile" "${prof:-no install summary}; linux-firmware: $(vm 'rpm -q linux-firmware 2>&1' || true)"
fi
if vm 'rpm -q basalt-release basalt-snapshots basalt-security >/dev/null && ! rpm -q fedora-release-common >/dev/null 2>&1'; then
  result PASS "basalt packages" "$(vm 'rpm -q basalt-release basalt-snapshots basalt-security' | paste -sd' ')"
else
  result FAIL "basalt packages" "missing basalt packages or fedora-release present"
fi
sb="$(vm 'mokutil --sb-state 2>&1 | head -1')"
[[ "$sb" == "SecureBoot enabled" ]] && result PASS "secure boot" "$sb" || result FAIL "secure boot" "$sb"
# Yama ptrace scope 1 from basalt-release-server (60-basalt-hardening.conf).
ps="$(vm 'sysctl -n kernel.yama.ptrace_scope' || true)"
[[ "$ps" == 1 ]] && result PASS "ptrace scope" "kernel.yama.ptrace_scope = 1" || result FAIL "ptrace scope" "kernel.yama.ptrace_scope = ${ps:-unknown}"
slots="$(vm 'dev=$(blkid -t TYPE=crypto_LUKS -o device | head -1); [ -n "$dev" ] && systemd-cryptenroll "$dev" | awk "NR > 1 {print \$2}" | sort | paste -sd" "' || true)"
[[ "$slots" == *tpm2* && "$slots" == *recovery* ]] && result PASS "luks key slots" "$slots" || result FAIL "luks key slots" "${slots:-no LUKS device}"
pcrs="$(vm 'dev=$(blkid -t TYPE=crypto_LUKS -o device | head -1); cryptsetup luksDump "$dev" | sed -n "s/.*tpm2-hash-pcrs: *//p" | head -1' || true)"
[[ "$pcrs" == 7 ]] && result PASS "tpm2 policy" "PCR $pcrs" || result FAIL "tpm2 policy" "PCRs: ${pcrs:-none}"
boot_checks "boot 1:"

log "snapshots before the dnf transaction:"; vm 'snapper list' >&2 || true
before="$(vm 'snapper --csvout list --columns number | tail -1')"
t0=$(date +%s)
if vm "dnf -y install $TEST_PACKAGE" >"$LOGS/dnf-install.log" 2>&1; then
  result PASS "dnf install $TEST_PACKAGE" "$(( $(date +%s) - t0 ))s"
else
  tail -20 "$LOGS/dnf-install.log" >&2
  result FAIL "dnf install $TEST_PACKAGE" "see dnf-install.log"
fi
pair="$(vm 'snapper --csvout list --columns number,type,pre-number,description | tail -1')"
post_num="${pair%%,*}"
pre_num="$(cut -d, -f3 <<<"$pair")"
pre_type="$(vm "snapper --csvout list --columns number,type | awk -F, -v n='$pre_num' '\$1 == n {print \$2}'" || true)"
if [[ "$pair" == *,post,* && "$pair" == *"$TEST_PACKAGE"* && "$pre_type" == pre && "$post_num" -gt "${before:-0}" ]]; then
  result PASS "snapper pre/post" "pre $pre_num, post $post_num ($(cut -d, -f4- <<<"$pair"))"
else
  result FAIL "snapper pre/post" "newest: '$pair', before: $before"
  pre_num=""
fi
if [[ -n "$pre_num" ]] && vm "basalt-snapshot-boot list" | grep -qw "$pre_num"; then
  result PASS "snapshot in boot menu" "snapshot $pre_num listed"
else
  result FAIL "snapshot in boot menu" "$(vm 'basalt-snapshot-boot list 2>&1 | head -3' | paste -sd' ')"
fi

default_before="$(vm 'btrfs subvolume get-default /')"
if [[ -n "$pre_num" ]]; then
  out="$(vm "printf 'n\n' | basalt-rollback $pre_num" 2>&1)" && rc=0 || rc=$?
  printf '%s\n' "$out" >"$LOGS/rollback-dry-run.log"
  default_after="$(vm 'btrfs subvolume get-default /')"
  if [[ $rc == 1 && "$out" == *"Command: snap"*"rollback"* && "$out" == *Cancelled.* && "$default_before" == "$default_after" ]]; then
    result PASS "basalt-rollback dry run" "snapshot $pre_num: command shown, declined, default subvolume unchanged"
  else
    result FAIL "basalt-rollback dry run" "exit $rc, see rollback-dry-run.log"
  fi
else
  result FAIL "basalt-rollback dry run" "no pre snapshot to roll back to"
fi
if vm 'basalt-rollback --kernels' >"$LOGS/rollback-kernels.log" 2>&1; then
  result PASS "basalt-rollback --kernels" "kernel table shown"
else
  result FAIL "basalt-rollback --kernels" "see rollback-kernels.log"
fi

# System assistant: installed by the kickstart, its daemon enabled and
# confined, read-only diagnosis, notifications idle on a server, and a
# sealed rotation of the audit log (verified again after the reboot).
if vm 'rpm -q basalt-assistant basalt-assistant-selinux' >"$LOGS/rpm-assistant.txt" 2>&1; then
  result PASS "assistant installed" "$(paste -sd' ' "$LOGS/rpm-assistant.txt")"
else
  result FAIL "assistant installed" "$(paste -sd' ' "$LOGS/rpm-assistant.txt")"
fi
st="$(vm 'printf "%s %s %s" "$(systemctl is-enabled basalt-assistantd)" "$(systemctl is-active basalt-assistantd)" "$(systemctl is-enabled basalt-audit-rotate.timer)"' || true)"
[[ "$st" == "enabled active enabled" ]] && result PASS "assistant daemon enabled" "basalt-assistantd enabled, active; rotation timer enabled" ||
  result FAIL "assistant daemon enabled" "basalt-assistantd / timer: $st"
dom="$(vm 'ps -eo label,comm | awk "/basalt-assistan/ {print \$1}"' || true)"
[[ "$dom" == *:basalt_assistant_t:* ]] && result PASS "assistant daemon confined" "$dom" || result FAIL "assistant daemon confined" "${dom:-not running}"
nt="$(vm 'printf "%s %s" "$(systemctl is-enabled basalt-notify)" "$(systemctl show -p Result --value basalt-notify)"; echo; journalctl -b -u basalt-notify -o cat | grep -m1 "^basalt-notify:"' || true)"
[[ "$nt" == "enabled success"*"nothing to deliver"* ]] && result PASS "notifications on a server" "basalt-notify enabled, nothing to deliver (no desktop, no webhook)" ||
  result FAIL "notifications on a server" "$nt"
if vm 'basalt status' >"$LOGS/basalt-status.txt" 2>&1 && grep -q '^  SELinux  *Enforcing' "$LOGS/basalt-status.txt"; then
  result PASS "basalt status" "$(grep -c . "$LOGS/basalt-status.txt") lines"
else
  result FAIL "basalt status" "see basalt-status.txt"
fi
if vm 'basalt audit verify && basalt audit rotate --force && basalt audit verify && systemctl restart basalt-assistantd && sleep 3 && basalt audit verify' >"$LOGS/audit-rotate.txt" 2>&1; then
  cur_attr="$(vm 'lsattr -l /var/log/basalt-assistant/audit.jsonl' 2>&1 || true)"
  old_attr="$(vm 'lsattr -l /var/log/basalt-assistant/audit-*.jsonl' 2>&1 || true)"
  attrs="current: ${cur_attr##* }, sealed: ${old_attr##* }"
  if grep -q '2 files, 1 seal,' "$LOGS/audit-rotate.txt" && [[ "$cur_attr" == *Append_Only* && "$old_attr" == *Immutable* ]]; then
    result PASS "audit sealed rotation" "$(tail -1 "$LOGS/audit-rotate.txt"); $attrs"
  else
    result FAIL "audit sealed rotation" "see audit-rotate.txt; attributes: $attrs"
  fi
else
  result FAIL "audit sealed rotation" "see audit-rotate.txt"
fi

# Per-session egress and the audit ledger: installed and enabled by the
# kickstart, each in its own SELinux domain; the ledger signs exports with
# its TPM-held key (the boot test has an emulated TPM) and answers through
# the `basalt ledger` spelling (the basalt command's basalt-<name> fallback).
if vm 'rpm -q basalt-resolver basalt-resolver-selinux basalt-ledger basalt-ledger-selinux' >"$LOGS/rpm-ledger.txt" 2>&1; then
  result PASS "resolver and ledger installed" "$(paste -sd' ' "$LOGS/rpm-ledger.txt")"
else
  result FAIL "resolver and ledger installed" "$(paste -sd' ' "$LOGS/rpm-ledger.txt")"
fi
st="$(vm 'printf "%s %s %s %s" "$(systemctl is-enabled basalt-resolver)" "$(systemctl is-active basalt-resolver)" "$(systemctl is-enabled basalt-ledger)" "$(systemctl is-active basalt-ledger)"' || true)"
[[ "$st" == "enabled active enabled active" ]] && result PASS "resolver and ledger enabled" "both enabled, active" ||
  result FAIL "resolver and ledger enabled" "basalt-resolver / basalt-ledger: $st"
dom="$(vm 'ps -eo label,comm | awk "/basalt-(resolver|ledgerd)/ {print \$1}" | sort -u | paste -sd" "' || true)"
[[ "$dom" == *:basalt_ledger_t:* && "$dom" == *:basalt_resolver_t:* ]] && result PASS "resolver and ledger confined" "$dom" ||
  result FAIL "resolver and ledger confined" "${dom:-not running}"
if vm 'basalt ledger status && basalt-ledger verify && basalt-ledger export -n 20 -o /root/ledger-ci-export.json && basalt-ledger verify-export /root/ledger-ci-export.json --key /var/log/basalt-ledger/keys/export.pub' >"$LOGS/ledger.txt" 2>&1 &&
   grep -q '(tpm' "$LOGS/ledger.txt"; then
  result PASS "ledger: TPM-signed export" "$(grep -m1 'export key' "$LOGS/ledger.txt"); $(grep -m1 'ledger chain intact' "$LOGS/ledger.txt")"
else
  result FAIL "ledger: TPM-signed export" "see ledger.txt"
fi

# --- 4. reboot ------------------------------------------------------------------------

boot_id="$(vm 'cat /proc/sys/kernel/random/boot_id')"
vm 'systemctl reboot' >/dev/null 2>&1 || true
sleep 15
t0=$(date +%s)
rebooted=0
while (( $(date +%s) - t0 < BOOT_TIMEOUT )); do
  if grep -aqE "$PROMPT_RE" "$LOGS/serial-boot.log"; then break; fi
  new_id="$(vm 'cat /proc/sys/kernel/random/boot_id' 2>/dev/null || true)"
  if [[ -n "$new_id" && "$new_id" != "$boot_id" ]]; then rebooted=1; break; fi
  sleep 3
done
if [[ $rebooted == 1 ]]; then
  result PASS "reboot to ssh" "$(( $(date +%s) - t0 + 15 ))s"
  vm 'systemctl is-system-running --wait >/dev/null 2>&1 || true'
  boot_checks "boot 2:"
  if vm "rpm -q $TEST_PACKAGE" >/dev/null; then
    result PASS "package persists" "$(vm "rpm -q $TEST_PACKAGE")"
  else
    result FAIL "package persists" "$TEST_PACKAGE missing after reboot"
  fi
  if out="$(vm 'systemctl is-active basalt-assistantd basalt-resolver basalt-ledger && basalt audit verify && basalt-ledger verify' 2>&1)"; then
    result PASS "boot 2: assistant and audit" "$(tail -1 <<<"$out")"
  else
    result FAIL "boot 2: assistant and audit" "$(paste -sd' ' <<<"$out")"
  fi
else
  result FAIL "reboot to ssh" "no SSH on a new boot within ${BOOT_TIMEOUT}s (prompt seen: $(grep -acE "$PROMPT_RE" "$LOGS/serial-boot.log"))"
fi

vm 'snapper list' >"$LOGS/snapper-list.txt" 2>&1 || true
vm 'systemctl poweroff' >/dev/null 2>&1 || true
wait_qemu_exit 180 "$LOGS/serial-boot.log" || log "the VM did not power off in 180s (killed)"

echo >&2
log "summary ($failures failed):"
cat "$SUMMARY" >&2
[[ $failures == 0 ]] || die "$failures check(s) failed"
log "boot test passed"
