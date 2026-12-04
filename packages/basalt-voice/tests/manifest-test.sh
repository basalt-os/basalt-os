#!/usr/bin/env bash
# Checks of the speech model manifest (run by scripts/ci/lint.sh):
# - every row has five columns, a SHA-256 and a positive size;
# - every URL is https and pinned: a Hugging Face "resolve/<commit>" URL;
# - Whisper and Silero models are MIT;
# - every Piper voice is one trained on public-domain data, or on CC0 data
#   from a base trained on CC0 data (allowlists below), and is labeled
#   public-domain-data or cc0-data; other Piper voices are refused;
# - the voice sets english-voice and portuguese-voice name listed voices,
#   and a voice named in lower case comes with its settings file;
# - the default and multilingual sets of basalt-voice-fetch exist in the
#   manifest (multilingual: ggml-base-q5_1 and Silero; ggml-small-q5_1
#   stays listed), and every Whisper model comes from one pinned revision;
# - basalt-voice-fetch refuses a file whose checksum does not match.
#
#   packages/basalt-voice/tests/manifest-test.sh
set -euo pipefail
here="$(cd "$(dirname "$0")/.." && pwd)"
manifest="$here/models.manifest"
fetch="$here/basalt-voice-fetch"
fail=0
bad() { printf 'manifest-test: %s\n' "$*" >&2; fail=1; }

# Piper voices whose training data is public domain (see the manifest
# header): LJ Speech, Kristin and Norman (LibriVox), John (from Kristin).
piper_ok='^en_US-(ljspeech|kristin|norman|john)-(medium|high)(\.json)?$'
# CC0 all the way (see the manifest header): pt_BR cadu and jeff as
# retrained from the rdh base (trained from scratch on CC0 data) on the
# CC0 datasets of OHF-Voice/voice-datasets, at revision 0e65c26 and later
# only (earlier revisions were fine-tuned from lessac).
cc0_ok='^pt_BR-(cadu|jeff)-medium(\.json)?$'
cc0_rev=0e65c26a78e9a841beb05f417d0240aca74d38cb

rows=0
while read -r name sha size lic url extra; do
  [[ -z "$name" || "$name" == \#* ]] && continue
  rows=$((rows + 1))
  [[ -z "${extra:-}" && -n "${url:-}" ]] || { bad "$name: expected 5 columns"; continue; }
  [[ "$sha" =~ ^[0-9a-f]{64}$ ]] || bad "$name: bad sha256"
  [[ "$size" =~ ^[1-9][0-9]*$ ]] || bad "$name: bad size"
  [[ "$url" =~ ^https://huggingface\.co/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/resolve/[0-9a-f]{40}/ ]] ||
    bad "$name: URL not pinned to a revision: $url"
  case "$name" in
    ggml-*) [[ "$lic" == MIT ]] || bad "$name: Whisper and Silero models must be MIT, got $lic" ;;
    en_*)
      [[ "$name" =~ $piper_ok ]] || bad "$name: Piper voice not trained on public-domain data"
      [[ "$lic" == public-domain-data ]] || bad "$name: Piper voice must be labeled public-domain-data" ;;
    pt_*)
      [[ "$name" =~ $cc0_ok ]] || bad "$name: Piper voice not trained on CC0 data only"
      [[ "$lic" == cc0-data ]] || bad "$name: CC0 Piper voice must be labeled cc0-data"
      [[ "$url" == */resolve/$cc0_rev/* ]] || bad "$name: CC0 Piper voice not at the revision that was checked" ;;
    *) bad "$name: unknown model family" ;;
  esac
done <"$manifest"
((rows > 0)) || bad "no rows"

for n in ggml-base.en ggml-silero-v5.1.2 en_US-ljspeech-medium en_US-ljspeech-medium.json; do
  awk -v n="$n" '$1 == n {f = 1} END {exit !f}' "$manifest" || bad "default model $n missing"
done
# The multilingual set (speech in languages other than English): the
# base quantized model by default; the small one stays fetchable by name
# (better for long dictation).
for n in ggml-base-q5_1 ggml-small-q5_1 ggml-silero-v5.1.2; do
  awk -v n="$n" '$1 == n {f = 1} END {exit !f}' "$manifest" || bad "multilingual model $n missing"
done
grep -q 'multilingual | default-multilingual) names+=(ggml-base-q5_1 ggml-silero-v5.1.2)' "$fetch" || bad "fetch has no multilingual set (ggml-base-q5_1 and Silero)"
# Every Whisper model of one pinned whisper.cpp revision.
revs=$(awk '!/^#/ && $1 ~ /^ggml-/ && $1 !~ /silero/ {split($5, p, "/"); print p[7]}' "$manifest" | sort -u | wc -l)
((revs == 1)) || bad "Whisper models come from $revs revisions, want one"

# The allowlist itself: Piper voices fine-tuned from lessac (every
# pt_BR voice, for example) or trained on CC BY data are not allowed.
for v in en_US-lessac-medium en_US-amy-medium pt_BR-faber-medium pt_BR-cadu-medium; do
  [[ ! "$v" =~ $piper_ok ]] || bad "allowlist accepts $v"
done
# hifi_tts_92 (CC BY 4.0, attribution) and ryan (CC BY-NC-SA) children stay out.
for v in pt_BR-faber-medium pt_PT-tugão-medium pt_BR-edresson-low; do
  [[ ! "$v" =~ $cc0_ok ]] || bad "CC0 allowlist accepts $v"
done

# The voice sets, and a lower-case voice name with its settings file.
plan=$("$fetch" --manifest "$manifest" --dir /nonexistent --plan english-voice portuguese-voice pt_br-jeff-medium | awk '{print $1}' | paste -sd' ')
[[ "$plan" == "en_US-ljspeech-medium en_US-ljspeech-medium.json pt_BR-cadu-medium pt_BR-cadu-medium.json pt_BR-jeff-medium pt_BR-jeff-medium.json" ]] ||
  bad "voice sets plan: $plan"

# --verify reports a model file whose checksum does not match (no network:
# a local file and a manifest row with a wrong checksum).
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
printf 'hello\n' >"$tmp/m.bin"
printf 'm 0000000000000000000000000000000000000000000000000000000000000000 6 MIT https://huggingface.co/x/y/resolve/0000000000000000000000000000000000000000/m.bin\n' >"$tmp/manifest"
if "$fetch" --manifest "$tmp/manifest" --dir "$tmp" --verify >/dev/null 2>&1; then
  bad "verify accepted a file with a wrong checksum"
fi

[[ $fail == 0 ]] || exit 1
echo "manifest-test: $rows models ok"
