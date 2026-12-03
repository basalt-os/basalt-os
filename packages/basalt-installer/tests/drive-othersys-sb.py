#!/usr/bin/env python3
"""Boot another Linux from Basalt's GRUB menu with Secure Boot on.

Usage:
  drive-othersys-sb.py --shell SHELL.sock --console SERIAL.sock --qmp QMP.sock
                       --out DIR --ssh-pubkey FILE [--reproduce-old]

Runs against the lab live ISO (root shell on the second serial port, see
liveshell.py) in a VM with Secure Boot on and two blank disks: vda
(serial basalt-disk) and vdb (serial basalt-other).

1. Installs Basalt OS on vdb (host name basalt-other): it stands in for
   another shim-based Linux, with Fedora's signed shim and GRUB in
   EFI/fedora on its own EFI system partition.
2. Installs Basalt OS on vda: the installer finds vdb's ESP and adds an
   entry for it to the boot menu (/etc/grub.d/35_basalt_other_systems).
3. Reboots; the firmware starts the newest boot entry, vda's. On the
   serial console the driver reads GRUB's shim_lock variable from the GRUB
   command line, then (--reproduce-old) runs the pre-0.2.5 entry by hand,
   chainloading the other system's shimx64.efi, and records what the
   screen says, then resets the VM.
4. Picks the other system's entry in Basalt's menu and expects the other
   system to boot to its login prompt (basalt-other login:), with no
   "System is compromised" message.

Writes DIR/summary.txt, DIR/entry.txt (the generated entry) and the
console transcript of each boot. Exits 0 when the checks pass.
"""
import argparse
import base64
import json
import os
import re
import socket
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from liveshell import Shell  # noqa: E402

ANSI = re.compile(rb"\x1b\[[0-9;?<>=]*[ -/]*[@-~]|\x1b[()][A-Za-z0-9]|\x1b[=>78]|\x1b\][^\x07]*\x07")
DOWN, ENTER = b"\x1b[B", b"\r"


def log(msg):
    print(f"--> [{time.strftime('%H:%M:%S')}] {msg}", flush=True)


class Console:
    def __init__(self, path):
        self.s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.s.connect(path)
        self.s.setblocking(False)
        self.buf, self.all = b"", b""

    def pump(self, seconds):
        end = time.time() + seconds
        while time.time() < end:
            try:
                data = self.s.recv(65536)
                if not data:
                    raise SystemExit("serial console closed")
                self.buf += data
                self.all += data
            except BlockingIOError:
                time.sleep(0.05)

    def text(self):
        return ANSI.sub(b"", self.buf).replace(b"\r", b"").decode("utf-8", "replace")

    def wait(self, pattern, timeout):
        rx = re.compile(pattern, re.S)
        end = time.time() + timeout
        while time.time() < end:
            self.pump(0.5)
            m = rx.search(self.text())
            if m:
                return m
        return None

    def send(self, data, pause=0.3):
        if isinstance(data, str):
            data = data.encode()
        for ch in data if len(data) > 3 else [data]:
            self.s.sendall(bytes([ch]) if isinstance(ch, int) else ch)
            time.sleep(0.02)
        self.pump(pause)

    def save(self, path):
        with open(path, "wb") as f:
            f.write(self.all)
        self.all = b""


def qmp(path, cmd):
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    s.connect(path)
    s.recv(65536)
    s.sendall(b'{"execute":"qmp_capabilities"}\n')
    s.recv(65536)
    s.sendall(json.dumps({"execute": cmd}).encode() + b"\n")
    out = s.recv(65536)
    s.close()
    return out


def wait_prompt(sh):
    sh.s.settimeout(1)
    seen, end = b"", time.time() + 900
    while time.time() < end and not re.search(rb"\]#.{0,40}$", seen[-300:], re.S):
        try:
            data = sh.s.recv(65536)
            if not data:
                raise SystemExit("the shell port closed")
            seen += data
        except OSError:
            pass
    sh.s.settimeout(0.5)
    for _ in range(100):
        rc, _ = sh.run("test -b /dev/vda && test -b /dev/vdb", timeout=30)
        if rc == 0:
            return
        time.sleep(3)
    raise SystemExit("the live shell did not come up")


def install(sh, disk, serial, host, pub, timeout):
    plan = f"""apiVersion: basalt-install-plan/v1
target: {{disk: /dev/{disk}, wipe: true}}
encryption: {{enabled: false}}
hostname: {host}
accounts:
  root:
    ssh_keys: ["{pub}"]
repos:
  basalt:
    url: media
finish: none
"""
    b64 = base64.b64encode(plan.encode()).decode()
    sh.run(f"echo {b64} | base64 -d > /root/plan-{host}.yaml")
    log(f"installing {host} on {disk}")
    rc, out = sh.run(f"basalt-installer install --plan /root/plan-{host}.yaml --confirm {serial} --no-finish > /root/install-{host}.out 2>&1; "
                     f"tail -3 /root/install-{host}.out", timeout=timeout)
    if rc != 0:
        raise SystemExit(f"install of {host} failed:\n{out}")


