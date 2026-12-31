#!/usr/bin/env bash
# Release signer: sign a release build and lay out the repository tree that
# scripts/release/upload.sh publishes to https://obpkg.org.
#
#   scripts/release/sign.sh --op       IN_DIR OUT_DIR   key from 1Password (op), the real run
#   scripts/release/sign.sh --key-file IN_DIR OUT_DIR   key from files (OB_SIGNING_KEY_FILE, OB_SIGNING_PASSPHRASE_FILE)
#   scripts/release/sign.sh --test-key IN_DIR OUT_DIR   throwaway key made here (dry run, never published)
#
# IN_DIR is the output of scripts/release/build.sh (RPMs and SHA256SUMS), or
# any directory of unsigned RPMs with a SHA256SUMS that lists exactly them.
# RPMs listed in IN_DIR/PUBLISHED (scripts/release/merge-published.sh: the
# packages already on obpkg.org) are already signed: they are kept
# byte-identical, not signed again, and verified with the release key.
# OUT_DIR gets the tree as it appears under https://obpkg.org/:
#   <repo>/<releasever>/<arch>/    binary RPMs + repodata (repomd.xml.asc)
#   <repo>/<releasever>/source/    source RPMs + repodata (repomd.xml.asc),
#                                  only when IN_DIR has source RPMs
# <repo> is OB_REPO: basalt (default), basalt-tools, basalt-testing or
# basalt-nonfree. This
# is what basalt-release's repository files expect
# ($basalt_repo_url/$releasever/$basearch/ with basalt_repo_url =
# https://obpkg.org/basalt, likewise basalt_tools_url and basalt_testing_url).
#
# Key material
# - --op reads from 1Password the ASCII armored export of the packages
#   signing subkey (made with --export-secret-subkeys): OB_OP_KEY_REF, an
#   op:// reference, or OB_OP_KEY_DOCUMENT, a document item in vault
#   OB_OP_VAULT (default OpenBasalt); and its passphrase, OB_OP_PASSPHRASE_REF
#   (op:// reference). Both go with --out-file into a 0700 directory on a
#   tmpfs. OP_ACCOUNT defaults to my.1password.com.
# - --key-file takes the same two files, which must be 0600, owned by the
#   caller and on a tmpfs. They are shredded when this script exits.
# - The keyring exists only in a tmpfs inside a container started with
#   --network none. The secret primary key must not be in the export (only
#   its stub): the script refuses a full secret key. Signing uses exactly the
#   packages subkey (OB_SIGNING_SUBKEY, forced with gpg's "!" suffix).
# - Nothing secret is passed on a command line or printed.
#
# Verification uses only the public key (OB_RELEASE_PUBKEY, default
# packages/basalt-release/RPM-GPG-KEY-basalt, which must equal the key
# published at https://obpkg.org/keys/openbasalt-release-key.asc), in a
# second container that never sees secret material: rpmkeys --checksig in a
# clean rpm database, gpg --verify of every repomd.xml.asc, and dnf with
# gpgcheck=1 and repo_gpgcheck=1 against the tree. On success it writes
# OUT_DIR/SIGNED-OK, which upload.sh requires.
# AppStream: before repomd.xml of the binary tree is signed,
# scripts/release/appstream-catalog.sh adds the catalog of the components
# its packages describe (records appstream and appstream-icons, named by
# checksum), so software centers list them (docs/appstream.md). The
# verification reads it back through dnf.
# Metadata validity: each repomd.xml.asc carries a signature expiration
# time, OB_METADATA_VALID_DAYS after signing (7 to 90; default 14 with a
# schedule, 30 without). dnf refuses metadata whose signature has expired,
# so a frozen or replayed older repository works for at most that long
# (docs/publishing.md, Metadata validity). The verification below checks
# the expiration and SIGNED-OK records it for upload.sh.
# Metadata renewal: with the public renewal key OB_RENEWAL_PUBKEY (default
# obpkg/metadata-renewal-key.asc, used when the file exists; in a
# --test-key dry run only when set), each repodata/ also gets
# repomd.xml.schedule: signatures of the same repomd.xml for the next
# OB_SCHEDULE_DAYS days (default 182, 0 for none, at most 366), one every
# 7 days, made now with this key and encrypted to the renewal key
# (sign-schedule.sh). The scheduled workflow metadata-renew.yml publishes
# them one at a time; nobody signs again until packages change or the
# schedule runs out.
# With --test-key and a PUBLISHED list, the tree mixes two keys (the test key
# and the release key of the published RPMs): client tests then need both,
# for example cat OUT_DIR.test-pubkey.asc packages/basalt-release/RPM-GPG-KEY-basalt.
source "$(dirname "$0")/../lib.sh"
# shellcheck source=scripts/release/signing-key.sh
source "$(dirname "$0")/signing-key.sh"

