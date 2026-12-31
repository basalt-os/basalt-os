# Basalt OS installer: one engine (declarative plan, exact preview, rollback,
# hash-chained install log) with a text frontend (tui-kit), a local JSON API
# and a graphical frontend (Quickshell) in the -gui subpackage.

Name:           basalt-installer
Version:        0.2.10
Release:        1%{?dist}
Summary:        Basalt OS installer: plan engine, text and graphical frontends

# Apache-2.0: this package. Bundled Go modules: tui-kit, Bubble Tea, Bubbles,
# Lip Gloss and their dependencies (MIT, BSD-3-Clause), go-yaml (Apache-2.0
# AND MIT).
License:        Apache-2.0 AND MIT AND BSD-3-Clause
URL:            https://github.com/basalt-os/basalt-os
Source0:        %{name}-%{version}.tar.gz
# `go mod vendor` output, made by packages/basalt-installer/build.sh from
# go.mod and go.sum (checksums verified); never committed.
Source1:        %{name}-vendor-%{version}.tar.gz

ExclusiveArch:  x86_64
# Built with the upstream Go toolchain named in go.mod (go 1.27.4):
# tui-kit needs Go 1.27 and Fedora 44 ships 1.26. build.sh puts a
# checksum-verified official Go first in PATH; nothing is downloaded here.
# gcc: a position-independent, dynamically linked binary (Fedora policy).
BuildRequires:  gcc
BuildRequires:  gettext

Requires:       util-linux
Requires:       gdisk
Requires:       dosfstools
Requires:       e2fsprogs
Requires:       btrfs-progs
Requires:       cryptsetup
Requires:       systemd
Requires:       dnf5
Requires:       efibootmgr
Recommends:     tpm2-tss
Recommends:     clevis-luks

Provides:       bundled(golang(github.com/tui-tools/tui-kit)) = 0.4.4
Provides:       bundled(golang(github.com/charmbracelet/bubbletea)) = 1.3.10
Provides:       bundled(golang(github.com/charmbracelet/bubbles)) = 1.0.0
Provides:       bundled(golang(github.com/charmbracelet/lipgloss)) = 1.1.0
Provides:       bundled(golang(go.yaml.in/yaml/v3)) = 3.0.4

%global debug_package %{nil}

%description
basalt-installer installs Basalt OS on one disk from a declarative plan:
GPT with an EFI system partition, /boot and btrfs with the Basalt subvolume
layout on LUKS2, a TPM2 key sealed to PCR 7 and a recovery key shown once,
packages with dnf from the signed repositories, boot loader setup for
Secure Boot with Fedora's signed shim, snapper, and a full SELinux relabel.
Every command is listed in a preview before anything is written, the
person types the disk name to confirm, and a hash-chained install log is
kept. Frontends: a text wizard (console and serial), a local JSON API for
the graphical frontend, and non-interactive installs from a plan file.

%package gui
Summary:        Graphical frontend of the Basalt OS installer (Quickshell)
BuildArch:      noarch
Requires:       %{name} = %{version}-%{release}
Requires:       quickshell
Requires:       cage

%description gui
The graphical Basalt OS installer: QML for Quickshell, run in the cage
kiosk compositor on the live image. It talks to `basalt-installer serve`
over a Unix socket and shows the same plan, preview, confirmation,
progress and recovery key as the text installer.

%prep
%setup -q -c -n %{name}-%{version}
tar -xzf %{SOURCE1}

