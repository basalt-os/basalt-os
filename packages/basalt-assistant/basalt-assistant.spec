# Basalt OS system assistant: diagnosis without a language model, typed
# proposals, confirmed changes with snapshots, a hash-chained audit log, an
# event engine, a decision layer and MCP tools. SELinux module in the
# -selinux subpackage.

%global selinuxtype targeted
%global modulename basalt_assistant
%global goipath github.com/basalt-os/basalt-os/packages/basalt-assistant
# Go binaries carry a Go build id (-B gobuildid); no separate debuginfo.
%global debug_package %{nil}

Name:           basalt-assistant
Version:        0.14.2
Release:        1%{?dist}
Summary:        Basalt OS system assistant: diagnosis, proposals, confirmed changes, audit
# The command runner is adapted from tui-kit (MIT).
# The table of NVIDIA GPUs is derived from NVIDIA's supported-gpus.json (Zlib).
License:        Apache-2.0 AND MIT AND Zlib
URL:            https://github.com/basalt-os/basalt-os
Source0:        %{name}-%{version}.tar.gz

# Go: built with the official Go release named by go.mod (go 1.27.4), not
# Fedora's golang, which can lag behind Go's security releases. build.sh
# puts a checksum-verified copy (scripts/go-toolchain.conf) first in PATH;
# nothing is downloaded here.
BuildRequires:  gcc
BuildRequires:  systemd-rpm-macros
BuildRequires:  selinux-policy-devel
BuildRequires:  make
BuildRequires:  bzip2
BuildRequires:  gettext
# The XKB registry and the console keymaps: %check validates keyboard
# actions against them (Fedora's golang used to bring both in through its
# own dependencies).
BuildRequires:  xkeyboard-config
BuildRequires:  kbd
# %%check validates the AppStream metadata.
BuildRequires:  appstream

Requires:       systemd
Requires:       snapper
Requires:       btrfs-progs
# basalt-rollback --kernel and --relabel, the pending rollback hook (0.3.0-2).
Requires:       basalt-snapshots >= 0.3.0-2
# The gate is optional, but an installed one must know this version's
# snapshot and driver actions (their id, until and channel arguments).
Conflicts:      basalt-gate < 0.3.3-2
# semanage, restorecon, setsebool, matchpathcon, getsebool, sesearch, seinfo
Requires:       policycoreutils
Requires:       policycoreutils-python-utils
Requires:       libselinux-utils
Requires:       setools-console
Requires:       python3-setools
Requires:       iproute
Requires:       diffutils
Requires:       findutils
Requires:       coreutils
Requires:       (%{name}-selinux = %{version}-%{release} if selinux-policy-%{selinuxtype})
# Data of the VSM decision backend, the default (decision.backend = vsm).
# Weak dependencies: without them the rules answer (marked fallback).
Recommends:     basalt-knowledge
Recommends:     basalt-vsm-planner
%{?systemd_requires}

%description
The Basalt OS system assistant diagnoses the system without a language
model. `basalt status`, `basalt why UNIT`, `basalt fix selinux`,
`basalt snapshots` and `basalt disk` read the journal, unit state, SELinux
denials and policy, snapshots and disk usage, and explain what is wrong.
A fix is a proposal made of typed actions; `basalt apply` shows the exact
commands, asks for confirmation, takes a snapshot before and after, runs
them, verifies the result and writes a hash-chained audit record.

basalt-assistantd watches the journal, disk usage and package transactions
and stores a diagnosis with a proposed fix for each event; it never changes
the system. basalt-mcp exposes the same diagnosers as MCP tools; its write
tools only store proposals. basalt-notify shows findings as desktop
notifications in local graphical sessions and can post them to a webhook
signed with HMAC-SHA256 (off by default); the journal always has them.
The audit log is sealed and rotated daily once it is large enough, and its
hash chain is verified across the rotated files.

The decision layer answers its cause and class questions with VSM by
default: a signed knowledge index (basalt-knowledge) and a small planner
(basalt-vsm-planner), in process, with deterministic rules as the
fallback. With the optional local model service (basalt-llm), `basalt ask`
accepts requests in English or Portuguese and the decision layer can use
the model as a backend; neither is enabled by default.

%package selinux
Summary:        SELinux policy module for the Basalt OS system assistant
BuildArch:      noarch
Requires:       selinux-policy-%{selinuxtype}
Requires(post): selinux-policy-%{selinuxtype}
%{?selinux_requires}

%description selinux
SELinux policy module basalt_assistant: the domain basalt_assistant_t for
basalt-assistantd and basalt-mcp, which may read what diagnosis needs and
write only its state directory and (append only) its audit log.

%prep
%setup -q -c

%build
export GOFLAGS="-mod=mod -trimpath" GOTOOLCHAIN=local GOPROXY=off
for c in basalt basalt-assistantd basalt-mcp basalt-notify basalt-gate-exec basalt-apply-exec; do
    go build -buildmode=pie -ldflags "-B gobuildid -X main.version=%{version}-%{release}" -o bin/$c ./cmd/$c
