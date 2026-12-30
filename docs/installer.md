# Basalt OS installer

Status: pre-alpha, version 0.2.0. The kickstart installer
(`kickstart/basalt-server.ks` on the Fedora netinst ISO, see
[design.md](design.md#installer)) keeps working and remains the path for
complex storage and fully unattended mass installs.

`basalt-installer` is Basalt OS's own installer: one Go engine that
executes a declarative install plan, with three ways in.

| Frontend | Where | How it reaches the engine |
|---|---|---|
| Text wizard (`basalt-installer tui`) | the screen and the serial console | in process |
| Graphical installer (Quickshell, `basalt-installer-gui`) | the screen, in the cage kiosk compositor | local JSON API (`basalt-installer serve`) on a Unix socket |
| Plan file (`basalt-installer install --plan`) | scripts, CI | in process |
| Boot menu (`basalt.inst.plan=` with `basalt.inst.confirm=`) | unattended installs | the engine service; the text installers follow it |

Every frontend produces the same plan, shows the same preview and needs
the same confirmation; the engine checks everything again.

## Principles

- Preview first. Before anything is written, the engine generates the
  exact list of steps: every command line (an argv, never a shell
  string) and the full content of every file it writes. File system and
  LUKS UUIDs, the FAT volume ID and the machine ID are chosen at that
  moment, so the preview is the installation, not an approximation of it.
  The person reads it, then types the disk's name (`vda`, `nvme0n1`) to
  confirm the wipe. The install request names the preview's token; a plan
  changed after the preview is refused.
- Secrets never reach a log or the preview: passwords travel on a
  command's standard input, the boot passphrase in its environment, and
  both are scrubbed from any output line. The recovery key is captured
  from `systemd-cryptenroll --recovery-key` and goes to the frontend once;
  it is never written to a disk unless the person or the plan asks for a
  copy on a USB stick (see [The recovery key](#the-recovery-key)).
- One installation at a time per machine (a lock), even with the text
  installer on the serial port and the graphical one on the screen.
- The disk is probed again right before the first write; a disk that got
  mounted or opened in the meantime stops the installation.
- The engine runs in its own mount namespace (propagation from the host
  only), so the target's mounts never appear in, or get pinned by, the
  namespaces of running services.
- Rollback where possible: mounts, the open LUKS volume and the temporary
  key are undone in reverse order when a step fails or the person
  cancels. A wiped partition table cannot be restored; the summary says
  so plainly.
- An install log for audit: one JSON record per line, each with the
  SHA-256 of the previous one (`basalt-installer log verify FILE`). A copy
  goes into the installed system at `/var/log/basalt-installer/`, with the
  plan (secrets replaced) and a summary line in the kickstart's format.

## The plan

YAML or JSON, schema `basalt-install-plan/v1`; unknown fields are errors,
so a typo never falls back to a default silently. `basalt-installer plan
template` prints a commented plan; `packages/basalt-installer/examples/`
has one.

| Field | Default | Notes |
|---|---|---|
| `edition` | `server` | `desktop` is accepted and marked experimental: the server system plus the desktop package set (`basalt-desktop`, `basalt-shell-selinux`, `basalt-greeter-selinux`, `basalt-voice`, `basalt-models`, `basalt-llm`, `basalt-llm-selinux`; no model: the desktop asks the person before it downloads one, see [models.md](models.md)) and `packages.extra`; the graphical boot splash (`rhgb quiet plymouth.ignore-serial-consoles` on the kernel command line; the serial console keeps working and can also answer the disk passphrase) and the Basalt login screen. A server keeps the text boot and console login |
| `target.disk` | | the disk Basalt OS goes on |
| `target.wipe` | `false` | `true` erases the whole disk; `false` keeps every partition on it and installs into its largest free region (dual boot, GPT only); a plan for an empty disk must say `true` (the wizard sets it for an empty disk it suggests) |
| `target.esp` | none | with `wipe: false`, an existing EFI system partition to share (for example Windows'); by default Basalt OS gets its own in the free space. Refused when the firmware's boot entries show another Fedora's `EFI/fedora` on it |
| `target.system`, `target.boot` | none | with `wipe: false`, existing partitions of the disk the person chose to reuse (custom layout): they are formatted, nothing else is. Windows, NTFS, BitLocker, exFAT and EFI partitions, the adopted /home and mounted partitions are refused; a Linux file system or LUKS volume is accepted with a warning that its files are lost. Minimum 8 GiB (system) and 500 MiB (/boot) |
| `layout.mode` | `automatic` | `manual`: `esp_mib`, `boot_mib`, `root_gib` (0 = rest), `subvolumes` (root, home and var_log required) |
| `encryption.enabled` | `true` | LUKS2 under btrfs (ADR 0002) |
| `encryption.scope` | `system` | `system` (everything), `home` (a new /home partition of its own only: the system, `/etc`, the logs and `/var` stay unencrypted; the system partition is 64 GiB unless `layout.root_gib` says otherwise) or `none` (servers in a controlled place; same as `enabled: false`) |
| `home.existing` | none | adopt a partition that already holds home directories: `device`, `passphrase` (LUKS; checked before anything is written, never stored), `tpm2` (also enroll this machine's TPM, the passphrase keeps working). It is never formatted |
| `encryption.unlock` | `tpm2` | `tpm2` (sealed to PCR 7), `tang`, `tpm2+tang`, `recovery-only`; `tpm2_pcrs` must be `[7]` |
| `encryption.passphrase` | none | an extra key slot typed at boot (desktops) |
| `encryption.store_recovery_key` | `false` | `true` also leaves the key in `/root/basalt-recovery-key.txt` on the disk it protects (labs; the kickstart's `basalt.recovery-key=store`) |
| `encryption.recovery_key_media` | none | the label of a file system on a USB stick (removable or USB disk, FAT, exFAT, ext4, btrfs or XFS) that receives a copy of the key when the installation has succeeded; that counts as the acknowledgement, so nobody has to be there. The stick must be plugged in when the plan is validated |
| `profile` | `auto` | `minimal` on a virtual machine, `standard` on bare metal (same rule as the kickstart) |
| `hostname`, `timezone`, `locale`, `keymap` | `basalt`, `Etc/UTC`, `en_US.UTF-8`, `us` | the wizard starts from the live session (boot line `basalt.inst.locale`, `keymap`, `timezone`; the session's `LANG` and XKB layout; `/etc/locale.conf`, `vconsole.conf`, `00-keyboard.conf`, `localtime`), and a language suggests its keyboard and time zone (pt_BR: ABNT2, America/Sao_Paulo). `keymap` is a console keymap (`br`, `us-intl`, legacy names such as `br-abnt2` are accepted): `vconsole.conf` gets it with its XKB layout, so the initramfs uses it at the disk passphrase prompt, and `/etc/X11/xorg.conf.d/00-keyboard.conf` gets the XKB layout for the login screen. The locale's `glibc-langpack-<lang>` is installed |
| `hardware_clock` | `auto` | how the installed system reads the hardware clock: `auto` is local time when Windows is on a disk the installation keeps, UTC otherwise; `utc`, `local` (see Time and the hardware clock) |
| `lockdown` | `true` | `lockdown=integrity module.sig_enforce=1` on the kernel command line |
| `accounts.root` | locked | `ssh_keys`, `password` or `password_hash` |
| `accounts.user` | none | `name`, `password` or `password_hash`, `ssh_keys`, `admin` (wheel, default true), `home_dir` (default `/home/<name>`), `uid` and `gid` (the numbers of the files on an existing /home) |
| `ssh.enabled` | `true` for a server, `false` for the desktop | the SSH server: on, sshd is enabled and the firewall zone `basalt` lets SSH in; off, sshd is disabled (openssh-server stays installed; its preset would enable it) and `/etc/firewalld/zones/basalt.xml` lets nothing in. That file shadows the zone `basalt-release-server` ships in `/usr/lib/firewalld/zones`, so a later change to the shipped zone does not reach such a system; firewall-cmd changes it as usual. The graphical installer has a "Start the SSH server" choice, the review says whether it is on |
| `ssh.password_auth` | `false` | Basalt OS accepts public keys only; `true` adds a drop-in and a warning |
| `network.mode` | `dhcp` | `static`: `interface`, `address` (CIDR), `gateway`, `dns` |
| `repos.basalt.url` | `media` | the repository on the installer image, or an http(s) URL |
| `repos.basalt.installed_url` | `url` when it is http(s), else `https://obpkg.org/basalt` | what the installed system uses (`/etc/dnf/vars/basalt_repo_url`) |
| `repos.basalt.installed_tools_url` | `https://obpkg.org/basalt-tools` with the default repository, else `<installed_url>/tools` (a lab or mirror) | the basalt-tools repository of the installed system (`/etc/dnf/vars/basalt_tools_url`) |
| `repos.basalt.gpg_key` | the media's key | the repository key used during the installation; the preview says whether it is the OpenBasalt release key (fingerprint `3601734842BD4E482D19DE4AE4EED5ECA395B302`) or another one, such as a lab key. The installed system trusts the key that `basalt-release` ships |
| `repos.fedora.baseurl`, `updates_baseurl` | Fedora's mirrors | for a local mirror |
| `repos.testing` | `false` | `true` turns on `basalt-testing` (pre-release packages): read at install time from `basalt/testing` on the media when the media carries it, else from `<installed_url>/testing` (or https://obpkg.org/basalt-testing with the default repository), and turned on in the installed system with a dnf repository override. The live desktop's plan has it off; a development build of the live desktop puts a copy with `testing: true` on the media (docs/versioning.md, Release builds) |
| `repos.tools` | `true` | the `basalt-tools` repository that `basalt-release` ships stays enabled (metadata only, nothing installed unless chosen, ADR 0005); `false` turns it off with a dnf repository override |
| `repos.third_party.tui_tools` | `false` | opt-in: the tui-tools repository, a third-party repository signed by a separate key that Basalt OS does not hold. Its packages run as root when they are installed or updated, so the installer adds it only when the plan or the person turns it on (both installers show it unchecked). When it is on, the installer writes the repository with its key; the key's fingerprint is pinned in the installer and checked before it is written. The repository file carries `includepkgs=` with the package names tui-tools publishes (the tools, the `tui-tools` launcher, `tui-tools-all` and `headscale`), so dnf takes nothing else from it: a package signed by that key under another name, a system package for example, is invisible. `basalt-release` ships the same filter as a vendor override (`/usr/share/dnf5/repos.override.d/30-tui-tools-filter.repo`) for systems installed before the installer wrote it. The filter limits names only: a listed package can still declare `Obsoletes`, and its scriptlets run as root |
| `assistant` | `true` | `basalt-assistant` installed and its daemon enabled |
| `serial_console` | unset | `true` or `false` puts the kernel console (`console=ttyS0,115200n8`) and the GRUB menu on the first serial port or keeps them off it. Unset: a server always has it (consoles over a BMC); a desktop only when the installing machine has a real UART (`/sys/class/tty/ttyS0/type` is not 0; QEMU's port is 4). The 8250 driver creates ttyS0 on every PC, so without this check a laptop got a serial login that failed and restarted every 10 seconds. Systems installed before are repaired once by `basalt-release` 44-14 (see below) |
| `packages.extra` | none | more packages |
| `finish` | `reboot` | `reboot`, `poweroff`, `none` |

Validation reports errors (blocking) and warnings (shown in the review).
It rejects what this version does not handle and points to the kickstart:
partitions as targets, RAID members and md devices, multipath, iSCSI,
device-mapper devices, disks in use, BIOS boots, disks under 16 GiB, MBR
disks whose partitions should be kept.

## Storage choices

Owner decisions of 2026-10-04 (encryption scope, an existing /home, dual
boot); every frontend offers them and the plan records them.

- Next to other systems. When the chosen disk already has partitions, the
  wizard asks whether to erase it or to use its free space. With the free
  space, the preview's partition step names every partition that is kept
  and every new one with its exact sectors; the new partitions take the
  lowest free numbers inside the largest free region, nothing else on the
  disk is written, and a failure deletes only the new partitions. Basalt
  OS gets its own EFI system partition unless the plan shares an existing
  one (`target.esp`; then Fedora's boot files go into `EFI/fedora` on it).
  The firmware boot menu lists "Basalt OS" next to the other systems.
  Making room (shrinking Windows) is done beforehand, in Windows.
- Custom: reuse partitions. With the free space option, the person may
  also pick an existing partition of the disk for the system and one for
  /boot (an old Linux, for example). Those two are formatted; every other
  partition is left exactly as it is. Windows data (NTFS, BitLocker), EFI
  system partitions and the adopted /home cannot be picked.
- Over an interrupted installation. An installation cut off before it
  finished (power loss, a reset) leaves its EFI system partition, /boot
  and system partitions, and often no free space. Reusing that /boot and
  system (custom layout) also reuses its ESP. The installer mounts each
  ESP of the disk read-only: the one whose `EFI/fedora/grub.cfg` stub
  boots from the /boot being reused belongs to the system being replaced;
  failing that, the only ESP that holds no working boot loader (empty, or
  only `EFI/BOOT` and `EFI/fedora` without the stub: an installation cut
  off before its boot loader step, during the packages for example). That
  ESP is shared instead of a new one being made (the refusal of an ESP
  that holds another Fedora makes this one exception); one with another
  vendor's loader or a stub pointing elsewhere is never picked. The text
  installer reuses only a system partition (its /boot is always new), so
  this applies to the graphical installer and to plan files.
  The firmware boot entry step (`basalt-installer boot-entry`) keeps an
  identical entry the first attempt added instead of adding a second one.
- What the disks hold. The disk page shows each disk's model, serial
  number, size and what is on it: the systems named by the firmware's
  boot entries and Windows' partition types, LUKS and BitLocker volumes,
  NTFS and Linux file systems, EFI system partitions. No disk is
  preselected and picking one never erases it: the next screen asks. A
  disk with another system, an encrypted volume or data carries a warning;
  one where no partition table or known signature is found says that a
  headerless encrypted disk (plain dm-crypt, VeraCrypt) or a locked
  self-encrypting disk looks the same, and only Erase goes on from there.
- The same disk at install time. The confirmation word is the disk's
  serial number (the kernel name only for a disk without one; kernel
  names can change between boots). Right before writing, the installer
  probes again and refuses when the disk differs from the review in
  serial, WWN, model, size, partition table ID or any partition's number,
  ID, type, start or size, or when the adopted /home changed.
  `target.disk` may be a kernel path, `serial:SERIAL` or a
  `/dev/disk/by-id/` link.
- A shared ESP that already holds EFI/fedora (another Fedora) is refused:
  the preview mounts it read-only to look. The installer then makes its
  own ESP and the other Fedora stays in the boot menu.
- The review starts with what happens to each disk, with model and
  serial: the partitions that are new, FORMATTED (chosen for reuse),
  shared (the ESP), adopted (/home) and untouched, and every other disk as
  untouched. Before anything runs, a safety check reads every generated
  command and refuses the plan if one would write to anything else:
  `sgdisk` only adds the new entries on the target disk (the whole table
  only when the disk is erased), `wipefs`, `mkfs` and `cryptsetup
  luksFormat` only touch the new and the chosen partitions, key slots
  change only on the new volume (and on the adopted /home when its TPM
  enrollment is asked for), `efibootmgr` only adds an entry, and raw
  writers (`dd`, `blkdiscard`, `sfdisk`, `parted`, `mkswap` and others)
  are never used (`internal/steps/safety.go`).
- The other systems in the boot menu. Before GRUB's configuration is
  generated, every other EFI system partition (on the kept disk and on the
  other disks) is mounted read-only, searched for Windows' boot manager
  and other distributions' shim, GRUB or systemd-boot, and unmounted;
  `/etc/grub.d/35_basalt_other_systems` chainloads each one
  (`basalt-installer other-systems`). A Linux that boots through its own
  shim is started through its own `grubx64.efi` instead: a second shim
  started from Basalt's GRUB makes Basalt's shim halt the machine under
  Secure Boot (see "Other systems in Basalt's boot menu" in
  [secure-boot.md](secure-boot.md), which also has the fix for systems
  installed by 0.2.5 and older). Other file systems are never
  mounted: os-prober is not used, because it mounts btrfs volumes
  read-write. The firmware's own boot entries and their order are kept;
  `efibootmgr --create` adds Basalt OS at the front.
- Secure Boot and dual boot. Windows' boot manager is signed through the
  Microsoft Windows Production PCA 2011 (and the Windows UEFI CA 2023),
  other distributions' shim through the Microsoft UEFI CA 2011 (and 2023).
  The default path (MOK mode, `basalt-secureboot enroll-mok`) changes only
  shim's MOK list, never the firmware's db, so both keep booting. Custom
  db mode (docs/secure-boot.md) replaces db and refuses them unless those
  Microsoft certificates are put back in db; the installer reads the
  firmware's db and warns when a system it found would be refused.
- TPM unlock next to Windows. A Windows or firmware update that changes
  the Secure Boot keys or the revocation list (dbx) changes PCR 7: the
  next Basalt OS start asks for the recovery key and seals the TPM key
  again. The review says so when Windows is on the machine.
- What is encrypted. The whole system (default), only a new /home
  partition, or nothing. With "/home only" the wizard says what stays
  readable: the system, its settings, the logs and `/var` with containers,
  virtual machines and databases; the recovery key and the unlock method
  apply to the /home volume, which opens after the system has started.
  Memory is never swapped to a disk (zram only).
- An existing /home. The wizard lists the LUKS volumes and Linux file
  systems of the machine (not on a disk that is erased), asks for the
  passphrase once and opens the volume read-only to list who owns its
  directories; the new user gets the same name, uid and gid and, by
  default, a directory of its own (`/home/<name>-basalt`, editable), so the
  other system's settings stay apart. The installation checks the
  passphrase before it writes anything, mounts the partition on /home
  without formatting it, writes crypttab (the passphrase is asked for at
  boot, or also the TPM when chosen; the passphrase slot stays) and fstab,
  creates only the new user's directory and labels only that directory
  (and the /home mount point) for SELinux during the installation: the
  other files keep their contents, owners, attributes and change times,
  and the relabel of the new system never walks that /home (see What an
  installation does). The rest of the /home gets its labels from the
  installed system, once, in the background from the first boot (see
  Labels of a kept /home).

## Time and the hardware clock

The installed system keeps its time with chrony (the NTP service a
kickstart install gets from Anaconda), enabled from the first boot: with a
network, the first boot sets the right time within seconds. Before 0.2.6
the installer did not install it; `basalt-release-server` 44-13 requires
it, so those systems get it with their next update.

The hardware clock (RTC) is read as UTC, as on Fedora, except next to
Windows. Windows keeps the hardware clock in local time, and a system
that reads it as UTC is off by the time zone's offset (three hours behind
in Brasilia time) until something sets the clock from the network. A
clock behind the real time also makes dnf refuse repository signatures
made in the last hours ("not live yet"). So, when Windows is on a disk the
installation keeps (its boot entry, its partition types or BitLocker, the
same detection as the disk page), the review says so and the installation:

- writes `/etc/adjtime` with `LOCAL`, the file `timedatectl set-local-rtc
  1` writes: the installed system reads and writes the hardware clock in
  local time, so Windows and Basalt OS both show the right time;
- sets the installer's own clock from the hardware clock read as local
  time in the chosen time zone (`basalt-installer clock-from-rtc`, which
  reads it through sysfs and never writes it), so the package step does
  not run three hours behind.

`hardware_clock: utc` in the plan keeps UTC (for a Windows told to keep
UTC, `RealTimeIsUniversal`), `local` forces local time. Afterwards,
`timedatectl` shows the choice ("RTC in local TZ: yes") and `sudo
timedatectl set-local-rtc 0` or `1` changes it. An erased disk does not
count: the Windows that was on it is gone.

## What an installation does

The default plan generates about 100 steps; the golden preview in
`packages/basalt-installer/internal/steps/testdata/preview-default.txt`
lists them all. In order:

1. Disk: `sgdisk --zap-all`, `wipefs`, one `sgdisk` call for the GPT
   (EFI system partition 600 MiB, `/boot` 1 GiB, the rest for the system),
   `mkfs.vfat`, `mkfs.ext4`.
2. Encryption: a 64 character temporary key in memory, `cryptsetup
   luksFormat --type luks2`, `cryptsetup open`.
3. File systems: `mkfs.btrfs`, the subvolumes of the Basalt layout (the
   same as the kickstart's), every one mounted with `compress=zstd:1` so
   the system is written compressed.
4. Configuration read by package scripts: fstab, crypttab (with
   `tpm2-device=auto` when a TPM key is enrolled), `/etc/kernel/cmdline`
   (otherwise kernel-install would copy the live system's command line),
   `/etc/default/grub` (serial-first menu when the system has a serial
   console, see `serial_console`), machine ID, host name, locale,
   keymap, time zone, `/etc/adjtime` (see Time and the hardware clock),
   the Basalt repository URL.
5. Packages: `/dev`, `/proc`, `/sys` and a `/run` for the target, then one
   `dnf --installroot` transaction from the configured repositories:
   `@core`, the kernel, Fedora's signed shim and GRUB, the Basalt
   packages and the assistant, `dnf5-plugins` (so `dnf config-manager`
   works, as obpkg.org documents), without `fedora-release` and
   `fedora-logos`, and without firmware in the minimal profile. Packages
   and the Basalt repository metadata are signature checked.
6. System: SELinux enforcing, accounts and SSH keys, the SSH and network
   drop-ins, the `basalt-tools` URL (and an override when the plan turns
   it off) and, when the plan turns it on, the tui-tools repository
   (limited by `includepkgs` to the tui-tools package names), the Basalt
   boot splash (theme `basalt`, or `basalt-pt_BR` for a Portuguese
   locale), `multi-user.target` as the default target (what Anaconda
   sets for a server; systemd's own default is graphical; the desktop
   edition gets `graphical.target`), the same services the kickstart
   enables, and on the desktop edition `bluetooth.service` (Basalt's
   preset leaves it off for servers; bluez's unit starts only where
   there is an adapter, and airplane mode stays as `systemd-rfkill` saved
   it).
7. Boot loader: the ESP stub that points Fedora's signed GRUB at `/boot`,
   `grub2-mkconfig`, a firmware boot entry (the removable-media fallback
   path also holds Fedora's shim).
8. Unlock: `systemd-cryptenroll --tpm2-pcrs=7` (or Clevis for Tang), the
   optional passphrase, the recovery key, a check that slot 0 is the
   temporary key (token plugins off), then that slot is wiped and the key
   file deleted.
9. `dracut --regenerate-all`, `basalt-snapshots-setup
   --no-initial-snapshot` (no snapshot inside an installer; the first one
   is taken on the first boot), the install record, a full SELinux
   relabel with the target's own policy (`setfiles` in the target, given
   every subvolume, `/.snapshots` and `/boot` by name, because it does not
   cross into another file system on its own; append-only and immutable
   files lose that attribute for the relabel and get it back), then
   everything is unmounted and closed.

The relabel and the attribute scan before it follow one rule: they visit
the new system only. setfiles is given the system's starting points (`/`,
`/boot`, `/.snapshots`, every subvolume, and `/home` only when this
installation created and encrypted it) and does not cross into another
file system. Before it runs, the engine clears the append-only and
immutable attributes that would make setfiles fail (the assistant's audit
log), and that scan walks the same starting points, each without leaving
its own file system (`KeepAttrsIn`), and never enters `/boot/efi`,
`/proc`, `/sys`, `/dev`, `/run` or an adopted /home, which are also named
as never to be entered (`KeepAttrsSkip`). An adopted /home is therefore
never walked: only the new user's directory is labeled (`restorecon -R`)
and the mount point itself (`restorecon` without `-R`). The safety check
refuses a plan whose relabel or scan would reach further into it. Before
0.2.5 the scan walked the whole target, adopted /home included, opening
every file: hours on a home with millions of files, with no output. The
labels of the adopted /home itself are given by the installed system
after the installation (Labels of a kept /home); the installation only
writes the request for that pass.

The attributes are put back when the step ends, whether it succeeded,
failed or was cancelled (Cancel, SIGINT or SIGTERM to `basalt-installer
install`, or stopping `basalt-installer-api.service`, which cancels the
installation and waits for its rollback). A power loss during that step
cannot be handled: the install log lists every file whose attribute was
cleared, with the `chattr` command that restores it. Those files are part
of the new, unfinished system, which a new installation formats.

Long steps show that they run: the scan reports its count every 5
seconds, setfiles prints its count of labeled files (`-p`, shown every 10
seconds), the engine prints a line when a command has been silent for 30
seconds, and the text and graphical installers show how long the current
step has been running.

## Repairs of systems installed before

Some choices of older installers are corrected by a package update, once
per system, by `basalt-release` (44-14 and later) in its `%posttrans`.
Each repair only changes the desktop edition, never fails the
transaction, says what it did (dnf's output and the journal, tag
`basalt-release`) and records that it ran in `/var/lib/basalt-release/`
(the file says what it decided), so it never runs again and an
administrator who changes the setting back keeps it.

- Serial console (`basalt-serial-console-repair`). basalt-installer up
  to 0.2.6 put `console=ttyS0,115200n8` on every desktop's command line.
  On a machine where ttyS0 is not a UART (`/sys/class/tty/ttyS0/type` is
  0 or missing) that exact argument is removed, and nothing else on the
  line, from `/etc/kernel/cmdline`, `GRUB_CMDLINE_LINUX` in
  `/etc/default/grub`, the `options` lines of `/boot/loader/entries` and
  `kernelopts` in the GRUB environment block when it is there; the
  serial login of the running boot is stopped. GRUB's serial terminal
  lines are left as they are. A machine with a serial port keeps it.
- Bluetooth (`basalt-desktop-bluetooth`). `80-basalt.preset` disables
  `bluetooth.service`, right for a server. On the desktop edition the
  service is enabled (and started) when it is in that preset's default
  state, disabled with the preset saying disabled; a masked unit, or one
  disabled while its preset says enabled, is an administrator's choice
  and stays. The service starts only where there is an adapter, and
  `systemd-rfkill` restores each radio's last soft block at boot, so a
  computer left in airplane mode starts in airplane mode.

## Labels of a kept /home

Every file under a kept /home gets the SELinux label the policy assigns,
as `restorecon -R /home` gives it, without making the installation any
longer: the installed system does it once, in the background, from its
first boot.

Why the pass is needed. The files of a kept /home carry the labels the
system that wrote them gave them. Files written by a system that did
not label them (SELinux disabled, or files copied without their
extended attributes) have no `security.selinux` attribute at all, and
files labelled with a type this policy does not define count as
unlabelled too: both read as `unlabeled_t`, and a file created inside
such a directory inherits `unlabeled_t`. Programs of the user's own
unconfined session do not notice; every confined domain does (sshd
reading `~/.ssh`, containers, the confined agents, the terminal guard)
and is denied, and the assistant reports each denial. The home
directories themselves are labelled correctly (the installer labels
the mount point and the new user's directory, and the other system had
labelled its own), so only what lies below them is affected.

What the pass does (`basalt-home-relabel`, its unit
`basalt-home-relabel.service`, both in `basalt-release-server` 44-16 and
later, a subpackage of `basalt-release` that requires the same version
of it, so updating either updates both; the installer installs it on
every installation, desktop and server editions alike, and so does the
server kickstart):

- It labels every entry under /home with `restorecon -R`, without `-F`:
  an entry whose type is not the policy's default (no label,
  `unlabeled_t`, a type the policy does not know or does not give it)
  gets the default; types the policy lists as customizable (for example
  `container_file_t` on a volume a container uses) and the SELinux user,
  role and level of entries that already have a valid type stay as they
  are. So no label becomes broader than the policy's default, and a
  setup that works keeps working. Contents, owners, modes and the other
  attributes are never changed and nothing is deleted (setting a label
  updates an entry's change time, as any relabel does). Other file
  systems mounted below /home are entered only when they carry SELinux
  labels; `/home/.snapshots` is left out; an immutable entry cannot be
  labelled and is listed in the state directory's `errors`.
- The home directory of a user that is not an account of the new system
  (another name or uid) gets the policy's default home directory rules:
  any directory directly under /home is `user_home_dir_t` and what lies
  below it `user_home_t` (`ssh_home_t` for `~/.ssh` and so on), the
  same labels as a known user's home. Nothing needs to be registered
  with `semanage login`; adding the account later changes no label.
- It runs at idle CPU and IO priority (`Nice=19`, `CPUSchedulingPolicy=idle`,
  `IOSchedulingClass=idle`) as a `Type=exec` unit: the boot does not
  wait for it and the programs that run meanwhile keep their share of
  the disk. Running programs see no other change than the labels.
- Resumable: /home is split into parts (/home and its entries first, so
  the home directories are right at once and new files in them inherit
  the right label; then each directory one level below a home directory
  with its tree, and the remaining files of each home directory).
  Finished parts are recorded; a pass that is stopped (shutdown, reboot,
  `systemctl stop`) carries on from the part it was in at the next boot.
  Checking an entry that already has the right label only reads it, so
  repeating a part is cheap and safe.
- Visible state: `systemctl status basalt-home-relabel` (a status line
  with the parts done, the entries checked and, on ext4 or xfs where the
  number of used inodes is known, the time left), `/usr/libexec/basalt-release/basalt-home-relabel status`,
  the journal (tag `basalt-home-relabel`) and
  `/var/lib/basalt-release/home-relabel/`: `pending` while a pass is
  due, `state` (progress), `units.done`, `done` once it finished (time,
  entries, parts with errors). After `done` it never runs again.

Who asks for it:

- The installer (0.2.9 and later), when the plan keeps a /home: it
  writes `/var/lib/basalt-release/home-relabel/pending` into the new
  system. The installation itself still never walks the kept /home, so
  its time does not depend on the size of that /home. A plan with a new
  /home writes nothing and the unit is skipped at every boot.
- The package update, for systems installed before: the `%posttrans` of
  `basalt-release-server` 44-16 and later runs `basalt-home-relabel
  schedule`, which on a running system with no finished pass takes a
  cheap sample of /home (up to 2000 entries at each of the first three
  levels below /home, checked with `restorecon -n -v`, a second or less)
  and, when some sampled entries lack the policy's label, writes
  `pending` and starts the unit without waiting. A clean sample changes
  nothing; it is taken again at the next update of the package until a
  pass has finished once. An unlabelled tree deeper than the sample
  reaches is labelled by running the pass by hand: `sudo touch
  /var/lib/basalt-release/home-relabel/pending && sudo systemctl start
  basalt-home-relabel`.

Cost, measured in the lab (`install-test.sh kept-home-labels`, a VM
with 4 vCPUs on an SSD host, ext4 /home, cold guest cache after a
reboot): 250000 entries took 18 seconds, 1000000 entries 68 seconds
(about 15000 entries a second). The pass is bound by CPU (65 of those 68
seconds were CPU time, spent matching each path against the file
contexts) and reads about 280 bytes per entry (282 MB in 68700 read
operations for the million entries; 2.3 MB written). Extrapolated: 5
million entries take about 6 minutes of CPU on a comparable core; on a
rotating disk the reads dominate, roughly 70 random reads per thousand
entries, so at about 150 reads a second a million entries take about 8
minutes and 5 million about 40, longer while other programs keep the
disk busy (they come first). The pass only reads an entry that already
has the right label, so a second pass over a labelled /home costs the
same reading and almost no writing. The idle IO class takes effect with
an IO scheduler that honors priorities (BFQ); with `none` or
`mq-deadline` (the usual choice for NVMe) the pass is held back by its
CPU priority only. The installation is not slower: the request is one
small file (the relabel step of an install that keeps a /home took 1.2
seconds, as with a new /home).

## The recovery key

It is shown once, by the frontend, grouped for reading, and the person
types its first group to confirm they stored it; only then can the
installer reboot. Before that, the person can write a copy to a USB stick:
ctrl+o in the text installer, "Save a copy to a USB stick" in the
graphical one. The file (`basalt-recovery-key-<host>-<time>.txt`, the key on
a line of its own and what it is for) goes to a writable file system on a
removable or USB disk, never to the installer media; a copy is not an
acknowledgement, the first group is still typed.

Nothing writes it to a disk otherwise. The exceptions are explicit: the
plan names a USB stick (`encryption.recovery_key_media`, written when the
installation has succeeded, and then no acknowledgement is asked), the plan
asks for the old behavior (`store_recovery_key`, the key next to what it
protects), or a non-interactive install names a file
(`--recovery-key-out`, which takes precedence). The engine forgets the key
after the acknowledgement.

The kickstart installer follows the same rule (`basalt.recovery-key=` in
`kickstart/basalt-server.ks`): by default the key is shown on the console
and the installation waits until its first group is typed there, and
`save` writes a copy to a USB stick first; `media:LABEL` writes it to a
USB stick without asking (checked before the disk is touched); `store`
(labs, CI) leaves it in `/root`.

## The live installer image

`packages/basalt-installer/live/` builds it with mkosi; `make live-iso`.

- mkosi installs a Fedora 44 system with `basalt-release`,
  `basalt-logos`, the installer, its GUI and the storage, TPM and Clevis
  tools into a directory, from Fedora's repositories and the signed
  Basalt repository.
- The tree becomes `LiveOS/squashfs.img`, an EROFS image whose SELinux
  labels come from the image's own policy (`mkfs.erofs --file-contexts`;
  the build host's labels play no part, and the build reads a few labels
  back from the image to check). A generic dracut initramfs with
  `dmsquash-live` finds the medium by its label, copies the image to
  memory (`rd.live.ram=1`) and boots it under a tmpfs overlay, the way
  Fedora's live media boot: the installer runs from memory and the medium
  can be removed.
- The ISO's EFI system partition image holds Fedora's signed shim (as the
  removable-media loader), GRUB and MokManager, taken unmodified from the
  tree; the kernel is Fedora's signed one. It boots with Secure Boot on
  and enrolls nothing. UEFI only, hybrid (optical or USB).
- The Basalt repository travels on the media (`/basalt/repo`); Fedora
  packages come from the network, as with the netinst.
- The serial console always gets the text installer. The screen gets the
  graphical installer when a display device exists, otherwise the text
  one; the boot menu can force either (`basalt.inst.ui=tui|gui`). The
  graphical installer runs as an unprivileged session user that may only
  talk to the engine's socket (checked with `SO_PEERCRED`); the engine
  runs as root. There is no root shell: root's password is locked and
  nothing logs it in. For debugging only, `basalt.inst.debug-shell` on the
  boot line logs root in on tty2 and on the second serial port (off by
  default, never on a release image's boot menu).
- The live system runs SELinux enforcing (targeted policy, `enforcing=1`
  on the command line: a live system that cannot load its policy does not
  boot). The engine, `/usr/bin/basalt-installer`, runs in `install_t`,
  the domain Fedora's policy gives Anaconda, bootc and rpm-ostree: it may
  write labels that only the installed system's policy knows (the
  assistant's types, for example), which a domain without `mac_admin`
  could not. There is no Basalt policy module for the installer (owner
  decision, 2026-10-04): the binary's `install_exec_t` label comes from a
  live-only `file_contexts.local` entry, and Fedora's policy starts it in
  `install_t` from a service (`init_t`) or a root login (`unconfined_t`).
  From any other domain (the systemd debug shell runs in `initrc_t`) the
  engine refuses to start and says to use `systemd-run --pty --wait`. The
  graphical session (cage and Quickshell) runs as an ordinary unconfined
  service of the unprivileged session user. The installed
  system is labeled with its own policy by `setfiles` and is enforcing
  from its first boot. Why not the earlier cpio-as-initramfs design: the
  kernel's initial root file system (`rootfs`) gets one fixed label for
  every file from the policy (`genfscon rootfs / root_t`), so a system
  running from it can only run with SELinux off.

Why mkosi and not lorax: lorax builds Anaconda's environment (or a
livemedia-creator live image through Anaconda itself), which is exactly
the stack this installer replaces; mkosi builds a plain system from
packages, declaratively, in minutes, and its directory output is all the
ISO needs. mkosi has no ISO output, so the script assembles the ISO with
xorriso around Fedora's signed boot files. Why not mkosi's own boot
loader and UKI: they would need our own Secure Boot signature (shim
review, ADR 0008); Fedora's signed chain needs none.

Hardware and the boot menu:

- Network firmware is on the image, so the network cards and Wi-Fi chips
  whose drivers load firmware work during the installation:
  `linux-firmware` (Broadcom NetXtreme, Chelsio, Intel ice, Marvell,
  Mellanox and other wired cards) and the vendor packages
  `realtek-firmware`, `iwlwifi-mvm-firmware`, `iwlwifi-mld-firmware`,
  `iwlwifi-dvm-firmware`, `atheros-firmware`, `brcmfmac-firmware`,
  `mt7xxx-firmware`, `nxpwireless-firmware` and `qed-firmware`, with
  NetworkManager's Wi-Fi support. `n` on the text installer's welcome
  screen opens `nmtui` to join a Wi-Fi network or set an address.
- GPU firmware is not on the installer image: its graphical installer
  draws in software (pixman) on whatever display the kernel brings up,
  with or without a GPU driver. The live desktop image carries it (see
  below).
- Several displays: the graphical installer runs in the cage kiosk
  compositor, which would stretch its one window across every display.
  Before the installer starts, `gui-session` picks one (the internal
  panel of a laptop when there is one, else the largest display), turns
  the others off through `wlr-randr` (they stay dark until the installer
  ends) and, on a high-density panel, scales it so text is readable: the
  largest of 2, 1.75, 1.5 and 1.25 that is at most the panel's density
  over 96 dpi and still leaves 1280x768 logical pixels. The choice is in
  the journal (`journalctl -u basalt-installer-gui`).
- The GRUB menu reads keys from the firmware console only: UEFI firmware
  that copies its console to a serial port (OVMF, BMC serial over LAN)
  passes the port's keys there, and GRUB reading the port as well garbled
  typed boot line edits. With the graphical theme on a screen, the screen
  shows it and the serial port the text menu; without it the text menu
  goes to the firmware console alone, because GRUB writing to the port as
  well showed every line twice on redirecting firmware. Firmware that does
  not redirect then shows the menu on the screen only; the default entry
  boots after the timeout and the installer runs on the serial console
  either way.

Kernel command line options of the live image: `basalt.inst.repo=URL`,
`basalt.inst.installed-repo=URL`, `basalt.inst.hostname=`,
`basalt.inst.unlock=`, `basalt.inst.finish=`, `basalt.inst.plan=PATH|URL`
(start from a plan file), `basalt.inst.plan.sha256=HEX` (the plan's
checksum, see below), `basalt.inst.confirm=SERIAL` (see below),
`basalt.inst.ui=auto|tui|gui`, `basalt.inst.debug-shell`. A plan at
`basalt/plans/default.yaml` on the media (`LIVE_PLANS` when building) is
the starting point when the boot line names none.

### A plan from the boot menu, and unattended installs

`basalt.inst.plan=` alone fills in the wizard: every screen shows the
plan's values (the welcome screen names the plan, or says why it could not
be read), and the person still reviews the steps and types the disk's
serial number.

An installation without questions needs the boot line to name the disk it
erases as well, the way a person types it in the wizard:

```
basalt.inst.plan=https://plans.example.org/web01.yaml basalt.inst.confirm=S4EWNX0R123456
```

(the disk's serial number, `lsblk -o NAME,MODEL,SERIAL`; the kernel name
only for a disk without a serial). Then the engine service
(`basalt-installer serve`) loads the plan, checks that
`basalt.inst.confirm` is the confirmation word of the plan's
`target.disk`, makes the
preview and installs; the screen and the serial console show the text
installer following it (`basalt-installer tui --attach`). When the
confirmation names another disk, or the plan cannot be read or is not
valid, nothing is written: the wizard opens with the plan and says why.
Without `basalt.inst.plan`, the confirmation applies to the plan on the
media. The recovery key is still shown and must be acknowledged on one of
the consoles, unless the plan writes it to a USB stick
(`encryption.recovery_key_media`); then the plan's end action runs by
itself.

### Where the plan comes from

A plan sets root's SSH keys, password hashes and repositories, so the
installer only takes one it can trust:

- a path on the live system or the media is read as is;
- an `https://` URL is fetched with the certificate checked; a redirect
  must stay on https and on the same host and port;
- a plain `http://` URL is refused unless the boot line also carries the
  plan's SHA-256, for a PXE or lab network without TLS:

```
basalt.inst.plan=http://192.0.2.1/plans/web01.yaml basalt.inst.plan.sha256=<sha256sum of web01.yaml> basalt.inst.confirm=S4EWNX0R123456
```

`basalt.inst.plan.sha256` may be given with a file or an https URL too.
When it is given, the plan is checked against it before it is read, and
redirects are allowed (the content is pinned). A plan larger than 1 MiB,
a checksum that is not 64 hexadecimal digits, a checksum that does not
match, or a redirect that leaves https or the host is refused at once,
without retries: the console says why, and nothing is written.

## The live desktop image

`LIVE_PROFILE=desktop` (`make live-desktop-iso`) builds a live system for
trying the desktop edition, from the same tooling: the installer image plus
the files in `packages/basalt-installer/live/desktop/`.

- Packages: `basalt-desktop` (the Basalt shell on SwayFX, the Basalt login
  screen on greetd (basalt-greeter), portals, PipeWire, fonts, themes, foot, Files, Text Editor and
  Firefox) and the assistant, from the media repository, which must hold
  them (the shell is built in its own repository); Fedora packages come
  from Fedora's repositories with their updates, so the image ships the
  current ones (selinux-policy among them).
- A live user, `basalt` (password `basalt`, in `wheel`), starts the Basalt
  session at boot (greetd's initial session); logging out leads to the
  login screen. The graphical installer is an app of the session
  ("Install Basalt OS"): the engine's API service allows that user. The
  serial console still gets the text installer, tty2 a login prompt (no
  root shell).
- GPU firmware: `intel-gpu-firmware`, `amd-gpu-firmware` and
  `nvidia-gpu-firmware`, which `linux-firmware` only recommends and the
  image installs no weak dependencies. Without them the session cannot
  start on real hardware: i915 declares recent Intel GPUs wedged when the
  GuC firmware is missing, amdgpu does not probe, and nouveau has no GSP
  firmware for NVIDIA RTX 20 and later (a machine whose only GPU is NVIDIA
  would have no driver at all). Virtual GPUs need no firmware, so a VM
  never shows the problem; the build fails instead when the image lacks
  the Intel GuC and Alder/Raptor Lake-S DMC files, an amdgpu file or the
  nouveau GSP files for Turing, Ampere and Ada. The NVIDIA firmware is
  the largest part (about 100 MiB of the ISO, two GSP releases for two
  GPU families; Intel about 14 MiB, AMD about 30 MiB). An installed
  system on the standard profile gets the same three packages from
  `linux-firmware`'s weak dependencies, which the installer installs; the
  minimal profile has no firmware.
- The boot menu has three entries: the live desktop (the default), the
  graphical installer with software rendering (`basalt.inst.ui=gui`) and
  the text installer (`basalt.inst.ui=tui`). The installer entries start
  the installer on the screen instead of the login screen
  (`greetd.service` and `basalt-installer-ui.service` carry kernel
  command line conditions), so a machine whose GPU the live session
  cannot drive can still be installed. The graphical installer runs there
  as the live user, the one the engine's API allows on this image.
- It runs from the medium (no `rd.live.ram`, a desktop image is too large
  to copy to memory on modest machines), boots `quiet`, and keeps SELinux
  enforcing and Fedora's signed boot chain like the installer image.
- The image stores every file as root (`mkfs.erofs --all-root`, so the
  build sandbox's ID mapping never reaches it); the build lists the
  packaged files that belong to other users (`/usr/lib/basalt-live/owners.list`)
  and `basalt-live-owners.service` gives those and the live home their
  owners back before anyone logs in. Only those few files are copied up
  into the overlay, which lives in memory.
- A plan at `basalt/plans/default.yaml` (from `live/desktop/plans/`, or
  `LIVE_PLANS`) with `edition: desktop` makes the installer install the
  desktop edition: its package set comes with the edition (voice, the
  consented model downloads and the local model service included),
  `packages.extra` adds to it. `repos.testing` is false in a release
  image and true in a development build (`LIVE_TESTING`, default on for
  the desktop with `BASALT_STAGE=dev`): then the media carries
  basalt-testing and the live and installed systems have it on.
- "Install Basalt OS" is the first icon of the live user's dock (the dock
  settings written for the live user, ahead of the dock's defaults), as
  well as an app in the launcher. Its window is its own icon's in the
  dock: the entry sets `QS_APP_ID=basalt-installer` (the window's app id
  from Quickshell 0.3 on), and with Quickshell 0.2.1, whose windows all
  say `org.quickshell` like Settings', the shell's dock goes
  by the unit and program of the window's process.

## Building

```sh
make rpm-installer     # basalt-installer, basalt-installer-gui, source RPM
make installer-test    # go vet + go test in a container
make repo              # sign and publish (with the other packages)
make live-iso          # build/live/basalt-os-<version>-server-x86_64.iso
make live-desktop-iso  # build/live/basalt-os-<version>-desktop-x86_64.iso
```

Images are named as in [versioning.md](versioning.md):
`basalt-os-<version>-<edition>-<arch>.iso`, the version taken from
`VERSION`, `BASALT_STAGE` (default `dev`) and `BASALT_BUILD` (default
today, UTC), for example `basalt-os-44.0-dev.20261005-server-x86_64.iso`;
`LIVE_NAME` adds a suffix for test variants (`-lab`). Each build rewrites
`build/live/SHA256SUMS` over the images of that version.

`LIVE_SOURCE=obpkg` builds from the published repositories instead of
`REPO_DIR`: `scripts/release/mirror-published.sh` mirrors
https://obpkg.org/basalt (and, for the desktop, basalt-testing)
byte-identical after checking the metadata signature and every checksum,
mkosi installs from that mirror with `gpgcheck` and `repo_gpgcheck`, and
the media carries it as `basalt/repo` and `basalt/testing`. Such an image
holds only packages signed with the OpenBasalt release key:

```sh
LIVE_SOURCE=obpkg make live-iso
LIVE_SOURCE=obpkg make live-desktop-iso
```

`LIVE_SOURCE=staging` builds from a signed tree that is not published
yet: `LIVE_STAGING_DIR` is the OUT_DIR of `scripts/release/sign.sh` for
the basalt channel, checked against its `SIGNED-OK`, and
`LIVE_STAGING_KEY` the key file dnf checks it with (default the release
key; for a dry run signed with `--test-key`, the test key and the release
key in one file). That is how a release candidate is built and tested
before the channel is promoted:

```sh
BASALT_STAGE=alpha.1 LIVE_SOURCE=staging LIVE_STAGING_DIR=/tmp/promote-out make live-desktop-iso
```

The live menu needs `basalt-grub2-theme` 0.2.0 or later in the
repository: 0.1.0 looked for the theme next to GRUB on the EFI image and
loaded font files, which Fedora's signed GRUB refuses under Secure Boot,
so the screen showed the plain text menu. The build stops when the image
has no theme or an older one.

Go toolchain: the text installer is built on
[tui-kit](https://github.com/tui-tools/tui-kit) as a module dependency, so
it shares the preview, confirm and run look of every tui-tools program.
tui-kit needs Go 1.27; Fedora 44 ships 1.26. `go.mod` names the Go
release (`go 1.27.4`, the first 1.27 release without the known standard
library vulnerabilities the installer reaches, and the oldest Go that may
build it) and `build.sh` puts that official release, checked
against the SHA-256 pinned in `scripts/go-toolchain.conf` (shared with
basalt-agent, basalt-assistant, basalt-shell and cotty), first in the
container's PATH. `go mod vendor`
(verified against `go.sum`) makes the vendor tarball that is the RPM's
second source; rpmbuild runs offline (`GOPROXY=off`, `GOTOOLCHAIN=local`).
Nothing is vendored into the repository.

## Testing

- Unit tests: plan validation (every rule), step generation (order,
  exact commands, the golden preview, secrets never in the preview, the
  pinned tui-tools key), the engine (rollback in reverse, cancellation,
  optional steps, the lock, the log chain, secrets scrubbed), the API
  (peer checks aside: stale tokens, the typed confirmation, the recovery
  key acknowledgement before the reboot, history without the key).
- Lab (`make lab-installer-iso lab-installer-tui lab-installer-gui`): a
  QEMU/KVM VM with Secure Boot (Microsoft and Red Hat keys) and swtpm boots
  the live ISO; the text installer is driven over the serial console like
  a person (every screen, the review, the typed disk name, the recovery
  key read off the screen and acknowledged); the graphical installer is
  clicked through with QMP and photographed page by page. Then the
  kickstart boot test's checks (`scripts/ci/vm-test.sh`,
  `INSTALL_MODE=external`) run on the installed disk: unattended TPM
  unlock, os-release, the profile, Secure Boot, SELinux enforcing with 0
  denials, LUKS slots and PCR 7, snapper around dnf, the rollback dry
  run, the assistant, sealed audit rotation, a reboot. Before the end
  action, the drivers read the live system's own SELinux state through
  the lab ISO's debug shell (`basalt.inst.debug-shell`,
  `tests/liveshell.py`): it must be enforcing with 0 AVC denials for the
  whole installation, or the test fails.
- Dual boot with an adopted /home (`install-test.sh dualboot-home`): the
  lab ISO's root shell gives the target disk another system's partition
  and free space and makes a second disk a LUKS2 /home with 300000 small
  files, one immutable and one append-only; the installation goes next to
  the other partition and adopts that /home with a new user in
  `/home/<name>-basalt`. The test checks that the relabel step stays
  under `MAX_RELABEL` seconds, that every existing entry of the /home
  keeps its inode, change time, label, owner, mode and attributes, that
  the new directory is the user's and labeled `user_home_dir_t`, that no
  `/.autorelabel` is left for the first boot (the kept /home is labelled
  by the background pass instead), and that the other partition is
  intact. `OLD_WALK` times the pre-0.2.5 scan for
  comparison.
- The labels of a kept /home (`install-test.sh kept-home-labels`): the
  lab ISO's root shell makes a second disk the /home of another system:
  ext4 whose root and `/home/olduser` carry labels, and below it, written
  through a `context=` mount that stores no label, `FILES` (250000) files
  in nested directories, `~/.bashrc` and `~/.ssh/authorized_keys`, owned
  by uid 1500, a user the new system does not have, plus a directory
  labelled `container_file_t`; debugfs shows that the files have no
  `security.selinux` attribute. The installation keeps that /home with a
  new user `basaltuser` (uid 1000). On the installed system the pass
  starts at the first boot, is stopped once by a reboot and carries on;
  afterwards no entry is `unlabeled_t`, `restorecon -R -n -v /home`
  names none, `/home/olduser` is `user_home_dir_t`, a kept file
  `user_home_t`, the kept key `ssh_home_t`, the customizable type stayed,
  inode, owner, mode, size and content of every kept entry are
  unchanged, olduser (added with uid 1500) logs in over SSH with the
  kept key (sshd, a confined domain, reads it) and a file created
  afterwards is `user_home_t`; no AVC and no failed unit.
  `kept-home-repair` installs the same fixture from an ISO built before
  the pass existed (`KEPT_HOME_OLD_ISO`, `KEPT_HOME_OLD_REPO`), checks
  the unlabelled files and that the SSH login of olduser is denied, then
  updates `basalt-release` from `REPO_DIR` and checks that the update
  labels /home once (a later reinstall of the package schedules
  nothing). `KEPT_HOME_FS=btrfs-luks` makes the kept /home btrfs on
  LUKS2 at its top level (the layout of an encrypted /home partition),
  opened at boot by the TPM, with `olduser/Projetos` as a subvolume of its
  own and a read-only snapshot in `/home/.snapshots`: the pass enters the
  subvolume, leaves the snapshot as it is, and the status line counts the
  entries without a time estimate (btrfs reports no inode count).
  `new-home-labels` installs with a new /home: no pass is due and the
  unit is skipped. The script itself is tested on fixture trees
  by `packages/basalt-release/tests/home-relabel-test.sh` (make
  ci-lint).
- Another Linux under Secure Boot (`install-test.sh othersys-sb`):
  Basalt OS on two disks; on the first boot of the second one, its menu
  entry for the first must boot it to its login prompt.
  `OTHER_SHIM_RELEASE=41` gives the other system Fedora 41's shim as
  released (15.8), as a Fedora installed from older media has.
  `REPRODUCE_OLD=1` runs the pre-0.2.6 entry instead (written to
  `custom.cfg`) and expects shim's "System is compromised. halting.": in
  the lab it shows when the two shims differ, and with the same shim on
  both the old entry happened to boot. Keys go to GRUB through QEMU's
  keyboard, the entry is chosen with `next_entry`, the VM has a VGA
  display with QMP screendumps, and the driver checks the documented fix
  for older installs on an old-style file.
- The hardware clock next to Windows (`install-test.sh clock`): the VM's
  hardware clock holds local time (America/Sao_Paulo) and a second disk
  has a Windows layout; the live clock is behind before the installation
  (three hours, or as far as systemd moves it forward to the image's
  clock epoch on a freshly built ISO) and right after it, and the
  installed system boots with the right time, `RTC in local TZ: yes`,
  chronyd running and ptrace scope 1.
- Reinstall over an interrupted installation (`install-test.sh
  reinstall`): a first installation adopting a LUKS /home is reset during
  a step (`CUT_AT`: the packages, before the boot loader is set up, or the
  initramfs, after it); a second one reusing its /boot and system, with
  no free space left, reuses its ESP and firmware entry and the leftover
  user directory, and the result boots to SSH with the /home unlocked by
  the TPM.
- Two displays (`install-test.sh gui2`): the graphical installer on a
  two-head virtio GPU uses the larger head, scaled, and turns the other
  off (screenshots of both, and of the old behavior through a drop-in),
  then installs as in `gui` with a screenshot of the progress page every
  20 seconds.

## Translations

User-facing text goes through a translation catalog; English is the
reference language. The text installer looks strings up with `i18n.T`
(`internal/i18n`: GNU gettext `.mo` catalogs, domain `basalt-installer`,
in `/usr/share/locale/<lang>/LC_MESSAGES/`, language from `LANGUAGE`,
`LC_ALL`, `LC_MESSAGES` or `LANG`); the graphical installer marks strings
with `qsTr`. Each message is a whole sentence, never pieces joined
together. Logs, the audit log and the plan format stay in English.

`i18n.T` and `i18n.N` (plural forms) take literal English text;
`po/basalt-installer.pot` is extracted from those calls by a test
(`go test ./internal/i18n -update` rewrites it), and another test checks
that every `po/<lang>.po` translates every message with the same
placeholders. The package compiles the catalogs with `msgfmt`. Brazilian
Portuguese is the first translation. New and changed texts go through the
catalog (0.1.3: the welcome text; 0.2.0: the recovery key copy, the
unattended mode, the summary of `install --plan` and the texts that were
reworded to fit 80 columns). Still to do: the remaining strings of both
front ends, a `QTranslator` loaded by the graphical installer, and the
engine's step titles and the plan's validation messages that both front
ends show.

## Complex storage

RAID, multipath, iSCSI, a system over several disks, MBR disks or LVM:
use the kickstart installer and write the storage section yourself
(see `kickstart/basalt-server.ks` and Anaconda's kickstart reference). The
Basalt parts (encryption enrollment, snapshots setup, services) are in its
`%post`.

## Not yet

- Offline installs (Fedora packages on the media).
- Joining a Wi-Fi network from the graphical installer (the text
  installer opens `nmtui`).
- Resizing another system's partition; using a chosen region other than
  the largest free one; BIOS boot.
- The tui-tools repository file moves into `basalt-third-party` once it
  exists (`basalt-tools` is already in `basalt-release`); the installer
  then only enables or disables it.
- Translations of the graphical installer's own texts (the text installer
  and the engine's messages are translated; the language, keyboard and
  time zone of the installed system can be chosen in both).
- Creating, deleting or resizing partitions by hand in the custom layout
  (it reuses existing partitions and adds new ones in the largest free
  region).