: "${OB_SIGNING_SUBKEY:=302461D26520E077D07FFCA9AA27C62C36CCFC4B}"
: "${OB_RELEASE_PUBKEY:=$REPO_ROOT/packages/basalt-release/RPM-GPG-KEY-basalt}"
: "${OB_PUBKEY_URL:=https://obpkg.org/keys/openbasalt-release-key.asc}"
: "${OB_REPO:=basalt}"
case "$OB_REPO" in basalt | basalt-tools | basalt-testing | basalt-nonfree | basalt-nonfree-testing) ;; *) die "OB_REPO must be basalt, basalt-tools, basalt-testing, basalt-nonfree or basalt-nonfree-testing" ;; esac

mode="${1:-}"
case "$mode" in --op | --key-file | --test-key) shift ;; *) sed -n '2,68p' "$0"; exit 2 ;; esac
# The schedule (Metadata renewal above) and the validity that goes with it.
renewal_pubkey="" renewal_fpr=""
if [[ -n "${OB_RENEWAL_PUBKEY:-}" ]]; then
  renewal_pubkey="$OB_RENEWAL_PUBKEY"
elif [[ "$mode" != --test-key && -f "$REPO_ROOT/obpkg/metadata-renewal-key.asc" ]]; then
  renewal_pubkey="$REPO_ROOT/obpkg/metadata-renewal-key.asc"
fi
: "${OB_SCHEDULE_DAYS:=182}"
[[ "$OB_SCHEDULE_DAYS" =~ ^[0-9]{1,3}$ ]] && (( OB_SCHEDULE_DAYS <= 366 )) || die "OB_SCHEDULE_DAYS must be 0 to 366"
(( OB_SCHEDULE_DAYS > 0 )) || renewal_pubkey=""
if [[ -n "$renewal_pubkey" ]]; then
  : "${OB_METADATA_VALID_DAYS:=14}"
  renewal_fpr="$(renewal_key_fpr "$renewal_pubkey")" || exit 1
else
  : "${OB_METADATA_VALID_DAYS:=30}"
  [[ "$mode" == --test-key ]] || log "no renewal key (obpkg/metadata-renewal-key.asc): no signature schedule; sign this repository again before its metadata expires"
fi
[[ "$OB_METADATA_VALID_DAYS" =~ ^[1-9][0-9]?$ ]] && (( OB_METADATA_VALID_DAYS >= 7 && OB_METADATA_VALID_DAYS <= 90 )) ||
  die "OB_METADATA_VALID_DAYS must be 7 to 90"
[[ -z "$renewal_pubkey" ]] || (( OB_METADATA_VALID_DAYS >= 10 )) ||
  die "with a signature schedule OB_METADATA_VALID_DAYS must be 10 or more (one signature every 7 days, overlapping)"
in="${1:?IN_DIR}"
out="${2:?OUT_DIR}"
in="$(cd "$in" && pwd)" || die "no $in"

# Secret work directory on a tmpfs, removed (files shredded) on exit.
signing_key_init
cleanup() { signing_key_cleanup; }

