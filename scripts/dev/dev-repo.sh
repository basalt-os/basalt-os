#!/usr/bin/env bash
# basalt-dev: a development package channel for a developer's own machines.
# Unreleased builds of Basalt OS components, signed with a development key
# that is never the release key, consumed as a local directory repository
# that the developer's machine fills with an rsync pull over ssh. See
# docs/dev-repo.md for what it is for and its trust model.
#
# On the build host (podman, rpm, gpg, git; BASALT_DEV_HOME, default ~/basalt-dev):
#   dev-repo.sh key                          create the development key once, print its fingerprint
#   dev-repo.sh build COMPONENT --ref REF [--src DIR|URL] [--base VERSION] [--no-published-check] [--wait[=SECONDS]]
#                                            build COMPONENT at REF of its source repository (a
#                                            branch, tag or commit; or a path to a local clone,
#                                            built at its HEAD), sign the RPMs, refresh and sign
#                                            the repository metadata. COMPONENT: basalt-shell or
#                                            cotty (their own repositories), or a package of the
#                                            basalt-os tree itself (packages/NAME/NAME.spec, such
#                                            as basalt-assistant or basalt-gate)
#   dev-repo.sh build --changed --ref REF [--since REF] [--src DIR|URL] [--no-published-check] [--wait[=SECONDS]]
#                                            build every basalt-os package whose directory REF
#                                            changes since it left --since (default main)
#   dev-repo.sh list                         packages in the repository and the builds behind them
#   dev-repo.sh prune [--keep N] [--wait[=SECONDS]]
#                                            keep the N newest builds of each package (default 3)
#   dev-repo.sh verify                       check package and metadata signatures
#
# build and prune take a lock on BASALT_DEV_HOME: a second run fails at once
# while another holds it, or with --wait waits for it (without a limit, or
# up to SECONDS).
#
# On the developer's machine (rsync, ssh, gpg; BASALT_DEV_DIR, default /srv/basalt-dev):
#   dev-repo.sh setup --host HOST --fingerprint FPR [--remote-dir DIR] [--apply]
#                                            print (with --apply: run, through sudo) the one time
#                                            root steps: the directory, the key, the .repo file
#   dev-repo.sh pull [--host HOST] [--remote-dir DIR] [--from PATH]
#                                            copy the repository from the build host (as yourself)
#   dev-repo.sh status                       repository file, key, local tree, installed dev builds
#   dev-repo.sh disable [--apply]            turn the repository off and return the dev builds
#                                            to the released versions (dnf distro-sync); the
#                                            key leaves rpm's keyring if an older setup put it there
#   dev-repo.sh enable [--apply]             turn it on again
#   dev-repo.sh remove [--apply]             disable, then remove the repository file, the key,
#                                            dnf's copy of the repository and the local tree
#
# Environment: BASALT_DEV_HOST (the build host, as ssh reaches it),
# BASALT_DEV_REMOTE_DIR (the repository on it, relative to the remote home
# or absolute; default basalt-dev/repo), BASALT_DEV_HOME, BASALT_DEV_DIR.
#
# Versions: a dev build of a component is <released version>^dev<UTC build
# time>.g<commit>, where the released version is the one the pinned commit
# in packages/<component>/source.conf produces (what basalt-testing ships);
# for a package of the basalt-os tree, the newest Version obpkg.org publishes.
# rpm sorts it above the released version and below any later release, so
# a dev build upgrades over the installed package and the next release
# upgrades over the dev build. A package of the basalt-os tree that wraps a
# pinned upstream release (its build.sh pins the spec's Version with the
# archive's SHA-256: scenefx, swayfx, basalt-voice-piper) keeps its Version
# and is marked in the Release instead: <release>.0.dev<UTC build
# time>.g<commit>%{?dist}, above the same Version-Release (Fedora's or
# ours) and below the next Release or Version. The build refuses a version
# that does not sort above what https://obpkg.org publishes (and, for a
# build marked in its Release, Fedora's repositories) unless
# --no-published-check.
ENV_FILE=/dev/null
export ENV_FILE
source "$(dirname "${BASH_SOURCE[0]}")/../lib.sh"

: "${BASALT_DEV_HOME:=$HOME/basalt-dev}"
: "${BASALT_DEV_DIR:=/srv/basalt-dev}"
: "${BASALT_DEV_HOST:=}"
: "${BASALT_DEV_REMOTE_DIR:=basalt-dev/repo}"
DEV_KEY_NAME=RPM-GPG-KEY-basalt-dev
DEV_REPO_ID=basalt-dev
GNUPG_DEV="$BASALT_DEV_HOME/gpg"
DEV_REPO="$BASALT_DEV_HOME/repo"
SYS_KEY="/etc/pki/rpm-gpg/$DEV_KEY_NAME"
SYS_REPO="/etc/yum.repos.d/$DEV_REPO_ID.repo"
# The OpenBasalt release key and its packages signing subkey: never usable here.
# The basalt-os repository, source of the in-tree packages (build --src overrides it).
BASALT_OS_URL=https://github.com/basalt-os/basalt-os.git
RELEASE_FPRS="3601734842BD4E482D19DE4AE4EED5ECA395B302 302461D26520E077D07FFCA9AA27C62C36CCFC4B"

usage() { sed -n '2,62p' "$0" | sed 's/^# \{0,1\}//'; exit 2; }

# The marks of a dev build. In the Version: <base>^dev<UTC>.g<commit>; in
# the Release (a package that keeps its upstream Version):
# <release>.0.dev<UTC>.g<commit>, then %{?dist}. The numeric 0 segment
# matters: rpm sorts a number above letters, so 2.0.dev<time> sorts above
# 2.fc44 (the same Release), where 2.dev<time> would sort below it ("dev" <
# "fc").
DEV_MARK_RE='(\^dev[0-9]+|\.0\.dev[0-9]{14}\.g[0-9a-f]{12})'
dev_version() { printf '%s^dev%s.g%s' "$1" "$2" "${3:0:12}"; }
dev_release() { printf '%s.0.dev%s.g%s' "$1" "$2" "${3:0:12}"; }

# fpr_of FILE: the fingerprint of the single public key in FILE.
fpr_of() {
  local n
  n="$(gpg --batch --show-keys --with-colons "$1" 2>/dev/null | grep -c '^pub:' || true)"
  [[ "$n" == 1 ]] || die "$1 must hold exactly one public key (found $n)"
  gpg --batch --show-keys --with-colons "$1" 2>/dev/null | awk -F: '$1 == "fpr" { print $10; exit }'
}

not_release_key() {
  local f
  for f in $RELEASE_FPRS; do
    [[ "${1^^}" != "$f" ]] || die "the key $1 is the OpenBasalt release key: basalt-dev never uses it"
  done
}

