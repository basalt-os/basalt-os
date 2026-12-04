#!/usr/bin/env bash
# Test of basalt-serial-console-repair on fixture trees: the installer's
# console=ttyS0,115200n8 leaves a desktop without a serial port, and
# nothing else changes anywhere.
# The variables a check reads are used inside its eval string.
# shellcheck disable=SC2034
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
t=$(mktemp -d)
trap 'rm -rf "$t"' EXIT
fail=0
check() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi; }

arg=console=ttyS0,115200n8
# A fake grub2-editenv over a plain "key=value" file (the real block is a
# fixed-size file; only the list and set commands are used).
cat >"$t/editenv" <<'EOF'
#!/usr/bin/env bash
f=$1; shift
case $1 in
  list) cat "$f" ;;
  set) k=${2%%=*}; grep -v "^$k=" "$f" >"$f.new" || :; printf '%s\n' "$2" >>"$f.new"; mv "$f.new" "$f" ;;
esac
EOF
chmod +x "$t/editenv"
: >"$t/systemctl.log"
cat >"$t/systemctl" <<EOF
#!/usr/bin/env bash
echo "\$*" >>"$t/systemctl.log"
EOF
chmod +x "$t/systemctl"

# mkroot DIR VARIANT TTYTYPE: an installed desktop as basalt-installer
# 0.2.6 wrote it (and one boot entry with the argument first, one written
# by hand with a longer look-alike argument that must stay).
mkroot() {
  local r=$1
  mkdir -p "$r/etc/kernel" "$r/etc/default" "$r/boot/loader/entries" "$r/boot/grub2" "$r/usr/lib" "$r/sys/class/tty/ttyS0"
  printf 'NAME="Basalt OS"\nVARIANT_ID=%s\n' "$2" >"$r/usr/lib/os-release"
  [ -n "$3" ] && printf '%s\n' "$3" >"$r/sys/class/tty/ttyS0/type"
  echo "root=UUID=1234 ro $arg console=tty0 rhgb quiet plymouth.ignore-serial-consoles lockdown=integrity module.sig_enforce=1" >"$r/etc/kernel/cmdline"
  cat >"$r/etc/default/grub" <<EOF
GRUB_TIMEOUT=5
GRUB_TERMINAL_INPUT="serial console"
GRUB_TERMINAL_OUTPUT="serial console"
GRUB_SERIAL_COMMAND="serial --speed=115200 --unit=0 --word=8 --parity=no --stop=1"
GRUB_CMDLINE_LINUX="$arg console=tty0 rhgb quiet plymouth.ignore-serial-consoles lockdown=integrity module.sig_enforce=1"
GRUB_ENABLE_BLSCFG=true
EOF
  cat >"$r/boot/loader/entries/abc-7.3.6-200.fc44.x86_64.conf" <<EOF
title Basalt OS (7.3.6-200.fc44.x86_64)
version 7.3.6-200.fc44.x86_64
linux /vmlinuz-7.3.6-200.fc44.x86_64
options root=UUID=1234 ro $arg console=tty0 rhgb quiet
grub_users \$grub_users
EOF
  cat >"$r/boot/loader/entries/abc-0-rescue.conf" <<EOF
title Basalt OS rescue
options $arg console=ttyS0,9600 xconsole=ttyS0,115200n8 ${arg}x
EOF
  printf '# GRUB Environment Block\nsaved_entry=abc\nkernelopts=root=UUID=1234 ro %s console=tty0\n' "$arg" >"$r/boot/grub2/grubenv"
}
run() { BASALT_ROOT=$1 BASALT_SYSTEMCTL=$t/systemctl BASALT_GRUB_EDITENV=$t/editenv BASALT_NO_LOGGER=1 "$here/basalt-serial-console-repair"; }

# --- a desktop without a UART: the argument goes, nothing else changes --------
r=$t/laptop
mkroot "$r" desktop 0
cp -a "$r" "$t/laptop.orig"
out=$(run "$r")
check "exits 0" 'true'
check "/etc/kernel/cmdline lost exactly the argument" \
  '[ "$(cat "$r/etc/kernel/cmdline")" = "root=UUID=1234 ro console=tty0 rhgb quiet plymouth.ignore-serial-consoles lockdown=integrity module.sig_enforce=1" ]'
check "GRUB_CMDLINE_LINUX lost exactly the argument" \
  'grep -qx "GRUB_CMDLINE_LINUX=\"console=tty0 rhgb quiet plymouth.ignore-serial-consoles lockdown=integrity module.sig_enforce=1\"" "$r/etc/default/grub"'