done
for po in po/*.po; do
    lang=$(basename "$po" .po)
    mkdir -p locale/$lang/LC_MESSAGES
    msgfmt --check -o locale/$lang/LC_MESSAGES/%{name}.mo "$po"
done
make -C selinux -f %{_datadir}/selinux/devel/Makefile %{modulename}.pp
bzip2 -9 selinux/%{modulename}.pp

%check
export GOFLAGS="-mod=mod" GOTOOLCHAIN=local GOPROXY=off
go test ./...
appstreamcli validate --no-net %{buildroot}%{_metainfodir}/org.basalt_os.Assistant.metainfo.xml

%install
install -Dpm 0755 bin/basalt %{buildroot}%{_bindir}/basalt
install -Dpm 0755 bin/basalt-mcp %{buildroot}%{_bindir}/basalt-mcp
# AppStream metadata for software centers (docs/appstream.md): this
# version, dated by SOURCE_DATE_EPOCH (the newest changelog entry).
appstream_date=$(date -u -d "@${SOURCE_DATE_EPOCH:-$(date +%%s)}" +%%Y-%%m-%%d)
install -d %{buildroot}%{_metainfodir}
sed -e "s/@VERSION@/%{version}/" -e "s/@DATE@/$appstream_date/" dist/org.basalt_os.Assistant.metainfo.xml.in \
    >%{buildroot}%{_metainfodir}/org.basalt_os.Assistant.metainfo.xml
install -Dpm 0755 bin/basalt-assistantd %{buildroot}%{_libexecdir}/basalt/basalt-assistantd
install -Dpm 0755 bin/basalt-notify %{buildroot}%{_libexecdir}/basalt/basalt-notify
install -Dpm 0755 dist/basalt-policy-query %{buildroot}%{_libexecdir}/basalt/basalt-policy-query
install -Dpm 0755 bin/basalt-gate-exec %{buildroot}%{_libexecdir}/basalt-assistant/basalt-gate-exec
install -Dpm 0644 dist/basalt-gate-exec@.service %{buildroot}%{_unitdir}/basalt-gate-exec@.service
install -Dpm 0755 bin/basalt-apply-exec %{buildroot}%{_libexecdir}/basalt-assistant/basalt-apply-exec
install -Dpm 0644 dist/basalt-apply@.service %{buildroot}%{_unitdir}/basalt-apply@.service
install -Dpm 0644 dist/basalt-updates-check.service %{buildroot}%{_unitdir}/basalt-updates-check.service
install -Dpm 0644 dist/basalt-updates-check.timer %{buildroot}%{_unitdir}/basalt-updates-check.timer
install -Dpm 0644 dist/basalt-updates-first-check.timer %{buildroot}%{_unitdir}/basalt-updates-first-check.timer
install -Dpm 0644 dist/basalt-offline-finish.service %{buildroot}%{_unitdir}/basalt-offline-finish.service
install -d %{buildroot}%{_unitdir}/multi-user.target.wants
ln -s ../basalt-offline-finish.service %{buildroot}%{_unitdir}/multi-user.target.wants/basalt-offline-finish.service
install -Dpm 0644 dist/basalt-offline-reboot.service %{buildroot}%{_unitdir}/basalt-offline-reboot.service
install -Dpm 0644 dist/basalt-drivers-refresh.service %{buildroot}%{_unitdir}/basalt-drivers-refresh.service
install -Dpm 0644 dist/basalt-snapshots-report@.service %{buildroot}%{_unitdir}/basalt-snapshots-report@.service
install -Dpm 0644 dist/basalt-snapshot-keep.service %{buildroot}%{_unitdir}/basalt-snapshot-keep.service
install -Dpm 0644 dist/50-basalt-assistant.rules %{buildroot}%{_datadir}/polkit-1/rules.d/50-basalt-assistant.rules
install -Dpm 0644 dist/basalt-assistantd.service %{buildroot}%{_unitdir}/basalt-assistantd.service
install -Dpm 0644 dist/basalt-notify.service %{buildroot}%{_unitdir}/basalt-notify.service
install -Dpm 0644 dist/basalt-audit-rotate.service %{buildroot}%{_unitdir}/basalt-audit-rotate.service
install -Dpm 0644 dist/basalt-audit-rotate.timer %{buildroot}%{_unitdir}/basalt-audit-rotate.timer
install -Dpm 0644 dist/81-basalt-assistant.preset %{buildroot}%{_presetdir}/81-basalt-assistant.preset
install -Dpm 0644 dist/basalt-assistant.tmpfiles %{buildroot}%{_tmpfilesdir}/%{name}.conf
install -Dpm 0644 dist/assistant.conf %{buildroot}%{_sysconfdir}/basalt/assistant.conf
install -dm 0700 %{buildroot}%{_sharedstatedir}/basalt-assistant
install -dm 0700 %{buildroot}%{_sharedstatedir}/basalt-assistant/proposals
install -dm 0700 %{buildroot}%{_localstatedir}/log/basalt-assistant
install -dm 0700 %{buildroot}%{_localstatedir}/cache/basalt-assistant
install -dm 2750 %{buildroot}%{_sharedstatedir}/basalt-assistant-reports
install -dm 0755 %{buildroot}%{_sharedstatedir}/basalt-assistant-published
install -Dpm 0644 selinux/%{modulename}.pp.bz2 %{buildroot}%{_datadir}/selinux/packages/%{selinuxtype}/%{modulename}.pp.bz2
install -Dpm 0644 selinux/%{modulename}.if %{buildroot}%{_datadir}/selinux/devel/include/distributed/%{modulename}.if
install -d licenses && install -pm 0644 LICENSE third_party/tui-kit.LICENSE internal/drivers/nvidia-gpus.LICENSE licenses/
# The NVIDIA Driver License Agreement the assistant shows before an install
# (embedded in the binary too: basalt drivers license nvidia).
install -pm 0644 internal/drivers/nvidia-driver-license.txt licenses/NVIDIA-Driver-License-Agreement.txt
for d in locale/*/LC_MESSAGES; do
    install -Dpm 0644 $d/%{name}.mo %{buildroot}%{_datadir}/$d/%{name}.mo