# lock_home: one build or prune at a time per BASALT_DEV_HOME. WAIT (from
# --wait[=SECONDS]): 0 fails at once (the default), -1 waits without a
# limit, N waits up to N seconds. The lock is released when the run exits.
WAIT=0
lock_home() {
  local l="$BASALT_DEV_HOME/.lock"
  mkdir -p "$BASALT_DEV_HOME"
  exec 9>"$l"
  flock -n 9 && return 0
  case "$WAIT" in
    0) die "another dev-repo.sh run holds $l (--wait[=SECONDS] waits for it)" ;;
    -1)
      log "another dev-repo.sh run holds $l: waiting for it"
      flock 9 || die "cannot take $l" ;;
    *)
      log "another dev-repo.sh run holds $l: waiting up to ${WAIT}s"
      flock -w "$WAIT" 9 || die "another dev-repo.sh run still holds $l after ${WAIT}s" ;;
  esac
  log "took $l"
}

# parse_wait ARG: set WAIT from --wait or --wait=SECONDS.
parse_wait() {
  case "$1" in
    --wait) WAIT=-1 ;;
    --wait=*)
      WAIT="${1#--wait=}"
      [[ "$WAIT" =~ ^[1-9][0-9]*$ ]] || die "--wait=SECONDS takes a positive number of seconds" ;;
  esac
}

# Environment for the package and repository scripts: no site .env, every
# build file and temporary directory under BASALT_DEV_HOME.
dev_env() {
  env ENV_FILE=/dev/null BUILD_DIR="$BASALT_DEV_HOME/build" TMPDIR="$BASALT_DEV_HOME/tmp" \
    REPO_DIR="$DEV_REPO" GNUPGHOME_LAB="$GNUPG_DEV" REPO_KEY_NAME="$DEV_KEY_NAME" "$@"
}

# --- build host ------------------------------------------------------------------------

cmd_key() {
  umask 077
  install -d -m 0700 "$GNUPG_DEV"
  if [[ ! -s "$GNUPG_DEV/keyid" ]]; then
    log "creating the development signing key in $GNUPG_DEV"
    openssl rand -hex 32 >"$GNUPG_DEV/passphrase"
    GNUPGHOME="$GNUPG_DEV" gpg --batch --quiet --pinentry-mode loopback \
      --passphrase-file "$GNUPG_DEV/passphrase" \
      --quick-generate-key "Basalt OS development builds (basalt-dev key, not for release) <dev@basalt-os.invalid>" \
      rsa4096 sign 2y
    GNUPGHOME="$GNUPG_DEV" gpg --batch --with-colons --list-secret-keys |
      awk -F: '$1 == "fpr" && !f {f = $10} END {print f}' >"$GNUPG_DEV/keyid"
    GNUPGHOME="$GNUPG_DEV" gpgconf --kill gpg-agent || true
  fi
  local fpr
  fpr="$(cat "$GNUPG_DEV/keyid")"
  not_release_key "$fpr"
  mkdir -p "$DEV_REPO"
  GNUPGHOME="$GNUPG_DEV" gpg --batch --armor --export "$fpr" >"$DEV_REPO/$DEV_KEY_NAME"
  chmod 0644 "$DEV_REPO/$DEV_KEY_NAME"
  [[ "$(fpr_of "$DEV_REPO/$DEV_KEY_NAME")" == "$fpr" ]] || die "exported key does not match $GNUPG_DEV/keyid"
  printf 'development key: %s\npublic key:      %s\n' "$fpr" "$DEV_REPO/$DEV_KEY_NAME"
  find "$GNUPG_DEV" -maxdepth 1 -printf '%m %p\n' | sort >&2
}

# component_conf NAME: set URL, PIN and PKG (the package compared with the
# published repositories) from packages/NAME/source.conf.
component_conf() {
  case "$1" in
    basalt-shell)
      # shellcheck source=/dev/null
      source "$REPO_ROOT/packages/basalt-shell/source.conf"
      URL="$BASALT_SHELL_REPO_URL" PIN="$BASALT_SHELL_COMMIT" PKG=basalt-shell ;;
    cotty)
      # shellcheck source=/dev/null
      source "$REPO_ROOT/packages/cotty/source.conf"
      URL="$COTTY_REPO_URL" PIN="$COTTY_COMMIT" PKG=cotty ;;
    *) die "unknown component ${1:-(none)}: basalt-shell or cotty" ;;
  esac
  [[ "$PIN" =~ ^[0-9a-f]{40}$ ]] || die "$1: the pinned commit is not a full commit id"
}

# fetch_commit GITDIR SOURCE REF NAME: fetch REF from SOURCE, keep it as
# refs/dev/NAME (so a later fetch from GITDIR can ask for it), print its id.
# Full history, not shallow: the package build fetches the commit from
# GITDIR again, and git refuses to fetch from a shallow repository. GITDIR
# is a cache kept between builds, so later fetches are small.
fetch_commit() {
  local gitd="$1" src="$2" ref="$3" name="$4"
  GIT_TERMINAL_PROMPT=0 git -C "$gitd" fetch -q "$src" "$ref" ||
    die "cannot fetch $ref from $src"
  git -C "$gitd" update-ref "refs/dev/$name" FETCH_HEAD
  git -C "$gitd" rev-parse "refs/dev/$name"
}

# published_check PKG EVR [fedora]: refuse EVR unless it sorts above the
# newest PKG in the published basalt and basalt-testing repositories (read
# with the release public key, as an installed system reads them). With
# fedora, Fedora's own repositories (fedora, updates) count too: a build
# marked in its Release wraps a package Fedora may ship (scenefx), and must
# replace it.
published_check() {
  local pkg="$1" evr="$2" repos="--enablerepo=basalt --enablerepo=basalt-testing" what="basalt, basalt-testing" hint="use --base"
  if [[ "${3:-}" == fedora ]]; then
    repos+=" --enablerepo=fedora --enablerepo=updates" what+=", Fedora" hint="raise the spec's Release"
  fi
  log "comparing $pkg $evr with https://obpkg.org ($what)"
  in_fedora -v "$REPO_ROOT/packages/basalt-release/RPM-GPG-KEY-basalt:/key.asc:ro" -e PKG="$pkg" -e EVR="$evr" \
    -e REPOS="$repos" -e HINT="$hint" "$FEDORA_IMAGE" bash -euc '
    dnf -q -y install rpmdevtools >/dev/null 2>&1 || { echo "dnf install failed" >&2; exit 1; }
    for r in basalt basalt-testing; do
      printf "[%s]\nname=%s\nbaseurl=https://obpkg.org/%s/\$releasever/\$basearch/\ngpgcheck=1\nrepo_gpgcheck=1\ngpgkey=file:///key.asc\n" \
        "$r" "$r" "$r" >"/etc/yum.repos.d/$r.repo"
    done
    # -y imports the key for the metadata check; a failed query fails the build.
    # shellcheck disable=SC2086  # REPOS is a list of options
    pub=$(dnf -y -q repoquery --disablerepo="*" $REPOS \
      --latest-limit=1 --qf "%{evr}\n" "$PKG" 2>/tmp/dnf.err) || { cat /tmp/dnf.err >&2; exit 1; }
    if [ -z "$pub" ]; then echo "$PKG: not published, nothing to compare"; exit 0; fi
    # One line per repository that has it: the dev build must be newer than each.
    for p in $(printf "%s\n" $pub | sort -u); do
      rc=0; rpmdev-vercmp "$EVR" "$p" >/dev/null || rc=$?
      echo "$PKG: published $p, dev build $EVR"
      [ "$rc" = 11 ] || { echo "the dev build does not sort above the published $p ($HINT)" >&2; exit 1; }
    done'
}

