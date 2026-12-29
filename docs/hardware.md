# Hardware

What Basalt OS needs, and what has been tested. This page describes
44.0-alpha.1; it changes with each release.

## Requirements

| | |
|---|---|
| Processor | 64-bit x86 (x86_64) |
| Firmware | UEFI. Legacy BIOS boot is not supported. Secure Boot can be on or off |
| Disk | at least 16 GiB for Basalt OS. Installing next to another system needs a GPT partition table and that much free space |
| Network | an internet connection during the install, because the Fedora packages are downloaded then. A wired connection is the simplest; Wi-Fi has to be joined in the live session first |
| TPM | a TPM 2.0 lets the encrypted disk unlock by itself at start. Computers without one have not been tested |
| Memory | we do not state a minimum yet: it has not been measured for this release |
| Install media | a USB stick larger than the image, or a DVD |

The live desktop runs from the USB stick, not from memory, so it can feel
slower than the installed system.

## Graphics

- The image carries the firmware that Intel, AMD and NVIDIA graphics need
  with the open drivers in the Linux kernel (i915, amdgpu,
  nouveau).
- The desktop effects (rounded corners, shadows, blur) are turned off on
  machines without a GPU.
- If the live desktop does not start on your graphics, pick "Install Basalt
  OS 44.0-alpha.1 (graphical installer, software rendering)" or the text
  installer in the boot menu. Both work without a GPU driver.
- The proprietary NVIDIA driver is not in the image. It is offered
  separately, through an opt-in channel, from Settings, Additional
  drivers, for GPUs of the Turing generation and newer ([nvidia.md](nvidia.md)).
  It may not be available yet for the newest kernel. Without it, the open
  nouveau driver is used.

## What was tested

44.0-alpha.1 was tested in virtual machines and on one laptop model.

The virtual machines: QEMU with KVM, UEFI firmware with Secure Boot on
and the Microsoft keys enrolled, an emulated TPM 2.0, one 64 GiB NVMe
disk, a virtio display at 1920x1080 drawn in software, and a wired,
emulated network. In them we checked the live session, an install that
erases the disk with encryption and TPM unlock, an install next to
another partition without encryption, the first login, updates,
snapshots and a rollback.

<!-- RELEASE: confirm the laptop test on the final image before merging, and keep
     the model out of this page. If it did not happen, change the first sentence
     to "only in virtual machines". -->

## What was not tested

Assume that anything on this list may not work, and tell us if you try it.

- Hardware in general: desktops and laptops other than the one model
  above, graphics acceleration on Intel, AMD or NVIDIA GPUs, hybrid
  graphics, high-density displays, several displays, touchpads,
  brightness keys, sound output and microphones, Bluetooth devices,
  webcams, fingerprint readers.
- Wi-Fi, in the live session and on the installed system.
- Suspend and resume. Battery life and power profiles.
- Booting from a real USB stick on the virtual machines (they used a
  virtual DVD drive).
- Firmware other than the one above: other Secure Boot key sets, Secure
  Boot with only Basalt's own keys, enrolling a machine owner key (MOK).
- Installing next to Windows, with or without BitLocker; next to another
  Fedora or another Linux system, and starting it from Basalt's boot
  menu with Secure Boot on (the firmware's boot menu can always start
  it).
- Reusing an existing `/home`, custom partitions, encrypting only
  `/home`, a boot passphrase, network unlock (Tang).
- The text installer and the software rendering installer entry.
- Languages other than English (US), and keyboard layouts other than US,
  including at the disk passphrase prompt.
- The Additional drivers page and the NVIDIA driver.
- The local language model, voice, the command bar, and the GNOME
  session that Basalt can fall back to.
- The Roll back button in Settings (the same rollback was tested from a
  terminal), and starting a snapshot from the boot menu on this image.
- An update of Basalt's own packages arriving through Settings: nothing
  newer than the image existed to install.
- Long-running use: days of uptime, memory over time, sleep of the
  display.
- Performance on modest computers.
