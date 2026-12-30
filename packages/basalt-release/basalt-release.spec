# Basalt OS release identity, repository definition and default services.
#
# Replaces fedora-release the same way generic-release does: it provides
# system-release and conflicts with the other providers. Built once per
# Fedora release (Version = the Fedora release it runs on, like
# fedora-release), so `dnf system-upgrade` moves it along with the base.
#
# Build: scripts/build-rpms.sh (in a Fedora container). RPM-GPG-KEY-basalt
# in this directory is the OpenBasalt release key (primary key fingerprint
# 3601734842BD4E482D19DE4AE4EED5ECA395B302, published at
# https://obpkg.org/keys/openbasalt-release-key.asc); its packages subkey
# 302461D26520E077D07FFCA9AA27C62C36CCFC4B signs the repository. Lab and CI
# builds replace it with their own key through BASALT_GPG_PUBKEY.

%global dist_version %{fedora}
# Version and stage (docs/versioning.md, scripts/lib.sh passes them):
# basalt_version <fedora>.<n> (44.0), basalt_stage dev, alpha.N, beta.N,
# rc.N or final, basalt_build the build date (YYYYMMDD).
%{!?basalt_version:%global basalt_version %{dist_version}.0}
%{!?basalt_stage:%global basalt_stage dev}
%{!?basalt_build:%global basalt_build 0}
# BUILD_ID in os-release: <UTC date>.<git commit> of the tree that built it
# (scripts/lib.sh passes it); "local" when built by hand.
%{!?basalt_build_id:%global basalt_build_id local}
# VERSION in os-release: "44.0 (dev)", "44.0 (alpha.1)", "44.0" when final.
%if "%{basalt_stage}" == "final"
%global basalt_version_text %{basalt_version}
%global basalt_release_type stable
%else
%global basalt_version_text %{basalt_version} (%{basalt_stage})
%global basalt_release_type development
%endif

Name:           basalt-release
Version:        %{dist_version}
Release:        16%{?dist}
Summary:        Basalt OS release files
# Apache-2.0: Basalt OS files. MIT: systemd preset files taken from fedora-release.
License:        Apache-2.0 AND MIT
URL:            https://github.com/basalt-os/basalt-os
BuildArch:      noarch

Source0:        LICENSE
Source1:        LICENSE.presets
Source2:        basalt.repo
Source3:        RPM-GPG-KEY-basalt
Source4:        basalt_repo_url
Source5:        20-basalt-defaults.conf
Source6:        basalt_tools_url
Source7:        basalt_testing_url
Source10:       80-basalt.preset
Source11:       85-display-manager.preset
Source12:       90-default.preset
Source13:       99-default-disable.preset
Source14:       90-default-user.preset
Source20:       10-basalt-hardening.conf
Source21:       basalt.xml
Source22:       firewalld-basalt.conf
Source23:       10-basalt-resolved.conf
Source24:       20-basalt-signatures.repo
Source25:       basalt-dnf-user-keys
Source26:       basalt-dnf-keys.service
Source27:       basalt-dnf-keys.path
Source28:       30-tui-tools-filter.repo
Source29:       org.basalt-os.basalt.metainfo.xml.in
Source30:       basalt-serial-console-repair
Source31:       basalt-desktop-bluetooth
Source32:       60-basalt-hardening.conf
Source33:       basalt-home-relabel
Source34:       basalt-home-relabel.service

Provides:       basalt-release-identity = %{version}-%{release}
Provides:       system-release
Provides:       system-release(%{version})
# dnf derives $releasever from this, so Fedora repositories keep working.
Provides:       system-release(releasever) = %{dist_version}
Conflicts:      system-release
Conflicts:      fedora-release
Conflicts:      fedora-release-common
Conflicts:      fedora-release-identity
Conflicts:      generic-release
Conflicts:      generic-release-common
# %%check validates the AppStream metadata.
BuildRequires:  appstream
# %%{_unitdir} for basalt-home-relabel.service.
BuildRequires:  systemd-rpm-macros
# Fedora's repository definitions and package signing keys stay in use.
Requires:       fedora-repos(%{dist_version})
# No dependency on libdnf5 for /usr/share/dnf5/repos.override.d: this
# package owns that directory itself (see %%files). system-release is pulled
# in by setup, so anything required here lands in the earliest part of the
# install ordering; libdnf5 brought crypto-policies there, closing a loop
# (glibc, filesystem, setup, system-release, libdnf5 and its libraries,
# crypto-policies, /bin/sh, glibc) that rpm broke by running
# crypto-policies' %%pre before glibc was installed, which failed the
# Anaconda install.