# published_latest PKG: the newest EVR of PKG in the published basalt and
# basalt-testing repositories (empty when neither has it), read as
# published_check reads them.
published_latest() {
  in_fedora -v "$REPO_ROOT/packages/basalt-release/RPM-GPG-KEY-basalt:/key.asc:ro" -e PKG="$1" \
    "$FEDORA_IMAGE" bash -euc '
    dnf -q -y install rpmdevtools >/dev/null 2>&1 || { echo "dnf install failed" >&2; exit 1; }
    for r in basalt basalt-testing; do
      printf "[%s]\nname=%s\nbaseurl=https://obpkg.org/%s/\$releasever/\$basearch/\ngpgcheck=1\nrepo_gpgcheck=1\ngpgkey=file:///key.asc\n" \
        "$r" "$r" "$r" >"/etc/yum.repos.d/$r.repo"
    done
    pub=$(dnf -y -q repoquery --disablerepo="*" --enablerepo=basalt --enablerepo=basalt-testing \
      --latest-limit=1 --qf "%{evr}\n" "$PKG" 2>/tmp/dnf.err) || { cat /tmp/dnf.err >&2; exit 1; }
    best=""
    for p in $pub; do
      rc=0; [ -z "$best" ] || rpmdev-vercmp "$p" "$best" >/dev/null || rc=$?
      if [ -z "$best" ] || [ "$rc" = 11 ]; then best="$p"; fi
    done
    printf "%s\n" "$best"'
}

cmd_build() {
  local comp="" ref="" src="" base="" since="" changed=0 check=1 names n
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --ref) ref="${2:?--ref REF}"; shift 2 ;;
      --src) src="${2:?--src DIR|URL}"; shift 2 ;;
      --base) base="${2:?--base VERSION}"; shift 2 ;;
      --since) since="${2:?--since REF}"; shift 2 ;;
      --changed) changed=1; shift ;;
      --no-published-check) check=0; shift ;;
      --wait | --wait=*) parse_wait "$1"; shift ;;
      -*) die "unknown option $1" ;;
      *) [[ -z "$comp" ]] || die "one component per build (or --changed)"; comp="$1"; shift ;;
    esac
  done
  if [[ $changed == 1 ]]; then
    [[ -z "$comp" ]] || die "--changed builds the changed packages of basalt-os: name no component"
    [[ -z "$base" ]] || die "--base applies to one component, not to --changed"
  else
    [[ -n "$comp" ]] || usage
    [[ -z "$since" ]] || die "--since goes with --changed"
  fi
  [[ -n "$ref" ]] || die "--ref REF is required (a branch, tag or commit, or a path to a local clone)"
  if [[ -z "$src" && -d "$ref" ]]; then src="$ref" ref=HEAD; fi
  [[ -z "$src" || ! -d "$src" ]] || src="$(cd "$src" && pwd)"
  command -v rpm >/dev/null || die "rpm is needed on the build host"
  [[ -s "$GNUPG_DEV/keyid" ]] || die "no development key in $GNUPG_DEV (dev-repo.sh key)"
  not_release_key "$(cat "$GNUPG_DEV/keyid")"
  lock_home
  mkdir -p "$BASALT_DEV_HOME"/{git,logs,tmp,build}

  case "$comp" in
    basalt-shell | cotty) build_external; return ;;
  esac

  # The basalt-os repository itself: one package directory, or every one
  # that --changed finds.
  local gitd="$BASALT_DEV_HOME/git/basalt-os" sha tree
  src="${src:-$BASALT_OS_URL}"
  [[ -d "$gitd/.git" ]] || git -C "$BASALT_DEV_HOME/git" init -q basalt-os
  sha="$(fetch_commit "$gitd" "$src" "$ref" build)"
  tree="$BASALT_DEV_HOME/tmp/tree-${sha:0:12}-$$"
  rm -rf "$tree"
  # shellcheck disable=SC2064  # the path is fixed now; the variable is local
  trap "rm -rf '$tree'" EXIT
  # A working tree that borrows the cache's objects (no copy, no refs).
  git init -q "$tree"
  printf '%s\n' "$gitd/.git/objects" >"$tree/.git/objects/info/alternates"
  git -C "$tree" -c advice.detachedHead=false checkout -q --detach "$sha"
  if [[ $changed == 1 ]]; then
    local since_sha mb
    since="${since:-main}"
    since_sha="$(fetch_commit "$gitd" "$src" "$since" since)"
    mb="$(git -C "$gitd" merge-base "$since_sha" "$sha")" || die "$ref and $since have no common history"
    log "packages of basalt-os that $ref (${sha:0:12}) changes since it left $since (${mb:0:12})"
    names=()
    for n in $(inrepo_dirs "$tree"); do
      git -C "$gitd" diff --quiet "$mb" "$sha" -- "packages/$n" && continue
      if [[ -n "$(inrepo_refusal "$tree" "$n")" ]]; then
        log "  $n: changed, skipped: $(inrepo_refusal "$tree" "$n")"
        continue
      fi
      log "  $n: changed"
      names+=("$n")
    done
    [[ ${#names[@]} -gt 0 ]] || { log "no buildable package changed"; return 0; }
  else
    names=("$comp")
  fi
  for n in "${names[@]}"; do
    build_inrepo "$n"
  done
}

# build_external: basalt-shell or cotty, from the repository pinned in its
# source.conf (cmd_build's variables).
build_external() {
  local gitd sha released ts dev log out
  component_conf "$comp"
  src="${src:-$URL}"
  gitd="$BASALT_DEV_HOME/git/$comp"
  [[ -d "$gitd/.git" ]] || git -C "$BASALT_DEV_HOME/git" init -q "$comp"

  sha="$(fetch_commit "$gitd" "$src" "$ref" build)"
  # The released version: what the pinned commit builds into.
  fetch_commit "$gitd" "$URL" "$PIN" pin >/dev/null
  case "$comp" in
    basalt-shell) released="$(git -C "$gitd" show "$PIN:VERSION" | tr -d '[:space:]')" ;;
    cotty)
      released="$COTTY_VERSION_BASE~git$(TZ=UTC date -u -d "@$(git -C "$gitd" show -s --format=%ct "$PIN")" +%Y%m%d%H%M%S).${PIN:0:12}" ;;
  esac
  base="${base:-$released}"
  [[ "$base" =~ ^[0-9][0-9A-Za-z.+~]*$ ]] || die "bad base version: $base"
  ts="$(date -u +%Y%m%d%H%M%S)"
  dev="$(dev_version "$base" "$ts" "$sha")"
  log "$comp at $ref ($sha) from $src"
  log "released version $released (pin ${PIN:0:12}); dev version $dev"
  if [[ $check == 1 ]]; then
    published_check "$PKG" "$dev-1.fc$FEDORA_RELEASE" || die "published version check failed"
  fi

  log="$BASALT_DEV_HOME/logs/build-$comp-$ts.log"
  out="$BASALT_DEV_HOME/tmp/out-$comp-$ts"
  rm -rf "$out"
  log "building (log: $log)"
  case "$comp" in
    basalt-shell)
      dev_env BASALT_SHELL_SRC="$gitd" BASALT_SHELL_COMMIT="$sha" BASALT_SHELL_VERSION_OVERRIDE="$dev" \
        "$REPO_ROOT/packages/basalt-shell/build.sh" "$out" >"$log" 2>&1 ;;
    cotty)
      dev_env COTTY_SRC="$gitd" COTTY_COMMIT_OVERRIDE="$sha" COTTY_VERSION_OVERRIDE="$dev" \
        "$REPO_ROOT/packages/cotty/build.sh" "$out" >"$log" 2>&1 ;;
  esac || { tail -40 "$log" >&2; die "$comp build failed (log: $log)"; }
  publish_build "$out" "$comp" "$dev" "" "$dev" "$sha" "$(git -C "$REPO_ROOT" rev-parse --short=12 HEAD 2>/dev/null || echo unknown)"
}

