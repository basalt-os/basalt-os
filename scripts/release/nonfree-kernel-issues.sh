#!/usr/bin/env bash
# GitHub issues for kernels waiting for their signed NVIDIA module, from
# the JSON report of scripts/release/nonfree-kernel-check.sh --json. The
# scheduled workflow .github/workflows/nonfree-kernels.yml runs it; it can
# run anywhere gh is logged in with permission to write issues.
#
#   scripts/release/nonfree-kernel-issues.sh REPORT_JSON
#
# One issue per kernel version, with a stable title, labelled
# OB_ISSUE_LABEL (default nvidia-kernel):
#   "Kernel K is waiting for its signed NVIDIA module"
#       a kernel of Fedora's updates has no module in a published channel,
#       or kmod-nvidia-open there does not follow it yet;
#   "Build the NVIDIA module ahead of time for kernel K (updates-testing)"
#       a kernel of updates-testing has no module yet.
# An issue that exists (open or closed) is updated or reopened, never
# opened twice; its body changes only when the facts do, so a daily run
# edits nothing on most days. An open issue of either kind whose kernel no
# longer needs it (the module is published, the kernel left
# updates-testing for updates, or Fedora dropped it) is closed with a
# comment saying why. Issues with other titles are left alone. When a
# channel could not be read the run opens and updates issues but closes
# none, since it cannot tell whether a module was published.
#
# gh finds the repository from GH_REPO (default basalt-os/basalt-os).
# OB_ISSUES_DRY_RUN=1 prints what would change and calls gh only to list
# the issues.
source "$(dirname "$0")/../lib.sh"

report="${1:?usage: $0 REPORT_JSON}"
[[ -r "$report" ]] || die "cannot read $report"
: "${GH_REPO:=basalt-os/basalt-os}"
: "${OB_ISSUE_LABEL:=nvidia-kernel}"
: "${OB_ISSUES_DRY_RUN:=0}"
export GH_REPO
command -v gh >/dev/null || die "gh not installed"
command -v python3 >/dev/null || die "python3 not installed"

python3 -I - "$report" "$OB_ISSUE_LABEL" "$OB_ISSUES_DRY_RUN" <<'EOF'
import json, re, subprocess, sys

report_path, label, dry = sys.argv[1], sys.argv[2], sys.argv[3] == "1"
data = json.load(open(report_path))

HELD = "Kernel {} is waiting for its signed NVIDIA module"
AHEAD = "Build the NVIDIA module ahead of time for kernel {} (updates-testing)"
HELD_RE = re.compile(r"^Kernel (\S+) is waiting for its signed NVIDIA module$")
AHEAD_RE = re.compile(r"^Build the NVIDIA module ahead of time for kernel (\S+) \(updates-testing\)$")
DEPS = "https://obpkg.org/basalt"
KEY = "packages/basalt-release/RPM-GPG-KEY-basalt"


def gh(*args, capture=False):
    if dry and not capture:
        print("would run: gh " + " ".join(args[:4]), file=sys.stderr)
        return ""
    r = subprocess.run(["gh", *args], check=True, text=True, capture_output=True)
    return r.stdout


def module_steps(repo):
    return "\n".join([
        "NONFREE_TESTING_KERNELS=1 scripts/release/build-nonfree.sh modules /tmp/nvidia-modules",
        "scripts/release/sign-modules.sh --op /tmp/nvidia-modules /tmp/nvidia-sigs",
        f"OB_REPO={repo} scripts/release/build-nonfree.sh packages /tmp/nvidia-sigs /tmp/nonfree-in",
        f"OB_REPO={repo} scripts/release/merge-published.sh /tmp/nonfree-in",
        f"OB_REPO={repo} scripts/release/sign.sh --op /tmp/nonfree-in /tmp/nonfree-out",
        f"OB_REPO={repo} CLIENT_TEST_DEPS_URL={DEPS} scripts/release/client-test.sh /tmp/nonfree-out {KEY} nvidia-driver-compute",
        "scripts/release/upload.sh /tmp/nonfree-out",
        f"scripts/release/nonfree-kernel-check.sh {repo}",
    ])


def follower_steps(repo):
    return "\n".join([
        f"OB_REPO={repo} scripts/release/build-nonfree.sh follower /tmp/follower-in",
        f"OB_REPO={repo} scripts/release/merge-published.sh /tmp/follower-in",
        f"OB_REPO={repo} scripts/release/sign.sh --op /tmp/follower-in /tmp/follower-out",
        f"OB_REPO={repo} CLIENT_TEST_DEPS_URL={DEPS} scripts/release/client-test.sh /tmp/follower-out {KEY} nvidia-driver-compute",
        "scripts/release/upload.sh /tmp/follower-out",
        f"scripts/release/nonfree-kernel-check.sh {repo}",
    ])


def fence(text):
    return "```sh\n" + text + "\n```"


FOOTER = ("This issue is opened, updated and closed by the scheduled workflow "
          "Nonfree kernels (.github/workflows/nonfree-kernels.yml, "
          "scripts/release/nonfree-kernel-check.sh). It closes itself once the "
          "module is published. The routine is described in docs/nvidia.md, "
          "Kernel module alert.")

if data.get("error"):
    print("the report has no kernel data (" + data["error"] + "): no issue changes", file=sys.stderr)
    sys.exit(0)

repos = data.get("repositories", [])
read_all = all(r.get("status") in ("published", "not-published") for r in repos)
rel = data.get("fedora_release", "")

