#!/usr/bin/env python3
"""Drive the Basalt OS graphical installer in a VM and take screenshots.

Usage:
  drive-gui.py --qmp QMP.sock --shell SHELL.sock --disk vda --shots DIR --key-out FILE [--confirm SERIAL]
               [--two-heads DEVICE]

Input goes through QEMU's QMP socket (absolute pointer on a USB tablet,
keyboard keys); screenshots are QMP screendumps converted to PNG. The
installer's state is read with `basalt-installer client status` on the lab
ISO's root shell (basalt.inst.debug-shell, on the second serial port), which is
also where the recovery key is read, so the driver can type its first group
into the GUI like a person who copied it down.

The page layout is fixed (window 1280x800 by default in cage): the bottom
bar's main button, the review page's confirmation field and button, and the
recovery dialog's field and button are clicked at the positions below,
scaled to the screen size of the first screenshot.

With --two-heads DEVICE (a virtio GPU with two heads), the driver first
checks that the installer took one display and turned the other off
(wlr-randr through the session's Wayland socket, the gui-session lines in
the journal, screenshots of both heads), then shows the old behavior with
a drop-in that starts cage straight on Quickshell (one window stretched
across both heads), removes it and checks again. During the installation
it takes a screenshot every 20 seconds (the running step and its clock).
"""
import argparse
import json
import os
import re
import socket
import struct
import sys
import time
import zlib

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from liveshell import Shell  # noqa: E402
from qmpshot import keys_for  # noqa: E402

# Click targets as fractions of the screen (x, y), measured on 1280x800.
TARGETS = {
    "primary": (1180 / 1280, 764 / 800),      # Continue / Review the plan / Power off
    "confirm_field": (760 / 1280, 537 / 800),  # review: "Type basalt-disk to confirm"
    "erase": (391 / 1280, 583 / 800),          # review: "Erase and install"
    "proof_field": (640 / 1280, 498 / 800),    # recovery dialog: first group
    "ack": (385 / 1280, 548 / 800),            # recovery dialog: "I stored the recovery key"
}


class QMP:
    def __init__(self, path):
        self.s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        for _ in range(100):
            try:
                self.s.connect(path)
                break
            except OSError:
                time.sleep(0.3)
        self.f = self.s.makefile("rwb")
        self._read()
        self.cmd("qmp_capabilities")

    def _read(self):
        while True:
            line = self.f.readline()
            if not line:
                raise SystemExit("QMP closed")
            msg = json.loads(line)
            if "event" in msg:
                continue
            return msg

    def cmd(self, name, **args):
        self.f.write(json.dumps({"execute": name, "arguments": args}).encode() + b"\n")
        self.f.flush()
        r = self._read()
        if "error" in r:
            raise RuntimeError(f"{name}: {r['error']}")
        return r.get("return")


