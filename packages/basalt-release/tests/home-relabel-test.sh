#!/usr/bin/env bash
# Test of basalt-home-relabel on fixture trees with a fake restorecon: the
# sample finds entries without the policy's label, the scheduling runs once,
# the pass visits every entry under /home exactly once (never .snapshots,
# never through a symbolic link, never outside /home), a stopped pass carries
# on where it stopped, and a finished pass never runs again.
# The variables a check reads are used inside its eval string.
# shellcheck disable=SC2034
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
tool=$here/basalt-home-relabel
t=$(mktemp -d)
trap 'rm -rf "$t"' EXIT
fail=0
check() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi; }

# The fake restorecon: an entry "lacks the policy label" when its name
# contains "unl". -n -v names those entries ("Would relabel"); without -n
# every visited path is appended to $FAKE_LOG (one per line, NUL-free names
# in the fixture), and -p prints a "\r Nk" counter. -R walks the tree
# without following symbolic links (find -P), like restorecon.
cat >"$t/restorecon" <<'EOF'
#!/usr/bin/env bash
dry=0 rec=0 prog=0 nul=0 fromfile=""
paths=()
while [ $# -gt 0 ]; do
  case $1 in
    -n) dry=1 ;; -v) ;; -R) rec=1 ;; -p) prog=1 ;; -0) nul=1 ;;
    -f) fromfile=$2; shift ;;
    -*) echo "fake restorecon: unknown option $1" >&2; exit 9 ;;
    *) paths+=("$1") ;;
  esac
  shift
done
if [ "$fromfile" = - ]; then
  if [ $nul = 1 ]; then while IFS= read -r -d '' p; do paths+=("$p"); done
  else while IFS= read -r p; do paths+=("$p"); done; fi
fi
all=()
for p in "${paths[@]}"; do
  if [ $rec = 1 ]; then
    while IFS= read -r -d '' q; do all+=("$q"); done < <(find "$p" -print0)
  else
    all+=("$p")
  fi