%description
Basalt OS release files: /usr/lib/os-release and the other files that
identify the system, the Basalt OS package repository with its signing
key, the dnf defaults and the systemd presets that decide which services
start by default. Basalt OS is based on Fedora and is not affiliated with
the Fedora Project.

%package server
Summary:        Basalt OS server defaults
Requires:       %{name} = %{version}-%{release}
Requires:       firewalld
Requires:       openssh-server
Requires:       audit
Requires:       selinux-policy-targeted
Requires:       policycoreutils
# Time synchronisation: Anaconda adds chrony to every kickstart install by
# itself and basalt-installer before 0.2.6 did not, so systems it installed
# had no NTP service. Required here, an upgrade brings it to them; the
# presets of this package enable chronyd when it is installed.
Requires:       chrony
Requires(posttrans): coreutils
# basalt-home-relabel: restorecon, find, flock and logger.
Requires:       findutils
Requires:       util-linux
Requires(posttrans): policycoreutils findutils util-linux

%description server
Server defaults for Basalt OS: SSH with public keys only, a firewalld zone
that only lets SSH in (made the default zone on first install), LLMNR and
multicast DNS off in systemd-resolved, time synchronisation with chrony,
Yama ptrace scope 1 (a process may only attach to its own children),
and a one-time background pass that gives the files of a kept /home the
SELinux labels the policy assigns. SELinux is expected to be enforcing;
installing this package warns when it is not.

%prep
%setup -q -c -T
cp -p %{sources} .

%build

%install
# --- identity ---------------------------------------------------------------
# Version numbers follow docs/versioning.md (ADR 0015): VERSION_ID is the
# Basalt OS version, <fedora>.<n> (44.0), so the Fedora base is its major
# number; PLATFORM_ID and the system-release(releasever) Provides carry the
# Fedora release itself for dnf and for tools that need it. BASALT_STAGE
# (dev, alpha.N, beta.N, rc.N, final) and BASALT_BUILD (date) say which
# build of that version this is.
#
# VARIANT: the same system is a server or, with basalt-desktop, the
# desktop edition. Both identities ship in os-release.d and
# /usr/lib/os-release is a symlink to one of them, chosen by the
# scriptlets below (desktop while basalt-desktop is installed), as Fedora
# did with its variants before identity packages. No Conflicts are needed,
# so installing or removing basalt-desktop never needs --allowerasing.
install -d %{buildroot}%{_prefix}/lib/os-release.d %{buildroot}%{_sysconfdir}
for variant in server desktop; do
  case $variant in
    server) variant_name=Server ;;
    desktop) variant_name=Desktop ;;
  esac
  cat >%{buildroot}%{_prefix}/lib/os-release.d/os-release-$variant <<EOF
NAME="Basalt OS"
VERSION="%{basalt_version_text}"
RELEASE_TYPE=%{basalt_release_type}
ID=basalt
ID_LIKE=fedora
VERSION_ID=%{basalt_version}
PLATFORM_ID="platform:f%{dist_version}"
BUILD_ID=%{basalt_build_id}
BASALT_VERSION=%{basalt_version}
BASALT_STAGE=%{basalt_stage}
BASALT_BUILD=%{basalt_build}
PRETTY_NAME="Basalt OS %{basalt_version_text}"
VARIANT="$variant_name"
VARIANT_ID=$variant
ANSI_COLOR="0;38;2;163;71;46"
LOGO=basalt-logo-icon
CPE_NAME="cpe:/o:basalt-os:basalt-os:%{basalt_version}"
DEFAULT_HOSTNAME="basalt"
HOME_URL="https://basalt-os.org/"
BUG_REPORT_URL="https://github.com/basalt-os/basalt-os/issues"
EOF
done
# %%ghost: the scriptlets own its target; this link only gives rpm its type.
ln -s os-release.d/os-release-server %{buildroot}%{_prefix}/lib/os-release
ln -s ../usr/lib/os-release %{buildroot}%{_sysconfdir}/os-release

