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
4. With --reproduce-old, writes the pre-0.2.6 entry (chainloading the
   other system's shimx64.efi) to vda's /boot/grub2/custom.cfg, which
   Fedora's grub.cfg sources, as a menu entry of its own.
5. Ejects the live ISO, sets GRUB's next_entry (grub2-editenv on vda's
   /boot) to the old entry (or the new one without --reproduce-old), and
   reboots; the firmware starts the newest boot entry, vda's. Keys go to
   GRUB through QEMU's keyboard (send-key): the serial port's input
   garbles typing at GRUB's graphical prompt. On the GRUB command line
   the driver shows shim_lock (screenshot), goes back to the menu and
   starts the default entry. The old entry must halt the machine (shim
   powers the VM off; -no-shutdown keeps it) or say "System is
   compromised"; the VM is then reset, and the other system's new entry
   is selected with the arrow keys and started: the other system must
   boot to its login prompt (basalt-other login: on the serial console),
   with no "System is compromised".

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
from qmpshot import QMP, Shots, press, type_keys  # noqa: E402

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
    ap.add_argument("--other-shim", help="URL of another shimx64.efi for the other system (another Fedora release's)")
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
    if a.other_shim:
        # Another Fedora release's shim on the other system's ESP (the live
        # system has no curl: plain HTTP/1.0 over bash's /dev/tcp).
        m = re.match(r"http://([^:/]+):(\d+)(/.*)", a.other_shim)
        rc, out = sh.run(f"exec 3<>/dev/tcp/{m.group(1)}/{m.group(2)} && printf 'GET {m.group(3)} HTTP/1.0\\r\\n\\r\\n' >&3 && "
                         "cat <&3 > /root/shim.http && exec 3<&- && len=$(grep -a -i -m1 '^content-length:' /root/shim.http | tr -dc 0-9) && "
                         "tail -c $len /root/shim.http > /root/shimx64.efi && mkdir -p /run/o && mount /dev/vdb1 /run/o && "
                         "sha256sum /run/o/EFI/fedora/shimx64.efi /root/shimx64.efi && cp /root/shimx64.efi /run/o/EFI/fedora/shimx64.efi && "
                         "sync && umount /run/o", timeout=120)
        note("the other system's shim replaced: " + " ".join(out.split()))
        check(rc == 0, "the other system starts with another Fedora release's shim")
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
    note(f"{nbls.strip()} BLS entries; the menu's other entries come from grub.cfg (saved as grub.cfg)")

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
    # The pre-0.2.6 entry, exactly as that installer wrote it, as a menu
    # entry of its own: Fedora's grub.cfg sources /boot/grub2/custom.cfg.
    old_title = "Fedora, pre-0.2.6 entry (/dev/vdb1)"
    old_entry = (f"menuentry '{old_title}' --class os {{\n\tinsmod part_gpt\n\tinsmod fat\n\tinsmod chain\n"
                 f"\tsearch --no-floppy --fs-uuid --set=root {uuid}\n\tchainloader /EFI/fedora/shimx64.efi\n}}\n")
    first = old_title if a.reproduce_old else title
    b64 = base64.b64encode(old_entry.encode()).decode()
    rc, out = sh.run("mkdir -p /run/m && mount /dev/vda2 /run/m && "
                     + (f"echo {b64} | base64 -d > /run/m/grub2/custom.cfg && " if a.reproduce_old else "")
                     + f"grub2-editenv /run/m/grub2/grubenv set next_entry='{first}' && grub2-editenv /run/m/grub2/grubenv list; umount /run/m")
    check(rc == 0 and f"next_entry={first}" in out, f"GRUB's next boot defaults to '{first}' (next_entry)")
    if a.reproduce_old:
        with open(os.path.join(a.out, "custom.cfg"), "w") as f:
            f.write(old_entry)
    # A reset must not boot the live ISO again (bootindex=1): eject it.
    q.cmd("eject", id="cdrom0", force=True)
    log("rebooting into the installed system (vda, the newest firmware entry)")
    con = Console(a.console)
    con.pump(1)
    con.buf = b""
    sh.run("systemctl reboot", timeout=5)

    pat = r"Use the .{0,3} and .{0,3} keys|Press enter to boot|GNU GRUB|GRUB version|choose"

    def at_menu(name):
        # GRUB's menu: wait for it on the console.
        if not con.wait(pat, 180):
            # The lab firmware sometimes hangs after the ISO is ejected:
            # one reset, recorded.
            shots.take(name + "-no-menu")
            note(f"no GRUB menu after 180 s ({name}), VM {q.status()}: reset once")
            q.cmd("system_reset")
            if not con.wait(pat, 180):
                shots.take(name + "-no-menu-again")
                finish()
                raise SystemExit("no GRUB menu on the serial console")
        time.sleep(1)
        shots.take(name)

    def grub_line(cmd, wait=1.5):
        type_keys(q, cmd)
        press(q, "ret", wait)

    def boot_and_watch(tag, want, seconds):
        """Start the selected entry; watch the console, the screen and the VM."""
        con.buf = b""
        press(q, "ret", 1)
        got, state, t0, last = None, "", time.time(), 0
        while time.time() - t0 < seconds:
            got = con.wait(want, 5)
            state = q.status()
            if got or state != "running":
                break
            if time.time() - t0 < 30 or time.time() - last > 20:
                shots.take(f"{tag}-%03ds" % int(time.time() - t0))
                last = time.time()
        con.pump(3)
        shots.take(f"{tag}-end")
        con.save(os.path.join(a.out, f"console-{tag}.log"))
        return got, state, int(time.time() - t0)

    at_menu("menu")
    press(q, "c", 2)  # the command line; it also stops the countdown
    grub_line("echo SHIMLOCK=[$shim_lock] LOCKDOWN=[$lockdown] DEFAULT=[$default]", 2)
    shots.take("grub-variables")
    note("GRUB variables: see the screenshot grub-variables (GRUB's graphical prompt does not echo to the serial console)")
    press(q, "esc", 2)  # back to the menu, the default entry selected
    shots.take("first-entry-selected")

    if a.reproduce_old:
        log(f"starting '{old_title}' (the pre-0.2.6 entry) from Basalt's menu")
        got, state, took = boot_and_watch("old-entry", r"compromised|halting|login:", 240)
        txt = ANSI.sub(b"", open(os.path.join(a.out, "console-old-entry.log"), "rb").read()).decode("utf-8", "replace")
        msg = [ln.strip() for ln in txt.replace("\r", "").splitlines() if re.search(r"compromised|halting|verif|violation|login:", ln, re.I)]
        note("old entry, serial console: " + (" / ".join(msg) if msg else "no message on the serial console"))
        note(f"VM after the old entry: {state} after {took} s")
        check(state == "shutdown" or any("compromised" in x.lower() for x in msg),
              "reproduced: the pre-0.2.6 entry (the other system's shim) halts the machine")
        log("reset")
        # The other system's own GRUB menu is still in the buffer: clear it,
        # or the next wait matches at once and the keys go to the firmware.
        con.pump(1)
        con.buf = b""
        q.cmd("system_reset")
        if q.status() != "running":
            q.cmd("cont")
        at_menu("menu-second")
        # The new entry by position: the BLS entries, UEFI Firmware Settings,
        # then the other systems (as on the screenshot of the menu).
        index = int(nbls.strip() or "0") + (1 if "fwsetup" in cfg else 0)
        press(q, "home", 0.5)
        for _ in range(index):
            press(q, "down", 0.5)
        shots.take("new-entry-selected")
        note(f"'{title}' selected as item {index} (see the screenshot new-entry-selected)")

    log(f"starting '{title}' from Basalt's menu")
    got, state, took = boot_and_watch("new-entry", r"compromised|halting|basalt-other login:", 420)
    txt = ANSI.sub(b"", open(os.path.join(a.out, "console-new-entry.log"), "rb").read()).decode("utf-8", "replace")
    note(f"VM after the new entry: {state} after {took} s")
    check(bool(got) and "basalt-other login:" in got.group(0), "the other system boots to its login prompt from Basalt's menu")
    check("compromised" not in txt.lower(), "no 'System is compromised' on the screen")
    finish()
    if fails:
        raise SystemExit(f"{len(fails)} check(s) failed")
    log("all checks passed")


if __name__ == "__main__":
    main()