%build
export GOFLAGS="-mod=vendor -trimpath" GOTOOLCHAIN=local GOPROXY=off
go build -buildmode=pie -ldflags "-s -w -linkmode=external -X main.Version=%{version}" -o basalt-installer ./cmd/basalt-installer
for po in po/*.po; do
    lang=$(basename "$po" .po)
    mkdir -p locale/$lang/LC_MESSAGES
    msgfmt --check -o locale/$lang/LC_MESSAGES/%{name}.mo "$po"
done

%check
export GOFLAGS="-mod=vendor" GOTOOLCHAIN=local GOPROXY=off
go vet ./...
go test ./...

%install
install -Dpm 0755 basalt-installer %{buildroot}%{_bindir}/basalt-installer
install -d %{buildroot}%{_datadir}/basalt-installer/gui
install -pm 0644 gui/*.qml %{buildroot}%{_datadir}/basalt-installer/gui/
install -Dpm 0644 examples/server.yaml %{buildroot}%{_datadir}/basalt-installer/examples/server.yaml
for mo in locale/*/LC_MESSAGES/%{name}.mo; do
    install -Dpm 0644 "$mo" "%{buildroot}%{_datadir}/$mo"
done
install -d licenses
install -pm 0644 LICENSE licenses/LICENSE
for m in vendor/github.com/tui-tools/tui-kit vendor/github.com/charmbracelet/bubbletea \
         vendor/github.com/charmbracelet/bubbles vendor/github.com/charmbracelet/lipgloss vendor/go.yaml.in/yaml/v3; do
  install -pm 0644 "$m/LICENSE" "licenses/$(echo "${m#vendor/}" | tr / _).LICENSE"
done

%files
%license licenses/*
%{_bindir}/basalt-installer
%dir %{_datadir}/basalt-installer
%{_datadir}/basalt-installer/examples/
%{_datadir}/locale/*/LC_MESSAGES/%{name}.mo

%files gui
%{_datadir}/basalt-installer/gui/

%changelog
* Wed Dec 30 2026 Basalt OS project <noreply@basalt-os.org> - 0.2.10-1
- The repositories page describes basalt as the official Basalt OS
  channel (the Basalt OS packages and their updates), in both
  installers, instead of "security and identity updates".

* Tue Dec 29 2026 Basalt OS project <noreply@basalt-os.org> - 0.2.9-1
- A kept /home gets the SELinux labels the policy assigns: the
  installation writes /var/lib/basalt-release/home-relabel/pending into
  the new system, and basalt-home-relabel.service (basalt-release-server
  44-16) labels every file under /home once, in the background from the
  first boot. The installation itself still never walks the kept /home,
  so it takes no longer; contents, owners and modes are not changed. Both
  installers say so on the /home pages.

* Tue Dec 29 2026 Basalt OS project <noreply@basalt-os.org> - 0.2.8-1
- The SSH server follows the edition: a desktop install leaves sshd off
  (disabled again after openssh-server's preset enabled it) and writes a
  firewall zone basalt without SSH; a server keeps sshd on and SSH open.
  The plan's ssh.enabled sets it either way, the graphical installer has
  a "Start the SSH server" choice, and the review says whether it is on.

* Fri Dec 04 2026 Basalt OS project <noreply@basalt-os.org> - 0.2.7-1
- The serial console (console=ttyS0,115200n8 and GRUB's serial
  terminal) goes on a desktop only when the installing machine has a
  serial port (/sys/class/tty/ttyS0/type is not 0); servers keep it. On a
  laptop without one, systemd started a serial login that failed and
  restarted every 10 seconds. The plan's serial_console sets it either
  way.
- A desktop install enables bluetooth.service (Basalt's preset leaves it
  off for servers); it starts only where there is an adapter.

* Fri Dec 04 2026 Basalt OS project <noreply@basalt-os.org> - 0.2.6-1
- Time: the installed system gets chrony and chronyd is enabled (Anaconda
  adds it to a kickstart install by itself; this installer did not, and
  with no time synchronisation dnf refused repository signatures that
  were "not live yet"). /etc/adjtime is written: LOCAL when Windows is
  on a disk the installation keeps (Windows keeps the hardware clock in
  local time; the review says so), UTC otherwise; plan field
  hardware_clock (auto, utc, local). With a local hardware clock the
  installer's own clock is set from it first (basalt-installer
  clock-from-rtc: reads the hardware clock through sysfs, never writes
  it; hwclock waits for a clock tick that some machines never deliver).
- Other systems in the boot menu: an entry for a Linux started by its own
  shim starts that system's grubx64.efi instead (looked for when the
  entry is chosen). A second shim started from Basalt's GRUB made
  Basalt's shim halt the machine under Secure Boot ("System is
  compromised"). Without a grubx64.efi the entry says to use the firmware
  boot menu when Secure Boot is on, and when its partition is not found
  it says so (searched into a variable of its own, never falling back to
  the current root). Windows' entry is unchanged.
