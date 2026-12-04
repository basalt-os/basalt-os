#!/usr/bin/env python3
"""The hardware clock next to Windows: install, then check the clock.

Usage:
  drive-clock.py --shell SHELL.sock --qmp QMP.sock --out DIR --tz ZONE
                 --ssh-key FILE --ssh-port PORT [--install-timeout S]

Runs against the lab live ISO (root shell on the second serial port, see
liveshell.py) in a VM whose hardware clock holds local time in ZONE, as
Windows keeps it (tests/vm-clock-test.sh), with two disks: vda (serial
basalt-disk) and vdb (serial basalt-win).

1. Reads the live system's clock: it takes the hardware clock for UTC, so
   it is off by ZONE's offset (the problem being fixed).
2. Gives vdb a Windows layout: an EFI system partition with
   EFI/Microsoft/Boot/bootmgfw.efi, a Microsoft reserved partition and a
   basic data partition.
3. Installs Basalt OS on vda from a plan (time zone ZONE, hardware_clock
   left at auto): the preview must read the hardware clock as local time,
   write /etc/adjtime LOCAL and set the installer's clock first; after the
   installation the live clock must be right. Windows' boot menu entry
   must be the plain chainload.
4. Ejects the ISO, boots the installed system and checks over SSH: the
   clock is right, timedatectl says RTC in local TZ and NTP active, chronyd
   is enabled and running, the hardware clock reads local time.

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


def wait_prompt(sh):
    wait_quiet_prompt(sh)
    for _ in range(300):
        rc, _ = sh.run("test -b /dev/vda && test -b /dev/vdb", timeout=10)
        if rc == 0:
            return
        time.sleep(3)
    raise SystemExit("the live shell did not come up")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--shell", required=True)
    ap.add_argument("--qmp", required=True)
    ap.add_argument("--out", required=True)
    ap.add_argument("--tz", required=True)
    ap.add_argument("--ssh-key", required=True)
    ap.add_argument("--ssh-port", required=True)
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

    def save(name, text):
        with open(os.path.join(a.out, name), "w") as f:
            f.write(text)

    os.environ["TZ"] = a.tz
    time.tzset()
    zone_offset = -time.altzone if time.daylight and time.localtime().tm_isdst else -time.timezone
    note(f"time zone {a.tz}: UTC{zone_offset / 3600:+.0f}")

    q = QMP(a.qmp)
    shots = Shots(q, os.path.join(a.out, "screens"))
    sh = Shell(a.shell)
    log("waiting for the live system's root shell")
    wait_prompt(sh)

    def live_offset():
        _, out = sh.run("date -u +%s")
        m = re.search(r"(\d{9,})", out)
        return int(m.group(1)) - int(time.time()) if m else None

    before = live_offset()
    note(f"live clock before the installation: {before:+d} s from the real time")
    # systemd moves a clock that is older than the image (/usr/lib/clock-epoch,
    # or its own build time) forward to it, so a lab ISO built minutes ago
    # hides a hardware clock read hours behind; the expected offset is the
    # later of the two.
    _, ep = sh.run("stat -c %Y /usr/lib/clock-epoch 2>/dev/null || echo 0")
    m = re.search(r"(\d+)\s*$", ep.strip())
    epoch = int(m.group(1)) if m else 0
    now = int(time.time())
    expected = max(now + zone_offset, epoch) - now if zone_offset < 0 else zone_offset
    note(f"expected from the zone offset ({zone_offset:+d} s)" + (f" and the image's clock epoch ({epoch - now:+d} s)" if zone_offset < 0 else "")
         + f": {expected:+d} s")
    check(before is not None and abs(before - expected) < 120,
          f"reproduced: the live system reads the local-time hardware clock as UTC ({before:+d} s)")

    log("giving vdb a Windows layout")
    rc, out = sh.run("sgdisk --zap-all /dev/vdb && sgdisk --new=1:0:+200M --typecode=1:ef00 --change-name=1:'EFI system partition' "
                     "--new=2:0:+16M --typecode=2:0c01 --change-name=2:'Microsoft reserved partition' "
                     "--new=3:0:+2G --typecode=3:0700 --change-name=3:'Basic data partition' /dev/vdb && udevadm settle && "
                     "mkfs.vfat -F 32 -n SYSTEM /dev/vdb1 && mkdir -p /run/w && mount /dev/vdb1 /run/w && "
                     "mkdir -p /run/w/EFI/Microsoft/Boot && echo lab > /run/w/EFI/Microsoft/Boot/bootmgfw.efi && umount /run/w && "
                     "lsblk -o NAME,PARTTYPENAME /dev/vdb", timeout=60)
    save("windows-layout.txt", out)
    check(rc == 0, "vdb has a Windows layout (ESP with bootmgfw.efi, MSR, basic data)")

    pub = open(a.ssh_key + ".pub").read().strip()
    plan = f"""apiVersion: basalt-install-plan/v1
target: {{disk: /dev/vda, wipe: true}}
encryption: {{enabled: false}}
hostname: basalt-clock
timezone: {a.tz}
accounts:
  root:
    ssh_keys: ["{pub}"]
repos:
  basalt:
    url: media
    installed_url: http://10.0.2.2:{os.environ.get('REPO_PORT', '8191')}
