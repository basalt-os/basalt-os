#!/usr/bin/env python3
"""Dual boot with an adopted, populated LUKS /home: the installer must not
walk it, change it or take long because of it.

Usage:
  drive-dualboot-home.py --shell SHELL.sock --out DIR --ssh-pubkey FILE
                         [--files N] [--old-walk URL]

Runs on the lab live ISO's root shell (second serial port, see
liveshell.py). The VM has two blank disks: vda (serial basalt-disk, the
install target) and vdb (serial basalt-home).

1. vda gets an "other system" partition (ext4 with a file), the rest of
   the disk stays free: the installation goes next to it.
2. vdb becomes a LUKS2 volume with ext4, a directory owned by uid 1000
   holding N small files (default 300000), one immutable file and one
   append-only file. A manifest of every entry (inode, ctime, SELinux
   label, owner, mode, path) and of the non-default attributes is taken.
3. With --old-walk, the scan the installer did before 0.2.5 (open and
   FS_IOC_GETFLAGS on every entry of the tree) is timed over that /home,
   from a cold cache: the cost the old relabel step paid before setfiles.
4. basalt-installer install runs a plan that installs into vda's free
   space, adopts vdb1 as /home (never formatted) with a new user edimar
   (uid 1000) in /home/edimar-basalt, no system encryption.
5. Checks: the installation succeeded; the relabel step took less than
   --max-relabel seconds; the attribute scan did not enter /home; the
   manifest of /home is unchanged except the new user's directory and the
   mount point's label; the immutable and append-only attributes are
   still set; the new directory belongs to 1000:1000 with user_home_dir_t;
   the installed system has no /.autorelabel (a first-boot relabel would
   walk /home); the other partition is intact.

Writes DIR/summary.txt, DIR/install.jsonl (the engine log) and the
manifests. Exits 0 when every check passes.
"""
import argparse
import base64
import json
import os
import re
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from liveshell import Shell  # noqa: E402

HOME_PASS = "lab home passphrase 1"
USER_PASS = "lab-user-pass-1"


def log(msg):
    print(f"--> [{time.strftime('%H:%M:%S')}] {msg}", flush=True)


class Run:
    def __init__(self, sh, out):
        self.sh, self.out, self.fails, self.lines = sh, out, [], []

    def do(self, cmd, timeout=120, ok=True):
        rc, text = self.sh.run(cmd, timeout=timeout)
        if ok and rc != 0:
            raise SystemExit(f"command failed ({rc}): {cmd}\n{text}")
        return rc, text

    def check(self, cond, what):
        self.lines.append(("PASS " if cond else "FAIL ") + what)
        log(("PASS " if cond else "FAIL ") + what)
        if not cond:
            self.fails.append(what)

    def note(self, what):
        self.lines.append("NOTE " + what)
        log(what)

    def fetch(self, path, dest, timeout=300):
        """Copy a file out of the live system (gzip + base64 over the shell)."""
        rc, text = self.sh.run(f"gzip -c {path} | base64 -w0; echo", timeout=timeout)
        if rc != 0:
            raise SystemExit(f"cannot read {path}: {text}")
        import gzip
        data = gzip.decompress(base64.b64decode("".join(text.split())))
        with open(dest, "wb") as f:
            f.write(data)
        return data


