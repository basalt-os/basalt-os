#!/usr/bin/env bash
# Which Fedora kernels are waiting for their signed NVIDIA module? The
# kernel modules of the non-free channels are built and signed by the
# project for each Fedora kernel, and kmod-nvidia-open holds a newer kernel
# back on machines with the driver until its module is published
# (docs/nvidia.md, Kernel updates). This check says when a new kernel is
# waiting, so the build, the signing and the publish can be scheduled.
# It needs no key material and no credentials: it reads Fedora's
# repositories and the published channels, verifying the channels'
# repository signatures with the public release key.
#
#   scripts/release/nonfree-kernel-check.sh [--json] [REPO...]
#
# REPO: basalt-nonfree-testing, basalt-nonfree (default: both), under
# OB_PUBLIC_URL (default https://obpkg.org), for FEDORA_RELEASE and ARCH.
# It compares the kernel-core packages of Fedora's fedora, updates and
# updates-testing repositories with the kmod-nvidia-open-<kernel> packages
# of each channel and reports, per channel: the kernels covered, the
# kernels without a module, the kernel kmod-nvidia-open follows and the
# driver version. --json prints the same as one JSON document on stdout
# (docs/nvidia.md, Kernel module alert, describes its fields).
#
# Waiting time: the days since the kernel-core package was built (its
# build time in the repository metadata). A kernel reaches updates some
# days after its build, so this is an upper bound of its time in updates.
#
# Exit status:
#   0  every kernel is covered (a channel that is not published counts as
#      covered: it reports "not published" and is skipped);
#   2  machines are held back now: a kernel of Fedora's updates (or the
#      newest stable kernel, when updates has none) has no module in a
#      published channel, or kmod-nvidia-open there follows an older kernel;
#   3  only a kernel of updates-testing has no module: time to build ahead
#      (build-nonfree.sh modules with NONFREE_TESTING_KERNELS=1);
#   1  the check could not run, or a channel could not be read or verified
#      (an unreachable server, a repository whose signature fails, a
#      missing signature). This wins over 2 and 3; the report still lists
#      what was read.
#
# Where dnf runs: in a Fedora container ($PODMAN, FEDORA_IMAGE), or on this
# host with OB_KERNEL_CHECK_HOST=1 (a Fedora or Basalt OS host). For tests:
# OB_FEDORA_URL replaces Fedora's repositories with
# OB_FEDORA_URL/{fedora,updates,updates-testing}/, and OB_CHECK_NOW (epoch)
# the current time. Every fetch of the preflight gives up after
# OB_FETCH_MAX_TIME seconds (default 60). Under GitHub Actions the results
# also show as annotations and as lines of the job summary.
# scripts/release/nonfree-kernel-issues.sh turns the JSON into GitHub
# issues (.github/workflows/nonfree-kernels.yml);
# scripts/release/nonfree-kernel-watch.sh runs it on a timer outside GitHub.
source "$(dirname "$0")/../lib.sh"

: "${OB_PUBLIC_URL:=https://obpkg.org}"
: "${OB_RELEASE_PUBKEY:=$REPO_ROOT/packages/basalt-release/RPM-GPG-KEY-basalt}"
: "${OB_FEDORA_URL:=}"
: "${OB_KERNEL_CHECK_HOST:=0}"
: "${OB_FETCH_MAX_TIME:=60}"
[[ "$OB_FETCH_MAX_TIME" =~ ^[0-9]{1,4}$ ]] || die "OB_FETCH_MAX_TIME must be a number"
OB_PUBLIC_URL="${OB_PUBLIC_URL%/}"
url_proto='=https'
[[ "$OB_PUBLIC_URL" == http://* ]] && url_proto='=http,https'
json=0
repos=()
for a in "$@"; do
  case "$a" in
    --json) json=1 ;;
    basalt-nonfree | basalt-nonfree-testing) repos+=("$a") ;;
    -h | --help) sed -n '2,47p' "$0"; exit 0 ;;
    *) die "unknown argument $a (see --help)" ;;
  esac
