#!/usr/bin/env python3
"""Boot another Linux from Basalt's GRUB menu with Secure Boot on.

Usage:
  drive-othersys-sb.py --shell SHELL.sock --console SERIAL.sock --qmp QMP.sock
                       --out DIR --ssh-pubkey FILE [--reproduce-old]
                       [--fix-command FILE]

Runs against the lab live ISO (root shell on the second serial port, see
liveshell.py) in a VM with Secure Boot on and two blank disks: vda
(serial basalt-disk) and vdb (serial basalt-other).

1. Installs Basalt OS on vdb (host name basalt-other): it stands in for
   another shim-based Linux, with Fedora's signed shim and GRUB in
   EFI/fedora on its own EFI system partition.
2. Installs Basalt OS on vda: the installer finds vdb's ESP and adds an
   entry for it to the boot menu (/etc/grub.d/35_basalt_other_systems).
3. Checks the documented fix for systems installed by 0.2.5 and older
   (--fix-command: the sed line of docs/secure-boot.md) on an old-style
   entry, in the live system.
4. Ejects the live ISO and reboots; the firmware starts the newest boot
   entry, vda's. The menu index of the other system's entry is read off
   the screen GRUB draws on the serial console (and compared with the one
   counted from grub.cfg). On the GRUB command line the driver reads
   shim_lock, then (--reproduce-old) runs the pre-0.2.6 entry by hand,
   chainloading the other system's shimx64.efi, records the screen and
   the VM state (a halted shim powers the VM off; -no-shutdown keeps it),
   then resets the VM.
5. Picks the other system's entry in Basalt's menu and expects the other
   system to boot to its login prompt (basalt-other login:), with no
   "System is compromised" message.

The VM has a VGA display too: screendumps of the menu, of the old entry's
halt and of the new entry's boot go to DIR/screens/.

Writes DIR/summary.txt, DIR/entry.txt (the generated entry) and the
console transcript of each boot. Exits 0 when the checks pass.
"""
import argparse
import base64
import os
import re
import socket
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from liveshell import Shell  # noqa: E402
from qmpshot import QMP, Shots  # noqa: E402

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


def screen_menu_index(raw, title):
    """Position of `title` in the menu GRUB drew on the serial console:
    GRUB addresses every line (ESC[row;colH); the first entry is on the
    row below the box's top border."""
    top = None
    for m in re.finditer(rb"\x1b\[(\d+);(\d+)H\xe2\x94\x8c", raw):
        top = int(m.group(1))
    if top is None:
        return None
    pos = raw.rfind(title.encode())
    if pos < 0:
        return None
    rows = list(re.finditer(rb"\x1b\[(\d+);(\d+)H", raw[:pos]))
    if not rows:
        return None
    return int(rows[-1].group(1)) - (top + 1)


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


