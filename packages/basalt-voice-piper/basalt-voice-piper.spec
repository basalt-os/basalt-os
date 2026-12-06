# Basalt OS desktop voice, text to speech: the Piper speech synthesizer
# (piper1-gpl's C++ library and command line program) for the CPU only,
# built against Fedora's onnxruntime and espeak-ng. The voice service
# (basalt-voiced, in basalt-shell) runs it as a separate process and talks
# to it over a pipe (one JSON line per sentence in, the path of the WAV
# file it wrote out). No voice is packaged: basalt-voice-fetch downloads
# the voices of its manifest, and a person may add one of their own in
# Settings, Voice.
#
# Why this synthesizer (see README.md in this directory for the
# measurements): rhasspy/piper (MIT) is archived since 2025; its maintained
# successor is OHF-Voice/piper1-gpl, GPL-3.0-or-later, which since 1.5
# also has a C++ library (libpiper) and command line program with the
# same --json-input protocol the service already speaks. Every Piper
# compatible synthesizer phonemizes with espeak-ng, which is
# GPL-3.0-or-later itself, so the program is GPL in any case; it is a
# separate executable run as its own process, which leaves the Apache-2.0
# shell and voice service unaffected, and it is a package of its own with
# its own license tag.
#
# Built for basalt-testing by packages/basalt-voice-piper/build.sh (also
# from scripts/release/build-testing.sh); a minute in the container.

%global piper_version 1.8.0
%global debug_package %{nil}
%global piperdir %{_libexecdir}/basalt-voice/piper
# libpiper is private to the program (no soname, not a system library).
%global __provides_exclude_from ^%{piperdir}/.*$
%global __requires_exclude ^libpiper\\.so.*$

Name:           basalt-voice-piper
Version:        %{piper_version}
Release:        2%{?dist}
Summary:        Local text to speech for the Basalt OS desktop (Piper, no network)
# piper1-gpl (libpiper and the program): GPL-3.0-or-later. Bundled headers:
# nlohmann/json (MIT), uni-algo (MIT or public domain, "choose whatever
# you want": MIT taken). The Basalt files of this package: Apache-2.0.
License:        GPL-3.0-or-later AND MIT AND Apache-2.0
URL:            https://github.com/basalt-os/basalt-os
Source0:        https://github.com/OHF-Voice/piper1-gpl/archive/refs/tags/v%{piper_version}.tar.gz#/piper1-gpl-%{piper_version}.tar.gz
Source1:        README.md
Patch0:         piper-json-input-flush.patch

ExclusiveArch:  x86_64 aarch64
BuildRequires:  gcc-c++
BuildRequires:  espeak-ng-devel
BuildRequires:  onnxruntime-devel
BuildRequires:  binutils
# The phoneme data is Fedora's (espeak-ng-data), found next to the program
# through a symbolic link.
Requires:       espeak-ng%{?_isa}
Provides:       bundled(nlohmann_json)
Provides:       bundled(uni-algo)
# No Supplements: basalt-voice and basalt-shell recommend this package. dnf
# takes a Supplements of a package that is already installed as a weak
# dependency the person declined, and then leaves it out of the upgrade
# that brings the new Recommends (exclude_from_weak_autodetect).

%description
The text-to-speech program of the Basalt OS desktop's spoken answers:
Piper (piper1-gpl's C++ library and command line program), built for
the CPU only against the system's onnxruntime and espeak-ng. The
desktop's voice service (basalt-voiced, in basalt-shell) keeps one warm
process per voice and runs it without network access, in a confined
domain that reads only voice files and the phoneme data.

No voice is included. basalt-voice-fetch downloads the voices of its
manifest (voices trained on public-domain or CC0 data only); a person
may add a voice of their own in Settings, Voice, into their own data
directory.

%prep
%autosetup -p1 -n piper1-gpl-%{piper_version}

%build
# Upstream's CMake build downloads espeak-ng and a prebuilt onnxruntime
# at build time; the two files below are compiled against Fedora's
# instead (the same sources and include paths as upstream's targets).
cd libpiper
flags="%{optflags} -std=c++17 -fPIC -Iinclude -Isrc/main -Isrc/main/utils -I%{_includedir}/onnxruntime -DPIPER_VERSION=\"%{piper_version}\""
g++ $flags -shared %{build_ldflags} -o libpiper.so src/piper.cpp src/chinese_phonemizer.cpp -lespeak-ng -lonnxruntime
# An absolute run path, not $ORIGIN: the voice service starts the program
# through an SELinux domain transition (basalt_voice_tts_t), so it runs in
# secure-execution mode, where the loader ignores $ORIGIN and
# LD_LIBRARY_PATH.
g++ $flags %{build_ldflags} -o piper src/main/main.cpp src/main/utils/*.cpp -L. -lpiper -lonnxruntime -Wl,-rpath,%{piperdir}

%install
install -d %{buildroot}%{piperdir}
install -pm 0755 libpiper/piper libpiper/libpiper.so %{buildroot}%{piperdir}/
# The program looks for espeak-ng-data next to itself.
ln -s ../../../share/espeak-ng-data %{buildroot}%{piperdir}/espeak-ng-data
install -d basalt-licenses
install -pm 0644 COPYING basalt-licenses/piper1-gpl.COPYING
install -pm 0644 %{SOURCE1} basalt-licenses/README.basalt.md

%check
# The program starts and reports the version it was built from (its run
# path is the installed directory: the build root's library here).
export LD_LIBRARY_PATH=%{buildroot}%{piperdir}
test "$(%{buildroot}%{piperdir}/piper --version)" = "%{piper_version}"
# It refuses a missing voice with an error, not a crash.
if %{buildroot}%{piperdir}/piper --model /nonexistent.onnx --json-input </dev/null 2>/dev/null; then exit 1; fi
# The run path is the installed directory.
readelf -d %{buildroot}%{piperdir}/piper | grep -q 'R.*PATH.*\[%{piperdir}\]'

%posttrans
# The program runs in the voice service's text-to-speech domain only with
# the type basalt-shell-selinux gives it (basalt_voice_tts_exec_t).
# Installed before or with that module, the file may keep the label of the
# policy loaded when it was written.
if [ -x %{_sbindir}/selinuxenabled ] && %{_sbindir}/selinuxenabled; then
    %{_sbindir}/restorecon -R %{_libexecdir}/basalt-voice >/dev/null 2>&1 || :
fi

%files
%license basalt-licenses/*
%dir %{_libexecdir}/basalt-voice
%{piperdir}/

%changelog
* Sun Dec 06 2026 Basalt OS project <noreply@basalt-os.org> - 1.8.0-2
- No Supplements on basalt-voice: with it dnf left this package out of the
  upgrade of a desktop that already had basalt-voice.

* Fri Dec 04 2026 Basalt OS project <noreply@basalt-os.org> - 1.8.0-1
- First version: piper1-gpl 1.8.0's C++ library and command line program,
  built against Fedora's onnxruntime and espeak-ng, with stdout flushed
  after each output path in --json-input mode (the voice service's warm
  process reads it line by line).
- An absolute run path to its library: started through an SELinux domain
  transition, it runs in secure-execution mode, where $ORIGIN is ignored.
