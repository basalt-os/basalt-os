#!/usr/bin/env bash
# Metadata signature schedule: signatures of one repomd.xml made ahead of
# time, each with its own creation time, for scripts/release/metadata-renew.sh
# to publish one after the other (docs/publishing.md, Metadata renewal).
# Runs where the packages signing subkey is loaded: inside the signer
# container of sign.sh and renew-sign.sh, never on its own.
#
#   sign-schedule.sh REPOMD_XML OUT_FILE
#
# Environment:
#   FPR            the packages signing subkey (fingerprint), used with "!"
#   PASSFILE       its passphrase file
#   T0             creation time (epoch) of the signature published now
#   VALID_DAYS     validity of each signature, in days
#   SCHEDULE_DAYS  how far ahead to sign, in days (a multiple of STEP_DAYS
#                  is used)
#   STEP_DAYS      days between two signatures (default 7)
#   RECIPIENT      the public encryption key the schedule is encrypted to
#                  (only the renewal workflow holds its secret part)
#   LABEL          the repository path, recorded in the manifest
#
# Signature k (1, 2, ...) is created at T0 + k * STEP_DAYS days and expires
# VALID_DAYS days later. A client refuses a signature before its creation
# time ("not alive") as well as after it expires, so a signature of the
# schedule is of no use before its day, whoever holds it. Each signature is
# checked with gpg before the schedule is written. OUT_FILE is a tar archive
# (MANIFEST and the signatures), encrypted to RECIPIENT. On success it prints
#   schedule: <number of signatures> <expiration of the last one (epoch)>
set -euo pipefail

repomd="${1:?REPOMD_XML}"
out="${2:?OUT_FILE}"
: "${FPR:?}" "${PASSFILE:?}" "${T0:?}" "${VALID_DAYS:?}" "${SCHEDULE_DAYS:?}" "${RECIPIENT:?}" "${LABEL:?}"
: "${STEP_DAYS:=7}"
for v in T0 VALID_DAYS SCHEDULE_DAYS STEP_DAYS; do
  [[ "${!v}" =~ ^[0-9]+$ ]] || { echo "sign-schedule: $v must be a number" >&2; exit 1; }
done
(( STEP_DAYS >= 1 && VALID_DAYS > STEP_DAYS + 1 )) ||
  { echo "sign-schedule: VALID_DAYS must be more than STEP_DAYS + 1, so consecutive signatures overlap" >&2; exit 1; }
count=$((SCHEDULE_DAYS / STEP_DAYS))
(( count >= 1 )) || { echo "sign-schedule: SCHEDULE_DAYS shorter than one step" >&2; exit 1; }

work="$(mktemp -d "${TMPDIR:-/tmp}/schedule.XXXXXX")"
trap 'rm -rf "$work"' EXIT
mkdir "$work/s"
{
  echo "basalt-metadata-schedule 1"
  echo "repomd $LABEL"
  echo "repomd-sha256 $(sha256sum "$repomd" | cut -d' ' -f1)"
  echo "signer $FPR"
} >"$work/s/MANIFEST"
last=0
for k in $(seq "$count"); do
  t=$((T0 + k * STEP_DAYS * 86400))
  exp=$((t + VALID_DAYS * 86400))
  name="$(printf '%03d.asc' "$k")"
  gpg --batch --pinentry-mode loopback --passphrase-file "$PASSFILE" \
    --faked-system-time "$(date -u -d "@$t" +%Y%m%dT%H%M%S)!" --local-user "$FPR!" \
    --default-sig-expire "${VALID_DAYS}d" --detach-sign --armor -o "$work/s/$name" "$repomd" 2>/dev/null ||
    { echo "sign-schedule: cannot sign for $(date -u -d "@$t" +%F) (does the subkey expire before?)" >&2; exit 1; }
  # VALIDSIG <fpr> <date> <created> <expires>: the subkey, the planned times.
  st="$(gpg --batch --status-fd 1 --verify "$work/s/$name" "$repomd" 2>/dev/null || true)"
  read -r vfpr vcreated vexp < <(awk '/^\[GNUPG:\] VALIDSIG / {print $3, $5, $6; exit}' <<<"$st") || true
  [[ "${vfpr:-}" == "${FPR^^}" && "${vcreated:-}" == "$t" && "${vexp:-}" == "$exp" ]] ||
    { echo "sign-schedule: signature $k does not verify as planned" >&2; exit 1; }
  echo "sig $name $t $exp" >>"$work/s/MANIFEST"
  last="$exp"
done
(cd "$work/s" && tar --sort=name --owner=0 --group=0 --numeric-owner --mtime="@$T0" -cf "$work/schedule.tar" MANIFEST ./*.asc)
gpg --batch --quiet --yes --trust-model always --recipient-file "$RECIPIENT" --encrypt -o "$out" "$work/schedule.tar" 2>/dev/null ||
  { echo "sign-schedule: cannot encrypt the schedule to $RECIPIENT" >&2; exit 1; }
echo "schedule: $count $last"