done
[[ ${#repos[@]} -gt 0 ]] || repos=(basalt-nonfree-testing basalt-nonfree)
[[ -s "$OB_RELEASE_PUBKEY" ]] || die "no release key at $OB_RELEASE_PUBKEY"
for c in curl python3; do command -v "$c" >/dev/null || die "$c not installed"; done
now="${OB_CHECK_NOW:-$(date +%s)}"
[[ "$now" =~ ^[0-9]+$ ]] || die "OB_CHECK_NOW must be an epoch time"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
facts="$work/facts"
: >"$facts"

# Preflight: a channel whose repomd.xml answers 404 is not published.
# Anything else that is not 200 is an error; dnf then reads the published
# ones with their signatures checked.
published=()
for r in "${repos[@]}"; do
  code="$(curl -sS -o /dev/null -w '%{http_code}' --proto "$url_proto" --max-time "$OB_FETCH_MAX_TIME" \
    "$OB_PUBLIC_URL/$r/$FEDORA_RELEASE/$ARCH/repodata/repomd.xml" 2>/dev/null || true)"
  case "$code" in
    200) published+=("$r") ;;
    404) echo "absent $r" >>"$facts" ;;
    000 | "") echo "error $r the server did not answer" >>"$facts" ;;
    *) echo "error $r HTTP status $code for repodata/repomd.xml" >>"$facts" ;;
  esac
done

# The collector: Fedora's kernels, then each published channel's modules
# and the kernel kmod-nvidia-open follows (from its release, see
# packages/nvidia/kmod-nvidia-open.spec). Lines: "kernel SOURCE K BUILDTIME",
# "module REPO K DRIVER", "follows REPO RELEASE DRIVER", "error REPO TEXT",
# "error fedora TEXT", "unreadable updates-testing TEXT".
# shellcheck disable=SC2016  # expanded by the shell that runs it
collect='
  set -u
  dnfq() { dnf -y --setopt=cachedir="$CACHE" "$@" 2>&1; }
  fedora_opts() {
    if [[ -n "$FEDORA_URL" ]]; then
      echo "--setopt=reposdir=/nonexistent --repofrompath=fed-$1,$FEDORA_URL/$1/ --repo=fed-$1 --setopt=fed-$1.gpgcheck=0"
    else
      echo "--disablerepo=* --enablerepo=$1"
    fi
  }
  for src in fedora updates updates-testing; do
    # shellcheck disable=SC2046
    if res="$(dnfq repoquery $(fedora_opts "$src") --arch "$ARCH" --qf "BASALT-K %{version}-%{release}.%{arch} %{buildtime}\n" kernel-core)"; then
      sed -n "s/^BASALT-K /kernel $src /p" <<<"$res"
    elif [[ "$src" == updates-testing ]]; then
      echo "unreadable updates-testing $(grep -m1 -E "Curl error|Status code|Failed|rror" <<<"$res" | tr -s "[:space:]" " " || echo "dnf failed")"
    else
      echo "error fedora cannot read the $src repository: $(grep -m1 -E "Curl error|Status code|Failed|rror" <<<"$res" | tr -s "[:space:]" " " || echo "dnf failed")"
      exit 0
    fi
  done
  for r in $REPOS; do
    res="$(dnfq repoquery --setopt=reposdir=/nonexistent --repofrompath="$r,$URL/$r/$REL/$ARCH/" --repo="$r" \
      --setopt="$r.gpgcheck=1" --setopt="$r.repo_gpgcheck=1" --setopt="$r.gpgkey=file://$KEY" \
      --setopt="$r.skip_if_unavailable=0" --setopt="$r.metadata_expire=0" \
      --qf "BASALT-PKG %{name}|%{version}|%{release}\n" "kmod-nvidia-open" "kmod-nvidia-open-*")" || {
      echo "error $r $(grep -m1 -iE "signature|gpg|key|Curl error|Status code|Failed" <<<"$res" | tr -s "[:space:]" " " || echo "dnf failed")"
      continue
    }
    echo "read $r"
    while IFS="|" read -r name ver rel; do
      [[ "$name" == "BASALT-PKG "* ]] || continue
      name="${name#BASALT-PKG }"
      case "$name" in
        kmod-nvidia-open) echo "follows $r $rel $ver" ;;
        kmod-nvidia-open-*) echo "module $r ${name#kmod-nvidia-open-} $ver" ;;
      esac
    done <<<"$res"
  done
'
if [[ "$OB_KERNEL_CHECK_HOST" == 1 ]]; then
  command -v dnf >/dev/null || die "dnf not installed (OB_KERNEL_CHECK_HOST=1 needs a Fedora or Basalt OS host)"
  mkdir "$work/cache"
  URL="$OB_PUBLIC_URL" REL="$FEDORA_RELEASE" ARCH="$ARCH" REPOS="${published[*]}" FEDORA_URL="$OB_FEDORA_URL" \
    KEY="$OB_RELEASE_PUBKEY" CACHE="$work/cache" bash -c "$collect" >>"$facts" || die "the check could not run"