MANIFEST = (
    "find /run/h -xdev -printf '%i %C@ %Z %U:%G %m %p\\n' | sort -k6 > {out}; "
    "lsattr -R -a /run/h 2>/dev/null | grep -v -E '^-+e-+ |^-+ |^$|:$' | sort > {out}.attrs; "
    "wc -l < {out}; sha256sum {out} {out}.attrs"
)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--shell", required=True)
    ap.add_argument("--out", required=True)
    ap.add_argument("--ssh-pubkey", required=True)
    ap.add_argument("--files", type=int, default=300000)
    ap.add_argument("--old-walk", default="")
    ap.add_argument("--repo-url", default="http://10.0.2.2:8191")
    ap.add_argument("--max-relabel", type=float, default=120)
    ap.add_argument("--install-timeout", type=int, default=3600)
    a = ap.parse_args()
    os.makedirs(a.out, exist_ok=True)
    sh = Shell(a.shell)
    r = Run(sh, a.out)

    log("waiting for the live system's root shell")
    # Type nothing before the shell is there: the same port shows the
    # firmware and the GRUB menu first, and a key there stops the countdown.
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
    r.do("setenforce 1; getenforce")

    # 1. The other system's partition, the rest of vda free.
    log("vda: an existing partition (3 GiB ext4) and free space")
    r.do("sgdisk -n1:0:+3G -t1:8300 -c1:other-linux /dev/vda && udevadm settle && mkfs.ext4 -q -L otherdata /dev/vda1 && "
         "mkdir -p /run/o && mount /dev/vda1 /run/o && echo kept > /run/o/keep.txt && sync && "
         "stat -c '%i %Z' /run/o/keep.txt > /root/other0.txt && umount /run/o", timeout=120)

    # 2. The adopted /home.
    log(f"vdb: LUKS2 + ext4 /home with {a.files} small files")
    r.do("sgdisk -n1:0:0 -t1:8300 -c1:home /dev/vdb && udevadm settle && "
         f"printf %s '{HOME_PASS}' | cryptsetup luksFormat --batch-mode --type luks2 --pbkdf argon2id --pbkdf-memory 262144 "
         "--key-file=- /dev/vdb1 && "
         f"printf %s '{HOME_PASS}' | cryptsetup open --key-file=- /dev/vdb1 labhome && "
         "mkfs.ext4 -q -L home /dev/mapper/labhome && mkdir -p /run/h && mount /dev/mapper/labhome /run/h", timeout=300)
    dirs = max(1, a.files // 1000)
    t0 = time.time()
    r.do("mkdir -p /run/h/edimar/files /run/h/edimar/vault /run/h/edimar/logs && cd /run/h/edimar/files && "
         f"for i in $(seq 0 {dirs - 1}); do mkdir d$i && (cd d$i && seq -f f%g 1000 | xargs touch); done && "
         "echo secret > /run/h/edimar/vault/locked.txt && echo entry > /run/h/edimar/logs/journal.log && "
         "echo hello > /run/h/edimar/.bashrc && chown -R 1000:1000 /run/h/edimar && "
         "chattr +i /run/h/edimar/vault/locked.txt && chattr +a /run/h/edimar/logs/journal.log && sync && cd /",
         timeout=1800)
    r.note(f"populated /home in {time.time() - t0:.0f}s")
    _, text = r.do(MANIFEST.format(out="/root/home0.txt"), timeout=900)
    r.note("manifest before: " + " ".join(text.split()[:1]) + " entries")
    _, attrs0 = r.do("cat /root/home0.txt.attrs")
    r.check(bool(re.search(r"^\S*i\S* /run/h/edimar/vault/locked.txt$", attrs0, re.M)),
            "fixture: locked.txt is immutable before the install")
    r.check(bool(re.search(r"^\S*a\S* /run/h/edimar/logs/journal.log$", attrs0, re.M)), "fixture: journal.log is append-only before the install")

    # 3. The old scan's cost on this /home, cold cache.
    if a.old_walk:
        log("timing the pre-0.2.5 attribute scan over this /home (cold cache)")
        # The live system may have no curl: plain HTTP/1.0 over bash's /dev/tcp.
        m = re.match(r"http://([^:/]+):(\d+)(/.*)", a.old_walk)
        host, port, path = m.group(1), m.group(2), m.group(3)
        r.do(f"exec 3<>/dev/tcp/{host}/{port} && printf 'GET {path} HTTP/1.0\\r\\n\\r\\n' >&3 && cat <&3 > /root/oldwalk.http && exec 3<&- && "
             "len=$(grep -a -i -m1 '^content-length:' /root/oldwalk.http | tr -dc 0-9) && "
             "tail -c $len /root/oldwalk.http > /root/oldwalk && chmod 0755 /root/oldwalk && rm -f /root/oldwalk.http", timeout=120)
        _, text = r.do("sync; echo 3 > /proc/sys/vm/drop_caches; /root/oldwalk /run/h", timeout=7200)
        r.note("old scan: " + text.strip().splitlines()[-1])

    r.do("cd / && umount /run/h && cryptsetup close labhome")

    # 4. The installation.
    pub = open(a.ssh_pubkey).read().strip()
    plan = f"""apiVersion: basalt-install-plan/v1
target: {{disk: /dev/vda, wipe: false}}
encryption: {{enabled: false}}
hostname: basalt-dual
home:
  existing: {{device: /dev/vdb1, passphrase: "{HOME_PASS}"}}
accounts:
  root:
    ssh_keys: ["{pub}"]
  user: {{name: edimar, password: "{USER_PASS}", home_dir: /home/edimar-basalt, uid: 1000, gid: 1000}}
repos:
  basalt:
    url: media
    installed_url: {a.repo_url}
finish: none
"""
    b64 = base64.b64encode(plan.encode()).decode()
    r.do(f"echo {b64} | base64 -d > /root/plan.yaml && chmod 0600 /root/plan.yaml")
    r.do("basalt-installer plan preview /root/plan.yaml > /root/preview.txt; tail -3 /root/preview.txt", ok=False)
    log("running basalt-installer install (alongside, adopted /home)")
    t0 = time.time()
    rc, _ = r.do("basalt-installer install --plan /root/plan.yaml --confirm basalt-disk --no-finish > /root/install.out 2>&1",
                 timeout=a.install_timeout, ok=False)
    took = time.time() - t0
    r.fetch("/root/install.out", os.path.join(a.out, "install.out"))
    r.check(rc == 0, f"the installation finished (exit {rc}, {took:.0f}s)")
    _, logpath = r.do("ls -t /var/log/basalt-installer/install-*.jsonl | head -1")
    raw = r.fetch(logpath.strip(), os.path.join(a.out, "install.jsonl"))
    recs = [json.loads(line) for line in raw.decode().splitlines() if line.strip()]
    relabel_id, relabel_s = None, None
    for rec in recs:
        if rec.get("type") == "step" and rec.get("text", "").startswith("Label every file for SELinux"):
            relabel_id = rec.get("step")
        if relabel_id and rec.get("type") == "done" and rec.get("step") == relabel_id:
            relabel_s = rec.get("fields", {}).get("seconds")
    r.check(relabel_s is not None and relabel_s < a.max_relabel,
            f"relabel step took {relabel_s}s (limit {a.max_relabel}s)")
    scan = [rec.get("text", "") for rec in recs if rec.get("step") == relabel_id and rec.get("type") == "output"]
    for line in scan:
        if line.startswith("checked") or line.startswith("cleared") or line.startswith("restored") or line.startswith("labeled"):
            r.note("relabel output: " + line)
    r.check(not any("/mnt/sysroot/home" in line for line in scan), "the attribute scan names nothing under /mnt/sysroot/home")

    # 5. The adopted /home, after.
    r.do(f"printf %s '{HOME_PASS}' | cryptsetup open --readonly --key-file=- /dev/vdb1 labhome && mount -o ro /dev/mapper/labhome /run/h",
         timeout=120)
    r.do(MANIFEST.format(out="/root/home1.txt"), timeout=900)
    _, diff = r.do("diff /root/home0.txt /root/home1.txt | grep '^[<>]' | grep -v ' /run/h/edimar-basalt' || true", timeout=300)
    changed = [line for line in diff.splitlines() if line.strip()]
    mount_point = [line for line in changed if line.rstrip().endswith(" /run/h")]
    others = [line for line in changed if line not in mount_point]
    r.check(not others, f"existing /home entries unchanged (inode, ctime, label, owner, mode): {len(others)} differ")
    for line in others[:20]:
        r.note("differs: " + line)
    for line in mount_point:
        r.note("mount point (labeled by restorecon -F /home, by design): " + line)
    _, adiff = r.do("diff /root/home0.txt.attrs /root/home1.txt.attrs || true")
    r.check(adiff.strip() == "", "immutable and append-only attributes unchanged on /home")
    _, nd = r.do("stat -c '%u:%g %a' /run/h/edimar-basalt; ls -Zd /run/h/edimar-basalt; ls -Za /run/h/edimar-basalt | head -5")
    r.note("new user directory: " + " | ".join(nd.strip().splitlines()))
    r.check(nd.startswith("1000:1000"), "the new user's directory belongs to 1000:1000")
    r.check("user_home_dir_t" in nd, "the new user's directory is labeled user_home_dir_t")
    r.do("cd / && umount /run/h && cryptsetup close labhome")

    # 6. The installed system and the other partition.
    _, parts = r.do("lsblk -nro NAME,FSTYPE,PARTLABEL /dev/vda")
    r.note("vda after: " + " | ".join(parts.strip().splitlines()))
    _, sysdev = r.do("blkid -t TYPE=btrfs -o device /dev/vda* | head -1")
    r.do(f"mkdir -p /run/s && mount -o ro,subvol=root {sysdev.strip()} /run/s")
    rc, _ = r.do("test -e /run/s/.autorelabel", ok=False)
    r.check(rc != 0, "the installed system has no /.autorelabel (no first-boot relabel of /home)")
    _, fst = r.do("grep -E ' /home ' /run/s/etc/fstab; cat /run/s/etc/crypttab")
    r.note("fstab/crypttab: " + " | ".join(fst.strip().splitlines()))
    r.do("umount /run/s")
    r.do("mount -o ro /dev/vda1 /run/o")
    _, o1 = r.do("cat /run/o/keep.txt; stat -c '%i %Z' /run/o/keep.txt; cat /root/other0.txt")
    lines = o1.strip().splitlines()
    r.check(len(lines) == 3 and lines[0] == "kept" and lines[1] == lines[2], "the other partition vda1 is intact")
    r.do("umount /run/o")

    for f in ("home0.txt.attrs", "home1.txt.attrs", "preview.txt"):
        r.fetch("/root/" + f, os.path.join(a.out, f))
    with open(os.path.join(a.out, "summary.txt"), "w") as f:
        f.write("\n".join(r.lines) + "\n")
    if r.fails:
        raise SystemExit(f"{len(r.fails)} check(s) failed")
    log("all checks passed")


if __name__ == "__main__":
    main()
