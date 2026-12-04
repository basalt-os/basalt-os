#!/usr/bin/env bash
# Test of basalt-desktop-bluetooth with a fake systemctl: Bluetooth is
# enabled once on the desktop edition when the unit is in Basalt's preset
# default state, and an administrator's choice is never overridden.
# The variables a check reads are used inside its eval string.
# shellcheck disable=SC2034
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
t=$(mktemp -d)
trap 'rm -rf "$t"' EXIT
fail=0
check() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi; }

# The fake systemctl answers from $t/state ("now preset") and logs the
# changes it is asked for.
cat >"$t/systemctl" <<EOF
#!/usr/bin/env bash
read -r now preset <"$t/state" || :
[ "\${1#--root=}" != "\$1" ] && shift
case \$1 in
  is-enabled) [ -n "\$now" ] && echo "\$now" ;;
  list-unit-files) [ -n "\$now" ] && echo "bluetooth.service \$now \$preset" ;;
  enable|disable|start) echo "\$*" >>"$t/calls" ;;
esac
EOF
chmod +x "$t/systemctl"

mkroot() {
  rm -rf "$t/root" "$t/calls"
  mkdir -p "$t/root/usr/lib/systemd/system"
  echo "VARIANT_ID=$1" >"$t/root/usr/lib/os-release"
  [ "$2" = yes ] && : >"$t/root/usr/lib/systemd/system/bluetooth.service"
  echo "$3" >"$t/state"
  : >"$t/calls"
}
run() { BASALT_ROOT=$t/root BASALT_SYSTEMCTL=$t/systemctl BASALT_NO_LOGGER=1 "$here/basalt-desktop-bluetooth"; }
marker=$t/root/var/lib/basalt-release/desktop-bluetooth.done

mkroot desktop yes "disabled disabled"
out=$(run)
check "desktop in the preset default state: enabled" 'grep -qx "enable bluetooth.service" "$t/calls"'
check "a fixture tree is never started" '! grep -q "^start" "$t/calls"'
check "says so" 'grep -q "enabled bluetooth.service" <<<"$out"'
check "records that it ran" 'grep -qx enabled "$marker"'
echo "disabled disabled" >"$t/state"; : >"$t/calls"
run >/dev/null
check "runs once: a later disable is kept" '[ ! -s "$t/calls" ]'

mkroot desktop yes "masked disabled"
out=$(run)
check "masked: untouched" '[ ! -s "$t/calls" ] && grep -q "masked" <<<"$out"'

mkroot desktop yes "disabled enabled"
out=$(run)
check "disabled against its preset (an administrator's choice): untouched" '[ ! -s "$t/calls" ] && grep -q "kept disabled" "$marker"'

mkroot desktop yes "enabled disabled"
run >/dev/null
check "already enabled: nothing to do" '[ ! -s "$t/calls" ] && grep -q "already enabled" "$marker"'

mkroot server yes "disabled disabled"
out=$(run)
check "a server stays off and is looked at again later" '[ ! -s "$t/calls" ] && [ -z "$out" ] && [ ! -e "$marker" ]'

mkroot desktop no "disabled disabled"
run >/dev/null
check "without bluez nothing happens, and it looks again later" '[ ! -s "$t/calls" ] && [ ! -e "$marker" ]'

mkroot desktop yes ""
run >/dev/null
check "systemctl without an answer: nothing, decided later" '[ ! -s "$t/calls" ] && [ ! -e "$marker" ]'

mkroot desktop yes "disabled"
run >/dev/null
check "no preset column: nothing, decided later" '[ ! -s "$t/calls" ] && [ ! -e "$marker" ]'

[ "$fail" = 0 ] && echo "desktop bluetooth: all checks passed"
exit "$fail"
