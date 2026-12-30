#!/usr/bin/env python3
"""The SELinux labels of a kept /home, installed and repaired.

Usage:
  drive-kept-home-labels.py install --mode MODE --shell SHELL.sock --out DIR
                                    --ssh-pubkey FILE [--files N]
  drive-kept-home-labels.py check --mode MODE --ssh-port PORT --ssh-key FILE
                                  --out DIR [--upgrade-url URL]

MODE is kept-home-labels, kept-home-repair or new-home-labels (see
vm-kept-home-labels-test.sh).

install runs on the lab live ISO's root shell (liveshell.py). For the two
kept-home modes, vdb becomes the /home of another system: ext4 whose root
and /home/olduser carry the labels a system with SELinux gives them, and
below it (written through a context= mount, which stores no label) the
files of a system without SELinux: N files in nested directories under
/home/olduser/Projetos, ~/.bashrc, ~/.ssh/authorized_keys (the lab key),
owned by uid 1500, a user the new system does not have. One directory is
labelled container_file_t (a customizable type, which must stay). A
manifest (inode, owner, mode, size, path) and a hash of every file's
content are taken. The plan keeps vdb1 as /home with a new user basaltuser
(uid 1000) in /home/basaltuser; new-home-labels installs with a new /home.
The live system powers off at the end.

check runs over SSH on the installed system:
  kept-home-labels: the background pass runs from the first boot; it is
    stopped once by a reboot and carries on; afterwards no entry under
    /home lacks the policy's label (restorecon -R -n -v names none, no
    unlabeled_t), the manifest and the contents are unchanged, the
    customizable type stayed, /home/olduser is user_home_dir_t,
    olduser (added with uid 1500) logs in over SSH with the key in its
    kept ~/.ssh (sshd reads it, which needs ssh_home_t), a file created
    afterwards inherits user_home_t, no AVC, no failed unit;
  kept-home-repair: first the state of a system installed without the
    pass (unlabelled files, denied SSH login, AVCs), then dnf updates
    basalt-release from --upgrade-url, which labels /home once; the same
    checks after it, and a reinstall of the package schedules nothing;
  new-home-labels: no pass is due, the unit is skipped, no AVC, no failed
    unit.

Writes DIR/summary.txt and DIR/*.txt evidence. Exits 0 when every check
passes.
"""
import argparse
import base64
import gzip
import json
import os
import re
import subprocess
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

USER_PASS = "lab-user-pass-1"
HOME_PASS = "lab home passphrase 1"
OLD_UID = 1500
STATE = "/var/lib/basalt-release/home-relabel"
# Every kept entry, across btrfs subvolumes (no -xdev), without the
# read-only snapshots, the new user's directory and lost+found. /home
# itself (".") is kept apart in .top: the installation adds the new user's
# directory to it, which changes its size on btrfs (ext4 keeps 4096).
MANIFEST = ("cd {root} && find . -path ./.snapshots -prune -o ! -path './basaltuser' ! -path './basaltuser/*' ! -path './lost+found' "
            "-printf '%i %U:%G %m %s %y %p\\n' | LC_ALL=C sort -k6 > {out} && "
            "find . -path ./.snapshots -prune -o -type f ! -path './basaltuser/*' -print0 | LC_ALL=C sort -z | xargs -0 cat | sha256sum > {out}.content && "
            "grep -v ' \\.$' {out} | sha256sum > {out}.sha && grep ' \\.$' {out} > {out}.top; "
            "wc -l < {out} && cat {out}.sha {out}.content {out}.top")


def log(msg):
    print(f"--> [{time.strftime('%H:%M:%S')}] {msg}", flush=True)


