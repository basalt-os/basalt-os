#!/bin/bash
# snapper's number cleanup against the Snapshots page's keep promises, on a
# lab VM (as root, inside it). It makes 2 x 12 snapshots more than
# NUMBER_LIMIT through real dnf transactions, runs `snapper cleanup number`
# (NUMBER_MIN_AGE 0 for the run, restored after) and checks that what the
# page keeps survives:
#   - the first snapshot (basalt-snapshots-setup --keep-initial);
#   - the snapshot that holds a role (basalt-keep=undo, set exactly as the
#     assistant's applier does after an update: apply.KeepCommands);
#   - a snapshot taken by hand (snapshot.create: no cleanup algorithm);
# and that a snapshot left as the applier created it before (number
# cleanup, no role) is removed by snapper once past the limit (the control:
# what happened to the undo's snapshot before).
# Changes snapshots: run it on a lab VM only.
set -uo pipefail
cfg=/etc/snapper/configs/root
pass=0 fail=0
ok() { pass=$((pass + 1)); echo "ok    $*"; }
bad() { fail=$((fail + 1)); echo "FAIL  $*"; }
sn() { snapper -c root "$@"; }
exists() { sn --csvout list --columns number | grep -qx "$1"; }
min_age=$(sed -n 's/^NUMBER_MIN_AGE="\(.*\)"/\1/p' $cfg)
# snapperd caches the configuration: stopped after each change (D-Bus
# starts it again).
trap 'sed -i "s/^NUMBER_MIN_AGE=.*/NUMBER_MIN_AGE=\"$min_age\"/" $cfg; systemctl stop snapperd 2>/dev/null' EXIT
sed -i 's/^NUMBER_MIN_AGE=.*/NUMBER_MIN_AGE="0"/' $cfg
systemctl stop snapperd 2>/dev/null
limit=$(sed -n 's/^NUMBER_LIMIT="\(.*\)"/\1/p' $cfg)
echo "NUMBER_LIMIT=$limit NUMBER_LIMIT_IMPORTANT=$(sed -n 's/^NUMBER_LIMIT_IMPORTANT="\(.*\)"/\1/p' $cfg)"

basalt-snapshots-setup --keep-initial
initial=$(sn --csvout list --columns number,description | awk -F, '$2 == "initial state" {print $1; exit}')
dnf -y -q install units >/dev/null 2>&1
dnf -y -q remove units >/dev/null 2>&1
read -r undo control <<<"$(sn --csvout list --columns number,type,userdata | awk -F, '$2 == "pre" && $3 ~ /basalt=dnf/ {print $1}' | tail -2 | paste -sd' ')"
# The role, as the applier gives it after an update.
sn modify --cleanup-algorithm "" --userdata basalt-keep=undo "$undo"
# The control stays as the applier left it before: number cleanup, no role.
manual=$(sn create -t single -p --userdata basalt=manual -d "lab: taken by hand")
echo "initial $initial, undo $undo, control $control, manual $manual"

for _ in $(seq 1 $(( (limit + 4) / 2 ))); do
  dnf -y -q install units >/dev/null 2>&1
  dnf -y -q remove units >/dev/null 2>&1
done
echo "snapshots now: $(sn --csvout list --columns number | grep -vxc 0)"
sn cleanup number
echo "after snapper cleanup number: $(sn --csvout list --columns number | grep -vxc 0)"

exists "$initial" && ok "the first snapshot ($initial) survives" || bad "the first snapshot ($initial) was removed"
exists "$undo" && ok "the undo's snapshot ($undo, basalt-keep=undo) survives" || bad "the undo's snapshot ($undo) was removed"
exists "$manual" && ok "the snapshot taken by hand ($manual) survives" || bad "the snapshot taken by hand ($manual) was removed"
exists "$control" && bad "control: the snapshot without a role ($control) survived (the run did not reach the limit)" || ok "control: the snapshot without a role ($control) was removed by snapper's number cleanup, as the undo's snapshot was before"
echo "passed $pass, failed $fail"
[ "$fail" = 0 ]