finish: none
"""
    sh.run(f"echo {base64.b64encode(plan.encode()).decode()} | base64 -d > /root/plan-clock.yaml")
    _, pv = sh.run("basalt-installer plan preview /root/plan-clock.yaml > /root/preview.txt 2>&1; "
                   "grep -n -i -A4 'hardware clock\\|clock-from-rtc\\|adjtime\\|warning' /root/preview.txt", timeout=60)
    save("preview-clock.txt", pv)
    check("Read the hardware clock as local time" in pv and "LOCAL" in pv, "the preview reads the hardware clock as local time (/etc/adjtime LOCAL)")
    check(f"basalt-installer clock-from-rtc --zone {a.tz}" in pv, "the preview sets the installer's clock from the hardware clock first")
    _, val = sh.run("basalt-installer plan validate /root/plan-clock.yaml", timeout=60)
    save("validate-clock.txt", val)
    check("hardware clock in local time" in val, "the review warns that Windows keeps the hardware clock in local time")

    log("installing Basalt OS on vda")
    rc, out = sh.run("basalt-installer install --plan /root/plan-clock.yaml --confirm basalt-disk --no-finish > /root/install.out 2>&1; "
                     "echo rc=$?; grep -n -A3 -i 'clock-from-rtc\\|installer.s clock' /root/install.out | head -20", timeout=a.install_timeout)
    save("install-clock.txt", out)
    check("rc=0" in out, "the installation succeeded")
    after = live_offset()
    note(f"live clock after the installation: {after:+d} s from the real time")
    check(after is not None and abs(after) < 120, "the installer's clock is right after it read the hardware clock as local time")
    check("optional step failed" not in out.split("clock-from-rtc", 1)[-1].split("[", 1)[0], "the clock step did not fail")
    sh.selinux_report(os.path.join(a.out, "live-selinux.txt"))
    sel = open(os.path.join(a.out, "live-selinux.txt")).read()
    check("mode Enforcing" in sel and "denials 0" in sel, "the live system stayed enforcing with 0 AVC denials")

    sh.run("mkdir -p /run/m && mount -o ro,subvol=root $(blkid -t LABEL=basalt -o device /dev/vda*) /run/m")
    _, adj = sh.run("cat /run/m/etc/adjtime")
    _, other = sh.run("cat /run/m/etc/grub.d/35_basalt_other_systems")
    sh.run("umount /run/m")
    save("adjtime.txt", adj)
    save("35_basalt_other_systems.txt", other)
    check(adj.strip().splitlines()[-1:] == ["LOCAL"], "/etc/adjtime on the installed system says LOCAL")
    m = re.search(r"menuentry 'Windows Boot Manager[^\n]*\{\n(.*?)\n\}", other, re.S)
    check(m is not None and "chainloader /EFI/Microsoft/Boot/bootmgfw.efi" in m.group(1) and "shim_lock" not in m.group(1),
          "Windows' boot menu entry chainloads bootmgfw.efi, unchanged")

    shots.take("live-done")
    q.cmd("eject", id="cdrom0", force=True)
    log("booting the installed system")
    sh.run("systemctl reboot", timeout=5)
    ssh = ["ssh", "-i", a.ssh_key, "-p", a.ssh_port, "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
           "-o", "ConnectTimeout=5", "-o", "LogLevel=ERROR", "root@127.0.0.1"]

    def vm(cmd, timeout=60):
        r = subprocess.run(ssh + [cmd], capture_output=True, text=True, timeout=timeout)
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
    _, out = vm("date -u +%s")
    off = int(out.strip().splitlines()[-1]) - int(time.time())
    note(f"installed system's clock at first boot: {off:+d} s from the real time")
    check(abs(off) < 120, "the installed system boots with the right time")
    _, st = vm("systemctl is-enabled chronyd; systemctl is-active chronyd; rpm -q chrony basalt-release-server")
    check(st.splitlines()[:2] == ["enabled", "active"], "chronyd is enabled and running")
    note("packages: " + " ".join(st.splitlines()[2:]))
    synced = ""
    for _ in range(24):
        _, td = vm("timedatectl show -p LocalRTC -p NTP -p NTPSynchronized; timedatectl")
        synced = re.search(r"^NTPSynchronized=(\w+)", td, re.M)
        if synced and synced.group(1) == "yes":
            break
        time.sleep(5)
    save("timedatectl.txt", td)
    check(re.search(r"^LocalRTC=yes", td, re.M) is not None and "RTC in local TZ: yes" in td, "timedatectl: RTC in local TZ: yes")
    check(re.search(r"^NTP=yes", td, re.M) is not None, "timedatectl: NTP service active")
    note("timedatectl: NTPSynchronized=" + (synced.group(1) if synced else "unknown") + " (needs a network path to the NTP pool)")
    _, tr = vm("chronyc -n tracking; chronyc -n sources")
    save("chrony.txt", tr)
    _, hw = vm("hwclock --show; date '+%Y-%m-%d %H:%M:%S %Z'")
    save("hwclock.txt", hw)
    note("hardware clock and local time: " + " | ".join(hw.strip().splitlines()))
    _, ps = vm("sysctl -n kernel.yama.ptrace_scope; systemd-analyze cat-config sysctl.d | grep -B1 ptrace_scope")
    save("ptrace.txt", ps)
    check(ps.strip().splitlines()[0] == "1", "kernel.yama.ptrace_scope = 1 on the installed system")
    vm("systemctl poweroff", timeout=20)
    finish()
    if fails:
        raise SystemExit(f"{len(fails)} check(s) failed")
    log("all checks passed")


if __name__ == "__main__":
    main()