# What each kernel needs: held[K] = {"module": [repos], "follower": [repos], "info": {...}}
held, ahead, drivers = {}, {}, {}
for r in repos:
    if r.get("status") != "published":
        continue
    drivers[r["name"]] = ", ".join(r.get("driver_versions") or []) or "none"
    for m in r.get("missing", []):
        if m.get("held"):
            h = held.setdefault(m["kernel"], {"module": [], "follower": [], "info": m})
            h["module"].append(r["name"])
        elif m.get("source") == "updates-testing":
            a = ahead.setdefault(m["kernel"], {"module": [], "info": m})
            a["module"].append(r["name"])
    if r.get("follower_behind") and data.get("newest_stable"):
        k = data["newest_stable"]
        info = next((dict(x, source="updates") for x in data["fedora"].get("updates", []) if x["kernel"] == k),
                    {"kernel": k, "source": "fedora", "built": None})
        h = held.setdefault(k, {"module": [], "follower": [], "info": info})
        h["follower"].append(r["name"])


def held_body(k, h):
    i = h["info"]
    parts = [
        f"Fedora {rel} kernel {k} is in Fedora's {i.get('source', 'updates')} repository. "
        "Its signed NVIDIA kernel module is the next step of the release routine: "
        "until it is published, kmod-nvidia-open keeps machines with the NVIDIA "
        "driver on the kernel they run, and new installs wait to be offered the driver.",
        "",
        f"Kernel: {k}",
        f"Built: {i.get('built') or 'unknown'} (kernel-core build time, from Fedora's repository metadata; "
        "the kernel reached updates some days later)",
        "Waiting since: the date this issue was opened",
    ]
    for repo in sorted(h["module"]):
        parts += ["", f"Channel {repo} (driver {drivers.get(repo)}): the module for this kernel is not published. "
                  "Build it, sign it (the module signatures and the repository need the release signer) and publish:",
                  "", fence(module_steps(repo))]
    for repo in sorted(h["follower"]):
        parts += ["", f"Channel {repo} (driver {drivers.get(repo)}): the module is published and kmod-nvidia-open "
                  "does not follow this kernel yet. No module is built or signed again; the follower is "
                  "built and the repository signed and published:", "", fence(follower_steps(repo))]
    parts += ["", FOOTER]
    return "\n".join(parts)


def ahead_body(k, a):
    i = a["info"]
    parts = [
        f"Fedora {rel} kernel {k} is in Fedora's updates-testing repository. Building its "
        "NVIDIA kernel module now means the module can be signed in the next weekly batch "
        "and published before the kernel reaches updates, so machines with the driver "
        "move to it on the same day.",
        "",
        f"Kernel: {k}",
        f"Built: {i.get('built') or 'unknown'} (kernel-core build time, from Fedora's repository metadata)",
    ]
    for repo in sorted(a["module"]):
        parts += ["", f"Channel {repo} (driver {drivers.get(repo)}):", "", fence(module_steps(repo))]
    parts += ["", FOOTER]
    return "\n".join(parts)


want = {}
for k, h in held.items():
    want[HELD.format(k)] = held_body(k, h)
for k, a in ahead.items():
    if k not in held:
        want[AHEAD.format(k)] = ahead_body(k, a)

existing = json.loads(gh("issue", "list", "--label", label, "--state", "all", "--limit", "200",
                         "--json", "number,title,state,body", capture=True) or "[]")
by_title = {}
for it in sorted(existing, key=lambda x: x["number"]):
    # Prefer an open issue; otherwise the newest closed one with that title.
    cur = by_title.get(it["title"])
    if cur is None or it["state"] == "OPEN" or cur["state"] != "OPEN":
        by_title[it["title"]] = it

label_ready = False
for title, body in sorted(want.items()):
    it = by_title.get(title)
    if it is None:
        if not label_ready and not dry:
            # Create the label once; it may exist already.
            subprocess.run(["gh", "label", "create", label, "--color", "5319e7",
                            "--description", "A kernel waiting for its signed NVIDIA module"],
                           text=True, capture_output=True)
            label_ready = True
        gh("issue", "create", "--title", title, "--label", label, "--body", body)
        print(f"opened: {title}", file=sys.stderr)
        continue
    num = str(it["number"])
    if it["state"] != "OPEN":
        gh("issue", "reopen", num, "--comment", "The kernel check finds this kernel waiting again.")
        print(f"reopened #{num}: {title}", file=sys.stderr)
    if (it.get("body") or "").strip() != body.strip():
        gh("issue", "edit", num, "--body", body)
        print(f"updated #{num}: {title}", file=sys.stderr)
    else:
        print(f"unchanged #{num}: {title}", file=sys.stderr)


def covered_in(k):
    return [r["name"] for r in repos if r.get("status") == "published" and k in r.get("covered", [])]


in_updates = {x["kernel"] for x in data.get("fedora", {}).get("updates", [])}
in_testing = {x["kernel"] for x in data.get("fedora", {}).get("updates-testing", [])}
for title, it in sorted(by_title.items()):
    if it["state"] != "OPEN" or title in want:
        continue
    m = HELD_RE.match(title) or AHEAD_RE.match(title)
    if not m:
        continue
    if not read_all:
        print(f"kept open #{it['number']} (a channel could not be read): {title}", file=sys.stderr)
        continue
    k = m.group(1)
    if k in held:
        why = f"Kernel {k} reached Fedora's updates repository and is tracked in the issue \"{HELD.format(k)}\"."
    elif covered_in(k):
        why = f"The signed NVIDIA module for kernel {k} is published in {', '.join(covered_in(k))}."
    elif k not in in_updates and k not in in_testing:
        why = f"Kernel {k} is no longer in Fedora's updates or updates-testing repositories."
    else:
        why = f"No published channel is waiting for kernel {k} any more."
    gh("issue", "close", str(it["number"]), "--comment", why + " Closed by the scheduled kernel check.")
    print(f"closed #{it['number']}: {title}", file=sys.stderr)
EOF