# publish_build DIR COMPONENT VERSION RELEASE RECORD COMMIT OSREV: check
# that every RPM in DIR carries VERSION (and, when RELEASE is set, that
# Release followed by the dist tag or nothing), sign them into the
# repository, refresh and verify the metadata, record the build as RECORD
# (cmd_build's ref, src, ts and log).
publish_build() {
  local out="$1" comp="$2" dev="$3" devrel="$4" record="$5" sha="$6" osrev="$7" f nevr v r
  shopt -s nullglob
  local rpms=("$out"/*.rpm)
  shopt -u nullglob
  [[ ${#rpms[@]} -gt 0 ]] || die "the build produced no RPMs (log: $log)"
  for f in "${rpms[@]}"; do
    v="$(rpm -qp --nosignature --qf '%{VERSION}' "$f" 2>/dev/null)"
    r="$(rpm -qp --nosignature --qf '%{RELEASE}' "$f" 2>/dev/null)"
    [[ "$v" == "$dev" ]] || die "$(basename "$f") does not carry the version $dev"
    [[ -z "$devrel" || "$r" == "$devrel" || "$r" == "$devrel".* ]] ||
      die "$(basename "$f") does not carry the dev release $devrel (it has $r)"
    [[ "$v-$r" =~ $DEV_MARK_RE ]] || die "$(basename "$f") carries no dev mark"
  done
  dev_env "$REPO_ROOT/scripts/repo.sh" publish "${rpms[@]}" >>"$log" 2>&1 ||
    { tail -20 "$log" >&2; die "signing or indexing failed (log: $log)"; }
  dev_env "$REPO_ROOT/scripts/repo.sh" verify >>"$log" 2>&1 ||
    { tail -20 "$log" >&2; die "verification failed (log: $log)"; }
  printf '%s\t%s\t%s\t%s\t%s\t%s\tbasalt-os %s\n' "$ts" "$comp" "$record" "$sha" "$ref" "$src" "$osrev" >>"$BASALT_DEV_HOME/builds.tsv"
  for f in "${rpms[@]}"; do
    nevr="$(rpm -qp --nosignature --qf '%{NAME}-%{VERSION}-%{RELEASE}.%|SOURCERPM?{%{ARCH}}:{src}|' "$f" 2>/dev/null)"
    printf '  %s\n' "$nevr"
  done
  rm -rf "$out"
  log "$comp $record is in $DEV_REPO (signed with $(cat "$GNUPG_DEV/keyid"))"
}

# --- packages built from the basalt-os tree itself ----------------------------------

# inrepo_dirs TREE: the package directories of TREE that hold a spec of
# the same name (packages/NAME/NAME.spec), the candidates for a dev build.
inrepo_dirs() {
  local d
  for d in "$1"/packages/*/; do
    d="$(basename "$d")"
    if [[ -f "$1/packages/$d/$d.spec" ]]; then printf '%s\n' "$d"; fi
  done
}

# inrepo_components TREE: every component a build accepts, on one line.
inrepo_components() {
  local c
  { printf '%s\n' basalt-shell cotty
    for c in $(inrepo_dirs "$1"); do
      if [[ -z "$(inrepo_refusal "$1" "$c")" ]]; then printf '%s\n' "$c"; fi
    done; } | sort -u | paste -sd' '
}

# Why the kernel module set is not a dev component, for every name of it.
KMOD_REFUSAL='kernel modules (kmod-*) and the NVIDIA driver set of packages/nvidia (basalt-nvidia and the rest) are refused: under Secure Boot the kernel loads only modules signed with a key it trusts, the NVIDIA modules are signed with the basalt-nonfree module signing key, and that key lives only on the release signer (docs/key-ceremony.md), never on a build host. A dev build could only carry unsigned modules, which the kernel refuses, or modules signed with another key, which would have to be enrolled as a machine owner key and would then be trusted for every module; basalt-nvidia ships the module signing certificate itself, so a dev build of it would change which modules the machine trusts. They ship in basalt-nonfree: test them with the release flow (docs/nvidia.md)'

# spec_version SPEC: the spec's Version with the %global and %define
# macros of the spec expanded (their literal values, %{name} form); empty
# when it does not resolve to a version (a macro given at build time).
spec_version() {
  awk '
    function subst(s, a, b,   i) {
      if (index(b, a)) return s
      while ((i = index(s, a)) > 0) s = substr(s, 1, i - 1) b substr(s, i + length(a))
      return s
    }
    /^%(global|define)[ \t]/ { m[$2] = $3 }
    /^Version:/ { v = $2; exit }
    END {
      for (n = 0; n < 5 && index(v, "%"); n++)
        for (k in m) v = subst(v, "%{" k "}", m[k])
      if (v ~ /^[0-9][0-9A-Za-z.+~]*$/) print v
    }' "$1"
}

# build_pins_version DIR VERSION: true when DIR/build.sh pins the upstream
# release VERSION: it sets a variable to that literal value (and checks it
# against the spec) and verifies the downloaded archive's SHA-256 (scenefx,
# swayfx, basalt-voice-piper). A build script that only pins a
# sub-component (basalt-llm's llama.cpp, basalt-voice's whisper.cpp) does
# not match: their Version is our own.
build_pins_version() {
  local b="$1/build.sh"
  [[ -f "$b" ]] && grep -q 'sha256sum -c' "$b" || return 1
  sed -nE "s/^[A-Za-z_][A-Za-z0-9_]*=[\"']?([^\"'[:space:]]+)[\"']?([[:space:]].*)?\$/\1/p" "$b" | grep -qxF "$2"
}

# inrepo_scheme TREE NAME: where a dev build of packages/NAME (a dev
# component) carries its mark: "release" when its build.sh pins the
# upstream Version (the Version stays, the Release is marked), else
# "version" (<published version>^dev<time>.g<commit>).
inrepo_scheme() {
  local d="$1/packages/$2" v
  v="$(spec_version "$d/$2.spec")"
  if [[ -n "$v" ]] && build_pins_version "$d" "$v"; then echo release; else echo version; fi
}

# inrepo_refusal TREE NAME: why packages/NAME of TREE is not a dev
# component; nothing when it is one.
inrepo_refusal() {
  local t="$1" n="$2" d="$1/packages/$2" spec other
  spec="$d/$n.spec"
  if [[ -f "$d/source.conf" ]]; then
    printf 'built from another repository pinned in packages/%s/source.conf (of those, basalt-dev builds basalt-shell and cotty)' "$n"; return
  fi
  if [[ ! -f "$spec" ]]; then
    other="$(find "$t/packages" -mindepth 2 -maxdepth 3 -name "$n.spec" -printf '%P\n' 2>/dev/null | head -1)"
    case "$n:$other" in
      kmod-* | *nvidia*)
        printf '%s' "$KMOD_REFUSAL" ;;
      *:lab/*)
        printf 'packages/%s is a lab fixture for the module signing tests (scripts/lab), not a package: out of scope for basalt-dev' "$other" ;;
      *:?*) printf 'packages/%s is built by a release script of its own, not as a dev component' "$other" ;;
      *) printf 'no packages/%s/%s.spec: not a package of basalt-os (components: %s)' "$n" "$n" "$(inrepo_components "$t")" ;;
    esac
    return
  fi
  if compgen -G "$d/*.repo" >/dev/null; then
    printf 'ships dnf repository definitions or keys: a dev build would change what the machine trusts'; return
  fi
  if grep -qE '^BuildRequires:.*kernel-devel|/lib/modules/|\.ko(\.xz)?([[:space:]]|$)' "$spec"; then
    printf '%s' "$KMOD_REFUSAL"; return
  fi
  if ! awk '/^Version:/ { v = $2; exit } END { exit !(v ~ /^[0-9][0-9A-Za-z.+~]*$/) }' "$spec"; then
    other="$(spec_version "$spec")"
    if [[ -z "$other" ]] || ! build_pins_version "$d" "$other"; then
      printf 'its Version comes from build time data (%s), not from the spec, and no packages/%s/build.sh pins it' \
        "$(awk '/^Version:/ { print $2; exit }' "$spec")" "$n"; return
    fi
  fi
  if ! awk '/^Release:/ { r = $2; exit } END { exit !(r ~ /^[0-9]+%\{\?dist\}$/) }' "$spec"; then
    printf 'its Release (%s) is not a plain number with %%{?dist}' "$(awk '/^Release:/ { print $2; exit }' "$spec")"; return
  fi
}

# build_inrepo NAME: build packages/NAME of the checked out tree (cmd_build's
# tree, sha, ref, src, base, check) with a dev version, then publish it.
# The version before the caret is the released one: the newest Version of
# NAME that https://obpkg.org publishes (basalt, basalt-testing), not the
# spec's Version at REF, which a branch may already have raised to the next
# release (a dev build of 0.13.6^dev would sort above the official 0.13.6).
# A package that is not published yet, or a build with
# --no-published-check, falls back to the spec's Version.
# A package whose build.sh pins its upstream Version (inrepo_scheme
# release) keeps that Version, which its build script checks, and carries
# the mark in the Release: <spec's Release>.0.dev<UTC>.g<commit>.
build_inrepo() {
  local n="$1" why spec ver rel ts dev devrel record log out pub b
  why="$(inrepo_refusal "$tree" "$n")"
  [[ -z "$why" ]] || die "$n: $why"
  spec="$tree/packages/$n/$n.spec"
  rel="$(awk '/^Release:/ { sub(/%\{\?dist\}$/, "", $2); print $2; exit }' "$spec")"
  if [[ "$(inrepo_scheme "$tree" "$n")" == release ]]; then
    build_inrepo_release
    return
  fi
  ver="$(awk '/^Version:/ { print $2; exit }' "$spec")"
  b="$base"
  if [[ -z "$b" && $check == 1 ]]; then
    pub="$(published_latest "$n")" || die "cannot read the published versions of $n"
    if [[ -n "$pub" ]]; then
      b="${pub#*:}" b="${b%-*}"
      log "$n: published $pub, spec at $ref $ver-$rel"
    fi
  fi
  if [[ -z "$b" ]]; then
    b="$ver"
    log "$n: base version from the spec ($ver): a later official $ver will not replace this build (--base VERSION sets it)"
  fi
  [[ "$b" =~ ^[0-9][0-9A-Za-z.+~]*$ ]] || die "bad base version: $b"
  ts="$(date -u +%Y%m%d%H%M%S)"
  dev="$(dev_version "$b" "$ts" "$sha")"
  log "$n at $ref ($sha) from $src"
  log "dev version $dev-$rel"
  if [[ $check == 1 ]]; then
    published_check "$n" "$dev-$rel.fc$FEDORA_RELEASE" || die "published version check failed"
  fi
  # The tree is a throwaway checkout: the spec carries the dev version, so
  # the package's own build script (which reads Version from the spec)
  # names the source tarball and the binaries' version after it.
  sed -i "s/^Version:\([[:space:]]*\).*/Version:\1$dev/" "$spec"
  devrel="" record="$dev"
  build_inrepo_run
}

