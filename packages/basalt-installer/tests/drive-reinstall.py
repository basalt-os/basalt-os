#!/usr/bin/env python3
"""Reinstall over an interrupted installation.

Usage:
  drive-reinstall.py --shell SHELL.sock --qmp QMP.sock --out DIR --ssh-key FILE
                     --ssh-port PORT --repo-url URL [--install-timeout S]

Runs against the lab live ISO (root shell on the second serial port, see
liveshell.py) in a VM with two disks: vda (serial basalt-disk) and vdb
(serial basalt-home), started by tests/vm-reinstall-test.sh.

1. vdb becomes a LUKS2 /home with a user's directory (uid 1000).
2. First installation on the whole of vda (encrypted, TPM), adopting that
   /home with a new user in /home/lab-basalt. When it reaches the
   initramfs build (late: the firmware entry, the user and its directory exist),
   the VM is reset, as a power loss would: three partitions are left and
   no free space.
3. The live ISO boots again. Second installation reusing the leftover
   /boot and system (custom layout, no ESP named): the installer must pick
   the leftover ESP (its EFI/fedora stub boots from that /boot), keep the
   firmware entry instead of adding a second, and cope with the leftover
   /home/lab-basalt.
4. Ejects the ISO, boots the installed system (TPM unlock of the system
   and the adopted /home) and checks over SSH.

Writes DIR/summary.txt and the evidence files; exits 0 when every check
passes.
"""
import argparse
import base64
import os
import re
import subprocess
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from liveshell import Shell  # noqa: E402
from qmpshot import QMP, Shots  # noqa: E402

HOME_PASS = "lab-home-passphrase-1"
USER_PASS = "lab-user-password-1"


def log(msg):
    print(f"--> [{time.strftime('%H:%M:%S')}] {msg}", flush=True)


def wait_quiet_prompt(sh, timeout=900):
    """Type nothing until the root shell's prompt is there: the same port
    shows the firmware and the live ISO's GRUB menu first, and a key there
    stops the countdown (and typed text lands in GRUB's editor)."""
    sh.s.settimeout(1)
    seen, end = b"", time.time() + timeout
    while time.time() < end and not re.search(rb"(\]#|root@[^\s]*[:\s]).{0,40}$", seen[-300:], re.S):
        try:
            data = sh.s.recv(65536)
            if not data:
                raise SystemExit("the shell port closed")
            seen += data
        except OSError:
            pass
    sh.s.settimeout(0.5)