# Several tools read these names; keep them, with Basalt content.
echo "Basalt OS release %{basalt_version_text}" \
  >%{buildroot}%{_prefix}/lib/fedora-release
echo "cpe:/o:basalt-os:basalt-os:%{basalt_version}" >%{buildroot}%{_prefix}/lib/system-release-cpe
ln -s ../usr/lib/fedora-release %{buildroot}%{_sysconfdir}/fedora-release
ln -s ../usr/lib/system-release-cpe %{buildroot}%{_sysconfdir}/system-release-cpe
ln -s fedora-release %{buildroot}%{_sysconfdir}/redhat-release
ln -s fedora-release %{buildroot}%{_sysconfdir}/system-release

printf '\\S\nKernel \\r on \\m (\\l)\n\n' >%{buildroot}%{_prefix}/lib/issue
printf '\\S\nKernel \\r on \\m (\\l)\n' >%{buildroot}%{_prefix}/lib/issue.net
ln -s ../usr/lib/issue %{buildroot}%{_sysconfdir}/issue
ln -s ../usr/lib/issue.net %{buildroot}%{_sysconfdir}/issue.net
install -d %{buildroot}%{_sysconfdir}/issue.d

# rpm dist macros: packages are still built "for Fedora N".
install -d %{buildroot}%{_rpmconfigdir}/macros.d
cat >%{buildroot}%{_rpmconfigdir}/macros.d/macros.dist <<EOF
# dist macros.
%%fedora              %{dist_version}
%%fc%{dist_version}                1
%%distcore            .fc%%{fedora}
%%dist                %%{?distprefix}%%{distcore}%%{?with_bootstrap:~bootstrap}
%%basalt              %{basalt_version}
%%dist_vendor         Basalt OS
%%dist_name           Basalt OS
%%dist_home_url       https://basalt-os.org/
%%dist_bug_report_url https://github.com/basalt-os/basalt-os/issues
EOF

# --- repository ---------------------------------------------------------------
# basalt.repo stays a configuration file (a mirror or a lab may change its
# base URLs), so an upgrade never replaces an edited or older copy. The
# signature checks are therefore not left to it: the vendor override below
# sets gpgcheck, repo_gpgcheck and the key for every Basalt repository, and
# dnf applies it after /etc/yum.repos.d.
install -Dpm 0644 basalt.repo %{buildroot}%{_sysconfdir}/yum.repos.d/basalt.repo
install -Dpm 0644 20-basalt-signatures.repo %{buildroot}%{_datadir}/dnf5/repos.override.d/20-basalt-signatures.repo
# The tui-tools third-party repository (written by the installer, owned by
# no package) only provides its own package names: the same includepkgs the
# installer writes, as a vendor override so systems installed before the
# installer wrote it get it on their next upgrade of this package.
install -Dpm 0644 30-tui-tools-filter.repo %{buildroot}%{_datadir}/dnf5/repos.override.d/30-tui-tools-filter.repo
install -Dpm 0644 RPM-GPG-KEY-basalt %{buildroot}%{_sysconfdir}/pki/rpm-gpg/RPM-GPG-KEY-basalt
install -Dpm 0644 basalt_repo_url %{buildroot}%{_sysconfdir}/dnf/vars/basalt_repo_url
install -Dpm 0644 basalt_tools_url %{buildroot}%{_sysconfdir}/dnf/vars/basalt_tools_url
install -Dpm 0644 basalt_testing_url %{buildroot}%{_sysconfdir}/dnf/vars/basalt_testing_url
install -Dpm 0644 20-basalt-defaults.conf %{buildroot}%{_datadir}/dnf5/libdnf.conf.d/20-basalt-defaults.conf
# dnf without root: each person's session copies the keys root's dnf trusts
# for the Basalt repositories into their own keyring (the script says why).
# Enabled statically for every user session, at login and when the system's
# dnf cache changes; no scriptlet (see the note on the install ordering).
install -Dpm 0755 basalt-dnf-user-keys %{buildroot}%{_libexecdir}/basalt-release/basalt-dnf-user-keys
# One-time repairs of installed desktops, run by %%posttrans (each script
# says what it changes and when; both always exit 0).
install -pm 0755 basalt-serial-console-repair basalt-desktop-bluetooth %{buildroot}%{_libexecdir}/basalt-release/
install -Dpm 0644 basalt-dnf-keys.service %{buildroot}%{_prefix}/lib/systemd/user/basalt-dnf-keys.service
install -Dpm 0644 basalt-dnf-keys.path %{buildroot}%{_prefix}/lib/systemd/user/basalt-dnf-keys.path
install -d %{buildroot}%{_prefix}/lib/systemd/user/default.target.wants
ln -s ../basalt-dnf-keys.service %{buildroot}%{_prefix}/lib/systemd/user/default.target.wants/basalt-dnf-keys.service
ln -s ../basalt-dnf-keys.path %{buildroot}%{_prefix}/lib/systemd/user/default.target.wants/basalt-dnf-keys.path