# build_inrepo_release: build_inrepo for a package that wraps a pinned
# upstream release (build_inrepo's variables): the Version stays, the
# Release carries the mark, and the published check also reads Fedora's
# repositories, whose package of the same name the build must replace.
build_inrepo_release() {
  ver="$(spec_version "$spec")"
  [[ -z "$base" ]] || die "$n: its Version ($ver) is the upstream release that packages/$n/build.sh pins, and a dev build keeps it: --base does not apply"
  [[ "$rel" =~ ^[0-9]+$ ]] || die "$n: its Release ($rel) is not a plain number"
  ts="$(date -u +%Y%m%d%H%M%S)"
  devrel="$(dev_release "$rel" "$ts" "$sha")"
  dev="$ver" record="$ver-$devrel"
  log "$n at $ref ($sha) from $src"
  log "$n wraps upstream $ver (pinned in packages/$n/build.sh): the dev build keeps that Version and carries the mark in its Release"
  log "dev version $ver-$devrel"
  if [[ $check == 1 ]]; then
    published_check "$n" "$ver-$devrel.fc$FEDORA_RELEASE" fedora || die "published version check failed"
  fi
  sed -i "s/^Release:\([[:space:]]*\).*/Release:\1$devrel%{?dist}/" "$spec"
  build_inrepo_run
}

# build_inrepo_run: run the package's build with the spec as build_inrepo
# left it, restore the spec, publish (build_inrepo's variables).
build_inrepo_run() {
  log="$BASALT_DEV_HOME/logs/build-$n-$ts.log"
  out="$BASALT_DEV_HOME/tmp/out-$n-$ts"
  rm -rf "$out" "$BASALT_DEV_HOME/build/rpms"
  mkdir -p "$out"
  log "building (log: $log)"
  if [[ -x "$tree/packages/$n/build.sh" ]]; then
    # Its own script, as scripts/build-rpms.sh and the release scripts run
    # it; it leaves the RPMs under $BUILD_DIR/rpms/.
    dev_env "$tree/packages/$n/build.sh" >"$log" 2>&1 || { tail -40 "$log" >&2; die "$n build failed (log: $log)"; }
    find "$BASALT_DEV_HOME/build/rpms" -name '*.rpm' -exec mv {} "$out/" \;
  else
    build_spec_only "$tree/packages/$n" "$out" >"$log" 2>&1 || { tail -40 "$log" >&2; die "$n build failed (log: $log)"; }
  fi
  git -C "$tree" checkout -q -- "packages/$n/$n.spec"
  publish_build "$out" "$n" "$dev" "$devrel" "$record" "$sha" "${sha:0:12}"
}

