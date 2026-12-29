# Installing Basalt OS

This guide is for people who want to try or install the Basalt OS desktop
from the live image, starting with 44.0-alpha.1. The developer reference
for the installer is [installer.md](installer.md).

Basalt OS is pre-alpha. Use a virtual machine or a spare computer. An
install can erase the disk you pick, and a pre-alpha system can lose data.
Back up everything you care about before you start, also from the other
systems on the same computer.

## What you need

- A 64-bit x86 computer (x86_64) that starts in UEFI mode. Legacy BIOS
  boot is not supported.
- A disk of at least 16 GiB for Basalt OS. To install next to another
  system on the same disk, the disk must use a GPT partition table and
  have that much free space; make the room beforehand, from the other
  system.
- An internet connection during the install. Only Basalt's own packages
  are on the image; the Fedora packages are downloaded while installing.
  A wired connection is the simplest.
- A USB stick larger than the image. Everything on it is erased.

More about hardware, and what was and was not tested:
[hardware.md](hardware.md).

## 1. Download and verify

Download the image and its signed checksums from
[basalt-os.org/download](https://basalt-os.org/download/), then verify
them as described in [verify-download.md](verify-download.md). Do not
write an image that fails the check.

## 2. Write the image to a USB stick

These steps are for a Linux computer. Writing the image replaces
everything on the USB stick. Writing it to the wrong device destroys the
data on that device, and there is no undo.

Plug in the USB stick, then list the disks by their stable names:

```sh
ls -l /dev/disk/by-id/ | grep -v -- '-part'
lsblk -o NAME,MODEL,SERIAL,SIZE,TRAN
```

Find the line for your USB stick: its name starts with `usb-` and its
model, serial number and size match the stick (`TRAN` says `usb`). Use the
whole-device name, never a name that ends in `-part1` or another
partition number. If you are not sure which one it is, unplug the stick,
run the commands again and see which line disappeared.

Unmount anything the desktop mounted from the stick, then write the image.
Replace `usb-EXAMPLE_STICK_0123456789-0:0` with the name you found, and
check it twice before you press Enter:

```sh
udisksctl unmount -b /dev/disk/by-id/usb-EXAMPLE_STICK_0123456789-0:0-part1
sudo dd if={{ISO_FILE}} of=/dev/disk/by-id/usb-EXAMPLE_STICK_0123456789-0:0 bs=4M conv=fsync oflag=direct status=progress
sync
```

The first command fails harmlessly when nothing was mounted. Never use a
name like `/dev/sdb` here: those names can change between plugs and
reboots, and the `by-id` name says which device it is.

Any tool that writes a raw image to a USB stick works as well. The image
is a hybrid ISO, so it also boots from a DVD.

## 3. Boot the live image

1. Plug the USB stick into the computer you want to try Basalt OS on and
   turn it on.
2. Open the firmware's boot menu (a key shown at power on, often F12, F11,
   F8 or Esc, depending on the maker) and pick the USB stick. It must be
   the UEFI entry for the stick.
3. Secure Boot can stay on. The image starts through Fedora's signed boot
   chain and does not ask you to enroll any key.

The Basalt boot menu has three entries:

| Entry | What it does |
|---|---|
| Try Basalt OS 44.0-alpha.1 (live desktop) | the live desktop (the default) |
| Install Basalt OS 44.0-alpha.1 (graphical installer, software rendering) | the graphical installer without the desktop, for a computer whose graphics the live desktop cannot drive |
| Install Basalt OS 44.0-alpha.1 (text installer) | the text installer |

The live desktop logs in by itself as the user `basalt`. If something asks
for that user's password, it is `basalt`. Nothing you do in the live
session is kept after you turn the computer off.

## 4. Before you install

- Connect to the network. On a computer with Wi-Fi only, join the network
  from the live session's Settings, Network, before you start the
  installer: the installer's own network page sets up wired connections
  only.
- Check that the computer's clock is right in the firmware, roughly.
- Back up the data on the computer, including the other systems on it.

## 5. Install

Open the launcher and start "Install Basalt OS". The installer asks, in
this order:

1. Welcome. It shows what it found: the firmware type (UEFI), whether
   Secure Boot is on, whether there is a TPM 2.0. It also says that the
   Fedora packages come from the network.
2. Language, keyboard and time zone. The time zone is a text field that
   starts at `Etc/UTC`: type your zone, for example `America/Sao_Paulo` or
   `Europe/Lisbon`.
3. Where Basalt OS should be installed. Each disk is shown with its model,
   serial number, size and what is on it (other systems, encrypted
   volumes, data). No disk is picked for you, and picking one erases
   nothing yet.
4. Disk use:
   - Erase the whole disk.
   - Install alongside: every partition is kept and Basalt OS goes into
     the free space. This is preselected when the disk holds a partition.
   - Custom: reuse partitions you choose (an old Linux system, for
     example). Only those are formatted.
5. Home directories: a new `/home` on this disk (the usual choice), or an
   existing `/home` partition whose files are kept.
6. Partitioning: automatic (recommended) or manual sizes.
7. Disk encryption (LUKS2). On by default, for the whole system. You can
   also encrypt only a new `/home`, or nothing. With encryption, the TPM
   2.0 unlocks the disk at start while the Secure Boot configuration is
   unchanged, so you are not asked for a passphrase at every boot. You can
   add a boot passphrase as well.
8. System: the computer's name and the time zone.
9. Network, for a wired connection: automatic (DHCP), or a static
   address.
10. Repositories: `basalt` and `basalt-tools` are on. Leave them as they
    are.
11. Accounts: an administrator's user name and password. Fill them in:
    this is the account you log in with. SSH keys are optional.