# --- presets --------------------------------------------------------------------
install -d %{buildroot}%{_prefix}/lib/systemd/system-preset %{buildroot}%{_prefix}/lib/systemd/user-preset
install -pm 0644 80-basalt.preset 85-display-manager.preset 90-default.preset 99-default-disable.preset \
  %{buildroot}%{_prefix}/lib/systemd/system-preset/
install -pm 0644 90-default-user.preset %{buildroot}%{_prefix}/lib/systemd/user-preset/
# The user-level "disable everything else" rule, as in fedora-release.
install -pm 0644 99-default-disable.preset %{buildroot}%{_prefix}/lib/systemd/user-preset/

# --- server defaults ------------------------------------------------------------
install -Dpm 0600 10-basalt-hardening.conf %{buildroot}%{_sysconfdir}/ssh/sshd_config.d/10-basalt-hardening.conf
install -Dpm 0644 basalt.xml %{buildroot}%{_prefix}/lib/firewalld/zones/basalt.xml
install -Dpm 0644 firewalld-basalt.conf %{buildroot}%{_sysconfdir}/firewalld/firewalld-basalt.conf
install -Dpm 0644 10-basalt-resolved.conf %{buildroot}%{_prefix}/lib/systemd/resolved.conf.d/10-basalt.conf
# Kernel settings: Yama ptrace scope 1 (only a parent may attach to its
# children). Sorts after elfutils' 10-default-yama-scope.conf, which sets 0.
install -Dpm 0644 60-basalt-hardening.conf %{buildroot}%{_prefix}/lib/sysctl.d/60-basalt-hardening.conf
# SELinux labels of a kept /home, once, in the background (the script says
# what it changes). Enabled statically: the unit runs only while
# /var/lib/basalt-release/home-relabel/pending exists, which the installer
# writes when it keeps a /home and %%posttrans writes when it finds entries
# without the policy's label on an installed system.
install -Dpm 0755 basalt-home-relabel %{buildroot}%{_libexecdir}/basalt-release/basalt-home-relabel
install -Dpm 0644 basalt-home-relabel.service %{buildroot}%{_unitdir}/basalt-home-relabel.service
install -d %{buildroot}%{_unitdir}/multi-user.target.wants
ln -s ../basalt-home-relabel.service %{buildroot}%{_unitdir}/multi-user.target.wants/basalt-home-relabel.service
install -d %{buildroot}%{_sharedstatedir}/basalt-release/home-relabel

# AppStream metadata of the operating system (docs/appstream.md): the
# component AppStream derives from os-release (HOME_URL and ID), with the
# Basalt OS version, its build date and a development release type until
# the final stage.
appstream_date=$(date -u -d "@${SOURCE_DATE_EPOCH:-$(date +%%s)}" +%%Y-%%m-%%d)
case "%{basalt_build}" in
  20[0-9][0-9][01][0-9][0-3][0-9]) appstream_date=$(echo "%{basalt_build}" | sed 's/^\(....\)\(..\)\(..\)$/\1-\2-\3/') ;;