done
%find_lang %{name}

%post
%tmpfiles_create %{name}.conf
%systemd_post basalt-assistantd.service basalt-notify.service basalt-audit-rotate.timer basalt-updates-check.timer basalt-updates-first-check.timer
# The daily update check came with 0.14: an upgrade from an older version
# applies its preset once (a later "systemctl disable" by an administrator
# stays as it is).
if [ ! -e %{_sharedstatedir}/basalt-assistant/.updates-check-timer-preset ]; then
  if [ "$1" -gt 1 ]; then systemctl --no-reload preset basalt-updates-check.timer >/dev/null 2>&1 || :; fi
  touch %{_sharedstatedir}/basalt-assistant/.updates-check-timer-preset 2>/dev/null || :
fi
# On an upgrade the timer starts now when it is enabled (by the preset
# above, or still enabled from before), not only at the next start; a
# timer an administrator disabled stays off.
if [ "$1" -gt 1 ] && systemctl -q is-enabled basalt-updates-check.timer 2>/dev/null; then
  systemctl start basalt-updates-check.timer >/dev/null 2>&1 || :
fi

%preun
%systemd_preun basalt-assistantd.service basalt-notify.service basalt-audit-rotate.service basalt-audit-rotate.timer basalt-updates-check.timer basalt-updates-first-check.timer

%postun
%systemd_postun_with_restart basalt-assistantd.service basalt-notify.service
%systemd_postun basalt-audit-rotate.service basalt-audit-rotate.timer basalt-updates-check.timer basalt-updates-first-check.timer

%pre selinux
%selinux_relabel_pre -s %{selinuxtype}

%post selinux
%selinux_modules_install -s %{selinuxtype} %{_datadir}/selinux/packages/%{selinuxtype}/%{modulename}.pp.bz2

%postun selinux
if [ $1 -eq 0 ]; then
    %selinux_modules_uninstall -s %{selinuxtype} %{modulename}
fi

%posttrans selinux
%selinux_relabel_post -s %{selinuxtype}

%posttrans
# Systems set up before the basalt-keep roles: the snapshot "Undo the last
# update" needs and the NVIDIA driver's rollback snapshot get their role and
# leave snapper's number cleanup (idempotent; nothing is deleted). Not in a
# chroot or an image build.
if [ -d /run/systemd/system ] && ! systemd-detect-virt -q --chroot 2>/dev/null; then
    %{_bindir}/basalt snapshots keep-migrate >/dev/null 2>&1 || :
fi
# The outcome of the last check for updates, published for readers without
# access to the assistant's state (an upgrade from a version that did not
# publish it: readers get it now, not at the next check). The module and
# its file contexts are loaded by now (%%post selinux), so the directory
# and the file get their type.
if [ -e %{_sharedstatedir}/basalt-assistant/updates.json ]; then
    %{_bindir}/basalt updates publish >/dev/null 2>&1 || :
fi
restorecon -R %{_sharedstatedir}/basalt-assistant-published >/dev/null 2>&1 || :

%files -f %{name}.lang
%license licenses/LICENSE licenses/tui-kit.LICENSE licenses/nvidia-gpus.LICENSE licenses/NVIDIA-Driver-License-Agreement.txt
%{_bindir}/basalt
%{_bindir}/basalt-mcp
%{_metainfodir}/org.basalt_os.Assistant.metainfo.xml
%dir %{_libexecdir}/basalt
%{_libexecdir}/basalt/basalt-assistantd
%{_libexecdir}/basalt/basalt-notify
%{_libexecdir}/basalt/basalt-policy-query
%dir %{_libexecdir}/basalt-assistant
%{_libexecdir}/basalt-assistant/basalt-gate-exec
%{_unitdir}/basalt-gate-exec@.service
%{_libexecdir}/basalt-assistant/basalt-apply-exec
%{_unitdir}/basalt-apply@.service
%{_unitdir}/basalt-updates-check.service
%{_unitdir}/basalt-updates-check.timer
%{_unitdir}/basalt-updates-first-check.timer
%{_unitdir}/basalt-offline-finish.service
%{_unitdir}/multi-user.target.wants/basalt-offline-finish.service
%{_unitdir}/basalt-offline-reboot.service
%{_unitdir}/basalt-drivers-refresh.service
%{_unitdir}/basalt-snapshots-report@.service
%{_unitdir}/basalt-snapshot-keep.service
%{_datadir}/polkit-1/rules.d/50-basalt-assistant.rules
%{_unitdir}/basalt-assistantd.service
%{_unitdir}/basalt-notify.service
%{_unitdir}/basalt-audit-rotate.service
%{_unitdir}/basalt-audit-rotate.timer
%{_presetdir}/81-basalt-assistant.preset
%{_tmpfilesdir}/%{name}.conf
%dir %{_sysconfdir}/basalt
%config(noreplace) %{_sysconfdir}/basalt/assistant.conf
%dir %attr(0700,root,root) %{_sharedstatedir}/basalt-assistant
%dir %attr(0700,root,root) %{_sharedstatedir}/basalt-assistant/proposals
%dir %attr(0700,root,root) %{_localstatedir}/log/basalt-assistant
%dir %attr(0700,root,root) %{_localstatedir}/cache/basalt-assistant
%dir %attr(2750,root,wheel) %{_sharedstatedir}/basalt-assistant-reports
%dir %attr(0755,root,root) %{_sharedstatedir}/basalt-assistant-published
%ghost %attr(0644,root,root) %{_sharedstatedir}/basalt-assistant-published/update-check.json