class Report:
    def __init__(self, out):
        self.out, self.fails, self.lines = out, [], []

    def check(self, cond, what):
        self.lines.append(("PASS " if cond else "FAIL ") + what)
        log(("PASS " if cond else "FAIL ") + what)
        if not cond:
            self.fails.append(what)

    def note(self, what):
        self.lines.append("NOTE " + what)
        log(what)

    def save(self, name, text):
        with open(os.path.join(self.out, name), "w") as f:
            f.write(text)

    def finish(self):
        with open(os.path.join(self.out, "summary.txt"), "a") as f:
            f.write("\n".join(self.lines) + "\n")
        if self.fails:
            raise SystemExit(f"{len(self.fails)} check(s) failed")
        log("all checks passed")


# --- install (live shell) ----------------------------------------------------------

def install(a):
    from liveshell import Shell
    sh = Shell(a.shell)
    rep = Report(a.out)

    def do(cmd, timeout=120, ok=True):
        rc, text = sh.run(cmd, timeout=timeout)
        if ok and rc != 0:
            raise SystemExit(f"command failed ({rc}): {cmd}\n{text}")
        return rc, text

    def fetch(path, dest):
        rc, text = sh.run(f"gzip -c {path} | base64 -w0; echo", timeout=300)
        if rc != 0:
            raise SystemExit(f"cannot read {path}: {text}")
        data = gzip.decompress(base64.b64decode("".join(text.split())))
        with open(dest, "wb") as f:
            f.write(data)
        return data

    log("waiting for the live system's root shell")
    sh.s.settimeout(1)
    seen, end = b"", time.time() + 900
    while time.time() < end and not re.search(rb"(\]#|root@[^\s]*[:\s]).{0,40}$", seen[-300:], re.S):
        try:
            data = sh.s.recv(65536)
            if not data:
                raise SystemExit("the shell port closed")
            seen += data
        except OSError:
            pass
    sh.s.settimeout(0.5)
    for _ in range(200):
        rc, _ = sh.run("systemctl is-system-running --wait >/dev/null; test -b /dev/vda && test -b /dev/vdb", timeout=30)
        if rc == 0:
            break
        time.sleep(3)
    else:
        raise SystemExit("the live shell did not come up")
    do("setenforce 1; getenforce")
    _, ver = do("rpm -q basalt-installer basalt-release", ok=False)
    rep.note("live ISO: " + " ".join(ver.split()))
    pub = open(a.ssh_pubkey).read().strip()
    keep = a.mode != "new-home-labels"

    luks = a.home_fs == "btrfs-luks"
    dev = "/dev/mapper/labhome" if luks else "/dev/vdb1"
    if keep:
        log(f"vdb: the other system's /home ({a.home_fs}) with {a.files} files")
        if luks:
            # The layout of an encrypted /home partition: LUKS2, btrfs at its top level.
            do("sgdisk -n1:0:0 -t1:8300 -c1:home /dev/vdb && udevadm settle && "
               f"printf %s '{HOME_PASS}' | cryptsetup luksFormat --batch-mode --type luks2 --pbkdf argon2id --pbkdf-memory 262144 "
               "--key-file=- /dev/vdb1 && "
               f"printf %s '{HOME_PASS}' | cryptsetup open --key-file=- /dev/vdb1 labhome && "
               "mkfs.btrfs -q -L oldhome /dev/mapper/labhome && mkdir -p /run/h && mount -o compress=zstd:1 /dev/mapper/labhome /run/h",
               timeout=300)
        else:
            do("sgdisk -n1:0:0 -t1:8300 -c1:home /dev/vdb && udevadm settle && mkfs.ext4 -q -L oldhome /dev/vdb1 && "
               "mkdir -p /run/h && mount /dev/vdb1 /run/h", timeout=300)
        # The entries a system with SELinux labelled: /home and the home
        # directory; a customizable type on a volume directory.
        do(f"mkdir -m 0700 /run/h/olduser && mkdir /run/h/olduser/vol && echo v > /run/h/olduser/vol/data && "
           "chcon system_u:object_r:home_root_t:s0 /run/h && chcon unconfined_u:object_r:user_home_dir_t:s0 /run/h/olduser && "
           "chcon -R unconfined_u:object_r:container_file_t:s0 /run/h/olduser/vol && cd / && umount /run/h")
        # Everything else written without labels: context= stores none.
        do(f"mount -o context=unconfined_u:object_r:user_home_t:s0 {dev} /run/h")
        if luks:
            # Projetos is a subvolume of its own (the pass must enter it), and
            # /home/.snapshots holds a read-only snapshot (left as it is).
            do("btrfs subvolume create /run/h/olduser/Projetos >/dev/null && btrfs subvolume create /run/h/olduser/Music >/dev/null && "
               "echo song > /run/h/olduser/Music/a.txt && mkdir -p /run/h/.snapshots/1 && "
               "btrfs subvolume snapshot -r /run/h/olduser/Music /run/h/.snapshots/1/snapshot >/dev/null")
        per = 500
        dirs = max(1, a.files // per)
        t0 = time.time()
        do("mkdir -p /run/h/olduser/.ssh /run/h/olduser/Documents && "
           f"printf '%s\\n' '{pub}' > /run/h/olduser/.ssh/authorized_keys && chmod 0700 /run/h/olduser/.ssh && "
           "chmod 0600 /run/h/olduser/.ssh/authorized_keys && echo 'export EDITOR=vi' > /run/h/olduser/.bashrc && "
           "echo notes > /run/h/olduser/Documents/notes.txt && "
           f"for i in $(seq 0 {dirs - 1}); do d=/run/h/olduser/Projetos/p$((i / 50))/src/m$i; mkdir -p $d && "
           f"(cd $d && seq -f f%g.txt {per} | xargs touch && echo content-$i > f1.txt); done && "
           f"chown -R {OLD_UID}:{OLD_UID} /run/h/olduser && sync && cd / && umount /run/h", timeout=3600)
        rep.note(f"populated the kept /home in {time.time() - t0:.0f}s")
        # Proof that the fixture has no label below the home directory: with
        # a plain mount, ls -Z prints ? for an entry without the attribute.
        do(f"mount -o ro {dev} /run/h")
        _, lz = do("ls -Zd /run/h /run/h/olduser /run/h/olduser/Projetos /run/h/olduser/Projetos/p0/src/m0/f2.txt "
                   "/run/h/olduser/.ssh/authorized_keys")
        rep.note("fixture labels (plain mount): " + " | ".join(" ".join(x.split()) for x in lz.strip().splitlines()))
        rep.check(re.search(r"^\s*\? /run/h/olduser/Projetos$", lz, re.M) is not None, "fixture: /home/olduser/Projetos has no SELinux label")
        rep.check(re.search(r"user_home_dir_t:s0 /run/h/olduser$", lz, re.M) is not None,
                  "fixture: /home/olduser has a label (as the other system gave it)")
        do("cd / && umount /run/h")
        if not luks:
            _, ea = do("for p in /olduser /olduser/Projetos /olduser/Projetos/p0/src/m0/f2.txt; do "
                       "echo \"$p: $(debugfs -R \"ea_list $p\" /dev/vdb1 2>/dev/null | grep -o 'security.selinux[^)]*' | head -1)\"; done")
            rep.note("security.selinux attributes on the fixture (debugfs, empty = none): " + " | ".join(ea.strip().splitlines()))
        do(f"mount -o ro {dev} /run/h")
        _, m = do(MANIFEST.format(root="/run/h", out="/root/home0.txt"), timeout=1800)
        rep.note("manifest before: " + " ".join(m.split()))
        # Hashes only: the manifest of a large fixture is too big for the serial shell.
        fetch("/root/home0.txt.sha", os.path.join(a.out, "home0.txt.sha"))
        fetch("/root/home0.txt.content", os.path.join(a.out, "home0.txt.content"))
        fetch("/root/home0.txt.top", os.path.join(a.out, "home0.txt.top"))
        _, n0 = do("wc -l < /root/home0.txt")
        with open(os.path.join(a.out, "home0.txt.count"), "w") as f:
            f.write(n0.strip() + "\n")
        do("cd / && umount /run/h" + (" && cryptsetup close labhome" if luks else ""))

    lines = [
        "apiVersion: basalt-install-plan/v1",
        "target: {disk: /dev/vda, wipe: true}",
        "encryption: {enabled: false}",
        "hostname: basalt-homelabel",
    ]
    if keep:
        if luks:
            # The TPM opens it at boot (the passphrase keeps working).
            lines.append(f'home:\n  existing: {{device: /dev/vdb1, passphrase: "{HOME_PASS}", tpm2: true}}')
        else:
            lines.append("home:\n  existing: {device: /dev/vdb1}")
    lines += [
        "accounts:",
        "  root:",
        f'    ssh_keys: ["{pub}"]',
        f'  user: {{name: basaltuser, password: "{USER_PASS}", home_dir: /home/basaltuser, uid: 1000, gid: 1000}}',
        "repos:",
        "  basalt:",
        "    url: media",
        f"    installed_url: {a.repo_url}",
        "finish: none",
    ]
    plan = "\n".join(lines) + "\n"
    do(f"echo {base64.b64encode(plan.encode()).decode()} | base64 -d > /root/plan.yaml && chmod 0600 /root/plan.yaml")
    do("basalt-installer plan preview /root/plan.yaml > /root/preview.txt 2>&1; true")
    fetch("/root/preview.txt", os.path.join(a.out, "preview.txt"))
    log("running basalt-installer install")
    t0 = time.time()
    rc, _ = do("basalt-installer install --plan /root/plan.yaml --confirm basalt-disk --no-finish > /root/install.out 2>&1",
               timeout=a.install_timeout, ok=False)
    took = time.time() - t0
    fetch("/root/install.out", os.path.join(a.out, "install.out"))
    rep.check(rc == 0, f"the installation finished (exit {rc}, {took:.0f}s)")
    _, logpath = do("ls -t /var/log/basalt-installer/install-*.jsonl | head -1")
    raw = fetch(logpath.strip(), os.path.join(a.out, "install.jsonl"))
    titles, secs = {}, {}
    for line in raw.decode().splitlines():
        if not line.strip():
            continue
        rec = json.loads(line)
        if rec.get("type") == "step":
            titles[rec.get("step")] = rec.get("text", "")
        if rec.get("type") == "done":
            secs[rec.get("step")] = rec.get("fields", {}).get("seconds")
    for sid, title in titles.items():
        if title.startswith("Label") or "label the kept /home" in title:
            rep.note(f"step {title!r}: {secs.get(sid)}s")
    rep.note(f"install total {took:.0f}s")
    asks = any("label the kept /home" in t for t in titles.values())
    rep.note(f"the installation asks for the background pass: {asks}")
    with open(os.path.join(a.out, "install-meta.json"), "w") as f:
        json.dump({"asks_for_pass": asks, "install_seconds": round(took)}, f)
    _, avc = do("journalctl -b --no-pager -o cat _TRANSPORT=audit | grep -cE 'avc: +denied' || true")
    rep.note(f"live system SELinux denials during the installation: {avc.strip()}")
    rep.finish()
    sh.run("poweroff", timeout=5)


# --- check (installed system, SSH) ---------------------------------------------------

class SSH:
    def __init__(self, port, key, user="root"):
        self.base = ["ssh", "-i", key, "-p", str(port), "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
                     "-o", "LogLevel=ERROR", "-o", "ConnectTimeout=10", "-o", "BatchMode=yes", f"{user}@127.0.0.1"]

    def run(self, cmd, timeout=600):
        try:
            p = subprocess.run(self.base + [cmd], capture_output=True, text=True, timeout=timeout)
            return p.returncode, p.stdout + p.stderr
        except subprocess.TimeoutExpired:
            return -1, "timeout"

    def wait(self, timeout=900):
        end = time.time() + timeout
        while time.time() < end:
            rc, _ = self.run("true", timeout=20)
            if rc == 0:
                return True
            time.sleep(5)
        return False


def labels_state(ssh, rep, tag):
    """Counts and samples of the labels under /home; returns the counts."""
    # Across btrfs subvolumes, without the read-only snapshots.
    _, out = ssh.run("find /home -path /home/.snapshots -prune -o -context '*:unlabeled_t:*' -print | wc -l; "
                     "restorecon -R -n -v -e /home/.snapshots /home 2>/dev/null | grep -c '^Would relabel'; "
                     "find /home -path /home/.snapshots -prune -o -print | wc -l", timeout=1800)
    nums = [int(x) for x in re.findall(r"^\d+$", out, re.M)]
    unl, wrong, total = (nums + [-1, -1, -1])[:3]
    rep.note(f"{tag}: {total} entries under /home, {unl} unlabeled_t, {wrong} without the policy's type (restorecon -n)")
    _, snap = ssh.run("test -d /home/.snapshots && { findmnt -no FSTYPE,OPTIONS -T /home | head -1; "
                      "find /home/.snapshots -context '*:unlabeled_t:*' | wc -l; ls -Zd /home/.snapshots/1/snapshot/a.txt; } 2>&1")
    if snap.strip():
        rep.note(f"{tag}: /home/.snapshots (read-only, left out): " + " | ".join(" ".join(x.split()) for x in snap.strip().splitlines()))
    _, sample = ssh.run("ls -Zd /home /home/olduser /home/olduser/Projetos /home/olduser/Projetos/p0/src/m0 "
                        "/home/olduser/Projetos/p0/src/m0/f2.txt /home/olduser/.ssh /home/olduser/.ssh/authorized_keys "
                        "/home/olduser/.bashrc /home/olduser/vol/data /home/basaltuser 2>&1")
    rep.save(f"ls-Z-{tag}.txt", sample)
    for line in sample.strip().splitlines():
        rep.note(f"{tag}: {line}")
    return unl, wrong, total


def olduser_login(a, ssh, rep, tag):
    ssh.run(f"getent passwd olduser >/dev/null || useradd -M -u {OLD_UID} -U -d /home/olduser olduser")
    o = SSH(a.ssh_port, a.ssh_key, "olduser")
    rc, out = o.run("id -Z; touch Projetos/p0/src/m0/created-after; ls -Z Projetos/p0/src/m0/created-after; cat .bashrc", timeout=60)
    rep.note(f"{tag}: SSH as olduser (key in the kept ~/.ssh): exit {rc}: " + " | ".join(out.strip().splitlines()[:4]))
    return rc, out


def avcs(ssh, since):
    """SELinux denials (AVC and USER_AVC) since SINCE: "boot" or a journal cursor.
    Read from the journal's audit messages: ausearch on these systems does not
    return them."""
    sel = "-b" if since == "boot" else f"--after-cursor='{since}'"
    _, out = ssh.run(f"journalctl {sel} --no-pager -o cat _TRANSPORT=audit | grep -E 'avc: +denied' || true")
    return [x for x in out.splitlines() if x.strip()]


def wait_pass(ssh, rep, timeout):
    """Wait for the pass to finish, sampling the unit's status line."""
    seen, end = [], time.time() + timeout
    while time.time() < end:
        rc, out = ssh.run(f"systemctl show -p StatusText --value basalt-home-relabel.service; test -e {STATE}/done && echo __DONE", timeout=30)
        line = out.replace("__DONE", "").strip()
        if line and (not seen or seen[-1] != line):
            seen.append(line)
        if "__DONE" in out:
            rep.save("status-lines.txt", "\n".join(seen) + "\n")
            for x in seen[:3] + (["..."] if len(seen) > 5 else []) + seen[-2:] if len(seen) > 5 else seen:
                rep.note("status line: " + x)
            return True
        time.sleep(2)
    rep.save("status-lines.txt", "\n".join(seen) + "\n")
    return False


def after_checks(a, ssh, rep, before_manifest=True):
    _, st = ssh.run(f"cat {STATE}/done; basalt-home-relabel status 2>/dev/null || /usr/libexec/basalt-release/basalt-home-relabel status")
    rep.save("relabel-status.txt", st)
    rep.note("pass: " + " | ".join(st.strip().splitlines()[:8]))
    _, show = ssh.run("systemctl show basalt-home-relabel.service -p ExecMainStartTimestamp -p ExecMainExitTimestamp "
                      "-p ExecMainStatus -p CPUUsageNSec -p IOReadBytes -p IOWriteBytes -p IOReadOperations -p IOWriteOperations; "
                      "journalctl -b -u basalt-home-relabel.service --no-pager -o short-monotonic | tail -n 20")
    rep.save("relabel-unit.txt", show)
    for line in show.strip().splitlines()[:8]:
        rep.note("unit: " + line)
    unl, wrong, total = labels_state(ssh, rep, "after")
    rep.check(unl == 0, f"no unlabeled_t entry under /home ({unl})")
    rep.check(wrong == 0, f"every entry under /home has the policy's type: restorecon -R -n names {wrong}")
    _, z = ssh.run("stat -c %C /home/olduser /home/olduser/Projetos/p0/src/m0/f2.txt /home/olduser/.ssh/authorized_keys "
                   "/home/olduser/vol/data /home/basaltuser")
    zs = z.split()
    rep.check(len(zs) == 5 and ":user_home_dir_t:" in zs[0], "/home/olduser (not an account at install time) is user_home_dir_t")
    rep.check(len(zs) == 5 and ":user_home_t:" in zs[1], "a kept file has the default home content label user_home_t")
    rep.check(len(zs) == 5 and ":ssh_home_t:" in zs[2], "the kept ~/.ssh/authorized_keys is ssh_home_t")
    rep.check(len(zs) == 5 and ":container_file_t:" in zs[3], "the customizable container_file_t stayed")
    rep.check(len(zs) == 5 and ":user_home_dir_t:" in zs[4], "the new user's directory is user_home_dir_t")
    _, mp = ssh.run("matchpathcon /home/olduser /home/someone-unknown /home/olduser/Projetos/x /home/olduser/.ssh/authorized_keys")
    rep.note("policy defaults: " + " | ".join(mp.strip().splitlines()))
    if before_manifest:
        ssh.run(MANIFEST.format(root="/home", out="/root/home1.txt"), timeout=1800)
        _, m1 = ssh.run("cat /root/home1.txt.sha")
        _, c1 = ssh.run("cat /root/home1.txt.content")
        m0 = open(os.path.join(a.out, "home0.txt.sha")).read()
        c0 = open(os.path.join(a.out, "home0.txt.content")).read()
        n0 = open(os.path.join(a.out, "home0.txt.count")).read().strip()
        rep.check(m1.split()[:1] == m0.split()[:1],
                  f"inode, owner, mode, size and type of every kept entry below /home unchanged ({n0} entries with /home, sha256 of the manifest)")
        _, t1 = ssh.run("cat /root/home1.txt.top")
        t0 = open(os.path.join(a.out, "home0.txt.top")).read()
        f0, f1 = t0.split(), t1.split()
        rep.note(f"/home itself (inode owner mode size type): before {' '.join(f0[:5])}, after {' '.join(f1[:5])}")
        rep.check(len(f0) >= 5 and len(f1) >= 5 and f0[:3] == f1[:3] and f0[4] == f1[4],
                  "/home itself keeps its inode, owner and mode (its size follows the new user's directory)")
        rep.check(c1.split()[:1] == c0.split()[:1], "the content of every kept file unchanged (sha256 over all files)")
    rc, out = olduser_login(a, ssh, rep, "after")
    rep.check(rc == 0 and "user_home_t" in out, "olduser logs in over SSH (sshd reads the kept key) and a new file gets user_home_t")
    _, failed = ssh.run("systemctl --failed --no-legend --plain")
    rep.check(failed.strip() == "", "no failed unit: " + failed.strip().replace("\n", " | "))
    return show


def check(a):
    rep = Report(a.out)
    ssh = SSH(a.ssh_port, a.ssh_key)
    log("waiting for SSH on the installed system")
    if not ssh.wait(1200):
        raise SystemExit("no SSH on the installed system")
    _, v = ssh.run("getenforce; rpm -q basalt-release-server; uptime")
    rep.note("installed: " + " | ".join(v.strip().splitlines()))
    rep.check(v.startswith("Enforcing"), "SELinux is enforcing")

    if a.mode == "new-home-labels":
        rc, _ = ssh.run(f"test -e {STATE}/pending")
        rep.check(rc != 0, "a new /home asks for no labelling pass")
        _, cond = ssh.run("systemctl show basalt-home-relabel.service -p ActiveState -p ConditionResult -p ExecMainStartTimestamp")
        rep.note("unit: " + " | ".join(cond.strip().splitlines()))
        rep.check("ConditionResult=no" in cond and "ActiveState=inactive" in cond, "the unit is skipped on boot (condition not met)")
        _, boot = ssh.run("systemd-analyze time; systemctl is-system-running")
        rep.note("boot: " + " | ".join(boot.strip().splitlines()))
        _, home = ssh.run("ls -Zd /home /home/basaltuser; find /home -xdev -context '*:unlabeled_t:*' | wc -l")
        rep.note("home: " + " | ".join(home.strip().splitlines()))
        rep.check(home.strip().splitlines()[-1:] == ["0"], "no unlabeled_t under the new /home")
        a_ = avcs(ssh, "boot")
        rep.check(not a_, f"no AVC since boot ({len(a_)})")
        _, failed = ssh.run("systemctl --failed --no-legend --plain")
        rep.check(failed.strip() == "", "no failed unit: " + failed.strip().replace("\n", " | "))
        rep.finish()
        return

    if a.mode == "kept-home-repair":
        rc, _ = ssh.run(f"test -e {STATE}/pending || test -e {STATE}/done")
        rep.check(rc != 0, "before the update: no pass was asked for (the older installer)")
        unl, wrong, total = labels_state(ssh, rep, "before")
        rep.check(unl > 0, f"before the update: the kept files are unlabeled_t ({unl} of {total})")
        rc, out = olduser_login(a, ssh, rep, "before")
        rep.check(rc != 0, "before the update: olduser cannot log in with the kept key (sshd is denied the unlabelled file)")
        before = avcs(ssh, "boot")
        rep.save("avc-before.txt", "\n".join(before) + "\n")
        rep.note(f"before the update: {len(before)} denials since boot, for example: " + (before[0][:400] if before else "none"))
        _, cur = ssh.run("journalctl -n 0 --show-cursor --no-pager")
        m = re.search(r"cursor: (\S+)", cur)
        since = m.group(1) if m else "boot"
        repo = (f"[basalt-lab-update]\nname=Basalt OS lab update\nbaseurl={a.upgrade_url}/44/x86_64/\n"
                "gpgcheck=1\nrepo_gpgcheck=1\ngpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-basalt\n")
        ssh.run(f"echo {base64.b64encode(repo.encode()).decode()} | base64 -d > /etc/yum.repos.d/basalt-lab-update.repo")
        t0 = time.time()
        rc, out = ssh.run("dnf -y upgrade basalt-release basalt-release-server 2>&1 | tail -n 15", timeout=1800)
        rep.save("dnf-upgrade.txt", out)
        rep.check(rc == 0, f"dnf upgrade of basalt-release took {time.time() - t0:.0f}s (exit {rc})")
        _, pend = ssh.run(f"cat {STATE}/pending 2>/dev/null; rpm -q basalt-release-server; systemctl is-active basalt-home-relabel.service")
        rep.note("after the update: " + " | ".join(pend.strip().splitlines()))
        if not wait_pass(ssh, rep, a.relabel_timeout):
            rep.check(False, "the pass finished")
            rep.finish()
        after_checks(a, ssh, rep)
        new = avcs(ssh, since)
        rep.save("avc-after.txt", "\n".join(new) + "\n")
        rep.check(not new, f"no AVC since the update ({len(new)})")
        rc, _ = ssh.run(f"dnf -y reinstall basalt-release-server >/dev/null 2>&1; test -e {STATE}/pending")
        rep.check(rc != 0, "a later update of the package schedules nothing (the pass finished once)")
        rep.finish()
        return

    # kept-home-labels: the pass from the first boot, stopped once by a reboot.
    rc, out = ssh.run(f"cat {STATE}/pending")
    rep.note("pending: " + out.strip())
    for _ in range(120):
        rc, st = ssh.run(f"cat {STATE}/state 2>/dev/null; test -e {STATE}/done && echo DONE")
        m = re.search(r"^units_done=(\d+)", st, re.M)
        if "DONE" in st or (m and int(m.group(1)) >= 2):
            break
        time.sleep(2)
    if "DONE" in st:
        rep.note("the pass finished before the reboot could stop it (no resume checked)")
    else:
        rep.note("stopping the pass with a reboot at: " + " ".join(st.split()))
        ssh.run("systemctl reboot", timeout=20)
        time.sleep(15)
        if not ssh.wait(900):
            raise SystemExit("no SSH after the reboot")
        rc, st2 = ssh.run(f"cat {STATE}/state; test -e {STATE}/pending && echo PENDING")
        rep.check("phase=stopped" in st2 or "phase=running" in st2 or "PENDING" in st2, "after the reboot the pass is still due")
    if not wait_pass(ssh, rep, a.relabel_timeout):
        rep.check(False, "the pass finished")
        rep.finish()
    _, j = ssh.run("journalctl -t basalt-home-relabel --no-pager -o short-monotonic --boot=all | tail -n 12")
    rep.save("relabel-journal.txt", j)
    rep.note("journal: " + " | ".join(j.strip().splitlines()[-6:]))
    if "DONE" not in st:
        rep.check("carrying on" in j, "the pass stopped by the reboot carried on where it stopped")
    after_checks(a, ssh, rep)
    a_ = avcs(ssh, "boot")
    rep.save("avc-after.txt", "\n".join(a_) + "\n")
    rep.check(not a_, f"no AVC since the last boot ({len(a_)})")
    rep.finish()


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("phase", choices=["install", "check"])
    ap.add_argument("--mode", required=True, choices=["kept-home-labels", "kept-home-repair", "new-home-labels"])
    ap.add_argument("--out", required=True)
    ap.add_argument("--shell")
    ap.add_argument("--ssh-pubkey")
    ap.add_argument("--files", type=int, default=250000)
    ap.add_argument("--home-fs", default="ext4", choices=["ext4", "btrfs-luks"])
    ap.add_argument("--repo-url", default="http://10.0.2.2:8191")
    ap.add_argument("--install-timeout", type=int, default=3600)
    ap.add_argument("--ssh-port", type=int, default=2293)
    ap.add_argument("--ssh-key")
    ap.add_argument("--relabel-timeout", type=int, default=7200)
    ap.add_argument("--upgrade-url", default="http://10.0.2.2:8193")
    a = ap.parse_args()
    os.makedirs(a.out, exist_ok=True)
    if a.phase == "install":
        install(a)
    else:
        check(a)


if __name__ == "__main__":
    main()