esac
install -d %{buildroot}%{_metainfodir}
sed -e "s/@VERSION@/%{basalt_version}/" -e "s/@DATE@/$appstream_date/" -e "s/@TYPE@/%{basalt_release_type}/" \
    org.basalt-os.basalt.metainfo.xml.in >%{buildroot}%{_metainfodir}/org.basalt-os.basalt.metainfo.xml

install -d licenses
install -pm 0644 LICENSE LICENSE.presets licenses/

%check
# AppStream derives the id from the domain, so it keeps the hyphen of
# basalt-os.org; the validator warns about that (and does not let the
# warning be lowered). That warning is expected; any other warning or error
# fails the build.
out=$(appstreamcli validate --no-net --no-color %{buildroot}%{_metainfodir}/org.basalt-os.basalt.metainfo.xml 2>&1) || :
printf '%%s\n' "$out"
if printf '%%s\n' "$out" | grep -E '^[EW]: ' | grep -qv ' cid-rdns-contains-hyphen '; then exit 1; fi
printf '%%s\n' "$out" | grep -qE '^(W: .* cid-rdns-contains-hyphen |✔ )'

# The os-release link, in Lua: system-release sits at the very start of
# the install ordering, before coreutils and even /bin/sh exist (see the
# note on libdnf5 above), and rpm's Lua needs neither.
# %%post: create the link on a fresh install, or replace the plain file
# that 44-10 and older shipped; an existing link (desktop or server) is
# kept, so an upgrade never flips the variant.
%post -p <lua>
local link = "%{_prefix}/lib/os-release"
local target = posix.readlink(link)
if not (target and target:find("os-release.d/os-release-", 1, true) == 1) then
  os.remove(link)
  posix.symlink("os-release.d/os-release-server", link)
end

%triggerin -p <lua> -- basalt-desktop
-- basalt-desktop installed (or this package installed or upgraded while
-- it is): the desktop edition.
local link = "%{_prefix}/lib/os-release"
if posix.readlink(link) ~= "os-release.d/os-release-desktop" then
  os.remove(link)
  posix.symlink("os-release.d/os-release-desktop", link)
end

%triggerpostun -p <lua> -- basalt-desktop
-- basalt-desktop removed (no instance left): a server again.
if tonumber(arg[3]) == 0 then
  local link = "%{_prefix}/lib/os-release"
  os.remove(link)
  posix.symlink("os-release.d/os-release-server", link)
end

%post server
# Apply the kernel settings now on a running system (at boot,
# systemd-sysctl reads them); nothing to do in an installer's chroot.
if [ -d /run/systemd/system ] && [ -x %{_prefix}/lib/systemd/systemd-sysctl ]; then
    %{_prefix}/lib/systemd/systemd-sysctl %{_prefix}/lib/sysctl.d/60-basalt-hardening.conf >/dev/null 2>&1 || :
fi
:

%posttrans
# The desktop edition, once per system: no serial console on a machine
# without a serial port (basalt-installer up to 0.2.6 put one on every
# desktop's command line, and its login failed and restarted every 10
# seconds), and Bluetooth enabled where Basalt's preset had left it off.
# Neither changes a server, and neither ever fails the transaction.
%{_libexecdir}/basalt-release/basalt-serial-console-repair || :
%{_libexecdir}/basalt-release/basalt-desktop-bluetooth || :

%posttrans server
# Make the "basalt" zone the default on first install. firewalld chooses
# its configuration in its own %%posttrans (a symlink to one of its
# firewalld-*.conf files, picked from VARIANT_ID); a missing file or one of
# those stock symlinks means nobody customized it yet.
conf=%{_sysconfdir}/firewalld/firewalld.conf
target=$(readlink "$conf" 2>/dev/null || :)
if [ ! -e "$conf" ] || case "$target" in firewalld-server.conf|firewalld-standard.conf|firewalld-workstation.conf) true ;; *) false ;; esac; then
    ln -sf firewalld-basalt.conf "$conf" || :
    if [ -d /run/systemd/system ] && systemctl -q is-active firewalld.service 2>/dev/null; then
        firewall-cmd --reload >/dev/null 2>&1 || :
    fi