- Reinstall over an interrupted installation: reusing its /boot and
  system partitions also reuses its EFI system partition (the one whose
  EFI/fedora stub boots from that /boot, read read-only), so it works
  with no free space left; the firmware boot entry step
  (basalt-installer boot-entry) keeps an identical existing entry.
- Graphical installer on several displays: cage stretched its one window
  across all of them. The live session (gui-session) now picks one, the
  internal panel or else the largest, turns the others off through
  wlr-randr and scales a high-density panel (at most its density over
  96 dpi, at least 1280x768 logical pixels left) before Quickshell starts.
- Graphical installer progress: the running step's elapsed time is in
  the step line from its first second, and after 10 seconds a line in the
  body text says how long the step and the whole installation have been
  running (it was small, muted and easy to miss; on two displays or an
  unscaled high-density panel it was not seen at all).

* Thu Dec 03 2026 Basalt OS project <noreply@basalt-os.org> - 0.2.5-1
- The attribute scan before the SELinux relabel visits only what setfiles
  labels: its starting points, each on its own file system. It no longer
  walks an adopted /home (hours on a large home, with no output, and it
  cleared the immutable and append-only attributes of files there until
  the step ended). It uses statx, reports its count every 5 seconds, and
  puts cleared attributes back when the step fails or the installation is
  cancelled, also when the API service is stopped.
- Long steps show that they run: setfiles -p counts labeled files, the
  engine prints a line after 30 quiet seconds, the text and graphical
  installers show the elapsed time of the running step.
- The safety check refuses relabels and attribute scans that would reach
  an adopted /home beyond the new user's directory and the mount point.

* Mon Nov 16 2026 Basalt OS project <noreply@basalt-os.org> - 0.2.4-2
- Built with the official Go 1.27.4 (checksum pinned in
  scripts/go-toolchain.conf). 0.2.4-1 was built with Go 1.27.1, which has
  standard library vulnerabilities on reachable paths (the plan download:
  HTTP client, TLS, x509).

* Thu Nov 05 2026 Basalt OS project <noreply@basalt-os.org> - 0.2.4-1
- Dual boot: installs next to Windows and another Linux on free space,
  lists the other systems in the boot menu without os-prober (only safe
  EFI names reach the chainload script), never shares an ESP that holds
  another Fedora's EFI/fedora, and keeps os-prober off in the installed
  GRUB configuration.
- The disk is known by serial, WWN, model, size and partition table: the
  installation probes again and refuses a disk that differs from the
  review; the confirmation word is the disk's serial number. Nothing is
  erased by picking a disk, none is preselected.
- Custom layout, reuse of chosen partitions (on a new partition), the
  probe of what each disk holds (a whole-disk LUKS or BitLocker volume
  is named as encrypted), languages and keyboards for the frontends.
- The safety check allows only the commands the generator uses and
  checks their arguments: partition table entries, file systems, LUKS
  key slots and boot entries as before, and now rm, chmod, chown and
  install only in the target root or the work directory (never a /dev
  path, never on an adopted /home but the new user's ~/.ssh), btrfs only
  as subvolume create on the new file system.

* Tue Oct 06 2026 Basalt OS project <noreply@basalt-os.org> - 0.2.3-1
- The installation's end state changes together with the "done" event: a
  frontend that finishes, retries or reads the status right after it no
  longer sees the installation still running. A run that stops before it
  can report (lock held, log not writable) is marked failed and announced
  instead of leaving the frontends waiting; a retry waits for the previous
  run to release its lock.
- An unattended installation reacts to each state change instead of
  polling once a second.

* Tue Oct 06 2026 Basalt OS project <noreply@basalt-os.org> - 0.2.2-1
- Desktop edition: the graphical boot splash (rhgb quiet
  plymouth.ignore-serial-consoles on the kernel command line, the serial
  console still works), so the disk passphrase is asked on the splash's
  card; servers keep the text boot.
- The splash theme follows the system's language (basalt-pt_BR for
  Portuguese, basalt otherwise).
