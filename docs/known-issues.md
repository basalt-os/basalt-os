# Known issues

Problems we know about in the current release, and what to do about them.
What was not tested at all is listed in [hardware.md](hardware.md). To
report something new, see the end of this page.

## 44.0-alpha.1

### General

- This is an alpha release for testers, for virtual machines and spare
  computers.
  The desktop edition is experimental, and the installer's review says so.
  It can break, and data on the computer can be lost. Back up first.

### Installing

- Installing needs an internet connection: the Fedora packages are
  downloaded during the install. Only Basalt's own packages are on the
  image.
- The installer's network page sets up wired connections only. On a
  computer with Wi-Fi only, join the network from the live session's
  Settings, Network, before you start the installer.
- UEFI only. The disk needs at least 16 GiB, and a GPT partition table
  to install next to another system.
- The live desktop has no install icon on the desktop or the dock. Start
  "Install Basalt OS" from the launcher.
- The time zone is a text field that starts at `Etc/UTC`. Type your zone
  (for example `America/Sao_Paulo`), or the installed system's clock shows
  UTC. To change it later:
  `sudo timedatectl set-timezone America/Sao_Paulo`.
- The live session runs on UTC and does not set its clock from the
  network. This does not affect the installed system, which keeps its
  time with chrony.

### Encryption and the TPM

- A firmware update, a change of the Secure Boot settings or keys, or a
  cleared TPM can make the TPM refuse to unlock the disk. The boot then
  asks for the recovery key. Keep the recovery key the installer shows,
  away from the computer. After you are in, `sudo basalt-tpm reenroll`
  seals the TPM key to the new state.

### Power

- Suspend and resume have not been tested.
- Hibernation is not available: the kernel's lockdown mode, which Basalt
  OS turns on, does not allow it.

### Graphics and drivers

- The proprietary NVIDIA driver is not in the image. It is opt-in, from a
  separate channel, and may not be available yet for the newest kernel.
  Without it, the open nouveau driver is used.

### Updates and software

- A manual `dnf upgrade` replaces Fedora's placeholder `noopenh264`
  package with `openh264`, Cisco's OpenH264 codec, from Fedora's Cisco
  repository, which is enabled by default, as on Fedora. The update check
  in Settings does not offer this change, so a system updated only from
  Settings keeps the placeholder.
- Settings, About shows the version of the desktop shell, not the version
  of Basalt OS. `cat /etc/os-release` shows the system version.
- There is no app store yet. Install applications with `dnf`, or with
  Flatpak from a terminal (Flathub is configured).

### Assistant and voice

- The local language model and the voice models are downloaded only
  after you agree, so the features that need them do nothing until then.
- With Portuguese (Brazil) as the language, some text is still in
  English, such as the output of `basalt status` and some of the
  assistant's fixed phrases.

## Reporting a problem

- The form at [basalt-os.org/#feedback](https://basalt-os.org/#feedback).
- E-mail to feedback@basalt-os.org.
- `basalt feedback` from inside Basalt OS: it shows exactly what will be
  sent and sends nothing until you say yes.
- An issue at https://github.com/basalt-os/basalt-os/issues.

Security problems go through private reporting, see
[SECURITY.md](../SECURITY.md).