fi
# SELinux must be enforcing on Basalt OS. Warn, do not change it silently.
if [ -r %{_sysconfdir}/selinux/config ] && ! grep -qE '^SELINUX=enforcing' %{_sysconfdir}/selinux/config; then
    echo "basalt-release-server: warning: SELinux is not set to enforcing in /etc/selinux/config" >&2
fi
# Systems installed with a kept /home before 44-16: when a sample of /home
# finds entries without the policy's label, label /home once in the
# background (never again after a finished pass; nothing in a chroot).
%{_libexecdir}/basalt-release/basalt-home-relabel schedule || :
:

%files
%license licenses/LICENSE licenses/LICENSE.presets
%dir %{_prefix}/lib/os-release.d
%{_prefix}/lib/os-release.d/os-release-server
%{_prefix}/lib/os-release.d/os-release-desktop
%ghost %{_prefix}/lib/os-release
%{_sysconfdir}/os-release
%{_prefix}/lib/fedora-release
%{_prefix}/lib/system-release-cpe
%{_sysconfdir}/fedora-release
%{_sysconfdir}/redhat-release
%{_sysconfdir}/system-release
%{_sysconfdir}/system-release-cpe
%attr(0644,root,root) %{_prefix}/lib/issue
%config(noreplace) %{_sysconfdir}/issue
%attr(0644,root,root) %{_prefix}/lib/issue.net
%config(noreplace) %{_sysconfdir}/issue.net
%dir %{_sysconfdir}/issue.d
%attr(0644,root,root) %{_rpmconfigdir}/macros.d/macros.dist
%config(noreplace) %{_sysconfdir}/yum.repos.d/basalt.repo
%dir %{_datadir}/dnf5/repos.override.d
%{_datadir}/dnf5/repos.override.d/20-basalt-signatures.repo
%{_datadir}/dnf5/repos.override.d/30-tui-tools-filter.repo
%{_sysconfdir}/pki/rpm-gpg/RPM-GPG-KEY-basalt
%config(noreplace) %{_sysconfdir}/dnf/vars/basalt_repo_url
%config(noreplace) %{_sysconfdir}/dnf/vars/basalt_tools_url
%config(noreplace) %{_sysconfdir}/dnf/vars/basalt_testing_url
%dir %{_datadir}/dnf5
%dir %{_datadir}/dnf5/libdnf.conf.d
%{_datadir}/dnf5/libdnf.conf.d/20-basalt-defaults.conf
%dir %{_libexecdir}/basalt-release
%{_libexecdir}/basalt-release/basalt-dnf-user-keys
%{_libexecdir}/basalt-release/basalt-serial-console-repair
%{_libexecdir}/basalt-release/basalt-desktop-bluetooth
%{_prefix}/lib/systemd/user/basalt-dnf-keys.service
%{_prefix}/lib/systemd/user/basalt-dnf-keys.path
%{_prefix}/lib/systemd/user/default.target.wants/basalt-dnf-keys.service
%{_prefix}/lib/systemd/user/default.target.wants/basalt-dnf-keys.path
%dir %{_prefix}/lib/systemd/system-preset
%dir %{_prefix}/lib/systemd/user-preset
%{_prefix}/lib/systemd/system-preset/80-basalt.preset
%{_prefix}/lib/systemd/system-preset/85-display-manager.preset
%{_prefix}/lib/systemd/system-preset/90-default.preset
%{_prefix}/lib/systemd/system-preset/99-default-disable.preset
%{_prefix}/lib/systemd/user-preset/90-default-user.preset
%{_prefix}/lib/systemd/user-preset/99-default-disable.preset
%{_metainfodir}/org.basalt-os.basalt.metainfo.xml

%files server
%config(noreplace) %{_sysconfdir}/ssh/sshd_config.d/10-basalt-hardening.conf
%{_prefix}/lib/firewalld/zones/basalt.xml
%config(noreplace) %{_sysconfdir}/firewalld/firewalld-basalt.conf
%dir %{_prefix}/lib/systemd/resolved.conf.d
%{_prefix}/lib/systemd/resolved.conf.d/10-basalt.conf
%{_prefix}/lib/sysctl.d/60-basalt-hardening.conf
%{_libexecdir}/basalt-release/basalt-home-relabel
%{_unitdir}/basalt-home-relabel.service
%{_unitdir}/multi-user.target.wants/basalt-home-relabel.service
%dir %{_sharedstatedir}/basalt-release
%dir %{_sharedstatedir}/basalt-release/home-relabel

