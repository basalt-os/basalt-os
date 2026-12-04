#!/usr/bin/bash
# Tests of basalt-rollback, basalt-rollback-pending and the relabel script
# basalt-rollback writes, on a fake root with stand-in snapper, btrfs, grubby
# and grub2 tools (no root, no btrfs needed):
#
#   tests/rollback-test.sh [PATH-TO-basalt-rollback]
#
# Each case prints ok or FAIL; the exit status is the number of failures.
set -uo pipefail
here="$(cd "$(dirname "$0")/.." && pwd)"
script="$(realpath "${1:-$here/basalt-rollback}")"
pending="$here/basalt-rollback-pending"
fail=0 pass=0
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT

ok() { pass=$((pass + 1)); echo "ok    $1"; }
bad() { fail=$((fail + 1)); echo "FAIL  $1"; [[ -n "${2:-}" ]] && sed 's/^/      /' <<<"$2"; }
check() { if eval "$2"; then ok "$1"; else bad "$1" "${3:-}"; fi; }

# --- stand-ins -------------------------------------------------------------------------

mkdir -p "$T/bin"
cat >"$T/bin/snapper" <<'EOF'
#!/usr/bin/bash
# State in $FAKE: list of snapshots, the default subvolume, calls.
echo "snapper $*" >>"$FAKE/calls"
while [[ $# -gt 0 && "$1" == -* && "$1" != --ambit ]]; do
  case "$1" in -c) shift 2 ;; *) shift ;; esac
done
case "$1" in
  get-config) exit 0 ;;
  list)
    cols="${*: -1}"
    for d in "$BASALT_ROLLBACK_ROOT"/.snapshots/*/; do
      n="${d%/}"; n="${n##*/}"
      if [[ "$cols" == number ]]; then echo "$n"; else echo "$n,single,2026-12-01 10:00:00,snap $n"; fi
    done | sort -n ;;
  --ambit)
    [[ -e "$FAKE/snapper-fails" ]] && { echo "snapper: rollback failed" >&2; exit 1; }
    n="${@: -1}"
    [[ "$n" =~ ^[0-9]+$ ]] || n="$(cat "$FAKE/booted")"
    mkdir -p "$BASALT_ROLLBACK_ROOT/.snapshots/12"
    cp -a "$BASALT_ROLLBACK_ROOT/.snapshots/$n/snapshot" "$BASALT_ROLLBACK_ROOT/.snapshots/12/snapshot"
    [[ -e "$FAKE/break-etc" ]] && { rm -rf "$BASALT_ROLLBACK_ROOT/.snapshots/12/snapshot/etc/basalt"; : >"$BASALT_ROLLBACK_ROOT/.snapshots/12/snapshot/etc/basalt"; }
    echo 260 >"$FAKE/default"
    echo "${FAKE_NEW_PATH:-root/.snapshots/12/snapshot}" >"$FAKE/default-path" ;;
esac
EOF
cat >"$T/bin/btrfs" <<'EOF'
#!/usr/bin/bash
case "$1 $2" in
  "subvolume get-default") echo "ID $(cat "$FAKE/default") gen 10 top level 256 path $(cat "$FAKE/default-path")" ;;
  "inspect-internal rootid") cat "$FAKE/running" ;;