else
  in_fedora -v "$OB_RELEASE_PUBKEY:/release-key.asc:ro" -e URL="$OB_PUBLIC_URL" -e REL="$FEDORA_RELEASE" -e ARCH="$ARCH" \
    -e REPOS="${published[*]}" -e FEDORA_URL="$OB_FEDORA_URL" -e KEY=/release-key.asc -e CACHE=/var/cache/libdnf5 \
    "$FEDORA_IMAGE" bash -c "$collect" >>"$facts" || die "the check could not run (container)"
fi

# The analysis and the report.
rc=0
python3 -I - "$facts" "$json" "$now" "$FEDORA_RELEASE" "$ARCH" "$OB_PUBLIC_URL" "${repos[*]}" \
  "${GITHUB_ACTIONS:-}" "${GITHUB_STEP_SUMMARY:-}" <<'EOF' || rc=$?
import json, re, sys, time

facts, as_json, now, rel, arch, url, repos, gha, summary = sys.argv[1:10]
now = int(now)
repos = repos.split()

def vkey(s):
    # rpm-like version ordering, enough for Fedora kernel releases.
    return [(0, int(p), "") if p.isdigit() else (1, 0, p) for p in re.findall(r"\d+|[A-Za-z]+", s)]

kernels = {"fedora": {}, "updates": {}, "updates-testing": {}}
mods, follows, state, errors, notes = {}, {}, {}, {}, []
fedora_error = None
for line in open(facts):
    f = line.rstrip("\n").split(" ", 3)
    if not f or not f[0]:
        continue
    kind = f[0]
    if kind == "kernel" and len(f) >= 4:
        kernels[f[1]][f[2]] = int(f[3]) if f[3].isdigit() else None
    elif kind == "module" and len(f) >= 4:
        mods.setdefault(f[1], {})[f[2]] = f[3]
    elif kind == "follows" and len(f) >= 4:
        follows.setdefault(f[1], []).append((f[2], f[3]))
    elif kind == "absent":
        state[f[1]] = "not-published"
    elif kind == "read":
        state[f[1]] = "published"
    elif kind == "error" and f[1] == "fedora":
        fedora_error = " ".join(f[2:])
    elif kind == "error":
        state[f[1]] = "error"
        errors[f[1]] = " ".join(f[2:]) or "unknown error"
    elif kind == "unreadable":
        notes.append("updates-testing could not be read: " + " ".join(f[2:]))

def kinfo(k, source):
    bt = kernels[source].get(k)
    return {
        "kernel": k,
        "source": source,
        "built": time.strftime("%Y-%m-%d", time.gmtime(bt)) if bt else None,
        "days_since_build": (now - bt) // 86400 if bt else None,
    }

stable = sorted(set(kernels["fedora"]) | set(kernels["updates"]), key=vkey)
newest = stable[-1] if stable else None
testing = sorted((k for k in kernels["updates-testing"] if newest is None or vkey(k) > vkey(newest)), key=vkey)

def source_of(k):
    for s in ("updates", "fedora", "updates-testing"):
        if k in kernels[s]:
            return s

def follower_kernel(release):
    m = re.match(r"^(.*)\.([0-9]+)\.[0-9]+\.(fc[0-9]+)$", release)
    return f"{m.group(1)}-{m.group(2)}.{m.group(3)}.{arch}" if m else None

out = {
    "fedora_release": rel,
    "arch": arch,
    "public_url": url,
    "checked_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now)),
    "time_source": "kernel-core build time from the repository metadata",
    "fedora": {s: [kinfo(k, s) for k in sorted(kernels[s], key=vkey)] for s in kernels},
    "newest_stable": newest,
    "newest_testing": testing[-1] if testing else None,
    "notes": notes,
    "repositories": [],
}
worst = "ok"
order = {"ok": 0, "ahead": 1, "held": 2, "error": 3}
codes = {"ok": 0, "ahead": 3, "held": 2, "error": 1}
if fedora_error or newest is None:
    out["error"] = fedora_error or f"no Fedora {rel} kernel found"
    worst = "error"