%changelog
* Tue Dec 29 2026 Basalt OS project <noreply@basalt-os.org> - 44-16
- A kept /home gets the SELinux labels the policy assigns: the server
  package ships basalt-home-relabel and its unit, which label every file
  under /home once, in the background at idle CPU and IO priority
  (restorecon -R without -F: customizable types stay; contents, owners
  and modes never change). The installer asks for it when it keeps a
  /home; on systems installed before, this update samples /home and
  starts it when entries lack the policy's label. A stopped pass carries
  on at the next boot; a finished one never runs again.
  basalt-home-relabel status shows where it is.

* Tue Dec 29 2026 Basalt OS project <noreply@basalt-os.org> - 44-15
- New build for the first published image, 44.0-alpha.1: built with
  BASALT_STAGE=alpha.1, os-release says VERSION="44.0 (alpha.1)" and
  BASALT_STAGE=alpha.1. Nothing else changes; a build with the default
  stage still says dev.

* Fri Dec 04 2026 Basalt OS project <noreply@basalt-os.org> - 44-14
- Desktop edition, once per system on update: console=ttyS0,115200n8
  comes off the kernel command line (/etc/kernel/cmdline,
  GRUB_CMDLINE_LINUX, the boot entries, kernelopts) when the machine has
  no serial port, so systemd no longer restarts a failing serial login
  every 10 seconds; nothing else on the line changes and servers keep
  their serial console.
- Desktop edition, once per system: bluetooth.service is enabled when it
  is in the preset's default state (disabled by 80-basalt.preset); a
  masked unit or one an administrator disabled stays as it is.

* Fri Dec 04 2026 Basalt OS project <noreply@basalt-os.org> - 44-13
- basalt-release-server requires chrony. Systems installed by
  basalt-installer up to 0.2.5 had no time synchronisation service
  (Anaconda adds chrony by itself, that installer did not); with a
  hardware clock behind the real time, dnf refused repository signatures
  that were "not live yet". The upgrade installs chrony and this
  package's presets enable chronyd.
- basalt-release-server sets kernel.yama.ptrace_scope = 1
  (/usr/lib/sysctl.d/60-basalt-hardening.conf, applied at install on a
  running system): only a parent may attach to its children, as on
  Fedora Workstation and Ubuntu. Fedora's elfutils-default-yama-scope
  sets 0; this file sorts after it. Nothing in Basalt OS attaches to
  processes it did not start; gdb and strace on a program they start
  still work, gdb -p and strace -p need root.
- AppStream metadata of the operating system
  (/usr/share/metainfo/org.basalt-os.basalt.metainfo.xml): the component
  derived from os-release, with the Basalt OS version, its build date and
  the release type.

* Fri Nov 13 2026 Basalt OS project <noreply@basalt-os.org> - 44-12
- The tui-tools third-party repository only provides its own package
  names: /usr/share/dnf5/repos.override.d/30-tui-tools-filter.repo sets
  includepkgs on [tui-tools] (the tools, the tui-tools launcher,
  tui-tools-all and headscale), the same line the installer now writes.
  A package signed by that key under any other name, such as a system
  package, is invisible to dnf. Systems installed before the installer
  wrote the line get it from this file; it does nothing where the
  repository is not configured.

* Tue Oct 20 2026 Basalt OS project <noreply@basalt-os.org> - 44-11
- os-release names the edition: VARIANT="Desktop", VARIANT_ID=desktop
  while basalt-desktop is installed, VARIANT="Server", VARIANT_ID=server
  otherwise (the desktop edition reported Server). Both files ship in
  /usr/lib/os-release.d; /usr/lib/os-release links to one of them,
  switched by triggers on basalt-desktop.