def wait_shell(sh):
    wait_quiet_prompt(sh)
    for _ in range(300):
        rc, _ = sh.run("systemctl is-system-running --wait >/dev/null; test -b /dev/vda && test -b /dev/vdb", timeout=30)
        if rc == 0:
            return
        time.sleep(3)
    raise SystemExit("the live shell did not come up")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--shell", required=True)
    ap.add_argument("--qmp", required=True)
    ap.add_argument("--out", required=True)
    ap.add_argument("--ssh-key", required=True)
    ap.add_argument("--ssh-port", required=True)
    ap.add_argument("--repo-url", required=True)
    ap.add_argument("--install-timeout", type=int, default=3600)
    ap.add_argument("--cut-at", default="Build the initramfs",
                    help="the step title (start) at which the first installation is cut off")
    a = ap.parse_args()
    os.makedirs(a.out, exist_ok=True)
    lines, fails = [], []

    def check(cond, what):
        lines.append(("PASS " if cond else "FAIL ") + what)
        log(lines[-1])
        if not cond:
            fails.append(what)

    def note(what):
        lines.append("NOTE " + what)
        log(what)

    def save(name, text):
        with open(os.path.join(a.out, name), "w") as f:
            f.write(text)

    def finish():
        save("summary.txt", "\n".join(lines) + "\n")

    q = QMP(a.qmp)
    shots = Shots(q, os.path.join(a.out, "screens"))
    sh = Shell(a.shell)
    log("waiting for the live system's root shell")
    wait_shell(sh)

    def do(cmd, timeout=120):
        rc, out = sh.run(cmd, timeout=timeout)
        if rc != 0:
            finish()
            raise SystemExit(f"command failed ({rc}): {cmd}\n{out}")
        return out

    log("vdb: a LUKS2 /home with a user's directory")
    do("sgdisk -n1:0:0 -t1:8300 -c1:home /dev/vdb && udevadm settle && "
       f"printf %s '{HOME_PASS}' | cryptsetup luksFormat --batch-mode --type luks2 --pbkdf pbkdf2 --pbkdf-force-iterations 1000 "
       "--key-file=- /dev/vdb1 && "
       f"printf %s '{HOME_PASS}' | cryptsetup open --key-file=- /dev/vdb1 labhome && "
       "mkfs.ext4 -q -L home /dev/mapper/labhome && mkdir -p /run/h && mount /dev/mapper/labhome /run/h && "
       "mkdir -p /run/h/lab && echo hello > /run/h/lab/notes.txt && chown -R 1000:1000 /run/h/lab && "
       "sync && umount /run/h && cryptsetup close labhome", timeout=300)

    pub = open(a.ssh_key + ".pub").read().strip()

    def plan(target):
        return f"""apiVersion: basalt-install-plan/v1
target: {target}
encryption: {{enabled: true, unlock: tpm2}}
hostname: basalt-again
home:
  existing: {{device: /dev/vdb1, passphrase: "{HOME_PASS}", tpm2: true}}
accounts:
  root:
    ssh_keys: ["{pub}"]
  user: {{name: lab, password: "{USER_PASS}", home_dir: /home/lab-basalt, uid: 1000, gid: 1000, ssh_keys: ["{pub}"]}}
repos:
  basalt:
    url: media
    installed_url: {a.repo_url}
finish: none
"""

    def put_plan(name, text):
        do(f"echo {base64.b64encode(text.encode()).decode()} | base64 -d > /root/{name} && chmod 0600 /root/{name}")

    # --- the first installation, cut off --------------------------------------------------
    put_plan("plan1.yaml", plan("{disk: /dev/vda, wipe: true}"))
    log(f"first installation (whole disk), to be cut off at: {a.cut_at}")
    do("(basalt-installer install --plan /root/plan1.yaml --confirm basalt-disk --no-finish "
       "--recovery-key-out /root/key1.txt > /root/install1.out 2>&1; echo DONE=$? > /root/install1.done) "
       "< /dev/null > /dev/null 2>&1 & echo started")
    # Late steps (the initramfs build) come after the firmware entry, the
    # user and its directory, and the TPM enrollment of the adopted /home;
    # the package step comes before the boot loader is set up.
    t0, step, done = time.time(), "", False
    while time.time() - t0 < a.install_timeout:
        _, out = sh.run("grep -o '^\\[[0-9]*/[0-9]*\\] .*' /root/install1.out | tail -1; cat /root/install1.done 2>/dev/null; true", timeout=20)
        steps_ = re.findall(r"^\[\d+/\d+\] .*$", out, re.M)
        step = steps_[-1] if steps_ else step
        done = "DONE=" in out
        if a.cut_at in step or done:
            break
        time.sleep(1)
    note(f"first installation cut off at: {step}" + (" (it had finished)" if done else ""))
    check(a.cut_at in step and not done, f"the first installation was cut off at: {a.cut_at}")
    time.sleep(3)
    q.cmd("system_reset")
    log("reset: the live ISO boots again")
    time.sleep(10)
    wait_shell(sh)

    out = do("lsblk -n -o NAME,SIZE,FSTYPE,PARTTYPENAME /dev/vda; echo; sfdisk -F /dev/vda | head -1; echo; efibootmgr", timeout=60)
    save("leftovers.txt", out)
    nparts = len(re.findall(r"vda\d", out))
    check(nparts == 3, f"leftovers: {nparts} partitions on vda")
    free = re.search(r"Unpartitioned space /dev/vda: ([^,]+)", out)
    note("free space on vda: " + (free.group(1) if free else "unknown"))
    entries1 = re.findall(r"Boot[0-9A-F]{4}\*? Basalt OS", out)
    note(f"firmware entries named Basalt OS after the cut: {len(entries1)}")
    out = do(f"printf %s '{HOME_PASS}' | cryptsetup open --readonly --key-file=- /dev/vdb1 labhome && mkdir -p /run/h && "
             "mount -o ro,noload /dev/mapper/labhome /run/h && ls -lnd /run/h/lab /run/h/lab-basalt; umount /run/h; cryptsetup close labhome; "
             "cryptsetup luksDump /dev/vdb1 | grep -c 'systemd-tpm2' || true")
    save("leftover-home.txt", out)
    # Read without replaying the journal (ro,noload): what the reset left
    # may still be in the journal only; the reinstall below says whether
    # the directory was there (useradd's warning).
    left = "/run/h/lab-basalt" in out and "No such file" not in out
    note("/home/lab-basalt seen without replaying the journal: " + ("yes" if left else "no"))

    # --- the reinstall ------------------------------------------------------------------------
    put_plan("plan2.yaml", plan("{disk: /dev/vda, wipe: false, boot: /dev/vda2, system: /dev/vda3}"))
    rc, pv = sh.run("basalt-installer plan preview /root/plan2.yaml > /root/preview2.txt 2>&1; echo rc=$?; "
                    "head -5 /root/preview2.txt; grep -n -i 'efi system partition\\|shared\\|boot-entry\\|wipefs\\|mkfs.vfat' /root/preview2.txt",
                    timeout=120)
    save("preview2.txt", pv)
    check("rc=0" in pv, "the reinstall plan (reuse /boot and system, no ESP named, no free space) has a preview")
    check("mkfs.vfat" not in pv and "/dev/vda1" in pv, "the preview reuses the leftover ESP /dev/vda1 without formatting it")
    log("second installation over the leftovers")
    rc, out = sh.run("basalt-installer install --plan /root/plan2.yaml --confirm basalt-disk --no-finish "
                     "--recovery-key-out /root/key2.txt > /root/install2.out 2>&1; echo rc=$?; "
                     "grep -n -A3 'Add a firmware boot entry\\|Create the user lab' /root/install2.out; tail -5 /root/install2.out",
                     timeout=a.install_timeout)
    save("install2.txt", out)
    check("rc=0" in out, "the reinstall over the leftovers succeeded")
    existed = "/home/lab-basalt already exists" in out
    if "Install the" in a.cut_at:
        note("the leftover /home/lab-basalt: " + ("there" if existed else "none (cut before the accounts)"))
    else:
        check(existed, "the first attempt's /home/lab-basalt was there and the reinstall kept it (useradd: already exists)")
    if entries1:
        check("kept, no duplicate added" in out, "the firmware entry step kept the first attempt's entry")
    else:
        note("the first attempt added no firmware entry (cut before the boot loader step)")
    out = do("efibootmgr; echo; lsblk -n -o NAME,FSTYPE,PARTTYPENAME /dev/vda /dev/vdb; echo; cryptsetup luksDump /dev/vdb1 | grep -E '^\\s+[0-9]+: |systemd-tpm2' ")
    save("after-reinstall.txt", out)
    entries2 = re.findall(r"Boot[0-9A-F]{4}\*? Basalt OS", out)
    check(len(entries2) == max(1, len(entries1)), f"firmware entries named Basalt OS: {len(entries2)} (no duplicate)")
    note("TPM tokens on the adopted /home: " + str(out.count("systemd-tpm2")))

    shots.take("live-done")
    q.cmd("eject", id="cdrom0", force=True)
    log("booting the installed system")
    sh.run("systemctl reboot", timeout=5)
    ssh = ["ssh", "-i", a.ssh_key, "-p", a.ssh_port, "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
           "-o", "ConnectTimeout=5", "-o", "LogLevel=ERROR"]

    def vm(cmd, user="root", timeout=60):
        r = subprocess.run(ssh + [f"{user}@127.0.0.1", cmd], capture_output=True, text=True, timeout=timeout)
        return r.returncode, r.stdout + r.stderr

    t0, reset = time.time(), False
    while time.time() - t0 < 600:
        try:
            rc, _ = vm("true", timeout=15)
        except subprocess.TimeoutExpired:
            rc = -1
        if rc == 0:
            break
        if not reset and time.time() - t0 > 240:
            # The lab firmware sometimes hangs after the ISO is ejected:
            # one reset, recorded.
            shots.take("no-ssh-240s")
            note(f"no SSH after 240 s, VM {q.status()}: reset once")
            q.cmd("system_reset")
            reset = True
        time.sleep(5)
    else:
        shots.take("no-ssh")
        finish()
        raise SystemExit("the installed system did not come up on SSH")
    log(f"installed system up on SSH after {int(time.time() - t0)} s")
    shots.take("installed-boot")
    _, st = vm("findmnt -n -o SOURCE,FSTYPE /home; ls -lndZ /home/lab-basalt /home/lab; cat /home/lab/notes.txt; "
               "id lab; systemctl --failed --no-legend; getenforce; journalctl -b -o cat | grep -c 'avc: *denied' || true")
    save("installed.txt", st)
    check("/dev/mapper/luks-" in st and "ext4" in st, "the adopted /home is mounted (unlocked by the TPM)")
    check(re.search(r"drwx\S* +\d+ 1000 1000 .*user_home_dir_t.* /home/lab-basalt", st) is not None,
          "/home/lab-basalt belongs to lab (1000:1000) and is labeled user_home_dir_t")
    check("hello" in st, "the other files of the adopted /home are intact")
    rc, who = vm("id -un; pwd", user="lab")
    check(rc == 0 and "lab" in who and "/home/lab-basalt" in who, "lab logs in with its SSH key into /home/lab-basalt")
    vm("systemctl poweroff", timeout=20)
    finish()
    if fails:
        raise SystemExit(f"{len(fails)} check(s) failed")
    log("all checks passed")


if __name__ == "__main__":
    main()