done
n=0
for p in "${all[@]}"; do
  if [ -n "${FAKE_STOP_AT:-}" ] && [ "$p" = "$FAKE_STOP_AT" ] && [ ! -e "$FAKE_STOP_AT.stopped" ]; then
    : >"$FAKE_STOP_AT.stopped"
    echo $$ >"$FAKE_PIDFILE"
    sleep 30
  fi
  if [ $dry = 1 ]; then
    case ${p##*/} in *unl*) echo "Would relabel $p from <<none>> to system_u:object_r:user_home_t:s0" ;; esac
  else
    echo "$p" >>"$FAKE_LOG"
  fi
  n=$((n + 1))
  [ $prog = 1 ] && [ $((n % 1000)) = 0 ] && printf '\r %dk' $((n / 1000))
done
exit 0
EOF
cat >"$t/systemctl" <<EOF
#!/usr/bin/env bash
echo "\$*" >>"$t/systemctl.log"
EOF
printf '#!/bin/sh\nexit 0\n' >"$t/enabled"
printf '#!/bin/sh\nexit 1\n' >"$t/disabled"
chmod +x "$t/restorecon" "$t/systemctl" "$t/enabled" "$t/disabled"
export BASALT_RESTORECON=$t/restorecon BASALT_SYSTEMCTL=$t/systemctl BASALT_SELINUXENABLED=$t/enabled BASALT_NO_LOGGER=1

# mkroot DIR: a kept /home with two users' directories, a dot file, a deep
# tree (1500 files, for the counter), a name with a blank and a newline, a
# symbolic link to a directory outside /home, a read-only snapshot
# directory and a file outside /home.
mkroot() {
  local r=$1
  mkdir -p "$r/home/olduser/Projetos/app/src" "$r/home/olduser/.config/x" "$r/home/newuser-basalt/.ssh" \
    "$r/home/.snapshots/1/snapshot/olduser" "$r/etc/outside" "$r/run/systemd/system" "$r/home/olduser/dir with blank"
  echo data >"$r/home/olduser/.bashrc"
  echo key >"$r/home/newuser-basalt/.ssh/authorized_keys"
  for i in $(seq 1 1500); do : >"$r/home/olduser/Projetos/app/src/f$i"; done
  : >"$r/home/olduser/dir with blank/a"$'\n'"b"
  : >"$r/home/.snapshots/1/snapshot/olduser/kept"
  : >"$r/etc/outside/secret"
  ln -s "$r/etc/outside" "$r/home/olduser/link-out"
}

# expected DIR: every entry under DIR/home but .snapshots, sorted.
expected() {
  find "$1/home" \( -path "$1/home/.snapshots" -prune \) -o -print | sort
}

# --- detect -------------------------------------------------------------------
r=$t/clean
mkroot "$r"
rc=0; out=$(BASALT_ROOT=$r "$tool" detect) || rc=$?
check "detect: a labelled /home is clean (exit 1, 0 entries)" '[ $rc = 1 ] && [ "$out" = 0 ]'
: >"$r/home/olduser/Projetos/unl-deep"
rc=0; out=$(BASALT_ROOT=$r "$tool" detect) || rc=$?
check "detect: an entry three levels down without the label is found" '[ $rc = 0 ] && [ "$out" = 1 ]'
rm "$r/home/olduser/Projetos/unl-deep"
: >"$r/home/olduser/Projetos/app/src/unl-too-deep"
rc=0; BASALT_ROOT=$r "$tool" detect >/dev/null || rc=$?
check "detect: the sample stops at the third level" '[ $rc = 1 ]'
rm "$r/home/olduser/Projetos/app/src/unl-too-deep"
: >"$r/home/.snapshots/unl-snap"
rc=0; BASALT_ROOT=$r "$tool" detect >/dev/null || rc=$?
check "detect: /home/.snapshots is not sampled" '[ $rc = 1 ]'
rm "$r/home/.snapshots/unl-snap"
rc=0; BASALT_ROOT=$r BASALT_SELINUXENABLED=$t/disabled "$tool" detect >/dev/null || rc=$?
check "detect: SELinux off (exit 2)" '[ $rc = 2 ]'
check "detect writes no state" '[ ! -e "$r/var/lib/basalt-release/home-relabel/pending" ]'

# --- schedule ----------------------------------------------------------------------
: >"$t/systemctl.log"
BASALT_ROOT=$r "$tool" schedule >/dev/null
check "schedule: a clean /home is not scheduled" '[ ! -e "$r/var/lib/basalt-release/home-relabel/pending" ] && [ ! -s "$t/systemctl.log" ]'
mkdir "$r/home/olduser/Projetos/unl-tree"
for i in 1 2 3; do : >"$r/home/olduser/Projetos/unl-tree/g$i"; done
rm -rf "$r/run/systemd"
BASALT_ROOT=$r "$tool" schedule >/dev/null
check "schedule: nothing in an installer's chroot (no /run/systemd/system)" '[ ! -e "$r/var/lib/basalt-release/home-relabel/pending" ]'
mkdir -p "$r/run/systemd/system"
BASALT_ROOT=$r "$tool" schedule >/dev/null
check "schedule: entries without the label mark the pass pending" 'grep -q "^update .*: 1 sampled entries" "$r/var/lib/basalt-release/home-relabel/pending"'
check "schedule: the unit is started without waiting" 'grep -qx "start --no-block basalt-home-relabel.service" "$t/systemctl.log"'

# --- run ---------------------------------------------------------------------------
export FAKE_LOG=$t/visits.log
: >"$FAKE_LOG"
BASALT_ROOT=$r "$tool" run >"$t/run.out"
st=$r/var/lib/basalt-release/home-relabel
check "run: every entry under /home is labelled once" 'diff <(sort "$FAKE_LOG") <(expected "$r") >/dev/null'
check "run: no entry is labelled twice" '[ -z "$(sort "$FAKE_LOG" | uniq -d)" ]'
check "run: nothing under .snapshots, nothing outside /home" '! grep -q -e "/home/.snapshots" -e "/etc/outside" "$FAKE_LOG"'
check "run: the link is labelled itself, not followed" 'grep -qx "$r/home/olduser/link-out" "$FAKE_LOG" && ! grep -q "link-out/" "$FAKE_LOG"'
check "run: done is written and pending removed" '[ -f "$st/done" ] && [ ! -e "$st/pending" ]'
check "run: the counter of visited entries is kept" 'grep -q "^entries=1000$" "$st/done"'
check "run: the state says finished" 'grep -qx "phase=finished" "$st/state" && grep -qx "failed_units=0" "$st/state"'
: >"$FAKE_LOG"
BASALT_ROOT=$r "$tool" run >/dev/null
check "run again: nothing is visited" '[ ! -s "$FAKE_LOG" ]'
: >"$t/systemctl.log"
BASALT_ROOT=$r "$tool" schedule >/dev/null
check "schedule after a finished pass: nothing happens" '[ ! -e "$st/pending" ] && [ ! -s "$t/systemctl.log" ]'
out=$(BASALT_ROOT=$r "$tool" status)
check "status: finished" 'grep -q "one-time pass finished" <<<"$out"'

# --- a pass stopped in the middle carries on at the next start -----------------------
r=$t/resume
mkroot "$r"
mkdir -p "$r/var/lib/basalt-release/home-relabel"
echo installer >"$r/var/lib/basalt-release/home-relabel/pending"
st=$r/var/lib/basalt-release/home-relabel
: >"$FAKE_LOG"
export FAKE_STOP_AT=$r/home/olduser/Projetos/app/src/f700 FAKE_PIDFILE=$t/fake.pid
BASALT_ROOT=$r "$tool" run >"$t/run1.out" &
pid=$!
for _ in $(seq 1 100); do [ -s "$FAKE_PIDFILE" ] && break; sleep 0.1; done
# What systemd does when the unit stops: SIGTERM to every process of it.
kill -TERM "$pid" "$(cat "$FAKE_PIDFILE")" 2>/dev/null || :
rc=0; wait "$pid" || rc=$?
check "stopped: the pass exits 143 and stays pending" '[ $rc = 143 ] && [ -e "$st/pending" ] && [ ! -e "$st/done" ]'
check "stopped: the state says stopped" 'grep -qx "phase=stopped" "$st/state"'
first=$(sort -u "$FAKE_LOG")
cp "$FAKE_LOG" "$t/first.log"
: >"$FAKE_LOG"
BASALT_ROOT=$r "$tool" run >"$t/run2.out"
check "resumed: finished" '[ -f "$st/done" ] && [ ! -e "$st/pending" ]'
check "resumed: the parts done before are not visited again" '! grep -qx "$r/home/olduser/.bashrc" "$FAKE_LOG" && ! grep -qx "$r/home" "$FAKE_LOG"'
check "resumed: the stopped part is done again, from its start" 'grep -qx "$r/home/olduser/Projetos" "$FAKE_LOG"'
check "resumed: together, every entry is labelled" 'diff <(sort -u "$t/first.log" "$FAKE_LOG") <(expected "$r") >/dev/null'
check "resumed: says it carries on" 'grep -q "carrying on" "$t/run2.out"'
unset FAKE_STOP_AT

# --- nothing pending, SELinux off -----------------------------------------------------
r=$t/idle
mkroot "$r"
: >"$FAKE_LOG"
BASALT_ROOT=$r "$tool" run >/dev/null
check "run without pending: nothing" '[ ! -s "$FAKE_LOG" ] && [ ! -e "$r/var/lib/basalt-release/home-relabel/done" ]'
mkdir -p "$r/var/lib/basalt-release/home-relabel" && : >"$r/var/lib/basalt-release/home-relabel/pending"
BASALT_ROOT=$r BASALT_SELINUXENABLED=$t/disabled "$tool" run >/dev/null
check "run with SELinux off: nothing, still pending" '[ ! -s "$FAKE_LOG" ] && [ -e "$r/var/lib/basalt-release/home-relabel/pending" ]'

exit "$fail"