%files selinux
%{_datadir}/selinux/packages/%{selinuxtype}/%{modulename}.pp.bz2
%{_datadir}/selinux/devel/include/distributed/%{modulename}.if
%ghost %verify(not md5 size mode mtime) %{_sharedstatedir}/selinux/%{selinuxtype}/active/modules/200/%{modulename}

%changelog
* Wed Dec 30 2026 Basalt OS project <noreply@basalt-os.org> - 0.14.2-1
- A new installation is checked for updates a few minutes after its
  first start (basalt-updates-first-check.timer, the same
  basalt-updates-check.service as the daily timer) instead of at the
  next daily run, so basalt updates no longer says "never checked" for
  up to a day. The timer runs only while
  /var/lib/basalt-assistant/updates-checked is missing; basalt updates
  check writes it once a check has had an answer from the repositories
  (ok, or a lasting failure). A first check that could not reach them
  writes nothing there, says "offline" as before and is tried again at
  the next start. The timer is turned on for new installations only.
- The diagnosis of a failed unit reads the state of its dependencies
  again when one of them is the root mount: unit names go to systemctl
  after "--", so "-.mount" is no longer read as options. The same for
  the unit state checks of stale proposals.
- unit.restart and update.install refuse a unit or package name that
  starts with "-", so no name can be read as an option of systemctl or
  dnf.

* Wed Dec 30 2026 Basalt OS project <noreply@basalt-os.org> - 0.14.1-1
- The check for updates loads each enabled repository on its own and
  says which one it could not check, and why: an expired signature, a
  signature not valid yet or certificate dates (the clock), a list that
  does not match its signing key, an unreachable repository. Every run
  has a deadline; a passing transport problem (an HTTP error, a sign-in
  page, a time-out) is said only when it lasts. The outcome per
  repository is kept in the updates report and shown by basalt updates.
- An upgrade from an assistant without basalt-updates-check.timer turns
  the daily check on once.
- The outcome of the last check is also published in
  /var/lib/basalt-assistant-published/update-check.json (type
  basalt_assistant_published_t, interface basalt_assistant_read_published)
  for readers that may not read the assistant's state.
- One report per container run kept out of files, folders or devices of
  this computer, with what to do (:z or :Z, --security-opt
  label=disable), never a label rule, boolean or policy change.
- basalt answer: the spoken processor name without (R) and (TM).
- Correct permissions for the assistant's log folder: the daemon and the
  MCP server open the existing audit log without O_CREAT, which asked
  for the right to create files in /var/log/basalt-assistant whenever
  the name had left the dentry cache (a denial after an idle while; the
  record was still written). basalt_assistant_t keeps read, append and
  lock on the log and only lists its folder (the unused add_name is
  gone). basalt audit init (root) creates a missing log, append-only;
  basalt-assistantd.service runs it before the daemon starts.
  A record that cannot be written is said in the journal at priority
  error, with its text.
- Clearer reports: a denial of one of Basalt's own domains (basalt_*_t)
  is one report per domain and object type that says it is a problem in
  Basalt, not something the person did, and what to send when reporting
  it, never "looks deliberate"; a denial of an agent says its
  confinement held. pasta looking into a FUSE folder and a container
  changing the owner or mode of its stdio pipes are one low note per
  shape that says nothing is broken, never a proposal or "no known fix".

* Fri Dec 04 2026 Basalt OS project <noreply@basalt-os.org> - 0.14.0-1
- basalt answer: the time, the date, the day of the week, the time zone,
  the battery, uptime, free disk space, the network, the system's
  version, and the processor and memory, answered without a model or the
  network, in English and Brazilian Portuguese, each with a spoken form.
  A fixed list of phrasings matched as a whole; everything else keeps its
  path. basalt ask tries it first; the desktop calls basalt answer --json.
- Proposals that went stale are closed: a unit active again, an SELinux
  proposal quiet for selinux_quiet with its fix in place, a proposal from
  the command line or MCP whose change already holds (resolved), and any
  proposal not seen again for stale_after (no longer applies, status
  expired). Each closing is audited; basalt apply says the proposal no
  longer applies; basalt recheck ID shows the verdict and changes
  nothing. last_seen follows every sighting. Snapshot rollbacks and
  deletes keep their own expiry.