# build_spec_only DIR OUT: a package with no build script of its own, built
# as scripts/build-rpms.sh builds it: every file next to the spec is a
# source, and a tree/ directory travels as <name>-<version>.tar.gz
# (basalt-logos).
build_spec_only() {
  local d="$1" out="$2" n ver work
  n="$(basename "$d")"
  ver="$(awk '/^Version:/ { print $2; exit }' "$d/$n.spec")"
  work="$(mktemp -d -p "$BASALT_DEV_HOME/tmp")"
  mkdir -p "$work/SOURCES" "$work/SPECS"
  find "$d" -maxdepth 1 -type f ! -name "$n.spec" -exec cp -p {} "$work/SOURCES/" \;
  cp -p "$d/$n.spec" "$work/SPECS/"
  [[ ! -d "$d/tree" ]] || tar -C "$d" --owner=0 --group=0 --sort=name -czf "$work/SOURCES/$n-$ver.tar.gz" tree
  in_fedora -v "$work:/rpmbuild" "$FEDORA_IMAGE" bash -euc '
    # The BuildRequires of the spec too (basalt-prompt needs appstream).
    dnf -q -y install rpm-build systemd-rpm-macros dnf5-plugins >/dev/null 2>&1 &&
      dnf -q -y builddep /rpmbuild/SPECS/*.spec >/dev/null 2>&1 || { echo "dnf install failed"; exit 1; }
    rpmbuild --define "_topdir /rpmbuild" -ba /rpmbuild/SPECS/*.spec' || { sudo rm -rf "$work"; return 1; }
  sudo find "$work/RPMS" "$work/SRPMS" -name '*.rpm' -exec cp {} "$out/" \;
  sudo chown -R "$(id -u):$(id -g)" "$out"
  sudo rm -rf "$work"
}

cmd_list() {
  local d f
  command -v rpm >/dev/null || die "rpm is needed on the build host"
  for d in "$DEV_REPO/$FEDORA_RELEASE/$ARCH" "$DEV_REPO/$FEDORA_RELEASE/source"; do
    [[ -d "$d" ]] || continue
    printf '%s:\n' "$d"
    for f in "$d"/*.rpm; do
      [[ -e "$f" ]] || continue
      printf '  %s\n' "$(rpm -qp --nosignature --qf '%{NAME}-%{VERSION}-%{RELEASE}.%|SOURCERPM?{%{ARCH}}:{src}|' "$f" 2>/dev/null)"
    done
  done
  if [[ -s "$BASALT_DEV_HOME/builds.tsv" ]]; then
    printf '\nbuilds (time, component, version (Version-Release for a build marked in its Release), commit, ref, source, basalt-os):\n'
    sed 's/^/  /' "$BASALT_DEV_HOME/builds.tsv"
  fi
}

# dev_build_times: read NAME<TAB>VERSION-RELEASE<TAB>FILE lines, print
# NAME<TAB>build time<TAB>FILE for the dev builds among them (the time of
# the ^dev mark in the Version or the .0.dev mark in the Release); other
# packages are left out.
dev_build_times() {
  awk -F'\t' 'match($2, /(\^|\.0\.)dev[0-9]+/) { m = substr($2, RSTART, RLENGTH); sub(/^.*dev/, "", m); print $1 "\t" m "\t" $3 }'
}

cmd_prune() {
  local keep=3 d f name ts n removed=0 seen=""
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --keep) keep="${2:?--keep N}"; shift 2 ;;
      --wait | --wait=*) parse_wait "$1"; shift ;;
      *) die "unknown option $1" ;;
    esac
  done
  [[ "$keep" =~ ^[1-9][0-9]*$ ]] || die "--keep takes a positive number"
  command -v rpm >/dev/null || die "rpm is needed on the build host"
  lock_home
  for d in "$DEV_REPO/$FEDORA_RELEASE/$ARCH" "$DEV_REPO/$FEDORA_RELEASE/source"; do
    [[ -d "$d" ]] || continue
    # name, build time (from the ^devYYYYMMDDHHMMSS mark in the Version or
    # the .0.devYYYYMMDDHHMMSS mark in the Release), file; newest first.
    while IFS=$'\t' read -r name ts f; do
      n="$(grep -c "^$name	" <<<"$seen" || true)"
      seen+="$name	"$'\n'
      if (( n >= keep )); then rm -f "$f"; log "removed $(basename "$f")"; removed=$((removed + 1)); fi
    done < <(for f in "$d"/*.rpm; do
      [[ -e "$f" ]] || continue
      rpm -qp --nosignature --qf '%{NAME}\t%{VERSION}-%{RELEASE}\t' "$f" 2>/dev/null
      printf '%s\n' "$f"
    done | dev_build_times | sort -t$'\t' -k1,1 -k2,2r)
    seen=""
  done
  log "removed $removed file(s); refreshing the metadata"
  dev_env "$REPO_ROOT/scripts/repo.sh" index
}

cmd_verify() {
  [[ -s "$GNUPG_DEV/keyid" ]] || die "no development key in $GNUPG_DEV"
  dev_env "$REPO_ROOT/scripts/repo.sh" verify
}

# --- developer's machine ---------------------------------------------------------------

# Options shared by setup and pull: --host, --remote-dir, --from.
HOST="$BASALT_DEV_HOST" REMOTE_DIR="$BASALT_DEV_REMOTE_DIR" FROM=""
client_source() {
  if [[ -n "$FROM" ]]; then printf '%s' "${FROM%/}"; return; fi
  [[ -n "$HOST" ]] || die "name the build host: --host HOST or BASALT_DEV_HOST (or --from PATH)"
  [[ "$HOST" =~ ^[A-Za-z0-9@._-]+$ ]] || die "bad host: $HOST"
  printf '%s:%s' "$HOST" "${REMOTE_DIR%/}"
}

# The key is trusted for this repository only. rpm keeps one keyring for
# every repository: a key imported there verifies packages from any of
# them. So the packages of basalt-dev are not checked with rpm's keyring
# (gpgcheck=0); dnf checks them against the repository metadata, whose
# signature it verifies with this key in a keyring of this repository
# alone (repo_gpgcheck=1, /var/cache/libdnf5/basalt-dev-*/pubring): the
# metadata names each package's SHA-256, and dnf refuses a package that
# does not match or metadata the key did not sign.
repo_file() {
  cat <<EOF
# basalt-dev: development builds from the developer's own build host,
# signed with the basalt-dev key (docs/dev-repo.md). Only on the
# developer's own machines. Turn it off: scripts/dev/dev-repo.sh disable
# Packages are checked through the signed metadata (repo_gpgcheck), so the
# key stays out of rpm's keyring, which every repository shares.
[$DEV_REPO_ID]
name=Basalt OS development builds \$releasever - \$basearch
baseurl=file://$BASALT_DEV_DIR/\$releasever/\$basearch/
enabled=1
gpgcheck=0
repo_gpgcheck=1
gpgkey=file://$SYS_KEY
metadata_expire=0
skip_if_unavailable=False
EOF
}