check "the other GRUB settings are untouched" \
  '[ "$(grep -v ^GRUB_CMDLINE_LINUX= "$r/etc/default/grub")" = "$(grep -v ^GRUB_CMDLINE_LINUX= "$t/laptop.orig/etc/default/grub")" ]'
check "the boot entry's options lost exactly the argument" \
  'grep -qx "options root=UUID=1234 ro console=tty0 rhgb quiet" "$r/boot/loader/entries/abc-7.3.6-200.fc44.x86_64.conf"'
check "the boot entry's other lines are untouched" \
  '[ "$(grep -v ^options "$r/boot/loader/entries/abc-7.3.6-200.fc44.x86_64.conf")" = "$(grep -v ^options "$t/laptop.orig/boot/loader/entries/abc-7.3.6-200.fc44.x86_64.conf")" ]'
check "an argument first on the options line goes, look-alikes and other ports stay" \
  'grep -qx "options console=ttyS0,9600 xconsole=ttyS0,115200n8 ${arg}x" "$r/boot/loader/entries/abc-0-rescue.conf"'
check "kernelopts lost exactly the argument" 'grep -qx "kernelopts=root=UUID=1234 ro console=tty0" "$r/boot/grub2/grubenv"'
check "the other environment variables are untouched" 'grep -qx "saved_entry=abc" "$r/boot/grub2/grubenv"'
check "says what it changed" '[ "$(grep -c "removed $arg from" <<<"$out")" = 5 ]'
check "a fixture tree never stops units of the host" '[ ! -s "$t/systemctl.log" ]'
check "it records that it ran" 'grep -q "removed" "$r/var/lib/basalt-release/serial-console-repair.done"'
snap=$(cd "$r" && find etc boot -type f -exec sha256sum {} + | sort)
out=$(run "$r")
check "a second run changes nothing and says nothing" '[ -z "$out" ] && [ "$snap" = "$(cd "$r" && find etc boot -type f -exec sha256sum {} + | sort)" ]'
rm "$r/var/lib/basalt-release/serial-console-repair.done"
out=$(run "$r")
check "idempotent even without its record" '[ -z "$out" ] && [ "$snap" = "$(cd "$r" && find etc boot -type f -exec sha256sum {} + | sort)" ]'

# --- once it ran, an argument the administrator puts back stays --------------
echo "root=UUID=1234 ro $arg" >"$r/etc/kernel/cmdline"
run "$r" >/dev/null
check "an argument put back by hand is kept" 'grep -q "$arg" "$r/etc/kernel/cmdline"'

# --- a machine with a real UART (QEMU reports 4): nothing changes -----------
r=$t/qemu
mkroot "$r" desktop 4
snap=$(cd "$r" && find etc boot -type f -exec sha256sum {} + | sort)
out=$(run "$r")
check "with a UART nothing changes" '[ -z "$out" ] && [ "$snap" = "$(cd "$r" && find etc boot -type f -exec sha256sum {} + | sort)" ]'
check "with a UART it records that it kept it" 'grep -q "kept" "$r/var/lib/basalt-release/serial-console-repair.done"'

# --- no ttyS0 at all counts as no UART ---------------------------------------
r=$t/nottys
mkroot "$r" desktop ""
rm -rf "$r/sys/class/tty/ttyS0"
run "$r" >/dev/null
check "without ttyS0 the argument goes" '! grep -q "$arg" "$r/etc/kernel/cmdline"'

# --- a server keeps its serial console ----------------------------------------
r=$t/server
mkroot "$r" server 0
snap=$(cd "$r" && find etc boot -type f -exec sha256sum {} + | sort)
out=$(run "$r")
check "a server is not touched" '[ -z "$out" ] && [ "$snap" = "$(cd "$r" && find etc boot -type f -exec sha256sum {} + | sort)" ]'
check "a server is looked at again on the next update" '[ ! -e "$r/var/lib/basalt-release/serial-console-repair.done" ]'

# --- missing files and an unwritable state directory never fail -------------
r=$t/bare
mkdir -p "$r/usr/lib"
echo VARIANT_ID=desktop >"$r/usr/lib/os-release"
check "a tree without the files exits 0" 'run "$r" >/dev/null'

[ "$fail" = 0 ] && echo "serial console repair: all checks passed"
exit "$fail"