# 1. Input: every RPM listed in SHA256SUMS, checksums good, nothing signed yet.
[[ -f "$in/SHA256SUMS" ]] || die "$in/SHA256SUMS missing (scripts/release/build.sh)"
(cd "$in" && sha256sum -c --quiet SHA256SUMS) || die "checksum mismatch in $in"
mapfile -t rpms < <(cd "$in" && find . -maxdepth 1 -name '*.rpm' -printf '%P\n' | sort)
[[ ${#rpms[@]} -gt 0 ]] || die "no RPMs in $in"
[[ "$(awk '{print $2}' "$in/SHA256SUMS" | sort)" == "$(printf '%s\n' "${rpms[@]}")" ]] ||
  die "the RPMs in $in and SHA256SUMS differ"
# A development build (version <released>^dev<time>.g<commit>, or release
# <release>.0.dev<time>.g<commit> for a package that keeps its upstream
# version; scripts/dev/dev-repo.sh) never goes into a release, whatever
# directory it was copied into: by its file name, and by the version and
# release in its header where rpm is at hand.
dev_mark='\^dev|\.0\.dev[0-9]{14}\.g[0-9a-f]{12}'
dev_builds="$(printf '%s\n' "${rpms[@]}" | grep -E "$dev_mark" || true)"
if [[ -z "$dev_builds" ]] && command -v rpm >/dev/null; then
  dev_builds="$(cd "$in" && for f in "${rpms[@]}"; do
    rpm -qp --nosignature --qf '%{VERSION}-%{RELEASE}\n' "$f" 2>/dev/null | grep -qE "$dev_mark" && echo "$f"
  done || true)"
fi
[[ -z "$dev_builds" ]] || die "development builds (version ^dev or release .0.dev) in $in, never released: ${dev_builds//$'\n'/ }"
# Published RPMs (already signed, kept as they are): each must be in
# SHA256SUMS with the same checksum.
release_subkey="${OB_SIGNING_SUBKEY^^}"
presigned=()
if [[ -f "$in/PUBLISHED" ]]; then
  while read -r psum name; do
    grep -qxF "$psum  $name" "$in/SHA256SUMS" || die "$name in PUBLISHED does not match SHA256SUMS"
    presigned+=("$name")
  done <"$in/PUBLISHED"
fi
# basalt-release carries the stage in its os-release (docs/versioning.md,
# Release builds). The NVR is the same for every stage, so a new build
# for the basalt channel that says dev would reach every installed system
# as a release: refused. Published builds (PUBLISHED) are kept as they are.
if [[ "$OB_REPO" == basalt ]]; then
  for f in "${rpms[@]}"; do
    [[ "$f" == basalt-release-[0-9]*.noarch.rpm ]] || continue
    printf '%s\n' "${presigned[@]}" | grep -qxF "$f" && continue
    command -v rpm2cpio >/dev/null && command -v cpio >/dev/null || die "rpm2cpio and cpio are needed to read the stage of $f"
    stage="$(cd "$in" && rpm2cpio "$f" | cpio -i --quiet --to-stdout ./usr/lib/os-release.d/os-release-server 2>/dev/null | sed -n 's/^BASALT_STAGE=//p')"
    [[ -n "$stage" ]] || die "$f: no BASALT_STAGE in its os-release"
    [[ "$stage" != dev ]] ||
      die "$f was built with BASALT_STAGE=dev; the basalt channel gets basalt-release built with the release's stage (BASALT_STAGE=alpha.1 scripts/release/build.sh)"
    log "$f: BASALT_STAGE=$stage"
  done
fi

# 2. The public key the tree is verified with.
if [[ "$mode" != --test-key ]]; then
  [[ "$(cut -c1-40 <<<"${OB_SIGNING_SUBKEY^^}")" =~ ^[0-9A-F]{40}$ ]] || die "OB_SIGNING_SUBKEY must be a fingerprint"
  published="$secret/published.asc"
  curl -fsSL --proto '=https' -o "$published" "$OB_PUBKEY_URL" || die "cannot fetch $OB_PUBKEY_URL"
  cmp -s "$published" "$OB_RELEASE_PUBKEY" || die "$OB_RELEASE_PUBKEY differs from $OB_PUBKEY_URL"
  rm -f "$published"
  pubkey="$OB_RELEASE_PUBKEY"
fi

# 3. Signer image: Fedora with the tools, built while no secret exists yet.
signer_image

# 4. Key material into the tmpfs.
case "$mode" in
  --op | --key-file) signing_key_read "$mode" ;;
  --test-key)
    # The throwaway key lives as long as the last signature of the schedule.
    test_days=1
    [[ -n "$renewal_pubkey" ]] && test_days=$((OB_SCHEDULE_DAYS + OB_METADATA_VALID_DAYS + 2))
    signing_key_test "$test_days"
    pubkey="$secret/pub.asc"
    ;;
