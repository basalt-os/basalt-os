#!/usr/bin/env bash
# The assistant's read tools as the people who run them, on a lab VM with
# SELinux enforcing: every read tool of basalt-mcp and the read commands of
# `basalt`, run by root (sudo basalt-mcp), by an administrator without root
# (an MCP client starts basalt-mcp as its user) and by an account outside
# wheel. It fails on any denial of the assistant's domain during the calls,
# and on any answer that reads as a fact when it was not read: "unknown"
# where root knows the answer, an empty list where root sees entries, an
# error text taken for a value (a unit named "Failed").
#
#   scripts/lab/assistant-reads-test.sh
#
# The VM needs basalt-assistant and basalt-assistant-selinux installed,
# snapper with a root configuration and at least one snapshot, and
# setools-console (sesearch). VM_NAME / VM_HOST select it as for the other
# lab scripts; VM_SSH replaces the SSH command (for example a throwaway VM
# behind user-mode networking): VM_SSH="ssh -p 2471 root@127.0.0.1".
# The test adds two accounts (basalt-reads-admin in wheel, basalt-reads-user
# outside it) and a unit that fails (basalt-reads-fail.service); `cleanup`
# removes them.
source "$(dirname "$0")/../lib.sh"
L="$REPO_ROOT/scripts/lab"
vm() {
  if [[ -n "${VM_SSH:-}" ]]; then
    # shellcheck disable=SC2086  # VM_SSH is a command line
    $VM_SSH "$@"
  else
    "$L/vm.sh" ssh "$@"
  fi
}

if [[ "${1:-}" == cleanup ]]; then
  vm 'systemctl reset-failed basalt-reads-fail.service 2>/dev/null; rm -f /etc/systemd/system/basalt-reads-fail.service
      rm -f /var/lib/basalt-assistant/proposals/p-5e1a0[123].json /root/basalt-pending-check.py
      systemctl daemon-reload; userdel -r basalt-reads-admin 2>/dev/null; userdel -r basalt-reads-user 2>/dev/null
      rm -rf /opt/basalt-reads; true'
  log "reads: cleaned up"
  exit 0
fi