# run_step DESCRIPTION COMMAND [ARG]: print the command; with --apply, run it.
APPLY=0
run_step() {
  local what="$1"
  shift
  printf '\n# %s\n' "$what"
  printf '%q ' "$@"
  printf '\n'
  if [[ $APPLY == 1 ]]; then "$@" || die "step failed: $what"; fi
}

cmd_pull() {
  local s d="$BASALT_DEV_DIR" t
  s="$(client_source)"
  [[ -d "$d" && -w "$d" ]] || die "$d is missing or not writable by you (dev-repo.sh setup)"
  t="$d/$FEDORA_RELEASE/$ARCH"
  mkdir -p "$t"
  log "pulling $s/$FEDORA_RELEASE/$ARCH/ into $t"
  # Packages and metadata blobs first, then repomd.xml and its signature
  # and the deletions, so dnf never reads metadata that names a missing
  # file. Regular files only (-rt, no symlinks or devices).
  rsync -rt --chmod=D0755,F0644 --exclude=repodata/repomd.xml --exclude=repodata/repomd.xml.asc \
    "$s/$FEDORA_RELEASE/$ARCH/" "$t/" || die "rsync from $s failed"
  rsync -rt --chmod=D0755,F0644 --delete-after "$s/$FEDORA_RELEASE/$ARCH/" "$t/" || die "rsync from $s failed"
  rsync -t --chmod=F0644 "$s/$DEV_KEY_NAME" "$d/$DEV_KEY_NAME" || die "cannot copy $DEV_KEY_NAME from $s"
  if [[ -f "$SYS_KEY" ]]; then
    [[ "$(fpr_of "$d/$DEV_KEY_NAME")" == "$(fpr_of "$SYS_KEY")" ]] ||
      log "WARNING: the build host's key differs from $SYS_KEY: dnf will refuse the repository until you check why"
    check_metadata "$SYS_KEY" "$t"
  fi
  date -u +%Y-%m-%dT%H:%M:%SZ >"$d/PULLED"
  log "packages in $t:"
  find "$t" -maxdepth 1 -name '*.rpm' -printf '  %f\n' | sort >&2
}

# check_metadata KEY DIR: verify DIR/repodata/repomd.xml with KEY only.
check_metadata() {
  local g rc=0
  g="$(mktemp -d)"
  GNUPGHOME="$g" gpg --batch --quiet --import "$1" 2>/dev/null
  GNUPGHOME="$g" gpg --batch --quiet --verify "$2/repodata/repomd.xml.asc" "$2/repodata/repomd.xml" 2>/dev/null || rc=$?
  GNUPGHOME="$g" gpgconf --kill gpg-agent 2>/dev/null || true
  rm -rf "$g"
  [[ $rc == 0 ]] || die "the metadata signature in $2 does not verify with $1"
  log "metadata signature verified with $1"
}

cmd_setup() {
  local fpr="" user group tmp got
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --host) HOST="${2:?--host HOST}"; shift 2 ;;
      --remote-dir) REMOTE_DIR="${2:?--remote-dir DIR}"; shift 2 ;;
      --from) FROM="${2:?--from PATH}"; shift 2 ;;
      --fingerprint) fpr="${2:?--fingerprint FPR}"; shift 2 ;;
      --apply) APPLY=1; shift ;;
      *) die "unknown option $1" ;;
    esac
  done
  [[ "$(id -u)" != 0 ]] || die "run setup as your own user: it calls sudo for the root steps"
  fpr="${fpr//[[:space:]]/}"
  fpr="${fpr^^}"
  [[ "$fpr" =~ ^[0-9A-F]{40}$ ]] || die "--fingerprint takes the 40 hex digit fingerprint that dev-repo.sh key printed on the build host"
  not_release_key "$fpr"
  user="$(id -un)" group="$(id -gn)"
  [[ $APPLY == 1 ]] || printf 'Dry run: the commands setup --apply runs, in order.\n'
  command -v rsync >/dev/null || run_step "0. rsync, which pull uses (root; dnf asks first)" sudo dnf install rsync
  command -v gpg >/dev/null || die "gpg is needed (gnupg2)"
  run_step "1. the repository directory, owned by you (root)" \
    sudo install -d -o "$user" -g "$group" -m 0755 "$BASALT_DEV_DIR"
  local pull=("$0" pull)
  if [[ -n "$FROM" ]]; then
    pull+=(--from "$FROM")
  else
    client_source >/dev/null || exit 1
    pull+=(--host "$HOST" --remote-dir "$REMOTE_DIR")
  fi
  run_step "2. the first pull (as you)" env BASALT_DEV_DIR="$BASALT_DEV_DIR" "${pull[@]}"
  if [[ $APPLY == 1 ]]; then
    got="$(fpr_of "$BASALT_DEV_DIR/$DEV_KEY_NAME")"
    [[ "$got" == "$fpr" ]] || die "the pulled key is $got, not $fpr: nothing installed"
    log "the pulled key matches $fpr"
  fi
  run_step "3. the development key, for dnf (root)" \
    sudo install -o root -g root -m 0644 "$BASALT_DEV_DIR/$DEV_KEY_NAME" "$SYS_KEY"
  if [[ $APPLY == 1 ]]; then
    # Checked again on the root-owned copy, which no user process can change.
    got="$(fpr_of "$SYS_KEY")"
    [[ "$got" == "$fpr" ]] || { sudo rm -f "$SYS_KEY"; die "the installed key is $got, not $fpr: removed"; }
    check_metadata "$SYS_KEY" "$BASALT_DEV_DIR/$FEDORA_RELEASE/$ARCH"
  fi
  tmp="$(mktemp)"
  repo_file >"$tmp"
  printf '\n# 4. %s (root), with this content:\n' "$SYS_REPO"
  sed 's/^/#   /' "$tmp"
  run_step "4. write $SYS_REPO" sudo install -o root -g root -m 0644 "$tmp" "$SYS_REPO"
  rm -f "$tmp"
  # An older setup (gpgcheck=1) let dnf import the key into rpm's keyring.
  forget_rpm_keys
  if [[ $APPLY == 1 ]]; then
    printf '\nDone. Next: sudo dnf upgrade --refresh (takes the dev builds of what is installed),\nor sudo dnf install PACKAGE. Back to the released versions: %s disable --apply\n' "$0"
  else
    printf '\nNothing was changed. Run again with --apply to do it.\n'
  fi
}