esac
signing_key_check
fpr="${OB_SIGNING_SUBKEY^^}"

# 5. Repository tree.
bin="$out/$OB_REPO/$FEDORA_RELEASE/$ARCH"
src="$out/$OB_REPO/$FEDORA_RELEASE/source"
[[ ! -e "$out/$OB_REPO" ]] || die "$out/$OB_REPO exists; sign into a new directory"
mkdir -p "$bin"
# Not grep -q: it stops reading at the first match, and with pipefail the
# SIGPIPE of a printf still writing a long list reads as "no source RPMs".
printf '%s\n' "${rpms[@]}" | grep '\.src\.rpm$' >/dev/null && mkdir -p "$src"
for f in "${rpms[@]}"; do
  case "$f" in
    *.src.rpm) cp -p "$in/$f" "$src/" ;;
    *) cp -p "$in/$f" "$bin/" ;;
  esac
done
out="$(cd "$out" && pwd)"
presigned_list="$(mktemp)"
printf '%s\n' "${presigned[@]}" | grep -v '^$' >"$presigned_list" || true
chmod 644 "$presigned_list"
# What sign-schedule.sh reports (one "schedule: N LAST" line per repodata/).
sched_info="$(mktemp)"
chmod 600 "$sched_info"  # rootless podman: the container root is the caller
trap 'cleanup; rm -f "$presigned_list" "$sched_info"' EXIT
sched_days=0
[[ -n "$renewal_pubkey" ]] && sched_days="$OB_SCHEDULE_DAYS"