- The desktop edition installs basalt-greeter-selinux (the login screen's
  SELinux module).

* Mon Oct 05 2026 Basalt OS project <noreply@basalt-os.org> - 0.2.1-1
- The Fedora release of the live system comes from the major number of
  os-release's VERSION_ID (44.0 since basalt-release 44-8), else
  PLATFORM_ID.
- New plan field repos.testing: basalt-testing at install time (from the
  media's basalt/testing tree when there is one) and turned on in the
  installed system; the desktop edition needs it while its shell is
  pre-release.
- A starting plan without target.disk (the live desktop's plan on the
  media) takes the suggested disk.

* Sun Oct 04 2026 Basalt OS project <noreply@basalt-os.org> - 0.2.0-1
- Owner decisions of 2026-10-04: the recovery key is never written to a
  disk by default; the person can save a copy to a USB stick (text
  installer ctrl+o, graphical installer button, plan field
  encryption.recovery_key_media) and still acknowledges it.
- Unattended installation from the boot menu only when the boot line
  names the disk to erase (basalt.inst.confirm=DISK with
  basalt.inst.plan=); the engine service runs it and the text installers
  follow it (tui --attach). Without the confirmation the plan prefills the
  wizard, and the welcome screen says which plan was loaded.
- The engine refuses to start outside install_t on the live image (the
  systemd debug shell runs in initrc_t) and says how to start it.
- install --plan ends with a summary: disk, edition, encryption, TPM,
  accounts, network, repositories, where the key went, time, log.
- dnf5-plugins in the package set of both editions (dnf config-manager).
- Text installer: a plan's password hash survives the accounts screen;
  the static network form is filled with the detected interface; the
  failure screen, the accounts form and the encryption, review and status
  texts fit 80x24; no terminal queries on a serial console (no 5 s wait,
  no swallowed keys); n on the welcome screen opens nmtui (network, Wi-Fi).
- Translation catalogs (po/, Brazilian Portuguese) for the new and changed
  texts; a test keeps the template current and the translations complete.
- Storage choices (ADR 0002 addendum): install into the free space of a
  disk that keeps its partitions (dual boot, own or shared EFI system
  partition, every partition change in the preview); encrypt the whole
  system, only a new /home, or nothing; adopt an existing /home partition
  (LUKS or plain, passphrase checked first, never formatted, crypttab with
  a passphrase prompt or the TPM too, user with the same name, uid and gid
  and a directory of its own, only that directory relabeled); zram swap.

* Sun Oct 04 2026 Basalt OS project <noreply@basalt-os.org> - 0.1.3-1
- The welcome text names the server and desktop editions, through a
  translation catalog (gettext in the text installer, qsTr in the
  graphical one).

* Sun Oct 04 2026 Basalt OS project <noreply@basalt-os.org> - 0.1.2-1
- Installs basalt-prompt (the shell prompt) on both editions, as the
  kickstart does.

* Sun Oct 04 2026 Basalt OS project <noreply@basalt-os.org> - 0.1.1-1
- Installs basalt-resolver and basalt-ledger (with their SELinux policy)
  and enables both services, as the kickstart does.
- basalt-release now ships the [basalt-tools] repository; the installer no
  longer writes basalt-tools.repo and turns the repository off with a dnf
  override only when the plan says repos.tools: false.

* Sat Oct 03 2026 Basalt OS project <noreply@basalt-os.org> - 0.1.0-1
- First version: plan engine, preview, rollback, install log, TUI, GUI API