def grub_menu_index(cfg, entries, title):
    """Position of the top-level entry `title` in the menu GRUB draws from
    grub.cfg, counting each BLS entry where blscfg runs."""
    idx, depth = 0, 0
    for line in cfg.splitlines():
        st = line.strip()
        if depth == 0 and st.startswith("blscfg"):
            idx += entries
        if st.startswith("menuentry ") or st.startswith("submenu "):
            if depth == 0:
                if title in st:
                    return idx
                idx += 1
        if st.endswith("{"):
            depth += 1
        if st == "}":
            depth = max(0, depth - 1)
    return None


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--shell", required=True)
    ap.add_argument("--console", required=True)
    ap.add_argument("--qmp", required=True)
    ap.add_argument("--out", required=True)
    ap.add_argument("--ssh-pubkey", required=True)
    ap.add_argument("--reproduce-old", action="store_true")
    ap.add_argument("--install-timeout", type=int, default=3600)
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

    # The console socket is opened only for the reboot: a connected socket
    # that nobody reads stalls the guest's serial port (QEMU waits for it).
    sh = Shell(a.shell)
    log("waiting for the live system's root shell")
    wait_prompt(sh)
    pub = open(a.ssh_pubkey).read().strip()
    install(sh, "vdb", "basalt-other", "basalt-other", pub, a.install_timeout)
    install(sh, "vda", "basalt-disk", "basalt-main", pub, a.install_timeout)

    _, uuid = sh.run("blkid -s UUID -o value /dev/vdb1")
    _, ldr = sh.run("ls /run/x 2>/dev/null; mkdir -p /run/x && mount -o ro /dev/vdb1 /run/x && ls /run/x/EFI/fedora; umount /run/x")
    note("other system's ESP vdb1 (" + uuid.strip() + "): " + " ".join(ldr.split()))
    sh.run("mkdir -p /run/m && mount -o ro,subvol=root $(blkid -t LABEL=basalt -o device /dev/vda*) /run/m && mount -o ro /dev/vda2 /run/m/boot")
    _, entry = sh.run("cat /run/m/etc/grub.d/35_basalt_other_systems")
    _, cfg = sh.run("cat /run/m/boot/grub2/grub.cfg", timeout=60)
    _, nbls = sh.run("ls /run/m/boot/loader/entries/*.conf | wc -l")
    _, bootorder = sh.run("efibootmgr")
    sh.run("umount /run/m/boot /run/m")
    with open(os.path.join(a.out, "entry.txt"), "w") as f:
        f.write(entry)
    with open(os.path.join(a.out, "grub.cfg"), "w") as f:
        f.write(cfg)
    note("firmware boot entries: " + " | ".join(bootorder.strip().splitlines()))
    m = re.search(r"menuentry '([^']*\(/dev/vdb1\))'", entry)
    check(m is not None, "Basalt's menu has an entry for the other system on vdb1")
    if not m:
        raise SystemExit("no entry")
    title = m.group(1)
    index = grub_menu_index(cfg, int(nbls.strip() or "0"), title)
    note(f"entry '{title}' is item {index} of the menu (0-based, {nbls.strip()} BLS entries)")

    log("rebooting into the installed system (vda, the newest firmware entry)")
    con = Console(a.console)
    con.pump(1)
    con.buf = b""
    sh.run("systemctl reboot", timeout=5)

    def at_menu():
        # GRUB's menu: wait for its frame, stop the countdown with a key.
        if not con.wait(r"Use the .{0,3} and .{0,3} keys|Press enter to boot|GNU GRUB|GRUB version", 300):
            raise SystemExit("no GRUB menu on the serial console")
        con.send(DOWN, 1)
        con.send(b"\x1b[A", 1)

    at_menu()
    con.send(b"c", 1)
    con.buf = b""
    con.send("echo SHIMLOCK=[$shim_lock] LOCKDOWN=[$lockdown]\r", 2)
    # GRUB redraws the command line: the echoed text may lose its first letters.
    mm = re.search(r"IMLOCK=\[(\w*)\] LOCKDOWN=\[(\w*)\]", con.text())
    note("GRUB variables under Secure Boot: " + (mm.group(0) if mm else "not read: " + con.text()[-300:]))
    check(bool(mm) and mm.group(1) == "y", "GRUB sets shim_lock=y with Secure Boot on")

    if a.reproduce_old:
        log("pre-0.2.5 entry by hand: chainload the other system's shim")
        con.buf = b""
        for cmd in (f"search --no-floppy --fs-uuid --set=root {uuid.strip()}", "chainloader /EFI/fedora/shimx64.efi", "boot"):
            con.send(cmd + "\r", 1.5)
        got = con.wait(r"compromised|halting|login:", 300)
        con.pump(5)
        txt = con.text()
        msg = [ln.strip() for ln in txt.splitlines() if re.search(r"compromised|halting|verif", ln, re.I)]
        note("old entry, screen: " + (" / ".join(msg) if msg else (got.group(0) if got else "nothing matched")))
        con.save(os.path.join(a.out, "console-old-entry.log"))
        st = qmp(a.qmp, "query-status")
        note("VM after the old entry: " + st.decode(errors="replace").strip())
        qmp(a.qmp, "system_reset")
        con.buf = b""
        at_menu()
    else:
        con.send(b"\x1b", 1)  # back to the menu

    log(f"picking '{title}' in Basalt's menu")
    con.buf = b""
    con.send(b"\x1b", 1)
    for _ in range(index):
        con.send(DOWN, 0.4)
    con.send(ENTER, 1)
    got = con.wait(r"compromised|halting|basalt-other login:", 420)
    con.pump(3)
    txt = con.text()
    con.save(os.path.join(a.out, "console-new-entry.log"))
    check(bool(got) and "basalt-other login:" in got.group(0), "the other system boots to its login prompt from Basalt's menu")
    check("compromised" not in txt.lower(), "no 'System is compromised' on the screen")
    with open(os.path.join(a.out, "summary.txt"), "w") as f:
        f.write("\n".join(lines) + "\n")
    if fails:
        raise SystemExit(f"{len(fails)} check(s) failed")
    log("all checks passed")


if __name__ == "__main__":
    main()