- basalt-assistantd publishes the pending list in
  /var/lib/basalt-assistant-reports/pending.json (the JSON of basalt
  pending --json, the MOK one-time password's hash withheld), at start
  and whenever the list changes.

* Thu Dec 03 2026 Basalt OS project <noreply@basalt-os.org> - 0.13.6-1
- basalt drivers: the NVIDIA driver comes from the basalt-nonfree channel
  that follows the system (basalt-nonfree-testing on a system that follows
  basalt-testing), and the channel is asked what it has before anything
  is offered: a repository that is not published or does not answer,
  missing driver packages, no module for the running kernel and an
  installed kernel newer than the one the driver follows each get their
  own message and no install. The install's first step checks the same
  and stops before anything changes; dnf no longer skips a missing package.
- basalt drivers: the desktop's interface for the NVIDIA install and
  removal (driver.remove), the Basalt module CA enrollment from the desktop
  (mok.enroll), consent and enrollment records only the person can make.
- basalt snapshots: what the desktop's Snapshots page needs (reports,
  snapshot.create, keep while started read-only from the boot menu); every
  rollback and delete names its snapshot by number, date and subvolume
  UUID, expires, and starts with a guard that stops it during a package
  change. Requires basalt-snapshots 0.3.0-2, conflicts with an older
  basalt-gate than 0.3.3-2.
- basalt-mcp: read tools work for an administrator without root.
- AppStream metadata (org.basalt_os.Assistant.metainfo.xml).

* Mon Nov 23 2026 Basalt OS project <noreply@basalt-os.org> - 0.13.5-1
- The update check runs dnf makecache with -y, so dnf imports the keys
  named by the repositories' gpgkey files, and it fails when a
  repository's metadata did not verify instead of reporting that no
  updates are waiting.
- The assistant never proposes widening an agent's confinement: a
  denial of a basalt_agent_* domain is reported as suspicious with no
  action, the domain's own type is not a candidate file type, and a file
  directly in a home directory no longer leads to a rule for the whole
  home.

* Mon Nov 16 2026 Basalt OS project <noreply@basalt-os.org> - 0.13.4-2
- Built with the official Go 1.27.4 (checksum pinned) instead of Fedora's
  golang 1.26, which has standard library vulnerabilities on reachable
  paths (net/http, GO-2026-6859 among them). go.mod: go 1.27.4.

* Thu Nov 05 2026 Basalt OS project <noreply@basalt-os.org> - 0.13.4-1
- basalt fallback gnome|basalt: the GNOME fallback's login screen as a
  proposal (desktop.fallback, gate 0.3.3): it enables the target display
  manager first, then disables the other, checks both, and takes the
  snapshot pair before applying.
- basalt status and check results in the reader's language;
  problems_local in basalt status --json next to the English problems.
- busctl options end before the Notify arguments.
- basalt apply asks and reports in the reader's language and accepts
  their word for yes (the applier had no catalog: English only).
- basalt status lines its values up under the translated labels (pt_BR
  "Registro de auditoria" ran into its value), counting letters, not bytes.

* Wed Oct 21 2026 Basalt OS project <noreply@basalt-os.org> - 0.13.3-1
- The body of proposals and reports in the reader's language: basalt
  show, pending and apply, and the proposal part of why, fix and disk,
  print what is wrong, what will run, the risk, the undo, the next
  step, the evidence headings and the applied result in the person's
  catalog (pt_BR translates all of it).
  Text written from facts is rendered in that language; reports stored
  in English without facts (updates, channels, sources, keyboard,
  security, an apply that did not finish) and what each check proves
  are translated sentence by sentence; commands, ids, codes, evidence
  and logs stay as they are. The daemon's log, MCP clients and the
  audit log stay English (a Tr chosen by the caller, English by
  default). show --json and pending --json keep the English text and
  add report_local, status_local and checks_local next to title_local.
  The optional humanize model writes English, so it is skipped for
  other languages. Tests: every catalog call (tr.T too) is in the
  template and translated, every scenario rendered with a pseudo
  catalog leaves no English prose, and every stored report sentence and
  check is a known form.

* Tue Oct 20 2026 Basalt OS project <noreply@basalt-os.org> - 0.13.2-1
- Proposal titles in the reader's language: titles stay stored, logged
  and audited in English, and basalt pending --json and basalt show
  --json add title_local, the title translated with the person's
  catalog, which the desktop shows. internal/titles knows every title
  the daemon, the command line and the typed actions write (forms with
  their values, causes translated too, an action's commands part by
  part); text it does not know stays English. pt_BR translates all of
  them; tests check every form, and that every action's command
  description is a known form.

* Tue Oct 20 2026 Basalt OS project <noreply@basalt-os.org> - 0.13.1-1
- The assistant's own executor units (basalt-apply@ID_CODE,
  basalt-gate-exec@REQUEST) never get a unit proposal named after them
  ("basalt-apply@p-..._....service stopped: cause unknown"). When one
  fails, the applied proposal's record tells the outcome; an apply that
  was interrupted (a package upgrade or a restart stopped it) leaves the
  proposal waiting; anything else is a report in plain words: which
  change did not finish, the log's reason when it gives one, and that
  the change still waits. Such proposals filed by older versions are
  closed.