12. Review. Before anything is written, the installer lists every step and
    every command it will run, and what happens to each partition of each
    disk: new, formatted, untouched. Read it. To start, type the disk's
    serial number exactly as shown.

The install takes about 10 to 15 minutes with a good connection. Long
steps show how long they have been running.

At the end the installer shows the recovery key, once. Write it down or
save a copy to another USB stick ("Save a copy to a USB stick"), then type
its first group to confirm that you have it. Keep it somewhere other than
this computer. Without the TPM unlock and without the recovery key, the
data on the disk cannot be read by anyone, you included.

Then the computer restarts. Remove the USB stick.

## 6. Secure Boot and keys

The installed system boots like Fedora does: the firmware checks Fedora's
shim, which checks Fedora's GRUB and kernel. The installer does not change
the firmware's keys and does not enroll anything, so Secure Boot keeps
working with the keys the computer came with, and another system on the
same computer keeps booting.

A key is enrolled only if you later install a driver that Basalt builds
and signs, such as the NVIDIA driver from Settings, Additional drivers.
Then Basalt's kernel module key is added as a machine owner key (MOK),
which needs one confirmation at the computer's console at the next start
(MokManager: Enroll MOK, Continue, Yes, the one-time password the page
shows, Reboot). Settings guides you through it. See
[secure-boot.md](secure-boot.md) for the details.

If the TPM stops unlocking the disk (after a firmware update, a change of
the Secure Boot settings or keys, or a cleared TPM), the boot stops at a
prompt that accepts the recovery key. After you are in, seal the TPM key
to the new state:

```sh
sudo basalt-tpm reenroll
```

## 7. First login

The Basalt login screen asks for your user name and password, and the
desktop starts. There is no setup wizard. Your browser may ask its own
first-run questions.

- `basalt status` in a terminal gives a short summary of the system's
  health.
- The local language model and the voice models are not installed.
  Basalt OS asks before it downloads them, from Settings, Assistant and
  AI, and Settings, Voice.
- To install applications, use `dnf` or Flatpak (Flathub is configured)
  from a terminal. There is no app store yet.

## 8. Updates

Settings, Updates and channels shows whether updates are available and
installs them. Check for updates runs without a password; installing asks
for your password. Updates that replace core parts of the system (the
kernel, the desktop, the package manager) are installed during a restart:
Settings counts down 60 seconds before it restarts, and you can cancel.

From a terminal:

```sh
sudo dnf upgrade --refresh
```

Every package change takes a snapshot before and after, whichever way you
update. The first update on a new install replaces Fedora's placeholder
OpenH264 package with Cisco's OpenH264 codec from Fedora's Cisco
repository, which is enabled by default, as on Fedora.

## 9. Snapshots and rollback

Settings, Snapshots lists the snapshots, what changed in each one, and has
Roll back for each of them. From a terminal:

```sh
snapper list                 # the snapshots, with numbers
sudo basalt-rollback 42      # make snapshot 42 the system again
sudo reboot
```

If an update leaves the system unable to start, choose "Basalt OS
snapshots" in the boot menu and pick the snapshot taken before that
update. It starts read-only with your data mounted; `sudo basalt-rollback`
keeps it, and the next start is back to normal.

A rollback changes the system only. Your home directory, logs, databases,
containers and virtual machines live in their own subvolumes and are not
rolled back.

## 10. The testing channel

Basalt OS gets its packages from the `basalt` channel, which is always on.
`basalt-testing` holds preview builds of Basalt components. It is off by
default. Preview builds can break things.

To turn it on or off: Settings, Updates and channels, the Basalt testing
card. Turning it on asks you to agree that preview builds can break
things, and a snapshot is taken before each update so you can go back.

From a terminal:

```sh
basalt channels                                                               # what is on
sudo basalt channels enable basalt-testing --consent preview-builds-1 --apply
sudo basalt channels disable basalt-testing --apply
```

Turning the channel off does not downgrade what it installed. To go back
to the packages of the `basalt` channel, roll back to a snapshot taken
before you turned it on, or ask for help through the feedback channels.

<!-- RELEASE: confirm that a fresh install of the final image has basalt-testing off
     (`basalt channels`). If the alpha ships following the testing channel, this
     section, the release notes and the download page must say so. -->

## 11. Removing Basalt OS

Back up what you want to keep from Basalt OS first. Once its partitions
are deleted, the data on them is gone.

If Basalt OS has the whole disk, install another system over it.

If Basalt OS is next to another system:

1. If you enrolled Basalt's module key (see Secure Boot and keys), queue
   its removal while Basalt OS still runs, and confirm it at the next
   start in MokManager:

   ```sh
   sudo basalt-secureboot unenroll-mok
   ```

2. Start the other system. With its disk tool, delete the partitions that
   Basalt OS created: its EFI system partition, its `/boot` partition and
   its system partition (encrypted, shown as LUKS). The installer's review
   named them; check their sizes and labels before you delete anything,
   and leave the other system's EFI system partition alone.
3. Remove the "Basalt OS" entry from the firmware's boot list, in the
   firmware settings or from a Linux system:

   ```sh
   sudo efibootmgr                                # find the number of the "Basalt OS" entry
   sudo efibootmgr --bootnum 0003 --delete-bootnum # use that number, not 0003
   ```

The other system then starts from the firmware's boot list as before.

## Getting help and reporting problems

- The form at [basalt-os.org/#feedback](https://basalt-os.org/#feedback),
  feedback@basalt-os.org, or `basalt feedback` from inside Basalt OS.
- Issues at https://github.com/basalt-os/basalt-os/issues.
- Known problems: [known-issues.md](known-issues.md).