# 6. Sign: import the subkey into the container's tmpfs keyring, sign every
# RPM with exactly that subkey, index, add the AppStream catalog to the
# binary tree, sign repomd.xml and, with a renewal key, make the schedule
# of later signatures of it (sign-schedule.sh).
log "signing $((${#rpms[@]} - ${#presigned[@]})) packages with subkey $fpr (${#presigned[@]} published ones kept as they are)"
signer -v "$secret:/secret:ro" -v "$out/$OB_REPO:/repo/basalt" -v "$presigned_list:/presigned.list:ro" -e FPR="$fpr" -e REL="$FEDORA_RELEASE" -e ARCH="$ARCH" \
  -v "$REPO_ROOT/scripts/release/appstream-catalog.sh:/appstream-catalog.sh:ro" -e ORIGIN="$OB_REPO" \
  -e VALID_DAYS="$OB_METADATA_VALID_DAYS" -e SCHEDULE_DAYS="$sched_days" \
  -v "$REPO_ROOT/scripts/release/sign-schedule.sh:/sign-schedule.sh:ro" -v "${renewal_pubkey:-/dev/null}:/renewal.asc:ro" \
  -v "$sched_info:/schedule.info" \
  "$SIGNER_IMAGE" bash -euc '
  shopt -s nullglob
  gpg --batch --quiet --import /secret/key.asc 2>/dev/null || { echo "key import failed" >&2; exit 1; }
  # The primary secret key must be a stub (sec#), the subkey present (ssb).
  gpg --batch --with-colons --list-secret-keys >/gnupg/list
  awk -F: "/^sec:/ && \$15 != \"#\" {bad=1} END {exit bad}" /gnupg/list ||
    { echo "the export contains the secret PRIMARY key; use the packages subkey export (--export-secret-subkeys)" >&2; exit 1; }
  awk -F: -v f="$FPR" "/^ssb:/ {s=\$15} /^fpr:/ && \$10 == f {found=1; ok=(s != \"#\")} END {exit !(found && ok)}" /gnupg/list ||
    { echo "secret subkey $FPR not in the export" >&2; exit 1; }
  rm -f /gnupg/list
  gpgopts="--batch --pinentry-mode loopback --passphrase-file /secret/passphrase"
  # Published RPMs (/presigned.list) are kept as they are; the others are signed here.
  tosign=()
  for f in /repo/basalt/$REL/$ARCH/*.rpm /repo/basalt/$REL/source/*.rpm; do
    grep -qxF "$(basename "$f")" /presigned.list && continue
    tosign+=("$f")
    if rpm -qp --qf "%{SIGPGP:pgpsig}%{RSAHEADER:pgpsig}%{OPENPGP:pgpsig}\n" "$f" 2>/dev/null | grep -q "Key ID"; then
      echo "already signed: $(basename "$f")" >&2; exit 1
    fi
  done
  [ ${#tosign[@]} -gt 0 ] && rpmsign --define "_gpg_name $FPR!" --define "_gpg_path /gnupg" \
    --define "_gpg_sign_cmd_extra_args $gpgopts" \
    --addsign "${tosign[@]}" 2>&1 >/dev/null | grep -v "GPG_TTY" >&2 || true
  for f in "${tosign[@]}"; do
    rpm -qp --qf "%{OPENPGP:pgpsig}%{RSAHEADER:pgpsig}\n" "$f" 2>/dev/null | grep -q "Key ID" ||
      { echo "rpmsign did not sign $(basename "$f")" >&2; exit 1; }
  done
  for d in /repo/basalt/$REL/$ARCH /repo/basalt/$REL/source; do
    [ -d "$d" ] || continue
    createrepo_c -q "$d"
    # The AppStream catalog goes into repomd.xml, so it comes before the
    # signature. Source RPMs have none. ORIGIN is the repository id clients use.
    if [ "$d" = "/repo/basalt/$REL/$ARCH" ]; then
      bash /appstream-catalog.sh "$d" "$ORIGIN" >&2 || { echo "AppStream catalog failed" >&2; exit 1; }
    fi
    # The signature expires: dnf refuses the metadata after VALID_DAYS days.
    gpg $gpgopts --local-user "$FPR!" --default-sig-expire "${VALID_DAYS}d" \
      --detach-sign --armor -o "$d/repodata/repomd.xml.asc" "$d/repodata/repomd.xml"
    # Later signatures of the same repomd.xml, from the creation time of this one.
    if [ "$SCHEDULE_DAYS" != 0 ]; then
      t0=$(gpg --batch --status-fd 1 --verify "$d/repodata/repomd.xml.asc" "$d/repodata/repomd.xml" 2>/dev/null |
        awk "/^\[GNUPG:\] VALIDSIG / {print \$5; exit}")
      FPR="$FPR" PASSFILE=/secret/passphrase T0="$t0" FIRST="$d/repodata/repomd.xml.asc" VALID_DAYS="$VALID_DAYS" SCHEDULE_DAYS="$SCHEDULE_DAYS" \
        RECIPIENT=/renewal.asc LABEL="$ORIGIN/$REL/$(basename "$d")" TMPDIR=/gnupg \
        bash /sign-schedule.sh "$d/repodata/repomd.xml" "$d/repodata/repomd.xml.schedule" >>/schedule.info ||
        { echo "signature schedule failed" >&2; exit 1; }
    fi
  done
  gpgconf --kill gpg-agent 2>/dev/null || true'

# 7. Shred the key material now, before verification. A dry run keeps its
# test PUBLIC key next to the tree (OUT_DIR.test-pubkey.asc) for the
# verification below and for client tests; it is not part of the tree.
if [[ "$mode" == --test-key ]]; then
  cp "$secret/pub.asc" "$out.test-pubkey.asc"
  pubkey="$out.test-pubkey.asc"
fi
cleanup
trap 'rm -f "$presigned_list"' EXIT
log "key material shredded"

# 8. Verify with the public key only, in a container that never saw a secret.
verify() {
  local key="$1"
  signer -v "$out/$OB_REPO:/repo/basalt:ro" -v "$key:/pub/key.asc:ro" -v "$OB_RELEASE_PUBKEY:/pub/release.asc:ro" \
    -v "$presigned_list:/presigned.list:ro" -e FPR="$fpr" -e RFPR="$release_subkey" -e REL="$FEDORA_RELEASE" -e ARCH="$ARCH" \
    -e PKG="$verify_pkg" -e VALID_DAYS="$OB_METADATA_VALID_DAYS" -e RENEWAL_IDS="$renewal_ids" "$SIGNER_IMAGE" bash -euc '
    shopt -s nullglob
    db=$(mktemp -d)
    rpmkeys --dbpath "$db" --import /pub/key.asc
    # Published RPMs carry the release key (the same key, except in a test-key dry run).
    [ -s /presigned.list ] && rpmkeys --dbpath "$db" --import /pub/release.asc
    bad=0 n=0
    for f in /repo/basalt/$REL/$ARCH/*.rpm /repo/basalt/$REL/source/*.rpm; do
      n=$((n+1))
      want="$FPR"
      grep -qxF "$(basename "$f")" /presigned.list && want="$RFPR"
      long=$(echo "$want" | tr A-F a-f)
      rpmkeys --dbpath "$db" --checksig "$f" 2>&1 | grep -q ": digests signatures OK$" ||
        { echo "BAD signature: $(basename "$f")" >&2; bad=1; continue; }
      # The signature names the signing key by its id: the packages subkey.
      rpm -qp --qf "%{OPENPGP:pgpsig}|%{RSAHEADER:pgpsig}\n" "$f" 2>/dev/null | grep -q "Key ID ${long: -16}" ||
        { echo "not signed by $want: $(basename "$f")" >&2; bad=1; }
    done
    gpg --batch --quiet --import /pub/key.asc 2>/dev/null
    now=$(date +%s)
    for d in /repo/basalt/$REL/$ARCH /repo/basalt/$REL/source; do
      [ -d "$d" ] || continue
      st=$(gpg --batch --status-fd 1 --verify "$d/repodata/repomd.xml.asc" "$d/repodata/repomd.xml" 2>/dev/null || true)
      if ! grep -q "^\[GNUPG:\] GOODSIG " <<<"$st" || ! grep -q "^\[GNUPG:\] VALIDSIG $FPR " <<<"$st"; then
        echo "BAD metadata signature: $d" >&2; bad=1; continue
      fi
      # VALIDSIG <fpr> <date> <created> <expires> (and more): the signature must
      # expire, within VALID_DAYS days (one hour of slack).
      exp=$(awk "/^\[GNUPG:\] VALIDSIG / {print \$6; exit}" <<<"$st")
      if ! [[ "$exp" =~ ^[0-9]+$ ]] || [ "$exp" -le "$now" ] || [ "$exp" -gt $((now + VALID_DAYS * 86400 + 3600)) ]; then
        echo "metadata signature without the expected expiration: $d" >&2; bad=1; continue
      fi
      echo "$exp" >>/tmp/expires
      # The signature schedule: present with a renewal key (absent without),
      # encrypted to one of its encryption subkeys.
      if [ -n "$RENEWAL_IDS" ]; then
        pk=$(gpg --batch --list-packets "$d/repodata/repomd.xml.schedule" 2>&1 | sed -n "s/.*pubkey enc packet: .* keyid \([0-9A-Fa-f]*\).*/\1/p" | tr a-f A-F)
        grep -qxF "${pk:-none}" <<<"$RENEWAL_IDS" || { echo "no schedule encrypted to the renewal key: $d" >&2; bad=1; }
      elif [ -e "$d/repodata/repomd.xml.schedule" ]; then
        echo "a schedule without a renewal key: $d" >&2; bad=1
      fi
    done
    [ -s /tmp/expires ] && echo "expires: $(sort -n /tmp/expires | head -1)"
    # dnf end to end: package and metadata signatures checked, offline.
    cat >/etc/yum.repos.d/verify.repo <<EOF