esac
EOF
cat >"$T/bin/grubby" <<'EOF'
#!/usr/bin/bash
[[ "$1" == --default-kernel ]] && echo "$BASALT_ROLLBACK_ROOT/boot/vmlinuz-$(cat "$FAKE/default-kernel")"
EOF
cat >"$T/bin/grub2-set-default" <<'EOF'
#!/usr/bin/bash
echo "grub2-set-default $*" >>"$FAKE/calls"
echo "$1" >"$FAKE/saved"
EOF
cat >"$T/bin/grub2-editenv" <<'EOF'
#!/usr/bin/bash
[[ -s "$FAKE/saved" ]] && echo "saved_entry=$(cat "$FAKE/saved")"
EOF
cat >"$T/bin/df" <<'EOF'
#!/usr/bin/bash
echo "Filesystem 1024-blocks Used Available Capacity Mounted on"
echo "/dev/fake 20000000 1000 ${FAKE_FREE_KB:-9000000} 1% /"
EOF
for t in matchpathcon chcon logger rpm uname; do printf '#!/usr/bin/bash\nexit 0\n' >"$T/bin/$t"; done
printf '#!/usr/bin/bash\nexit 0\n' >"$T/bin/snapshot-boot"
chmod +x "$T/bin"/*
export PATH="$T/bin:$PATH" BASALT_SNAPSHOT_BOOT="$T/bin/snapshot-boot" TMPDIR="$T"

K1=6.19.10-300.fc44.x86_64 K2=7.3.6-200.fc44.x86_64

# new_case: a fresh fake root. Snapshot 4 has kernel K1's complete modules
# (vfat, fat, dm-crypt), the root runs K2, both on /boot with boot entries.
new_case() {
  local r="$T/case" s
  rm -rf "$r"; mkdir -p "$r/fake"
  export BASALT_ROLLBACK_ROOT="$r/root" FAKE="$r/fake" BASALT_ROLLBACK_CMDLINE="$r/fake/cmdline"
  unset FAKE_NEW_PATH FAKE_FREE_KB
  echo "BOOT_IMAGE=/vmlinuz-$K2 root=UUID=x ro" >"$FAKE/cmdline"
  mkdir -p "$BASALT_ROLLBACK_ROOT/boot/loader/entries" "$BASALT_ROLLBACK_ROOT/etc"
  for k in $K1 $K2; do
    : >"$BASALT_ROLLBACK_ROOT/boot/vmlinuz-$k"; : >"$BASALT_ROLLBACK_ROOT/boot/initramfs-$k.img"
    : >"$BASALT_ROLLBACK_ROOT/boot/loader/entries/abc-$k.conf"
  done
  s="$BASALT_ROLLBACK_ROOT/.snapshots/4/snapshot"
  modules "$s" $K1
  modules "$BASALT_ROLLBACK_ROOT" $K2
  for root in "$s" "$BASALT_ROLLBACK_ROOT"; do
    mkdir -p "$root/etc"
    printf 'UUID=a / btrfs subvol=root 0 0\nUUID=b /boot ext4 defaults 1 2\nUUID=c /boot/efi vfat umask=0077 0 2\n/dev/mapper/luks-d /home ext4 defaults 1 2\n' >"$root/etc/fstab"
    printf 'luks-d UUID=d /etc/cryptsetup-keys.d/luks-d.key\n' >"$root/etc/crypttab"
  done
  echo 256 >"$FAKE/default"; echo 256 >"$FAKE/running"; echo "root" >"$FAKE/default-path"
  echo "$K2" >"$FAKE/default-kernel"; echo "abc-$K2" >"$FAKE/saved"
  : >"$FAKE/calls"
}

# modules ROOT K: a complete modules tree for K in ROOT.
modules() {
  local d="$1/usr/lib/modules/$2"
  mkdir -p "$d/kernel/fs/fat" "$d/kernel/drivers/md" "$d/kernel/fs/ext4"
  : >"$d/kernel/fs/fat/vfat.ko.xz"; : >"$d/kernel/fs/fat/fat.ko.xz"; : >"$d/kernel/drivers/md/dm-crypt.ko.xz"
  printf 'kernel/fs/fat/vfat.ko.xz: kernel/fs/fat/fat.ko.xz\nkernel/fs/fat/fat.ko.xz:\nkernel/drivers/md/dm-crypt.ko.xz:\n' >"$d/modules.dep"
  printf 'kernel/fs/ext4/ext4.ko\nkernel/fs/btrfs/btrfs.ko\n' >"$d/modules.builtin"
}

run() { out="$(bash "$script" "$@" 2>&1)"; rc=$?; }
called() { grep -q -- "$1" "$FAKE/calls"; }

# --- H: a kernel needs a complete modules tree and the modules the mounts need ---------

new_case
rm -rf "$BASALT_ROLLBACK_ROOT/.snapshots/4/snapshot/usr/lib/modules/$K1"/*
run --yes 4
check "an empty modules directory is not a usable kernel: refused, nothing changed" \
  '[[ $rc != 0 ]] && ! called "rollback" && [[ $(cat "$FAKE/saved") == abc-$K2 ]]' "$out"

new_case
rm "$BASALT_ROLLBACK_ROOT/.snapshots/4/snapshot/usr/lib/modules/$K1/kernel/fs/fat/vfat.ko.xz"
run --yes 4
check "a kernel without the vfat module /boot/efi needs is refused" \
  '[[ $rc != 0 ]] && ! called "rollback" && grep -q "vfat" <<<"$out"' "$out"

new_case
sed -i '/dm-crypt/d' "$BASALT_ROLLBACK_ROOT/.snapshots/4/snapshot/usr/lib/modules/$K1/modules.dep"
run --yes 4
check "a kernel without dm_crypt, with a volume in crypttab, is refused" \
  '[[ $rc != 0 ]] && ! called "rollback" && grep -q "dm_crypt" <<<"$out"' "$out"

new_case
run --yes 4
check "a complete kernel: rolled back, its entry the default, success" \
  '[[ $rc == 0 ]] && called "rollback" && [[ $(cat "$FAKE/saved") == abc-$K1 ]] && grep -q "Rolled back to snapshot 4, restart needed." <<<"$out"' "$out"

# --- C: everything that can fail before the switch; after it, warnings -----------------

new_case
rm "$BASALT_ROLLBACK_ROOT/boot/loader/entries/abc-$K1.conf"
run --yes 4
check "no boot entry for the kernel: refused before the switch" \
  '[[ $rc != 0 ]] && ! called "rollback"' "$out"

new_case
: >"$FAKE/snapper-fails"
run --yes 4
check "snapper rollback fails: the default boot entry is restored, failure" \
  '[[ $rc != 0 ]] && [[ $(cat "$FAKE/saved") == abc-$K2 ]]' "$out"

new_case
export FAKE_FREE_KB=1000
run --yes 4
check "a full root file system: refused before the switch" \
  '[[ $rc != 0 ]] && ! called "rollback" && grep -qi "free" <<<"$out"' "$out"

new_case
: >"$FAKE/break-etc"
run --yes --relabel /var/log 4
check "the relabel unit cannot be written after the switch: success with a warning, not a failure" \
  '[[ $rc == 0 ]] && called "rollback" && grep -q "warning" <<<"$out" && grep -q "restart needed, with 1 warning" <<<"$out"' "$out"
check "that warning is a notice too" \
  'grep -q "relabel" "$BASALT_ROLLBACK_ROOT/var/log/basalt/snapshots.log" 2>/dev/null' "$out"

new_case
export FAKE_NEW_PATH=elsewhere
run --yes --relabel /var/log 4
check "a new default that is not a snapshot path: a warning, never silent" \
  '[[ $rc == 0 ]] && grep -q "warning: the new default subvolume" <<<"$out"' "$out"

# --- D: the relabel unit ------------------------------------------------------------------

new_case
run --yes --relabel /var/log:/var/lib/containers 4
u="$BASALT_ROLLBACK_ROOT/.snapshots/12/snapshot/etc/systemd/system/basalt-rollback-relabel.service"
check "the relabel unit has a timeout and runs its script" \
  'grep -q "^TimeoutStartSec=" "$u" && grep -q "relabel-after-rollback.sh" "$u"' "$(cat "$u" 2>/dev/null)"
check "it relabels only the volumes named" \
  '[[ "$(cat "$BASALT_ROLLBACK_ROOT/.snapshots/12/snapshot/etc/basalt/relabel-after-rollback" 2>/dev/null)" == $'"'"'/var/log\n/var/lib/containers'"'"' ]]'
run --yes --relabel /etc 4
check "a relabel path outside /var and /srv is refused" '[[ $rc != 0 ]]' "$out"

# The script, run in a sandbox: paths moved under $T/sb, restorecon a stand-in.
new_case
run --yes --relabel /var/log 4
sb="$T/sb"; rm -rf "$sb"; mkdir -p "$sb/etc/basalt" "$sb/etc/systemd/system/sysinit.target.wants" "$sb/var/log/basalt" "$sb/data"
src="$BASALT_ROLLBACK_ROOT/.snapshots/12/snapshot/etc/basalt/relabel-after-rollback.sh"
if [[ -f "$src" ]]; then
  sed -e "s|/etc/|$sb/etc/|g" -e "s|/var/log|$sb/var/log|g" -e "s|/usr/sbin/restorecon|$T/bin/restorecon|" "$src" >"$sb/relabel.sh"
  echo "$sb/data" >"$sb/etc/basalt/relabel-after-rollback"
  : >"$sb/etc/systemd/system/basalt-rollback-relabel.service"; : >"$sb/etc/systemd/system/sysinit.target.wants/basalt-rollback-relabel.service"
  printf '#!/usr/bin/bash\nexit 0\n' >"$T/bin/restorecon"; chmod +x "$T/bin/restorecon"
  bash "$sb/relabel.sh" >/dev/null 2>&1; rc=$?
  check "after success the relabel script removes itself, its unit and its marker" \
    '[[ $rc == 0 && ! -e "$sb/etc/basalt/relabel-after-rollback" && ! -e "$sb/etc/systemd/system/basalt-rollback-relabel.service" && ! -e "$sb/etc/basalt/relabel-after-rollback.sh" ]]'
  cp "$src" "$sb/etc/basalt/relabel-after-rollback.sh" 2>/dev/null
  echo "$sb/data" >"$sb/etc/basalt/relabel-after-rollback"
  : >"$sb/etc/systemd/system/basalt-rollback-relabel.service"
  printf '#!/usr/bin/bash\nexit 1\n' >"$T/bin/restorecon"
  for _ in 1 2 3; do bash "$sb/relabel.sh" >/dev/null 2>&1; done
  bash "$sb/relabel.sh" >/dev/null 2>&1; rc=$?
  check "after 3 failed starts it gives up, removes itself and leaves a notice" \
    '[[ $rc == 0 && ! -e "$sb/etc/basalt/relabel-after-rollback" && ! -e "$sb/etc/systemd/system/basalt-rollback-relabel.service" ]] && grep -q "gave up" "$sb/var/log/basalt/snapshots.log"'
  rm -f "$T/bin/restorecon"
else
  bad "the relabel script is written into the rolled-back root"
fi

# --- G: updates prepared for the next start ----------------------------------------------

new_case
ln -s /var/cache/dnf "$BASALT_ROLLBACK_ROOT/system-update"
run --yes 4
check "an update prepared in the running root: the rollback is refused" \
  '[[ $rc != 0 ]] && ! called "rollback" && grep -q "prepared" <<<"$out"' "$out"

new_case
ln -s /var/cache/dnf "$BASALT_ROLLBACK_ROOT/.snapshots/4/snapshot/system-update"
run --yes 4
check "an update prepared in the snapshot is removed from the rolled-back root" \
  '[[ $rc == 0 && ! -L "$BASALT_ROLLBACK_ROOT/.snapshots/12/snapshot/system-update" ]]' "$out"

new_case
mkdir -p "$BASALT_ROLLBACK_ROOT/usr/lib/sysimage/libdnf5/offline"
printf '[offline-transaction-state]\nverb = "upgrade"\nstatus = "download-complete"\n' >"$BASALT_ROLLBACK_ROOT/usr/lib/sysimage/libdnf5/offline/offline-transaction-state.toml"
run --yes 4
check "dnf5's offline update downloaded and waiting (no /system-update yet): refused" \
  '[[ $rc != 0 ]] && ! called "rollback" && grep -q "prepared" <<<"$out"' "$out"

new_case
mkdir -p "$BASALT_ROLLBACK_ROOT/.snapshots/4/snapshot/usr/lib/sysimage/libdnf5/offline"
printf 'status = "download-complete"\n' >"$BASALT_ROLLBACK_ROOT/.snapshots/4/snapshot/usr/lib/sysimage/libdnf5/offline/offline-transaction-state.toml"
run --yes 4
check "dnf5's offline state in the snapshot is forgotten in the rolled-back root" \
  '[[ $rc == 0 && ! -e "$BASALT_ROLLBACK_ROOT/.snapshots/12/snapshot/usr/lib/sysimage/libdnf5/offline" ]]' "$out"

# --- B: the default boot entry at shutdown, and dnf while a rollback is pending --------

new_case
run --yes 4
echo "$K2" >"$FAKE/default-kernel"     # a kernel update made K2 the default again
: >"$FAKE/calls"
out="$(bash "$script" --check-boot-entry 2>&1)"; rc=$?
check "at shutdown: a default kernel without modules in the next root is replaced by one that has them" \
  '[[ $rc == 0 ]] && called "grub2-set-default abc-$K1" && grep -q "kernel $K1 is the default now" "$BASALT_ROLLBACK_ROOT/var/log/basalt/snapshots.log"' "$out"

new_case
: >"$FAKE/calls"
out="$(bash "$script" --check-boot-entry 2>&1)"; rc=$?
check "at shutdown with no rollback pending and a good default: nothing changes" \
  '[[ $rc == 0 ]] && ! called "grub2-set-default"' "$out"

new_case
out="$(bash "$pending" 2>&1)"; rc=$?
check "dnf hook: no rollback pending, no output" '[[ $rc == 0 && -z "$out" ]]' "$out"
echo 260 >"$FAKE/default"; echo "root/.snapshots/12/snapshot" >"$FAKE/default-path"
out="$(bash "$pending" 2>&1)"; rc=$?
check "dnf hook: a rollback pending stops the transaction with a reason" \
  '[[ $rc != 0 ]] && grep -q "^error=A snapshot rollback waits for the restart" <<<"$out"' "$out"
new_case
echo "BOOT_IMAGE=x basalt.snapshot=7 ro" >"$FAKE/cmdline"
out="$(bash "$pending" 2>&1)"; rc=$?
check "dnf hook: started read-only from a snapshot stops the transaction" '[[ $rc != 0 ]] && grep -q "^error=" <<<"$out"' "$out"
: "$rc"

echo "passed $pass, failed $fail"
exit "$fail"
