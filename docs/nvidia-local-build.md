# Design note: building the NVIDIA module on the machine (optional)

Status: proposed, not implemented.

Today the NVIDIA kernel modules of basalt-nonfree are built and signed by
the project for each Fedora kernel and installed prebuilt
([nvidia.md](nvidia.md)). That stays the default. This note describes an
option a person may choose in addition: when a new kernel has no prebuilt
module yet, the machine builds the module for that kernel itself and signs
it with a key of its own, in the way akmods works. Nothing here changes
the default path.

## What the option would do

- Install a compiler, `kernel-devel` for each new kernel and the open
  module source of the installed driver version (the same source the
  prebuilt packages are built from, `packages/nvidia/source.conf`).
- Generate a module signing key on the machine, shaped as a CA as Fedora
  kernels require for the `.machine` keyring (secure-boot.md, "Why a CA"),
  and enroll its certificate as a MOK once, with the confirmation at the
  firmware console that every MOK needs.
- When a kernel arrives without a prebuilt module, build the module for
  it, sign it with the machine key, and let `kmod-nvidia-open` and the
  boot entry plugin treat it as that kernel's module.
- When the prebuilt module for that kernel is published, go back to it, so
  the machine follows the project's signed build again.

## Trade-offs

- A new kernel does not wait for the project's build and signing
  schedule: the machine takes it as soon as its local build succeeds.
- One more enrollment step per machine (the machine key as a MOK), unless
  the installer or Settings can do it in the same confirmation as the
  Basalt module CA.
- The signing key lives on that machine. Whoever can read it as root can
  sign modules that machine accepts; it has to be kept readable by root
  only, and removing the option should unenroll it.
- Build tools and kernel headers are installed on the machine, and each
  kernel update spends time and disk on a build.
- The kernel must still be held when the local build fails, so the display
  keeps working: the same guard as today (the dependency of
  `kmod-nvidia-open` and the boot entry plugin) has to cover a failed or
  unfinished local build, and the result has to be reported to the person.
- Locally built modules are not byte-identical to the project's, so a
  problem report has to say which module was running.

## Open questions

- How the installer enrolls keys today (`basalt-secureboot enroll-mok`,
  the Basalt module CA, a one-time password confirmed in MokManager) and
  whether the same flow could enroll a key generated on the machine, in
  one request with the CA, keeping the check code and the
  approval gate rules for `mok.enroll`.
- How Settings, Additional drivers offers the choice: off by default,
  with the trade-offs above in plain words, and how the assistant proposes
  and records it (a new action next to `driver.install`).
- How to fall back: from a failed local build to the held kernel, from the
  local module to the prebuilt one once it is published, and from the
  option back to the default (removing the build tools and the machine
  key, and unenrolling it).
- Whether the option is offered with Secure Boot off as well, where no
  enrollment is needed but module signature enforcement still is.
- Which existing tool runs the build (akmods, or a small Basalt hook in
  kernel-install), and how it interacts with the conflicts the packages
  declare against other NVIDIA packagings.