[verify]
name=verify
baseurl=file:///repo/basalt/$REL/$ARCH/
gpgcheck=1
repo_gpgcheck=1
gpgkey=file:///pub/key.asc file:///pub/release.asc
EOF
    dnf -q -y --disablerepo="*" --enablerepo=verify makecache >/dev/null 2>&1 || { echo "dnf rejected the repository metadata" >&2; bad=1; }
    # The AppStream catalog, when there is one, as software centers fetch it
    # (dnf checks each file against the signed repomd.xml).
    if grep -q "<data type=\"appstream\">" /repo/basalt/$REL/$ARCH/repodata/repomd.xml; then
      dnf -q -y --disablerepo="*" --enablerepo=verify --setopt=optional_metadata_types=comps,updateinfo,appstream \
        makecache --refresh >/dev/null 2>&1 || { echo "dnf could not fetch the AppStream catalog" >&2; bad=1; }
      cat=$(find /var/cache/libdnf5 -path "*/repodata/*-appstream.xml.gz" 2>/dev/null | head -1)
      if [ -n "$cat" ]; then
        echo "appstream: $(zcat "$cat" | grep -c "<component ") components in the catalog"
      else
        echo "the AppStream catalog was not fetched" >&2; bad=1
      fi
    fi
    dnf -q -y --disablerepo="*" --enablerepo=verify download --destdir /tmp/dl "$PKG" >/dev/null 2>&1 ||
      { echo "dnf could not fetch $PKG" >&2; bad=1; }
    echo "verified: $n packages, $(ls /repo/basalt/$REL/*/repodata/repomd.xml.asc | wc -l) repomd.xml.asc, failures: $bad"
    [ "$bad" = 0 ]'
}
# The package dnf fetches end to end: basalt-release in the basalt
# repository, otherwise the first binary package.
if [[ "$OB_REPO" == basalt ]]; then
  verify_pkg=basalt-release