def ppm_to_png(ppm, png):
    with open(ppm, "rb") as f:
        data = f.read()
    m = re.match(rb"P6\s+(\d+)\s+(\d+)\s+(\d+)\s", data)
    w, h = int(m.group(1)), int(m.group(2))
    px = data[m.end():]
    raw = b"".join(b"\x00" + px[y * w * 3:(y + 1) * w * 3] for y in range(h))

    def chunk(t, d):
        c = struct.pack(">I", len(d)) + t + d
        return c + struct.pack(">I", zlib.crc32(t + d) & 0xFFFFFFFF)
    with open(png, "wb") as f:
        f.write(b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0))
                + chunk(b"IDAT", zlib.compress(raw, 6)) + chunk(b"IEND", b""))
    os.remove(ppm)
    return w, h


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--qmp", required=True)
    ap.add_argument("--shell", required=True)
    ap.add_argument("--disk", default="vda")
    ap.add_argument("--confirm", default="basalt-disk", help="the confirmation word: the disk's serial number")
    ap.add_argument("--shots", required=True)
    ap.add_argument("--key-out", required=True)
    ap.add_argument("--install-timeout", type=int, default=3600)
    ap.add_argument("--selinux-out", help="write the live system's SELinux mode and denials here")
    ap.add_argument("--two-heads", metavar="DEVICE", help="the display device has two heads: check that one is used")
    a = ap.parse_args()
    os.makedirs(a.shots, exist_ok=True)
    q = QMP(a.qmp)
    size = [1280, 800]
    count = [0]

    def shot(name, head=None):
        count[0] += 1
        ppm = os.path.join(a.shots, f"{count[0]:02d}-{name}.ppm")
        args = {"filename": ppm}
        if a.two_heads:
            args.update(device=a.two_heads, head=head or 0)
        try:
            q.cmd("screendump", **args)
        except RuntimeError as e:
            print(f"--> screenshot {name} failed: {e}", flush=True)
            return
        w, h = ppm_to_png(ppm, ppm[:-4] + ".png")
        if not head:
            size[0], size[1] = w, h
        print(f"--> screenshot {count[0]:02d}-{name}.png ({w}x{h})", flush=True)

    def click(target, pause=1.5):
        fx, fy = TARGETS[target]
        x, y = int(fx * 32767), int(fy * 32767)
        q.cmd("input-send-event", events=[
            {"type": "abs", "data": {"axis": "x", "value": x}},
            {"type": "abs", "data": {"axis": "y", "value": y}}])
        time.sleep(0.2)
        for down in (True, False):
            q.cmd("input-send-event", events=[{"type": "btn", "data": {"down": down, "button": "left"}}])
            time.sleep(0.1)
        time.sleep(pause)

    def type_text(text):
        for ch in text:
            q.cmd("send-key", keys=keys_for(ch))
            time.sleep(0.08)

    sh = Shell(a.shell)
    print("--> waiting for the engine and the GUI", flush=True)
    end = time.time() + 600
    while time.time() < end:
        st = sh.json("basalt-installer client status")
        rc, _ = sh.run("pgrep -x quickshell >/dev/null")
        if st is not None and rc == 0:
            break
        time.sleep(3)
    else:
        raise SystemExit("the graphical installer did not start")
    time.sleep(8)
    fails = []

    def check(cond, what):
        print(("--> PASS " if cond else "--> FAIL ") + what, flush=True)
        if not cond:
            fails.append(what)

    if a.two_heads:
        randr = ("u=$(id -u basalt-live); s=$(ls /run/user/$u | grep -m1 -x 'wayland-[0-9]*'); "
                 "XDG_RUNTIME_DIR=/run/user/$u WAYLAND_DISPLAY=$s wlr-randr")

        def displays(tag):
            """Each output's state from wlr-randr: enabled, current mode, scale."""
            _, out = sh.run(randr, timeout=20)
            with open(os.path.join(a.shots, f"wlr-randr-{tag}.txt"), "w") as f:
                f.write(out)
            state, cur = {}, None
            for line in out.splitlines():
                if line and not line.startswith(" "):
                    cur = line.split()[0]
                    state[cur] = {"on": "", "mode": (0, 0), "scale": ""}
                elif cur and line.strip().startswith("Enabled:"):
                    state[cur]["on"] = line.split()[-1]
                elif cur and line.strip().startswith("Scale:"):
                    state[cur]["scale"] = line.split()[-1]
                elif cur and "current" in line:
                    m = re.match(r"\s*(\d+)x(\d+) px", line)
                    if m:
                        state[cur]["mode"] = (int(m.group(1)), int(m.group(2)))
            print(f"--> displays ({tag}): {state}", flush=True)
            return state

        def restart_gui():
            sh.run("systemctl daemon-reload && systemctl restart basalt-installer-gui.service", timeout=30)
            for _ in range(40):
                rc, _ = sh.run("pgrep -x quickshell >/dev/null")
                if rc == 0:
                    break
                time.sleep(2)
            time.sleep(10)

        def one_display(st, want):
            on = [k for k, v in st.items() if v["on"] == "yes"]
            return on == [want]

        st = displays("new")
        _, jl = sh.run("journalctl -b -t gui-session -o cat", timeout=20)
        print("--> journal: " + " | ".join(jl.strip().splitlines()), flush=True)
        shot("two-heads-new-head0", 0)
        shot("two-heads-new-head1", 1)
        # The old behavior: cage straight on Quickshell spans both heads.
        drop = "/run/systemd/system/basalt-installer-gui.service.d"
        sh.run(f"mkdir -p {drop} && printf '[Service]\\nExecStart=\\nExecStart=/usr/bin/cage -s -- "
               f"/usr/bin/quickshell -p /usr/share/basalt-installer/gui\\n' > {drop}/90-old.conf")
        restart_gui()
        old = displays("old")
        shot("two-heads-old-head0", 0)
        shot("two-heads-old-head1", 1)
        check(all(v["on"] == "yes" for v in old.values()) and len(old) == 2,
              "reproduced: without gui-session both displays stay on (one window across both)")
        # The larger display by its current mode (gui-display-plan's rule
        # when there is no internal panel).
        want = max(old, key=lambda k: old[k]["mode"][0] * old[k]["mode"][1]) if old else ""
        check(one_display(st, want), f"two displays: the installer uses {want} (the larger) and turned the other off")
        check(f"uses display {want}" in jl, "gui-session logged its choice (journalctl -t gui-session)")
        w, h = old.get(want, {}).get("mode", (0, 0))
        note_scale = st.get(want, {}).get("scale", "")
        print(f"--> {want}: {w}x{h}, scale {note_scale}", flush=True)
        sh.run(f"rm -f {drop}/90-old.conf")
        restart_gui()
        st = displays("new-again")
        shot("two-heads-again-head0", 0)
        shot("two-heads-again-head1", 1)
        check(one_display(st, want), "after a restart the installer again uses one display")
        # The click targets below are measured on a 1280x800 window: the
        # rest of the run uses Virtual-1 (head 0), switched by hand.
        if want != "Virtual-1":
            sh.run(randr + " --output Virtual-1 --on --scale 1 --output " + want + " --off", timeout=20)
            time.sleep(5)
            displays("for-the-clicks")
    shot("welcome")
    for name in ("disk", "options", "accounts"):
        click("primary")
        shot(name)
    click("primary", pause=4)  # Review the plan: the engine makes the preview
    shot("review")
    click("confirm_field", pause=0.5)
    type_text(a.confirm)
    time.sleep(1)
    shot("review-confirmed")
    click("erase", pause=3)

    t0 = time.time()
    key = None
    progress_shot, last_shot = False, 0.0
    while time.time() - t0 < a.install_timeout:
        st = sh.json("basalt-installer client status") or {}
        if st.get("state") == "installing" and time.time() - t0 > 30 and (
                not progress_shot or (a.two_heads and time.time() - last_shot >= 20 and count[0] < 80)):
            shot("installing-%04ds" % int(time.time() - t0))
            progress_shot, last_shot = True, time.time()
        if st.get("recovery_key_pending"):
            for _ in range(5):
                k = sh.json("basalt-installer client recovery_key") or {}
                key = k.get("key")
                if key:
                    break
                time.sleep(2)
            break
        if st.get("state") == "failed":
            shot("failed")
            raise SystemExit(f"the installation failed: {st.get('error')}")
        time.sleep(5)
    if not key:
        raise SystemExit("no recovery key")
    fd = os.open(a.key_out, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o400)
    os.write(fd, (key + "\n").encode())
    os.close(fd)
    time.sleep(2)
    shot("recovery-key")
    click("proof_field", pause=0.5)
    type_text(key.split("-")[0])
    time.sleep(0.5)
    click("ack", pause=2)
    st = sh.json("basalt-installer client status") or {}
    if not st.get("recovery_key_acknowledged"):
        shot("ack-failed")
        raise SystemExit("the acknowledgement typed into the GUI was not accepted")
    print("--> recovery key acknowledged in the GUI", flush=True)
    while time.time() - t0 < a.install_timeout:
        st = sh.json("basalt-installer client status") or {}
        if st.get("state") in ("succeeded", "failed"):
            break
        time.sleep(10)
    time.sleep(3)
    shot("done" if st.get("state") == "succeeded" else "failed")
    if st.get("state") != "succeeded":
        raise SystemExit(f"the installation failed: {st.get('error')}")
    print(f"--> installed in {int(time.time() - t0)}s", flush=True)
    if a.selinux_out:
        sh.selinux_report(a.selinux_out)
    if fails:
        raise SystemExit(f"{len(fails)} check(s) failed: " + "; ".join(fails))
    click("primary", pause=2)  # Power off
    print("--> end action clicked", flush=True)
    return 0


if __name__ == "__main__":
    sys.exit(main())