- dnf without root verifies the Basalt repositories without asking: a
  user service (basalt-dnf-keys, at login and when the system's dnf cache
  changes) copies the keys root's dnf trusts for the Basalt repositories
  into the person's own per-repository keyring. Without it, `dnf
  repoquery` or `dnf makecache` without sudo stopped at a key import
  question, and failed with "Signing key not found" without a terminal.

* Tue Oct 20 2026 Basalt OS project <noreply@basalt-os.org> - 44-10
- Own /usr/share/dnf5/repos.override.d instead of requiring libdnf5. The
  requirement put libdnf5 and its dependencies (crypto-policies among
  them) before glibc in the install ordering, and Anaconda failed running
  crypto-policies' %%pre without a working /bin/sh.

* Wed Oct 07 2026 Basalt OS project <noreply@basalt-os.org> - 44-9
- The signature checks of the Basalt repositories (gpgcheck, repo_gpgcheck
  and the OpenBasalt key for basalt, basalt-tools and basalt-testing) are
  enforced by /usr/share/dnf5/repos.override.d/20-basalt-signatures.repo,
  which dnf applies after /etc/yum.repos.d and every upgrade replaces. An
  older or hand-written basalt.repo without repo_gpgcheck=1, which
  %%config(noreplace) kept in effect with only a .rpmnew next to it, no
  longer weakens them.
- Preset: enable basalt-snapshots-auto.service (snapshots set up at boot
  on a system that has none yet).

* Mon Oct 05 2026 Basalt OS project <noreply@basalt-os.org> - 44-8
- Version numbers of ADR 0015 (docs/versioning.md): VERSION_ID=44.0,
  VERSION "44.0 (dev)", PRETTY_NAME "Basalt OS 44.0 (dev)"; new fields
  BASALT_STAGE (dev, alpha.N, beta.N, rc.N, final) and BASALT_BUILD (the
  build date), PLATFORM_ID with the Fedora release; BASALT_CODENAME gone.

* Sun Oct 04 2026 Basalt OS project <noreply@basalt-os.org> - 44-7
- Preset: enable basalt-resolver.service (per-session default-deny
  egress) and basalt-ledger.service (the audit ledger), installed by
  default on servers (also in their own presets).
- New [basalt-tools] repository (ADR 0005): optional OpenBasalt tools
  such as Samba Conductor at $basalt_tools_url (default
  https://obpkg.org/basalt-tools), enabled, signature checked like
  [basalt], skip_if_unavailable so an outage never breaks dnf.

* Sun Oct 04 2026 Basalt OS project <noreply@basalt-os.org> - 44-6
- Repositories on https://obpkg.org: basalt_repo_url is
  https://obpkg.org/basalt; new dnf variables basalt_tools_url
  (https://obpkg.org/basalt-tools) and basalt_testing_url
  (https://obpkg.org/basalt-testing); new [basalt-testing] repository,
  disabled. Builds may override the three defaults (BASALT_DEFAULT_REPO_URL,
  BASALT_DEFAULT_TOOLS_URL, BASALT_DEFAULT_TESTING_URL in scripts/build-rpms.sh).

* Sun Oct 04 2026 Basalt OS project <noreply@basalt-os.org> - 44-5
- RPM-GPG-KEY-basalt is the OpenBasalt release key (fingerprint
  3601734842BD4E482D19DE4AE4EED5ECA395B302) instead of a placeholder.

* Sat Oct 03 2026 Basalt OS project <noreply@basalt-os.org> - 44-4
- os-release: VERSION_ID is the Fedora release; VERSION "44 (Basalt 0.0.1)",
  BUILD_ID, BASALT_VERSION and BASALT_CODENAME carry the Basalt version.
- Preset: enable basalt-assistantd.service, basalt-notify.service and
  basalt-audit-rotate.timer (also in basalt-assistant's own preset).

* Sat Oct 03 2026 Basalt OS project <noreply@basalt-os.org> - 44-3
- Preset: enable basalt-module-keys.service; basalt-tpm-resume.service stays
  off until basalt-tpm suspend enables it.

* Sat Oct 03 2026 Basalt OS project <noreply@basalt-os.org> - 44-2
- Preset: enable basalt-initial-snapshot.service.

* Sat Oct 03 2026 Basalt OS project <noreply@basalt-os.org> - 44-1
- Basalt OS 0.0.1 (pre-alpha): identity, repository, presets, server defaults.