- basalt channels enable basalt-nonfree-testing stores no proposal while
  its definition (basalt-nonfree-release) is in no enabled repository:
  it says so and how to get it, instead of a proposal whose first
  command fails.
- A package transaction that runs longer than two minutes (a large
  upgrade) was reported as "package transaction failed" while it was
  still running and stayed so afterwards. The proposal is closed once the
  transaction's post snapshot appears.

* Thu Oct 08 2026 Basalt OS project <noreply@basalt-os.org> - 0.13.0-1
- basalt security audit, accept ITEM, review ITEM and risks: the
  audit.run, risk.accept and risk.review proposals behind Security and
  Activity's Run audit, I accept this risk and Review again. The audit
  runs the AI audit suite as the unprivileged account basalt-audit
  (basalt-audit-suite, installed from the Basalt repositories when
  missing); accepted risks (encryption, Secure Boot, TPM, audit, ledger;
  never SELinux, updates or snapshots) go to
  /etc/basalt/security/accepted-risks.json with who and when.
- basalt status as a normal user: no more "A rollback is waiting" and
  "Snapshots none" from btrfs and /.snapshots errors without root; it
  says only root can check. basalt snapshots diff and basalt pending say
  they need root instead of raw permission errors.
- Reports of an SELinux denial with no known fix open with a plain
  sentence (what happened, nothing to do now) before the SELinux terms
  and the raw AVC.

* Thu Oct 08 2026 Basalt OS project <noreply@basalt-os.org> - 0.12.3-1
- MCP basalt_drivers (and basalt_propose_driver) in the confined server
  read the report root wrote (basalt drivers refresh, Settings) instead of
  running rpm, dnf and mokutil in basalt_assistant_t, which has no rights
  on the package database, dnf's cache or the kernel's key rings: every
  call was denied (and mokutil's key ring walk flooded the audit log),
  and the driver showed as unavailable. Without root's report the server
  lists the GPUs and says how to get the rest. SELinux: read the PCI id
  database (hwdata_t) for GPU names (basalt_assistant 0.3.1).
- basalt status: "Snapshots are off" when the root has no snapper
  configuration, with the reason (not btrfs; or btrfs and set up at the
  next boot by basalt-snapshots-auto.service).
- basalt channels reads dnf's vendor overrides
  (/usr/share/dnf5/repos.override.d, where basalt-release enforces the
  signature checks) as dnf does, so it shows the settings in effect.

* Tue Oct 06 2026 Basalt OS project <noreply@basalt-os.org> - 0.12.2-1
- basalt keyboard: the system's keyboard (the login screen, the text
  console, new accounts), and the keyboard.system proposal (basalt keyboard
  set LAYOUTS [--options OPTIONS]) that the desktop's Settings, Keyboard
  stores through its read helper. Layouts, variants and options are checked
  against the system's XKB registry; the executor runs localectl
  set-x11-keymap and set-keymap (no snapshot: one setting).

* Tue Oct 06 2026 Basalt OS project <noreply@basalt-os.org> - 0.12.1-1
- An offline update no longer restarts the computer by itself: it stays
  staged until Settings' 60 second countdown ends (or Restart now), through
  basalt-offline-reboot.service (basalt updates restart); a start that did
  not run it keeps it staged.
- basalt-offline-finish.service is linked into multi-user.target.wants by
  the package (it was enabled by a preset only, which an upgrade skips).
- The %files list of 0.12.0 sat in %install; the sources test read a file
  outside the package. Both fixed.
- The Additional drivers report the desktop reads is written by
  basalt-drivers-refresh.service (basalt drivers refresh); with --cached,
  basalt drivers, drivers install and drivers rollback run no rpm or dnf.

* Tue Oct 06 2026 Basalt OS project <noreply@basalt-os.org> - 0.12.0-1
- Updates, channels and software sources (docs/updates.md): basalt updates
  and basalt channels, and the actions update.check, update.install,
  update.rollback, repo.enable, repo.disable, source.add, source.remove.
- update.install installs offline (dnf offline, at the next start, before
  the session) when the set replaces core packages; snapshots before and
  after in both modes; basalt-offline-finish.service records the result.
- The desktop applies proposals through basalt-apply@.service and checks
  for updates through basalt-updates-check.service (basalt-apply-exec,
  SELinux basalt_apply_t, polkit rule 50-basalt-assistant.rules); it never
  runs dnf or basalt apply itself.

* Tue Oct 06 2026 Basalt OS project <noreply@basalt-os.org> - 0.11.0-1
- The approval gate (ADR 0020 phase 2, docs/gate.md): with basalt-gate
  installed, basalt apply tells the gate what root decided at the
  terminal (shadow mode); where the gate decides (enforce = apply), the
  proposal is queued there with its fingerprint as the short code, root's
  typed yes or --yes --confirm CODE is recorded as the person's decision,
  a decision in the desktop shell or the queue is just as good, and
  basalt-gate-exec@REQUEST.service (basalt apply REQUEST --gate, SELinux
  basalt_gate_exec_t) claims the decision and applies the proposal with
  its snapshots, checks and audit record. basalt submit ID queues a
  proposal for the shell. Without the gate nothing changes.