else
  # A loop, not a pipe into head: head exits early, the writer gets SIGPIPE
  # and pipefail turns that into a silent exit 141 with a long list.
  first=""
  for f in "${rpms[@]}"; do [[ "$f" == *.src.rpm ]] || { first="$f"; break; }; done
  [[ -n "$first" ]] || die "no binary RPM in $in"
  verify_pkg="$(rpm -qp --qf '%{NAME}' "$in/$first" 2>/dev/null)" || die "cannot read the name of $first"
fi
renewal_ids=""
[[ -n "$renewal_pubkey" ]] && renewal_ids="$(renewal_key_ids "$renewal_pubkey" | tr a-f A-F)"
verify_out="$(verify "$pubkey")" || die "verification failed; do not publish $out"
grep -v '^expires: ' <<<"$verify_out" >&2 || true
meta_expires="$(sed -n 's/^expires: \([0-9]*\)$/\1/p' <<<"$verify_out")"
[[ "$meta_expires" =~ ^[0-9]+$ ]] || die "the verification did not report when the metadata expires"

sched_n=0 sched_last=0
if [[ -n "$renewal_pubkey" ]]; then
  # One line per repodata/; the earliest end counts.
  [[ "$(wc -l <"$sched_info")" -ge 1 ]] || die "sign-schedule.sh reported nothing"
  read -r sched_n sched_last < <(awk '$1 == "schedule:" {print $2, $3}' "$sched_info" | sort -k2,2n | head -1)
  [[ "$sched_n" =~ ^[0-9]+$ && "$sched_last" =~ ^[0-9]+$ ]] || die "cannot read the schedule report"
fi

# 9. Marker for upload.sh: what was verified, with which key.
{
  echo "signed and verified $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "mode: ${mode#--}"
  echo "subkey: $fpr"
  echo "repo: $OB_REPO"
  echo "published kept: ${#presigned[@]}"
  echo "metadata expires: $(date -u -d "@$meta_expires" +%Y-%m-%dT%H:%M:%SZ) ($meta_expires)"
  if [[ -n "$renewal_pubkey" ]]; then
    echo "renewal key: $renewal_fpr"
    echo "metadata schedule: $sched_n signatures, renewable until $(date -u -d "@$sched_last" +%Y-%m-%dT%H:%M:%SZ) ($sched_last)"
  fi
  [[ -f "$in/BUILD-INFO.txt" ]] && sed 's/^/build: /' "$in/BUILD-INFO.txt"
  (cd "$out" && find "$OB_REPO" -type f | sort | xargs -d '\n' sha256sum)
} >"$out/SIGNED-OK"
if [[ -n "$renewal_pubkey" ]]; then
  log "repository metadata valid until $(date -u -d "@$meta_expires" +%Y-%m-%dT%H:%M:%SZ), renewable by metadata-renew.yml until $(date -u -d "@$sched_last" +%Y-%m-%dT%H:%M:%SZ) ($sched_n signatures)"
else
  log "repository metadata valid until $(date -u -d "@$meta_expires" +%Y-%m-%dT%H:%M:%SZ): sign it again before then"
fi
log "signed repository: $out/$OB_REPO/$FEDORA_RELEASE ($(find "$bin" -name '*.rpm' | wc -l) binary, $( [[ -d "$src" ]] && find "$src" -name '*.rpm' | wc -l || echo 0) source)"
