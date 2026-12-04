# Desktop voice: basalt-voice

`basalt-voice` is the speech-to-text part of the desktop's push to talk.
The voice service itself (`basalt-voiced`, its SELinux domain
`basalt_voice_t` and the user unit `basalt-voice.service`) ships with
[basalt-shell](https://github.com/basalt-os/basalt-shell); see its
`docs/voice.md` for how push to talk, the skills and their security model
work.

On the desktop edition voice works out of the box: basalt-voice is
installed with the desktop, the voice service starts with each person's
session, and the first push to talk without a speech model offers the
model for the person's language on the voice card (Download, Not now),
with its size and where it comes from. Nobody runs a command; see
[models.md](models.md) for how the download is approved, confined and
recorded.

## What the package holds

- whisper.cpp's `whisper-cli`, built from the upstream release archive
  (version and SHA-256 pinned in `packages/basalt-voice/build.sh` and the
  spec) for the CPU only. Every x86-64 variant is built and the best one
  is picked at run time. Files live in `/usr/lib64/basalt-voice`
  (RUNPATH `$ORIGIN`), so they never shadow a system library.
- `basalt-voice-fetch`, the only program that downloads speech models
  (run by the desktop's confined download service after the person's
  consent, or by an administrator).
- `/usr/share/basalt-voice/models.manifest`, the list of models it may
  download.

No model is packaged. Fedora's `whisper-cpp` is not used: it ships the
library only (no `whisper-cli`) and pulls the ROCm runtime.

## Models: how they are fetched

The person never has to fetch a model. Push to talk offers the speech
model for the speech language (the session's language unless the person
chose one): English gets the `english` set (`ggml-base.en` and Silero
VAD), any other language the `multilingual` set (`ggml-base-q5_1` and
Silero VAD). Settings, Voice and assistant, downloads and removes any
speech model of the manifest. Either way, after the person chose
Download, the confined service of [basalt-models](models.md) runs
`basalt-voice-fetch` with a progress file the desktop shows; a download
cut by the network keeps its partial file and resumes when the network
is back. Administrators can also fetch models themselves (For
administrators, below).

- Each manifest row is `name sha256 size license url`. Every URL is
  pinned to a commit of the publisher's Hugging Face repository
  (`/resolve/<commit>/`), so a moved tag or branch cannot change what is
  downloaded.
- The download is https only (`curl --proto =https`). The file is written
  as `.part`, checked against the SHA-256 of the manifest, and only then
  moved into `/var/lib/basalt-voice/models` with its SELinux label. A
  mismatch deletes the file and fails.
- The voice service has no network at all (no inet sockets in its SELinux
  domain, `RestrictAddressFamilies=AF_UNIX` in its unit). Fetching is the
  only network step and it is never done by the service.

## Speech models and languages

Whisper models named `.en` understand English only. The others are
multilingual and are what a speech language other than English needs:

| Model | Download | Languages | Speech to text in the lab (10 vCPU) |
|---|---|---|---|
| `ggml-base.en`, `ggml-base.en-q5_1` | 141 MiB, 56 MiB | English | about 1.4 s per request |
| `ggml-small.en`, `ggml-small.en-q5_1` | 465 MiB, 181 MiB | English | |
| `ggml-base`, `ggml-base-q5_1` | 141 MiB, 56 MiB | multilingual | about 1.3 s (q5_1); the default multilingual model |
| `ggml-small`, `ggml-small-q5_1` | 465 MiB, 181 MiB | multilingual | about 3.8 s (q5_1), fewer mistakes on long dictation |
| `ggml-large-v3-turbo-q5_0` | 547 MiB | multilingual | slow on a CPU |

`ggml-base-q5_1` is the default for another language (`multilingual`
fetches it, and the desktop's Settings switch to it first): it is about
three times faster than `ggml-small-q5_1` and, in the lab, heard short
spoken commands better (it never took "escuro" for another word, the
small model did in 4 of 6 runs). `ggml-small-q5_1` makes fewer mistakes
on longer sentences, so it is the better choice for long dictation; an
administrator fetches it by name and a person chooses it in Settings.

Each person picks their own speech language, speech model and voice in
the desktop's Settings (Voice and assistant), within the administrator's
policy in `/etc/basalt/voice.conf` (`BASALT_VOICE_LANGUAGE`,
`BASALT_VOICE_ALLOWED_MODELS`, `BASALT_VOICE_MAX_MODEL_MB`); the voice
service checks every choice on every request. See basalt-shell's
`docs/voice.md` for the settings and the measurements.

## Licenses of the models

- Whisper (OpenAI weights, ggml conversions by whisper.cpp): MIT.
- Silero VAD v5.1.2 (ggml conversion): MIT.
- Piper voices: only voices trained on public-domain or CC0 data are
  listed: LJ Speech, Kristin and Norman (LibriVox readings), and John
  (fine-tuned from Kristin) in English; cadu and jeff in Brazilian
  Portuguese (below). Most other English Piper voices are trained on or
  fine-tuned from the "lessac" voice, whose dataset license does not allow
  redistribution in a product, and some are CC BY-NC-SA. They are not
  listed.

Portuguese: until November 2026 every Portuguese Piper voice was
fine-tuned from "lessac" or from "ryan" (CC BY-NC-SA data). At revision
0e65c26 of rhasspy/piper-voices (2026-12-04) the Brazilian voices cadu
and jeff are retrained (2026-11-09) from the "rdh" base model, which was
trained from scratch on a CC0 Flemish dataset (r-dh/dutch-vl-tts,
CC0-1.0), on the CC0 datasets of OHF-Voice/voice-datasets: CC0 data all
the way, listed as `cc0-data` at that revision only. Brazilian faber and
European tugão are now fine-tuned from hifi_tts_92 (Hi-Fi TTS, CC BY 4.0,
attribution required) and edresson from ryan: not listed. Most Spanish,
French, German and Italian voices are fine-tuned from lessac or ryan too.
A voice is added to the manifest only when its training data and its
base voice meet the rule above.

Every other voice of the public Piper catalog can still be used by a
person who chooses it: Settings, Voice, "Add a voice" lists the catalog
from a snapshot this package ships (`/usr/share/basalt-voice/catalog`:
the index and every model card at the same pinned revision, no voice),
shows the voice's license and dataset as its publisher wrote them, and
after the person confirms downloads it for that person only, into
`~/.local/share/basalt/voices` (basalt-shell, `docs/voice.md`). Basalt
never places such a voice in `/usr` or `/var` and never redistributes it.

`packages/basalt-voice/tests/manifest-test.sh` (run by `make ci-lint`)
fails when a row is not pinned, has no checksum, names a Piper voice
outside those allowlists (or a CC0 voice at another revision than the
one checked), when the default, multilingual, english-voice or
portuguese-voice sets of `basalt-voice-fetch` are missing or wrong, or
when the Whisper models come from more than one revision.

## Text to speech

Spoken answers use Piper with one of the voices above (or a voice the
person added for themselves), and only for answers in the voice's own
language. The synthesizer is the package `basalt-voice-piper`
(piper1-gpl's C++ program, GPL-3.0-or-later, built against Fedora's
onnxruntime and espeak-ng; `packages/basalt-voice-piper/README.md` has
the choice, the options left out and the measurements). basalt-voice
recommends it. Without a voice for the answer language, answers are shown
and not spoken, as before.

```sh
sudo basalt-voice-fetch english-voice     # en_US-ljspeech-medium (+ .json)
sudo basalt-voice-fetch portuguese-voice  # pt_BR-cadu-medium (+ .json)
sudo basalt-voice-fetch pt_br-jeff-medium # a voice by name, in any letter case
```

## Build

- `packages/basalt-voice/build.sh [OUT_DIR]` builds the binary and source
  RPMs in a Fedora container (a few minutes: it compiles whisper.cpp, and
  `piper-catalog` takes the catalog snapshot at the pinned revision, its
  index checked against a pinned SHA-256 and each model card against the
  index). `make rpm-voice` runs it.
- `packages/basalt-voice-piper/build.sh [OUT_DIR]` builds the synthesizer
  (a minute). `make rpm-voice-piper` runs it.
- It is part of the basalt-testing release set: `scripts/release/build-testing.sh`
  builds it next to basalt-shell (see `docs/publishing.md`). It is not built
  by CI.

## For administrators

Nothing here is needed on a desktop; these are for servers, images and
machines where downloads from the desktop are turned off
(`downloads = nobody` in `/etc/basalt/models.conf`).

```sh
sudo basalt-voice-fetch default      # ggml-base.en, Silero VAD, en_US-ljspeech-medium (+ .json)
sudo basalt-voice-fetch english      # ggml-base.en and Silero VAD (what push to talk offers for English)
sudo basalt-voice-fetch multilingual # ggml-base-q5_1 and Silero VAD: speech in other languages
sudo basalt-voice-fetch ggml-small-q5_1 # multilingual, slower: better for long dictation
basalt-voice-fetch --list            # every model of the manifest, size, license, present or not
basalt-voice-fetch --plan english    # what a download would fetch, machine readable (no root)
sudo basalt-voice-fetch --verify     # re-check the files already downloaded
sudo basalt-voice-fetch --remove ggml-small-q5_1
```

Exit status: 0 done, 3 the server could not be reached (the partial file
is kept and the next run resumes it), 4 checksum mismatch (the file was
deleted), 5 the model directory is not writable. With `--status FILE` it
writes its progress (state, model, bytes, total, error) for the desktop.