* Mon Oct 05 2026 Basalt OS project <noreply@basalt-os.org> - 0.10.0-1
- Additional drivers: basalt drivers finds the graphics hardware and the
  driver that fits (the NVIDIA driver of the opt-in basalt-nonfree
  repository for Turing and newer GPUs), shows the NVIDIA Driver License
  Agreement, and proposes driver.install, a new action of the closed set
  (repository on, packages, nouveau off, a trial start that falls back to
  nouveau); basalt drivers rollback returns to the snapshot taken before.
  MCP tools basalt_drivers and basalt_propose_driver_install.
- Until the basalt-nonfree repository is published (no enabled
  repository offers basalt-nonfree-release in dnf's cached metadata, and
  it is not installed), basalt drivers reports the action unavailable
  ("Driver installation is coming soon"), recommends and proposes no
  install; state.nonfree_available tells the desktop.

* Sun Oct 04 2026 Basalt OS project <noreply@basalt-os.org> - 0.9.0-1
- basalt feedback: an opt-in report to the Basalt OS project. The person's
  own text plus, only for the parts they accept one by one, the OS
  version, the basalt-* package versions, a hardware summary and the
  assistant's recent findings. Personal data is scrubbed (host and user
  names, IP and MAC addresses, paths under /home and /root, tokens, keys,
  passwords), the exact payload is shown and sent only after a yes; it
  can be edited first. Without a terminal, --preview prints the payload
  and a confirmation code and --yes --confirm CODE sends exactly that
  payload (the hook for the shell's future voice action "send feedback").
  It sends from the person's session; the confined daemon has no network.
  [feedback] endpoint and timeout in assistant.conf (empty endpoint: off).
- Translation catalogs (gettext, domain basalt-assistant) with Brazilian
  Portuguese as the first translation; the feedback flow's text goes
  through them. A test keeps po/basalt-assistant.pot current and checks
  every translation for completeness and placeholders.

* Sun Oct 04 2026 Basalt OS project <noreply@basalt-os.org> - 0.8.0-1
- The VSM backend is the default decision backend ([decision] backend =
  vsm in the shipped assistant.conf and the built-in default). The rules
  stay the fallback: they answer, marked "(fallback)" with the reason in
  the decision record, when basalt-knowledge or basalt-vsm-planner is
  missing or damaged, the knowledge manifest is not signed by the
  OpenBasalt knowledge subkey, or a question takes more than 2 s.
  backend = rules keeps the previous behaviour. A modified assistant.conf
  is kept on upgrade (the new one is saved as assistant.conf.rpmnew).
- basalt-knowledge and basalt-vsm-planner are weak dependencies
  (Recommends) instead of suggestions, so a default install has them.

* Sun Oct 04 2026 Basalt OS project <noreply@basalt-os.org> - 0.7.0-1
- VSM backend speaks DSL 3: the file-permission finding (dac_denied) has
  its own code (dm), oom_killed is in the table; the audit of every
  finding against the DSL is in internal/vsm (NotCodes).
- Signed knowledge: the index is used only when manifest.json.sig is a
  valid OpenPGP signature by the pinned OpenBasalt knowledge subkey of the
  pinned release key (checked with the Go standard library: subkey
  binding with its back signature, revocations, expiry, RSA PKCS#1 v1.5
  over SHA-256/384/512) and the manifest addresses every file; anything
  else falls back to the rules with the reason recorded ([vsm]
  require_signature, knowledge_key, knowledge_signer).
- Questions from the confined view carry that fact; the VSM backend
  spreads part of an abstention's probability over the options there
  (evidence-coverage calibration shipped with the planner), so its
  confidence reflects what the daemon could not see.
- basalt-eval knowledge-verify checks an index as the assistant does.
- SELinux denials of its own domain removed: no label lookup (matchpathcon
  stats the path) for paths under /proc and /sys, whose labels never come
  from file contexts; users and groups for the file-permission check read
  from /etc/passwd and /etc/group (id, getent and stat %U went through
  NSS, whose systemd module reads systemd-userdbd's runtime directory).

* Sun Oct 04 2026 Basalt OS project <noreply@basalt-os.org> - 0.6.3-1
- basalt NAME ... runs basalt-NAME for a NAME the command does not have,
  so basalt ledger works: only an executable regular file in
  /usr/libexec/basalt or /usr/bin (never PATH), lower-case names, the
  built-in commands and the assistant's own helpers excluded.
- Audit log: files sealed within the same second (audit-TS.jsonl,
  audit-TS-2.jsonl, ...) are read in sealing order, so verify no longer
  fails after rotations in the same second.

* Sun Oct 04 2026 Basalt OS project <noreply@basalt-os.org> - 0.6.2-1
- A denial's fix is proposed only when the decision is confident in the
  class the fix was built for, never for a confident "unknown" or another
  class (a model or VSM backend can be confident in either).
- VSM backend: a known case without a verified fix (for example a port
  another service's type owns) is never confident enough for the
  automatic path of avc.class.

* Sun Oct 04 2026 Basalt OS project <noreply@basalt-os.org> - 0.6.1-1
- Policy queries: one walk of the policy per batch of queries
  (basalt-policy-query, python3-setools), answers reused for as long as the
  same policy is loaded (the kernel's policy load counter), and kept across
  runs by the root command line only, in a root-only cache it never shares
  with the confined daemon. The domain of a unit is only looked up when
  denials or "Permission denied" need it.
- Crashes: a unit that crashes again and again (systemd restarts, the same
  exit status repeated, the start limit) or right as it starts gets no
  restart proposal, only the evidence and how to investigate; a restart is
  proposed for a first crash after the unit ran for a while.

* Sun Oct 04 2026 Basalt OS project <noreply@basalt-os.org> - 0.6.0-1
- Optional VSM decision backend (decision.backend = vsm): a knowledge
  index (package basalt-knowledge) ranks known cases for the diagnosers'
  findings, a small planner (package basalt-vsm-planner) judges them, and
  a deterministic guard turns any pick the evidence does not fully support
  into the cautious answer. It answers unit.cause, avc.class, disk.cause
  and dnf.next; the rules stay the default and the fallback. Its decisions
  carry the picked case, the candidates and the knowledge version in the
  audit log.
- SELinux: basalt_knowledge_t for the shipped knowledge and weights,
  read only; the daemon may read dnf5.log (it was denied, so the event
  engine missed failed post-install scriptlets).
- basalt-eval decide -backend vsm measures it next to the rules.

* Sun Oct 04 2026 Basalt OS project <noreply@basalt-os.org> - 0.5.0-1
- Plain, friendly English everywhere: each finding says what is wrong,
  why, what applying will do, the risk, how to undo it and the next step;
  the exact commands stay in their own block; length follows severity.
- Proposals carry the structured facts their text is written from.
- Optional humanize layer (off by default): a local or, by opt-in, remote
  OpenAI-compatible model writes the explanation from the facts only; a
  faithfulness check rejects any text naming a value outside the facts,
  and the template is shown instead. Remote requests are redacted and
  shown before they leave the machine.
- MCP clients never receive the confirmation code (basalt_proposal too).
- basalt-eval render-data and humanize replace the render experiment.

* Sat Oct 03 2026 Basalt OS project <noreply@basalt-os.org> - 0.4.0-1
- Fixes from a live run on a lab VM. SELinux policy queries retry with a
  jittered backoff when another process holds /sys/fs/selinux/policy
  (EBUSY) and a query that still fails is an error and an incomplete
  diagnosis, never "no rule"; answers are cached briefly per process.
- Config checkers (nginx -t and the others) run in a private mount
  namespace where every file system is a throwaway overlay (basalt
  __sandbox): a diagnosis no longer creates the log files a configuration
  names. A restore candidate is the newest snapshot copy that passes the
  checker in place of the current file; copies that fail are listed.
- The AVC path search covers the document roots in the nginx and httpd
  configurations and the usual web roots; every answer must be a valid
  path with the AVC's name and inode (find's error text is never a path).
- The service domain comes from the policy (the transition from init_t,
  or SELinuxContext=): a unit that runs a shell is unconfined_service_t,
  not shell_t. "Permission denied" is checked against file mode and owner
  for the unit's User= first (DAC), so file permissions are not blamed on
  SELinux.
- Out-of-memory kills (result oom-kill, systemd and kernel messages) are
  recognized: cause crashed, the memory limits as evidence, no restart.
- From the confined daemon and the MCP server a file restore or a rollback
  is a hint, not an action; basalt confirm ID checks the snapshot as root
  and stores it as a proposal. Proposals are validated when stored and
  applied.

* Sat Oct 03 2026 Basalt OS project <noreply@basalt-os.org> - 0.3.0-1
- Installed and enabled by default (the daemon only proposes; applying
  still needs basalt apply and a confirmation).
- Audit log sealed rotation: basalt audit rotate (daily timer, [audit]
  rotate_size) ends the file with a seal record carrying the SHA-256 of
  its content, keeps it immutable and starts the next file with a continue
  record chained to the seal; basalt audit verify checks every file.
- basalt-notify: desktop notifications (freedesktop) for findings the
  decision layer marks, only where a graphical session exists; optional
  HMAC-signed webhook ([notify] in assistant.conf), off by default.

* Sat Oct 03 2026 Basalt OS project <noreply@basalt-os.org> - 0.2.0-1
- Optional local language model (package basalt-llm): basalt ask translates
  requests in natural language into basalt commands (schema-constrained,
  validated, grounded in the request; changes are never run from it), and
  an opt-in model backend for the decision layer (option probabilities from
  token log-probabilities, per-question temperature). Rules stay the default.
- Unit-cause questions carry the journal lines, disk-cause questions the
  sizes, for a model backend.
- [translator] prompt = auto (new default): the compact prompt for a
  fine-tuned translator (basalt-translator-*), the prompt with examples
  for any other model, by the name the model service reports.

* Sat Oct 03 2026 Basalt OS project <noreply@basalt-os.org> - 0.1.0-1
- First version: basalt CLI (status, why, fix selinux, snapshots, disk,
  pending, apply, ignore, audit), basalt-assistantd event engine, decision
  layer with a rules backend, MCP server, SELinux module.