OLD_ENTRY = """menuentry 'Fedora (/dev/vdb1)' --class os {
	insmod part_gpt
	insmod fat
	insmod chain
	search --no-floppy --fs-uuid --set=root C1EC-7127
	chainloader /EFI/fedora/shimx64.efi
}
menuentry 'Windows Boot Manager (/dev/vdb1)' --class windows --class os {
	search --no-floppy --fs-uuid --set=root C1EC-7127
	chainloader /EFI/Microsoft/Boot/bootmgfw.efi
}
"""


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--shell", required=True)
    ap.add_argument("--console", required=True)
    ap.add_argument("--qmp", required=True)
    ap.add_argument("--out", required=True)
    ap.add_argument("--ssh-pubkey", required=True)
    ap.add_argument("--reproduce-old", action="store_true")
    ap.add_argument("--fix-command", help="file with the documented sed line for 0.2.5 installs")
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

    def finish():
        with open(os.path.join(a.out, "summary.txt"), "w") as f:
            f.write("\n".join(lines) + "\n")

    q = QMP(a.qmp)
    shots = Shots(q, os.path.join(a.out, "screens"))
    # The console socket is opened only for the reboot: a connected socket
    # that nobody reads stalls the guest's serial port (QEMU waits for it).
    sh = Shell(a.shell)
    log("waiting for the live system's root shell")
    wait_prompt(sh)
    pub = open(a.ssh_pubkey).read().strip()
    install(sh, "vdb", "basalt-other", "basalt-other", pub, a.install_timeout)
    install(sh, "vda", "basalt-disk", "basalt-main", pub, a.install_timeout)

    _, uuid = sh.run("blkid -s UUID -o value /dev/vdb1")
    uuid = uuid.strip()
    _, ldr = sh.run("ls /run/x 2>/dev/null; mkdir -p /run/x && mount -o ro /dev/vdb1 /run/x && ls /run/x/EFI/fedora; umount /run/x")
    note("other system's ESP vdb1 (" + uuid + "): " + " ".join(ldr.split()))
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
        finish()
        raise SystemExit("no entry")
    title = m.group(1)
    check("chainloader /EFI/fedora/grubx64.efi" in entry and "[ -f /EFI/fedora/grubx64.efi ]" in entry,
          "the entry starts the other system's grubx64.efi, not its shim")
    index = grub_menu_index(cfg, int(nbls.strip() or "0"), title)
    note(f"entry '{title}' is item {index} of the menu counted from grub.cfg (0-based, {nbls.strip()} BLS entries)")

    if a.fix_command:
        # The documented fix for 0.2.5 installs, on an old-style file.
        cmd = open(a.fix_command).read().strip()
        b64 = base64.b64encode(OLD_ENTRY.encode()).decode()
        sh.run(f"echo {b64} | base64 -d > /root/old-35")
        rc, out = sh.run(cmd.replace("/etc/grub.d/35_basalt_other_systems", "/root/old-35") + " && cat /root/old-35")
        ok = (rc == 0 and "\tchainloader /EFI/fedora/grubx64.efi" in out and "shimx64" not in out
              and "\tchainloader /EFI/Microsoft/Boot/bootmgfw.efi" in out)
        with open(os.path.join(a.out, "old-entry-fixed.txt"), "w") as f:
            f.write(out)
        check(ok, "the documented fix turns an old entry's shimx64.efi into grubx64.efi and leaves Windows alone")

    shots.take("live-after-install")
    # A reset must not boot the live ISO again (bootindex=1): eject it.
    q.cmd("eject", id="cdrom0", force=True)
    log("rebooting into the installed system (vda, the newest firmware entry)")
    con = Console(a.console)
    con.pump(1)
    con.buf = b""
    sh.run("systemctl reboot", timeout=5)

    def at_menu(name):
        # GRUB's menu: wait for its frame, stop the countdown with a key.
        if not con.wait(r"Use the .{0,3} and .{0,3} keys|Press enter to boot|GNU GRUB|GRUB version", 300):
            shots.take(name + "-no-menu")
            finish()
            raise SystemExit("no GRUB menu on the serial console")
        con.pump(2)
        con.send(DOWN, 1)
        con.send(b"\x1b[A", 1)
        shots.take(name)

    at_menu("menu")
    si = screen_menu_index(con.buf, title)
    note(f"entry '{title}' is item {si} of the menu GRUB drew on the console")
    if si is not None:
        index = si
    con.send(b"c", 1)
    con.buf = b""
    con.send("echo SHIMLOCK=[$shim_lock] LOCKDOWN=[$lockdown]\r", 2)
    # GRUB redraws the command line: the echoed text may lose its first letters.
    mm = re.search(r"IMLOCK=\[(\w*)\] LOCKDOWN=\[(\w*)\]", con.text())
    note("GRUB variables under Secure Boot: " + (mm.group(0) if mm else "not read: " + con.text()[-300:]))
    check(bool(mm) and mm.group(1) == "y", "GRUB sets shim_lock=y with Secure Boot on")

    if a.reproduce_old:
        log("pre-0.2.6 entry by hand: chainload the other system's shim")
        con.buf = b""
        for cmd in (f"search --no-floppy --fs-uuid --set=root {uuid}", "chainloader /EFI/fedora/shimx64.efi", "boot"):
            con.send(cmd + "\r", 1.5)
        state, halted_at, t0 = "", None, time.time()
        while time.time() - t0 < 180:
            con.pump(3)
            state = q.status()
            if state in ("shutdown", "paused", "guest-panicked") or re.search(r"login:", con.text()):
                halted_at = time.time() - t0
                break
            if int(time.time() - t0) % 15 < 3:
                shots.take("old-entry-%03ds" % int(time.time() - t0))
        shots.take("old-entry-end")
        txt = con.text()
        msg = [ln.strip() for ln in txt.splitlines() if re.search(r"compromised|halting|verif|violation", ln, re.I)]
        note("old entry, console: " + (" / ".join(msg) if msg else "no shim message on the serial console"))
        note(f"VM after the old entry: {state}" + (f" after {int(halted_at)}s" if halted_at is not None else ""))
        check(state == "shutdown" or any("compromised" in x.lower() for x in msg),
              "reproduced: the pre-0.2.6 entry (the other system's shim) halts the machine")
        con.save(os.path.join(a.out, "console-old-entry.log"))
        q.cmd("system_reset")
        if q.status() != "running":
            q.cmd("cont")
        con.buf = b""
        at_menu("menu-after-reset")
    else:
        con.send(b"\x1b", 1)  # back to the menu

    log(f"picking '{title}' (item {index}) in Basalt's menu")
    con.buf = b""
    con.send(b"\x1b", 1)
    for _ in range(index):
        con.send(DOWN, 0.4)
    shots.take("entry-selected")
    con.send(ENTER, 1)
    got, t0, last = None, time.time(), 0
    while time.time() - t0 < 420:
        got = con.wait(r"compromised|halting|basalt-other login:", 15)
        if got:
            break
        if q.status() != "running":
            break
        if time.time() - last > 30:
            shots.take("new-entry-%03ds" % int(time.time() - t0))
            last = time.time()
    con.pump(3)
    txt = con.text()
    shots.take("new-entry-end")
    con.save(os.path.join(a.out, "console-new-entry.log"))
    note(f"VM after the new entry: {q.status()}")
    check(bool(got) and "basalt-other login:" in got.group(0), "the other system boots to its login prompt from Basalt's menu")
    check("compromised" not in txt.lower(), "no 'System is compromised' on the screen")
    finish()
    if fails:
        raise SystemExit(f"{len(fails)} check(s) failed")
    log("all checks passed")


if __name__ == "__main__":
    main()