else:
    for r in repos:
        st = state.get(r, "error")
        e = {"name": r, "status": st, "error": None, "driver_versions": [], "follows": None,
             "follower_behind": False, "covered": [], "missing": [], "other_modules": [], "result": st}
        if st == "not-published":
            e["result"] = "not-published"
        elif st == "error":
            e["error"] = errors.get(r, "the channel was not read")
            e["result"] = "error"
        else:
            m = mods.get(r, {})
            fl = sorted(follows.get(r, []), key=lambda x: vkey(x[0]))
            e["follows"] = follower_kernel(fl[-1][0]) if fl else None
            e["driver_versions"] = sorted(set(m.values()) | {v for _, v in fl}, key=vkey)
            result = "ok"
            for k in stable + testing:
                s = source_of(k)
                if k in m:
                    e["covered"].append(k)
                    continue
                i = kinfo(k, s)
                # Held: machines with the driver do not get this kernel now.
                i["held"] = s == "updates" or k == newest
                i["superseded"] = not i["held"] and s != "updates-testing"
                e["missing"].append(i)
                if i["held"]:
                    result = "held"
                elif s == "updates-testing" and result == "ok":
                    result = "ahead"
            e["other_modules"] = sorted((k for k in m if k not in e["covered"]), key=vkey)
            if newest in m and e["follows"] != newest:
                e["follower_behind"] = True
                result = "held"
            e["result"] = result
        out["repositories"].append(e)
        if order.get(e["result"], 0) > order[worst]:
            worst = e["result"]
out["result"] = worst
out["exit_code"] = codes[worst]

def annotate(level, text):
    print(f"{level}: {text}", file=sys.stderr)
    if gha:
        print(f"::{level} title=NVIDIA kernel modules::{text}", file=sys.stderr if as_json == "1" else sys.stdout)
        if summary:
            with open(summary, "a") as s:
                s.write(f"- {level}: {text}\n")

lines = []
if "error" in out:
    annotate("error", "cannot read Fedora's kernels: " + out["error"])
else:
    lines.append(f"Fedora {rel} {arch}, checked {out['checked_at']}")
    for s in ("fedora", "updates", "updates-testing"):
        ks = ", ".join(f"{k['kernel']} (built {k['built']})" for k in out["fedora"][s]) or "none"
        lines.append(f"  {s}: {ks}")
    lines.extend("  note: " + n for n in notes)
    lines.append("  waiting days count from the kernel-core build time (repository metadata)")
    for e in out["repositories"]:
        r = e["name"]
        if e["result"] == "not-published":
            lines.append(f"{r}: not published")
            continue
        if e["result"] == "error":
            lines.append(f"{r}: could not be read: {e['error']}")
            annotate("error", f"{r}: the channel could not be read or verified ({e['error']})")
            continue
        lines.append(f"{r}: driver {', '.join(e['driver_versions']) or 'none'}; kmod-nvidia-open follows {e['follows'] or 'nothing'}")
        lines.append(f"  covered: {', '.join(e['covered']) or 'none'}")
        if e["other_modules"]:
            lines.append(f"  also published, for kernels no longer in Fedora's repositories: {', '.join(e['other_modules'])}")
        for i in e["missing"]:
            tag = "held, machines with the driver wait for it" if i["held"] else (
                "updates-testing, build ahead" if i["source"] == "updates-testing" else "older, not offered")
            lines.append(f"  missing: {i['kernel']} ({i['source']}, built {i['built']}, {i['days_since_build']} days ago; {tag})")
            if i["held"]:
                annotate("error", f"{r}: kernel {i['kernel']} of Fedora's {i['source']} has no NVIDIA module, built {i['days_since_build']} days ago: build, sign and publish it (docs/nvidia.md, Kernel module alert)")
            elif i["source"] == "updates-testing":
                annotate("warning", f"{r}: kernel {i['kernel']} of updates-testing has no NVIDIA module yet: build it ahead of time (NONFREE_TESTING_KERNELS=1)")
        if e["follower_behind"]:
            lines.append(f"  kmod-nvidia-open follows {e['follows'] or 'nothing'}, not {newest}: publish a new follower (build-nonfree.sh follower)")
            annotate("error", f"{r}: kmod-nvidia-open follows {e['follows'] or 'nothing'}, not {newest}: machines with the driver hold that kernel (build-nonfree.sh follower)")
    lines.append(f"result: {worst}")

if as_json == "1":
    for l in lines:
        print(l, file=sys.stderr)
    json.dump(out, sys.stdout, indent=2)
    print()
else:
    print("\n".join(lines))
sys.exit(out["exit_code"])
EOF
exit "$rc"
