# basalt-voice-piper

The text-to-speech program of the Basalt OS desktop's spoken answers:
Piper, from [piper1-gpl](https://github.com/OHF-Voice/piper1-gpl) 1.8.0
(its C++ library `libpiper` and command line program), built for the CPU
against Fedora's `onnxruntime` and `espeak-ng`.

The voice service (`basalt-voiced`, in basalt-shell) starts it with the
first spoken answer and keeps one warm process per voice:

```
/usr/libexec/basalt-voice/piper/piper --model VOICE.onnx --json-input --output_dir $XDG_RUNTIME_DIR/basalt-voice
{"text": "One sentence.", "output_file": ".../tts-1-0.wav"}   ->   .../tts-1-0.wav
```

The program reads `VOICE.onnx.json` next to the voice and the phoneme data
from `espeak-ng-data` next to itself (a link to Fedora's
`/usr/share/espeak-ng-data`). It runs in its own SELinux domain
(`basalt_voice_tts_t`, from basalt-shell-selinux): it reads voice files and
the phoneme data, writes the WAV files in the voice service's runtime
directory, and has no network, no microphone, no other home access and
cannot run any program.

No voice is packaged. `basalt-voice-fetch english-voice` (or
`portuguese-voice`) downloads one from the basalt-voice manifest, and
Settings, Voice offers the same with one click; a person can also add a
voice of their own choice, for themselves only (basalt-shell,
`docs/voice.md`).

## Why this synthesizer

Criteria: maintained, a license that lets us build and ship it in our
repositories, CPU only, no network at run time, the protocol the voice
service already speaks (or a small adapter), fast to start.

| Option | Maintained | License | Fits the service | Rejected because |
|---|---|---|---|---|
| piper1-gpl 1.8.0, C++ `libpiper` and program (chosen) | yes (releases every few weeks, 1.9.0 on 2026-12-03) | GPL-3.0-or-later | yes: `--model`, `--json-input`, `--output_dir`, one output path per line; needs one flush (patch below) | |
| rhasspy/piper 2023.11.14-2, the last MIT release | no: archived in 2025 | MIT, but it links espeak-ng (GPL-3.0-or-later), so the program is GPL anyway | yes | unmaintained, and its phonemizer (piper-phonemize) is archived too; the MIT license gains nothing once espeak-ng is linked |
| piper1-gpl as Python (`python3 -m piper`) | yes | GPL-3.0-or-later | needs an adapter (no `--json-input` warm loop with output paths) | a Python runtime and onnxruntime wheels in the voice domain (about 190 MB of site-packages from PyPI); the C++ program of the same project does the job |
| sherpa-onnx 2.0.3 | yes | Apache-2.0 (with espeak-ng it would be GPL too) | no | it refuses an unmodified Piper voice ("'sample_rate' does not exist in the metadata"): every voice would have to be rewritten with its metadata first, and since 2.0 it no longer phonemizes with espeak-ng itself (an external phonemizer is needed) |

License: every Piper voice is driven by espeak-ng phonemes, and espeak-ng
is GPL-3.0-or-later, so any Piper-compatible program that phonemizes
itself is a GPL work. This one is a separate executable, run as its own
process and spoken to over a pipe: the GPL applies to it and not to the
Apache-2.0 shell or voice service that run it. It is a package of its own
with its own license tag (`GPL-3.0-or-later AND MIT AND Apache-2.0`: the
bundled nlohmann/json and uni-algo headers are MIT, this README is
Apache-2.0). onnxruntime (MIT) and espeak-ng come from Fedora 44 and get
Fedora's updates; nothing is downloaded at run time.

Build: upstream's CMake downloads espeak-ng from Git and a prebuilt
onnxruntime from GitHub while it builds. The spec compiles the same two
targets with `g++` against Fedora's libraries instead (espeak-ng 1.52 in
Fedora 44 has `espeak_TextToPhonemesWithTerminator`, the one call Piper
needed a fork for in the past).

Patch: `piper-json-input-flush.patch` flushes standard output after each
output path in `--json-input` mode. Without it the path stays in the stdio
buffer of the pipe and the warm process never answers. To be proposed
upstream.

## Measurements

Server CPU (Intel Xeon E5-2690 v4, 2.6 GHz, 2016) limited to 4 cores
with `taskset -c 0-3`, which is slower per core than a current laptop;
`en_US-ljspeech-medium` (63 MB), the 12-word sentence "The weather today
is sunny with a light breeze from the west." (about 3.6 s of audio):

| What | This package (Fedora onnxruntime 1.22.2) |
|---|---|
| cold: process start to the WAV written, one-word sentence (almost all of it is loading the voice) | 1.37 to 1.39 s |
| cold: process start to the WAV written, the 12-word sentence | 1.76 to 1.80 s |
| warm process: next sentence (11 and 8 words) | 0.49 s, 0.35 s |
| peak memory (maximum resident set) | 200 to 215 MB |
| `pt_BR-cadu-medium`, an 11-word Portuguese sentence, cold | 1.62 s (5.2 s of audio), 268 MB |

Through the voice service in a Fedora 44 VM (4 vCPU on the same server,
SELinux enforcing, the program in its own domain), Settings' Test with a
cold synthesizer, from the request to the first sound on the PipeWire
sink: 1.95 s for `en_US-ljspeech-medium`, 1.57 s for
`pt_BR-faber-medium`, 1.59 s for `pt_BR-cadu-medium`. The program writes
32-bit float WAV files; pw-play plays them as they are.

The voice service only pays the cold start once per session and voice:
the process stays warm, and an answer is spoken sentence by sentence (the
first sentence plays while the next is synthesized). Libpiper runs
onnxruntime with one thread, so speaking does not take the whole CPU.

Most of the cold start is onnxruntime creating the session: Fedora's
onnxruntime 1.22.2 takes 1.2 s for this voice, upstream's 1.32.0 wheel
0.4 s on the same CPU (measured with each library's Python binding). For
comparison, piper1-gpl's Python program with onnxruntime 1.32.0 from PyPI
spoke the 12-word sentence in 0.93 s cold (222 MB). Using Fedora's library
keeps the distribution's updates and builds from source; when Fedora
moves to a newer onnxruntime the first answer gets faster with no change
here.

## Files

| Path | What |
|---|---|
| `/usr/libexec/basalt-voice/piper/piper` | the program (`basalt_voice_tts_exec_t`) |
| `/usr/libexec/basalt-voice/piper/libpiper.so` | its library (private, found through the program's absolute run path: started through an SELinux domain transition, the program runs in secure-execution mode, where the loader ignores `$ORIGIN`) |
| `/usr/libexec/basalt-voice/piper/espeak-ng-data` | link to `/usr/share/espeak-ng-data` |

`packages/basalt-voice-piper/build.sh [OUT_DIR]` builds the RPM in a
Fedora container (source pinned by version and SHA-256).