# dev_rpm_keys: fingerprints (lower case) of development keys in rpm's
# keyring: the one in SYS_KEY or the local tree, and any key named like
# the basalt-dev key (an older setup let dnf import it there).
dev_rpm_keys() {
  local f k want=""
  for f in "$SYS_KEY" "$BASALT_DEV_DIR/$DEV_KEY_NAME"; do
    [[ -f "$f" ]] && k="$(fpr_of "$f" 2>/dev/null)" && want+=" ${k,,}"
  done
  rpmkeys --list 2>/dev/null | while read -r k rest; do
    k="${k,,}"
    [[ "$k" =~ ^[0-9a-f]{40}$ ]] || continue
    if [[ " $want " == *" $k "* || "$rest" == *"basalt-dev key"* ]]; then
      [[ " ${RELEASE_FPRS,,} " == *" $k "* ]] || printf '%s\n' "$k"
    fi
  done | sort -u
}

# forget_rpm_keys: remove the development key from rpm's keyring.
forget_rpm_keys() {
  local k keys
  mapfile -t keys < <(dev_rpm_keys)
  if [[ ${#keys[@]} == 0 ]]; then
    printf '\n# the development key is not in rpm'"'"'s keyring\n'
    return
  fi
  for k in "${keys[@]}"; do
    run_step "remove the development key $k from rpm's keyring, where it would verify packages of every repository (root)" \
      sudo rpmkeys --delete "$k"
  done
}

# dev_installed: names of installed packages that are dev builds (marked in
# the Version or in the Release).
dev_installed() {
  rpm -qa --qf '%{NAME}\t%{VERSION}-%{RELEASE}\n' | grep -E "	.*$DEV_MARK_RE" | cut -f1 | sort -u
}

cmd_status() {
  local t="$BASALT_DEV_DIR/$FEDORA_RELEASE/$ARCH" keys
  printf 'repository file: %s\n' "$( [[ -f "$SYS_REPO" ]] && grep -m1 '^enabled=' "$SYS_REPO" || echo missing)"
  if [[ -f "$SYS_KEY" ]]; then printf 'key:             %s\n' "$(fpr_of "$SYS_KEY")"; else printf 'key:             missing\n'; fi
  keys="$(dev_rpm_keys | paste -sd ' ')"
  if [[ -n "$keys" ]]; then
    printf 'rpm keyring:     WARNING: the development key is in it (%s): it verifies packages of every repository.\n' "$keys"
    printf '                 Take it out: %s disable --apply (or: sudo rpmkeys --delete FINGERPRINT)\n' "$0"
  else
    printf 'rpm keyring:     the development key is not in it (trusted for basalt-dev only)\n'
  fi
  if [[ -f "$SYS_REPO" ]] && grep -q '^gpgcheck=1' "$SYS_REPO"; then
    printf 'WARNING: %s has gpgcheck=1, from an older setup: dnf imports the key into rpm'"'"'s keyring.\n         Run setup again (it rewrites the file) or remove and set up again.\n' "$SYS_REPO"
  fi
  if [[ -f "$SYS_REPO" ]] && grep -q '^enabled=1' "$SYS_REPO" && [[ -f "$SYS_KEY" ]] &&
    ! (check_metadata "$SYS_KEY" "$t") >/dev/null 2>&1; then
    printf 'WARNING: the local tree %s is missing or its metadata does not verify, and basalt-dev is on\n' "$t"
    printf '         with skip_if_unavailable=False: every dnf transaction fails, security updates and the\n'
    printf '         assistant'"'"'s update check included, until you pull again or run: %s disable --apply\n' "$0"
  fi
  printf 'local tree:      %s (last pull %s)\n' "$BASALT_DEV_DIR" "$(cat "$BASALT_DEV_DIR/PULLED" 2>/dev/null || echo never)"
  find "$BASALT_DEV_DIR/$FEDORA_RELEASE/$ARCH" -maxdepth 1 -name '*.rpm' -printf '  %f\n' 2>/dev/null | sort
  printf 'installed dev builds:\n'
  rpm -qa --qf '%{NAME}-%{VERSION}-%{RELEASE}.%{ARCH}\n' | grep -E "$DEV_MARK_RE" | sort | sed 's/^/  /' || printf '  none\n'
}

set_enabled() {
  [[ -f "$SYS_REPO" ]] || die "$SYS_REPO is missing (dev-repo.sh setup)"
  run_step "$SYS_REPO: enabled=$1 (root)" sudo sed -i "s/^enabled=[01]\$/enabled=$1/" "$SYS_REPO"
}

cmd_toggle() {
  local what="$1" names
  shift
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --apply) APPLY=1; shift ;;
      *) die "unknown option $1" ;;
    esac
  done
  [[ "$(id -u)" != 0 ]] || die "run it as your own user: it calls sudo for the root steps"
  if [[ "$what" == enable ]]; then
    set_enabled 1
    return
  fi
  if [[ "$what" == remove && ! -f "$SYS_REPO" ]]; then
    printf '\n# %s is already gone\n' "$SYS_REPO"
  else
    set_enabled 0
  fi
  mapfile -t names < <(dev_installed)
  if [[ ${#names[@]} -gt 0 ]]; then
    # distro-sync moves each package to the newest version the enabled
    # repositories (basalt, basalt-testing) have: here, a downgrade.
    run_step "return the dev builds to the released versions (root; dnf asks before it changes anything)" \
      sudo dnf distro-sync --refresh "${names[@]}"
  else
    printf '\n# no dev builds installed\n'
  fi
  # A key an older setup let dnf import into rpm's keyring would keep
  # verifying packages of every repository after the way back.
  forget_rpm_keys
  if [[ "$what" == remove ]]; then
    run_step "dnf's copy of the repository, with its keyring (root)" \
      sudo find /var/cache/libdnf5 -maxdepth 1 -name "$DEV_REPO_ID-*" -exec rm -rf {} +
    run_step "the repository file and the key (root)" sudo rm -f "$SYS_REPO" "$SYS_KEY"
    run_step "the local tree (root: it sits in a root-owned directory)" sudo rm -rf "$BASALT_DEV_DIR"
  fi
  [[ $APPLY == 1 ]] || printf '\nNothing was changed. Run again with --apply to do it.\n'
}

# Sourced (scripts/dev/tests): the functions only.
[[ "${BASH_SOURCE[0]}" == "$0" ]] || return 0

case "${1:-}" in
  key) cmd_key ;;
  build) shift; cmd_build "$@" ;;
  list) cmd_list ;;
  prune) shift; cmd_prune "$@" ;;
  verify) cmd_verify ;;
  setup) shift; cmd_setup "$@" ;;
  pull)
    shift
    while [[ $# -gt 0 ]]; do
      case "$1" in
        --host) HOST="${2:?--host HOST}"; shift 2 ;;
        --remote-dir) REMOTE_DIR="${2:?--remote-dir DIR}"; shift 2 ;;
        --from) FROM="${2:?--from PATH}"; shift 2 ;;
        *) die "unknown option $1" ;;
      esac
    done
    cmd_pull ;;
  status) cmd_status ;;
  disable | enable | remove) w="$1"; shift; cmd_toggle "$w" "$@" ;;
  -h | --help | help | "") usage ;;
  *) die "unknown command $1 (dev-repo.sh help)" ;;
esac
