#!/usr/bin/env bash
# Promote published packages from one channel to another (basalt-testing
# to basalt) without rebuilding or re-signing them: the RPMs that the
# list names are copied byte-identical, with their source RPMs, into a
# release input, so sign.sh keeps their signatures and indexes them in the
# target channel.
#
#   OB_FROM=basalt-testing OB_REPO=basalt scripts/release/promote.sh IN_DIR LIST
#
# Order of a promotion (docs/publishing.md, Promoting packages):
#   OB_REPO=basalt scripts/release/merge-published.sh IN_DIR   the published basalt set
#   scripts/release/promote.sh IN_DIR LIST                      this script
#   OB_REPO=basalt scripts/release/sign.sh --op IN_DIR OUT_DIR
#   scripts/release/closure-check.sh OUT_DIR/basalt             before any upload
#
# LIST has one binary package per line, "<name> <version>-<release>
# <arch>" (as rpm prints %{NAME} %{VERSION}-%{RELEASE} %{ARCH}); "#"
# starts a comment. Each one must be in the OB_FROM channel, which is
# mirrored and verified by mirror-published.sh (repomd.xml signed by the
# packages subkey, every file checked against the signed metadata), binary
# and source trees. The source RPM of every promoted package comes along.
#
# IN_DIR must already hold the published set of the target (PUBLISHED, from
# merge-published.sh). Promoted RPMs are added to PUBLISHED (published and
# signed already: sign.sh verifies their signature instead of signing
# them) and SHA256SUMS is rewritten over all the RPMs. A file of the same
# name with other content in IN_DIR stops the promotion.
source "$(dirname "$0")/../lib.sh"

: "${OB_FROM:=basalt-testing}"
: "${OB_REPO:=basalt}"
case "$OB_FROM" in basalt-testing | basalt-nonfree-testing) ;; *) die "OB_FROM must be basalt-testing or basalt-nonfree-testing" ;; esac
case "$OB_FROM:$OB_REPO" in basalt-testing:basalt | basalt-nonfree-testing:basalt-nonfree) ;; *) die "$OB_FROM promotes to its official channel only, not $OB_REPO" ;; esac
in="${1:?usage: OB_FROM=basalt-testing $0 IN_DIR LIST}"
list="${2:?usage: OB_FROM=basalt-testing $0 IN_DIR LIST}"
in="$(cd "$in" && pwd)" || die "no $in"
[[ -f "$list" ]] || die "no $list"
[[ -f "$in/SHA256SUMS" ]] || die "$in/SHA256SUMS missing"
[[ -f "$in/PUBLISHED" ]] || die "$in/PUBLISHED missing: run OB_REPO=$OB_REPO scripts/release/merge-published.sh $in first"
# An empty SHA256SUMS (nothing rebuilt, nothing published yet) has nothing to check.
[[ ! -s "$in/SHA256SUMS" ]] || (cd "$in" && sha256sum -c --quiet SHA256SUMS) || die "checksum mismatch in $in"
command -v rpm >/dev/null || die "rpm not installed"

work="${OB_PROMOTE_MIRROR:-}"
if [[ -z "$work" ]]; then
  work="$(mktemp -d)"
  trap 'rm -rf "$work"' EXIT
  OB_REPO="$OB_FROM" "$REPO_ROOT/scripts/release/mirror-published.sh" "$work"
  OB_REPO="$OB_FROM" OB_MIRROR_SUB=source "$REPO_ROOT/scripts/release/mirror-published.sh" "$work"
fi
bin="$work/$FEDORA_RELEASE/$ARCH" src="$work/$FEDORA_RELEASE/source"
[[ -d "$bin/repodata" && -d "$src/repodata" ]] || die "no mirror of $OB_FROM in $work"

# add FILE: copy one published RPM into IN_DIR and PUBLISHED.
added=0 kept=0
add() {
  local f="$1" name sum
  name="$(basename "$f")"
  sum="$(sha256sum "$f" | cut -d' ' -f1)"
  if [[ -e "$in/$name" ]]; then
    [[ "$(sha256sum "$in/$name" | cut -d' ' -f1)" == "$sum" ]] ||
      die "$name is in $in with other content; a published file is never replaced (bump the release)"
    grep -qxF "$sum  $name" "$in/PUBLISHED" || printf '%s  %s\n' "$sum" "$name" >>"$in/PUBLISHED"
    kept=$((kept + 1))
    return
  fi
  cp -p "$f" "$in/$name"
  printf '%s  %s\n' "$sum" "$name" >>"$in/PUBLISHED"
  added=$((added + 1))
}

n=0
# "|| -n": a last line without a newline is read too.
while read -r pname evr parch rest || [[ -n "$pname" ]]; do
  [[ -z "$pname" || "$pname" == \#* ]] && continue
  [[ -n "$evr" && -n "$parch" && -z "$rest" ]] || die "$list: \"$pname $evr $parch $rest\": expected <name> <version>-<release> <arch>"
  f="$bin/$pname-$evr.$parch.rpm"
  [[ -f "$f" ]] || die "$pname-$evr.$parch is not in $OB_FROM"
  # The file name must say what the header says.
  [[ "$(rpm -qp --nosignature --qf '%{NAME} %{VERSION}-%{RELEASE} %{ARCH}' "$f" 2>/dev/null)" == "$pname $evr $parch" ]] ||
    die "$(basename "$f"): its header does not match its name"
  add "$f"
  srpm="$(rpm -qp --nosignature --qf '%{SOURCERPM}' "$f" 2>/dev/null)"
  [[ -f "$src/$srpm" ]] || die "$srpm (source of $pname) is not in $OB_FROM"
  add "$src/$srpm"
  n=$((n + 1))
done <"$list"
[[ $n -gt 0 ]] || die "$list names no package"
sort -u -k2 "$in/PUBLISHED" -o "$in/PUBLISHED"
(cd "$in" && find . -maxdepth 1 -type f -name '*.rpm' -printf '%P\n' | sort | xargs -d '\n' sha256sum >SHA256SUMS)
log "promoted $n packages from $OB_FROM to $OB_REPO: $added files added, $kept already in $in (with their source RPMs)"
