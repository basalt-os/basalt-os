"""QMP helpers for the installer lab drivers: a QMP connection and
screendumps of the VM's display, saved as PNG (no image library needed)."""
import json
import os
import re
import socket
import struct
import time
import zlib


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

    def status(self):
        try:
            return self.cmd("query-status").get("status", "")
        except RuntimeError as e:
            return f"unknown ({e})"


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


class Shots:
    """Numbered screendumps into a directory. head selects the display head
    of a multi-head device (None: the first console)."""

    def __init__(self, qmp, out):
        self.q, self.out, self.n = qmp, out, 0
        os.makedirs(out, exist_ok=True)

    def take(self, name, device=None, head=None):
        self.n += 1
        ppm = os.path.join(self.out, f"{self.n:02d}-{name}.ppm")
        args = {"filename": ppm}
        if device is not None:
            args["device"] = device
        if head is not None:
            args["head"] = head
        try:
            self.q.cmd("screendump", **args)
        except RuntimeError as e:
            print(f"--> screenshot {name} failed: {e}", flush=True)
            return None
        w, h = ppm_to_png(ppm, ppm[:-4] + ".png")
        path = ppm[:-4] + ".png"
        print(f"--> screenshot {os.path.basename(path)} ({w}x{h})", flush=True)
        return path