log "reads: accounts, a failing unit, root's reports"
vm 'set -e
  rpm -q basalt-assistant basalt-assistant-selinux snapper setools-console >/dev/null
  test "$(getenforce)" = Enforcing
  # The administrator has the home layout of a real one: bin and .config
  # are symlinks into another directory, and PATH starts with ~/bin.
  mkdir -p /opt/basalt-reads/bin /opt/basalt-reads/config
  id basalt-reads-admin >/dev/null 2>&1 || useradd -m -G wheel basalt-reads-admin
  id basalt-reads-user >/dev/null 2>&1 || useradd -m basalt-reads-user
  for u in basalt-reads-admin basalt-reads-user; do
    h=$(getent passwd $u | cut -d: -f6)
    ln -sfn /opt/basalt-reads/bin $h/bin
    ln -sfn /opt/basalt-reads/config $h/.config
  done
  chmod 755 /opt/basalt-reads /opt/basalt-reads/bin /opt/basalt-reads/config
  printf "[Unit]\nDescription=fails on purpose (assistant reads test)\n[Service]\nType=oneshot\nExecStart=/usr/bin/false\n" \
    >/etc/systemd/system/basalt-reads-fail.service
  systemctl daemon-reload
  systemctl start basalt-reads-fail.service 2>/dev/null || true
  systemctl restart basalt-assistantd.service
  basalt drivers refresh >/dev/null
  for i in $(seq 1 30); do test -s /var/lib/basalt-assistant-reports/snapshots.json && break; sleep 1; done
  ls -ldZ /var/lib/basalt-assistant-reports /var/lib/basalt-assistant-reports/* || true'

# A denial on a device node, analyzed by basalt_selinux_denials below
# (matchpathcon stats the path): the daemon's write probe, through systemd,
# so that it runs in basalt_assistant_t. It comes before the mark: it is
# the probe's denial, not one of the calls.
# The denial names the node only (name="card0"); the journal line below
# carries the path the analysis finds it by, as a failing service's own
# error message would.
vm 'systemd-run --wait --pipe --quiet /usr/libexec/basalt/basalt-assistantd --probe-write /dev/dri/card0 || true
  logger -p user.err -t basalt-reads-test "cannot open \"/dev/dri/card0\": Permission denied"'

# The calls, as one MCP session per account. The JSON answers are checked
# in the VM against what root sees.
vm 'cat >/root/basalt-reads-check.py' <<'PY'
import json, subprocess, sys

def sh(cmd):
    return subprocess.run(cmd, shell=True, capture_output=True, text=True).stdout

failed_truth = [l.split()[0] for l in sh("systemctl list-units --failed --plain --no-legend --no-pager").splitlines() if l.split()]
snaps_truth = sorted(int(l.split()[0]) for l in sh("snapper --csvout --no-headers -c root list --columns number").splitlines()
                     if l.strip() and l.split()[0] != "0")
daemon_truth = sh("systemctl is-active basalt-assistantd.service").strip()

def session(user, calls):
    req = [{"jsonrpc": "2.0", "id": 0, "method": "initialize", "params": {"protocolVersion": "2025-06-18",
            "capabilities": {}, "clientInfo": {"name": "lab", "version": "1"}}}]
    for i, (name, args) in enumerate(calls, 1):
        req.append({"jsonrpc": "2.0", "id": i, "method": "tools/call", "params": {"name": name, "arguments": args}})
    data = "\n".join(json.dumps(r) for r in req) + "\n"
    if user == "root":
        argv = ["basalt-mcp"]
    else:
        # The user's own PATH, ~/bin (a symlink) first, as an MCP client passes it.
        home = sh(f"getent passwd {user} | cut -d: -f6").strip()
        argv = ["runuser", "-u", user, "--", "env", f"HOME={home}", f"PATH={home}/bin:/usr/local/bin:/usr/bin", "basalt-mcp"]
    out = subprocess.run(argv, input=data, capture_output=True, text=True, timeout=600).stdout
    res = {}
    for line in out.splitlines():
        r = json.loads(line)
        if r.get("id"):
            name = calls[r["id"] - 1][0]
            if name in res:
                name += "#2"
            res[name] = r["result"]
    return res

calls = [("basalt_status", {}), ("basalt_why_unit", {"unit": "basalt-reads-fail"}), ("basalt_why_unit", {"unit": "sshd"}),
         ("basalt_selinux_denials", {"since_minutes": 120}), ("basalt_disk", {}), ("basalt_snapshots", {}),
         ("basalt_snapshot_diff", {"from": snaps_truth[0]}), ("basalt_pending", {}), ("basalt_proposal", {"id": "p-000000"}),
         ("basalt_drivers", {}), ("basalt_audit_tail", {"n": 3})]

bad = []
def check(cond, user, what):
    print(("ok   " if cond else "FAIL ") + f"{user}: {what}")
    if not cond:
        bad.append(f"{user}: {what}")

def text(r):
    return r["content"][0]["text"]

# What each account may not read: an error that says so is the right
# answer there (never an empty list or a negative).
root_only = {"basalt_pending", "basalt_proposal", "basalt_audit_tail"}
for user in sys.argv[1:]:
    res = session(user, calls)
    check(len(res) == len(calls), user, f"{len(res)} of {len(calls)} answers")
    st = json.loads(text(res["basalt_status"]))
    nr = st.get("not_read") or []
    check(st["failed_units"] == failed_truth or set(st.get("failed_units") or []) == set(failed_truth), user,
          f"failed units {st.get('failed_units')} (root sees {failed_truth})")
    check(not any(u in ("Failed", "Failed:") for u in st.get("failed_units") or []), user, "no error text read as a unit")
    check(st["daemon"] == daemon_truth, user, f"assistant service {st['daemon']} (root sees {daemon_truth})")
    if user == "basalt-reads-user":
        check(any(n.startswith("snapshots:") for n in nr) and st.get("snapshots_unreadable"), user, "snapshots said not read")
        check(any(n.startswith("SELinux denials:") for n in nr), user, "denials said not read")
    else:
        check(st["snapshots"] == len(snaps_truth) and not st.get("snapshots_unreadable"), user,
              f"{st['snapshots']} snapshots (root sees {len(snaps_truth)})")
        allowed = {"proposals"} if user != "root" else set()
        check(all(n.split(":")[0] in allowed for n in nr), user, f"not read: {nr}")
    w = res["basalt_why_unit"]
    check(not w.get("isError") and "failed" in text(w).lower(), user, "why basalt-reads-fail: diagnosed as failed")
    w = res["basalt_why_unit#2"]
    check(not w.get("isError") and (w.get("structuredContent") or {}).get("healthy"), user, "why sshd: healthy")
    d = res["basalt_selinux_denials"]
    if user == "basalt-reads-user":
        check(d.get("isError") and "could not read the denials" in text(d), user, "denials: said not read")
    else:
        check(not d.get("isError") and "/dev/dri/card0" in json.dumps(d.get("structuredContent")), user,
              "denials: the probe's denial on /dev/dri/card0 analyzed")
    check(not res["basalt_disk"].get("isError"), user, "disk report")
    s = res["basalt_snapshots"]
    if user == "basalt-reads-user":
        check(s.get("isError") and "could not read the snapshots" in text(s), user, "snapshots: said not read")
    else:
        got = sorted(x["number"] for x in ((s.get("structuredContent") or {}).get("snapshots") or []))
        check(not s.get("isError") and got == snaps_truth, user, f"snapshots {got} (root sees {snaps_truth})")
    sd = res["basalt_snapshot_diff"].get("structuredContent") or {}
    check(sd.get("error") or sd.get("from_count"), user, "snapshot diff: packages, or why not")
    for name in root_only:
        r = res[name]
        if user == "root":
            continue
        check(r.get("isError") and "could not read" in text(r), user, f"{name}: said not read")
    dr = res["basalt_drivers"]
    drs = dr.get("structuredContent") or {}
    check(not dr.get("isError") and drs.get("state", {}).get("mode") != "unknown" and drs.get("recommendation", {}).get("action") != "unknown",
          user, "drivers: a known state and recommendation (" + text(dr).splitlines()[0][:100] + ")")
    if user == "basalt-reads-admin":
        check("Report written by root" in text(dr), user, "drivers: root's report read through the administrators' copy")

print("RESULT", "FAIL" if bad else "PASS")
sys.exit(1 if bad else 0)
PY

# ausearch -ts has a resolution of one second: the mark is taken one
# second after the probe, and the calls start one second after the mark.
sleep 1
t="$(vm 'date +%H:%M:%S')"
sleep 1
rc=0
vm 'python3 /root/basalt-reads-check.py root basalt-reads-admin basalt-reads-user' || rc=1

log "reads: the CLI without root"
out="$(vm "runuser -u basalt-reads-admin -- env PATH=/home/basalt-reads-admin/bin:/usr/bin basalt status" || true)"
printf '%s\n' "$out"
grep -q 'Failed has failed' <<<"$out" && { log "reads: basalt status read an error as a unit"; rc=1; }
out="$(vm "runuser -u basalt-reads-admin -- basalt snapshots" 2>&1 || true)"
printf '%s\n' "$out" | head -5
grep -q 'There are no snapshots' <<<"$out" && { log "reads: basalt snapshots said none without reading them"; rc=1; }

log "reads: stale proposals closed by the confined daemon, the published pending list"
# Three proposals as the command line and an MCP client store them: a
# port label that is already in place (tcp 8443 is http_port_t), a
# boolean already at its value, and one not seen for 8 days. The daemon's
# re-check at start runs in basalt_assistant_t (seinfo, getsebool).
vm 'set -e
  d=/var/lib/basalt-assistant/proposals; mkdir -p $d
  now=$(date -u +%Y-%m-%dT%H:%M:%SZ); old=$(date -u -d "8 days ago" +%Y-%m-%dT%H:%M:%SZ)
  w() { printf "%s\n" "$2" >$d/$1.json; }
  w p-5e1a01 "{\"id\":\"p-5e1a01\",\"created\":\"$now\",\"updated\":\"$now\",\"last_seen\":\"$now\",\"seen\":1,\"source\":\"mcp\",\"kind\":\"action\",\"subject\":\"selinux.port\",\"key\":\"mcp:reads-port\",\"title\":\"label tcp port 8443 http_port_t\",\"report\":\"reads test\",\"actions\":[{\"kind\":\"selinux.port\",\"params\":{\"type\":\"http_port_t\",\"proto\":\"tcp\",\"port\":\"8443\",\"mode\":\"add\"}}],\"needs_review\":true,\"severity\":1,\"status\":\"pending\"}"
  w p-5e1a02 "{\"id\":\"p-5e1a02\",\"created\":\"$now\",\"updated\":\"$now\",\"last_seen\":\"$now\",\"seen\":1,\"source\":\"cli\",\"kind\":\"action\",\"subject\":\"selinux.boolean\",\"key\":\"mcp:reads-bool\",\"title\":\"boolean\",\"report\":\"reads test\",\"actions\":[{\"kind\":\"selinux.boolean\",\"params\":{\"name\":\"httpd_can_network_connect\",\"value\":\"$(getsebool httpd_can_network_connect | awk "{print \$3}")\"}}],\"needs_review\":true,\"severity\":1,\"status\":\"pending\"}"
  w p-5e1a03 "{\"id\":\"p-5e1a03\",\"created\":\"$old\",\"updated\":\"$old\",\"last_seen\":\"$old\",\"seen\":1,\"source\":\"daemon\",\"kind\":\"selinux\",\"subject\":\"reads\",\"key\":\"avc:reads-old\",\"title\":\"an old denial\",\"report\":\"reads test\",\"needs_review\":true,\"severity\":1,\"status\":\"pending\"}"
  restorecon -R $d
  systemctl restart basalt-assistantd.service
  for i in $(seq 1 60); do grep -q p-5e1a03 /var/lib/basalt-assistant-reports/pending.json 2>/dev/null || break; sleep 1; done'
vm 'cat >/root/basalt-pending-check.py' <<'PY'
import json, os, stat, subprocess, sys
bad = []
def check(cond, what):
    print(("ok   " if cond else "FAIL ") + what)
    if not cond:
        bad.append(what)
def sh(argv):
    return subprocess.run(argv, capture_output=True, text=True)
path = "/var/lib/basalt-assistant-reports/pending.json"
st = os.stat(path)
check(st.st_uid == 0 and stat.S_IMODE(st.st_mode) == 0o640, f"pending.json root's, mode {oct(stat.S_IMODE(st.st_mode))}")
check(":basalt_assistant_report_t:" in sh(["ls", "-Z", path]).stdout, "pending.json labeled basalt_assistant_report_t")
truth = sorted(p["id"] for p in json.loads(sh(["basalt", "pending", "--json"]).stdout))
r = sh(["runuser", "-u", "basalt-reads-admin", "--", "cat", path])
check(r.returncode == 0, "an administrator reads pending.json without root")
pub = sorted(p["id"] for p in json.loads(r.stdout or "[]"))
check(pub == truth, f"published {pub} (root sees {truth})")
check(sh(["runuser", "-u", "basalt-reads-user", "--", "cat", path]).returncode != 0, "an account outside wheel cannot read it")
for pid, want in (("p-5e1a01", "resolved"), ("p-5e1a02", "resolved"), ("p-5e1a03", "expired")):
    p = json.loads(sh(["basalt", "show", pid, "--json"]).stdout)
    check(p["status"] == want and p.get("extra", {}).get("closed_because"), f"{pid}: {p['status']} ({p.get('extra', {}).get('closed_because')})")
    check(pid not in pub, f"{pid} not published")
a = sh(["basalt", "apply", "p-5e1a03", "--yes"])
check(a.returncode != 0 and "no longer applies" in a.stderr, "basalt apply: " + a.stderr.strip())
v = json.loads(sh(["basalt", "recheck", "p-5e1a01", "--json"]).stdout)
check(v["verdict"] == "closed", f"basalt recheck after closing: {v['verdict']}")
print("RESULT", "FAIL" if bad else "PASS")
sys.exit(1 if bad else 0)
PY
vm 'python3 /root/basalt-pending-check.py; rc=$?; rm -f /var/lib/basalt-assistant/proposals/p-5e1a0[123].json; exit $rc' || rc=1

denials="$(vm "ausearch --input-logs -m AVC,USER_AVC,SELINUX_ERR -ts $t 2>/dev/null | grep -o 'avc: .*' | grep 'scontext=[^ ]*:basalt_assistant_t' | sed 's/ pid=[0-9]*//; s/ ino=[0-9]*//' | sort | uniq -c" || true)"
n="$(grep -c . <<<"$denials" || true)"
log "reads: kinds of denials of basalt_assistant_t during the calls: $n (expected 0)"
[[ -n "$denials" ]] && { printf '%s\n' "$denials"; rc=1; }
[[ $rc == 0 ]] || die "reads: failed"
log "reads: every read tool answered as root, an administrator and another account; 0 denials"
