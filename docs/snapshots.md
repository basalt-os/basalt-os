# Snapshots from the desktop

Basalt OS keeps snapper snapshots of the root file system before and after
every dnf transaction, and around every change the system assistant
applies. The desktop's Settings, Snapshots page (basalt-shell) shows them
and lets an administrator go back to one, delete old ones and take one by
hand. This page describes what the system side gives the desktop and
which rules it applies. The page itself is described in basalt-shell's
`docs/design.md` ("Snapshots").

## Commands

| Command | Who | What |
|---|---|---|
| `basalt snapshots page [--json] [--cached]` | anyone who can read the list | the page report (below); with `--cached`, from the report root's unit wrote, brought up to date with the list as it is now |
| `basalt snapshots refresh` | root | measure the snapshots and write the page report |
| `basalt snapshots changes N [--files] [--json] [--cached]` | root, or `--cached` | what differs between snapshot N and the system now: the packages, or with `--files` the changed system files (`snapper status N..0`; of the first 500 changes, only paths under /usr, /etc, /opt and /boot are named, the rest are counted) |
| `basalt snapshots propose rollback N` | root stores | `snapshot.rollback` to N (a post snapshot is refused: roll back to its pre) |
| `basalt snapshots propose delete N,M,...` | root stores | one `snapshot.delete` per snapshot |
| `basalt snapshots propose cleanup --expect N,M,...` | root stores | the cleanup plan as `snapshot.delete` actions, refused when the plan is not exactly the list the preview showed |
| `basalt snapshots propose create --description-hex HEX` | root stores | `snapshot.create`: a snapshot now, with the description given as hexadecimal UTF-8 (at most 10 snapshots taken by hand exist at a time) |
| `basalt snapshots guard [--idle] [--until T] [--id N@DATE@UUID] [--role R] [--manual-below N]` | root | the first step of every snapshot rollback, delete, update undo and snapshot taken by hand (below) |
| `basalt snapshots keep-booted` | root | started read-only from the boot menu's snapshot: make it the system (run by `basalt-snapshot-keep.service`) |
| `basalt snapshots measure` | root | what the kept snapshots hold, measured once with `btrfs filesystem du` (at most 8 minutes; run by `basalt-snapshots-report@space.service`) |
| `basalt snapshots keep-migrate` | root | give the existing undo and driver snapshots their role, out of snapper's number cleanup (run when basalt-assistant is installed or updated) |

Storing a proposal changes nothing. It is applied like every other
proposal: `basalt apply ID` at a terminal, or from the desktop through
`basalt-apply@ID_CODE.service` (an administrator's password) or the
approval gate.

The root unit `basalt-snapshots-report@INSTANCE.service` runs `refresh`
(instance `list`), `measure` (instance `space`) or `changes` (instances
`packages-N`, `files-N`) through
`basalt-apply-exec` in `basalt_apply_t`, at idle I/O priority. Polkit lets
an administrator at the computer start it without a password. It takes a
start limit (6 a minute per instance), the reports run one at a time (a
lock), and a report younger than 10 minutes is reused, so a program that
starts every `files-N` at once cannot walk every root in parallel. The
desktop reads the results with `--cached`, so its read helper never runs
rpm, snapper or a btrfs change; a test of the command line checks the
forms the helper allows (`TestSnapshotsReadHelperForms`).

Reports: root keeps them in `/var/lib/basalt-assistant`
(`snapshots-page.json`, `snapshots-summaries.json`,
`snapshots-packages-N.json`, `snapshots-files-N.json`, the last 7 of each
kind). The page report and the package reports are published for
administrators in `/var/lib/basalt-assistant-reports` (mode 2750
root:wheel); the file report is not: it stays root's and is read through
the desktop's read helper.

## Safety of a rollback

Kernels live on /boot, outside the snapshots. A rolled-back root must have
the modules of a kernel still on /boot, else it cannot load the drivers for
/boot/efi (vfat), an encrypted /home (dm_crypt) and other disks, and starts
in emergency mode. With three kernels kept, any long-lived snapshot (taken
by hand, the first one) reaches that point after three kernel updates.

- A kernel is usable for a root when its image and initramfs are on /boot
  and the root has its complete modules tree (`modules.dep` and `kernel/`;
  an empty or partial directory left behind does not count) with the
  modules the root's own mounts need: the file systems its fstab mounts at
  boot (vfat for /boot/efi, ext4, xfs) and dm_crypt when its crypttab opens
  a volume, built in or present with the files they depend on.
- When the proposal is stored, the newest usable kernel is chosen and named
  in the proposal (`kernel` parameter; the sheet shows it). When there is
  none, the rollback is refused with the kernels on /boot, what each lacks,
  and what would be needed.
- When it is applied, `basalt-rollback --kernel K N` checks everything that
  can refuse before snapper switches the default subvolume: the kernel and
  its modules, its boot entry (made the default first, restored if the
  switch fails), at least 64 MiB free on the root, and no update prepared
  for the next start. After the switch the rollback has happened: the
  remaining steps (the relabel unit, removing an update the snapshot had
  prepared, the snapshot menu) only warn. The apply then ends with "Rolled
  back to snapshot N, restart needed, with K warning(s)", never with a
  failure that would let the same rollback be applied again; each warning
  is also a notice in /var/log/basalt/snapshots.log, which the page shows.
- When the system uses the NVIDIA driver and the snapshot has no NVIDIA
  module for that kernel, the proposal says the computer may start without
  graphics acceleration and the driver may need to be installed again.
- `/etc` goes back with the root: passwords, users and groups, Wi-Fi and VPN
  connections, fstab and crypttab, the kernel command line. Data volumes do
  not; the proposal names those present (databases, containers, virtual
  machines) and says data written by newer software may not suit the older
  one.
- Relabel: only the data volumes under /var and /srv whose file contexts
  differ between the running policy and the snapshot's (compared rule by
  rule for each mount point, not by the policy file, so a module change
  elsewhere relabels nothing) are named in the proposal (`relabel`, colon
  separated). basalt-rollback writes into the rolled-back root a one-shot
  unit, `basalt-rollback-relabel.service`, that runs `restorecon -R -x` on
  each of them (never crossing into another file system: container storage
  or virtual machine disks on their own volumes are walked only when they
  are named). It has a 15 minute timeout, removes itself, its marker and
  its script after success, and after three failed starts gives up with a
  notice. /home is never relabeled.
- The package difference on the sheet is one measured in the last 10
  minutes (the desktop measures it just before storing), else "not
  measured".

### Kernel updates while a rollback waits

A kernel installed after a rollback and before the restart goes into the
root that the restart leaves, and kernel-install makes it the default boot
entry: the rolled-back root has no modules for it. Three layers:

- Basalt's own paths refuse package changes while a rollback waits (or
  while the system runs from a snapshot started from the boot menu): `basalt
  apply` refuses every proposal whose commands install, update or remove
  packages (Settings, Updates and Additional drivers apply that way).
- The libdnf5 actions hook `basalt-rollback-pending.actions` (next to the
  snapshot hook) stops every libdnf5 transaction once it is resolved, before
  anything is downloaded or a snapshot is taken: dnf at a terminal, and
  GNOME Software when PackageKit uses libdnf5. `dnf --disableplugin=actions`
  goes on anyway (it also skips the pre and post snapshots).
- Whatever installed the kernel, `basalt-boot-entry-check.service` runs
  `basalt-rollback --check-boot-entry` at shutdown: when the default entry's
  kernel cannot start the root of the next start, the newest kernel that
  can becomes the default, with a notice. It also removes an update the
  rolled-back root had prepared for its next start.

The page's banner for a rollback waiting says not to install updates before
restarting.

## Stored proposals

- Every snapshot rollback, delete and update undo, whatever made the
  proposal, takes one path before it is stored: Settings, Snapshots;
  `basalt snapshots rollback`; `basalt updates rollback`; `basalt drivers
  rollback`; `basalt disk`; and `basalt confirm`, which turns the hints of
  the confined daemon and of MCP clients into proposals (the rollback after
  a failed dnf transaction, a disk report's delete, `basalt_propose_action`
  with `snapshot.delete`: from the confined view a delete is a hint too).
  It names each snapshot by number, creation date and subvolume UUID (`id`,
  `N@YYYYMMDDhhmmss@UUID`: snapper reuses a number once the highest snapshot
  is deleted), sets an expiry 30 minutes ahead (`until`), the kernel and
  relabel of a rollback, and the role of a delete, and applies the rules
  above and below. A proposal without them is never stored nor applied: one
  stored by an older version is refused with "ask again".
- Its first step is `basalt snapshots guard`, which stops the apply, with
  nothing changed, when the proposal expired, when the number now names
  another snapshot, when a delete's snapshot took another role since, when
  a package change runs (or PackageKit installs, or an update is prepared
  for the next start). A snapshot taken by hand is guarded too: it expires,
  and it is refused when ten taken by hand already exist.
- "A package change runs" means: the rpm database's transaction lock is
  held, or dnf, dracut, akmods or kernel-install runs. An rpm query does not
  count. The same check runs when a rollback, delete or cleanup is stored.
  A pre snapshot without its post is a running transaction for its first 10
  minutes and an unfinished change after that: never in a cleanup, and only
  deleted on its own, with the sheet saying what it is.
- A proposal the person declines on the shell's sheet is closed
  (`basalt ignore`, through the read helper; tried again when it fails),
  never applied later; one that still could not be closed expires.
- A proposal that cannot be saved (a read-only root, a full disk) is an
  error, never reported as stored.

## Started from the boot menu

The boot menu's "Basalt OS snapshots" starts a snapshot read only
(`basalt.snapshot=N` on the kernel command line). Nothing can be stored
then, and the cached reports are that snapshot's old ones: the page report
ignores them, says `read_only` and offers only keeping that state.
Keeping it is not a proposal: `basalt-snapshot-keep.service` runs
`basalt-rollback` (which keeps the started snapshot), asks for an
administrator's password through polkit after the person confirmed on the
shell's sheet, refuses on a normal start, and records it in the audit log on
/var/log. Polkit asks for the password only of a process in the active local
session: an agent or a remote session cannot make the dialog appear. From a terminal: `sudo basalt-rollback`, then restart. Restarting
without keeping returns to the system as it was.

## Layouts

Rollbacks are refused, and the page says why, when the system runs from the
btrfs top-level subvolume, when the kernel command line names the root
subvolume (`rootflags=subvol=`, except on a start from the boot menu), or
when /boot is part of the root's btrfs file system (a directory of the root
or a subvolume of it): kernels would roll back with the root and the boot
loader could stop finding its files. Basalt OS keeps /boot on its own
partition. No snapper configuration for the root: the page explains and
offers nothing.

## The page report

- `entries`, newest first: one per change. A post snapshot joins its pre
  (`number` is the pre, `post` the post, `numbers` both). `kind`:
  `packages` (a dnf transaction), `assistant` (a change the assistant
  applied, with its `proposal`), `manual` (taken by hand), `timeline`,
  `rollback` (kept by a rollback), `initial` (the first snapshot),
  `other`. `summary` counts what a transaction installed, updated and
  removed, with the first package names (computed once per pair, at most
  12 per refresh; `summaries_pending` says how many are left).
- `running_number` and `default_number`: the snapshot the root runs from
  and the one the next start uses (0: the original root subvolume);
  `rollback_pending` when they differ; `booted_number` when started
  read-only from the boot menu (`basalt.snapshot=N`).
- `busy`: a pre snapshot without its post younger than 10 minutes, a
  transaction still running. Changes wait.
- `space`: `measured` (btrfs quota groups), `inconsistent` (quotas need a
  rescan), `quota_off`, or `unknown`. `exclusive_bytes` per entry is what
  only its snapshots hold; `total_bytes` the sum, without the running
  root's own.
- `available` false with `reason` `no_btrfs`, `no_snapper` or
  `unreadable`: the page explains and offers nothing.
- `space.free_bytes`, `space.size_bytes`: the root file system's;
  `space.measured` the last "measure space" (`bytes` by snapshot,
  `partial` when it stopped at its limit); per entry `measured_bytes` and
  `old_release`.
- `notices`: the last lines of /var/log/basalt/snapshots.log (30 days).

Sizes come only from quota groups (`btrfs qgroup show`), which btrfs keeps
up to date: reading them is instant. Basalt OS does not turn quotas on by
itself (they cost some write performance on busy systems); without them
the page says that sizes are not measured. `btrfs filesystem du` per
snapshot (what `basalt disk` uses as root) walks every file and is not
used here.

## Keep rules

`keep` says why a cleanup never deletes an entry:

| Rule | Entry |
|---|---|
| `running` | the snapshot the root runs from |
| `default` | the snapshot the next start uses |
| `booted` | the snapshot started from the boot menu |
| `running-transaction` | a transaction still running |
| `initial` | the first snapshot of the system |
| `important` | marked important by snapper or Basalt (`important=yes`) |
| `manual` | taken by hand: deleted one by one, never by a cleanup |
| `undo` | the pre snapshot "Undo the last update" returns to |
| `driver` | the pre snapshot the NVIDIA driver's rollback returns to |
| `unfinished` | a pre snapshot whose transaction never finished |
| `newest` | the newest 5 entries |

A delete (not a cleanup) refuses only the running, default and boot menu
snapshots and a running transaction. The undo's and the driver's snapshots
and an unfinished change are deleted only on their own, never with others.
Every line of the sheet says what the snapshot is for, in words ("needed by
Undo the last update", "the NVIDIA driver's rollback snapshot", "taken by
hand: DESCRIPTION", "the first snapshot of this system") and when it was
taken, in local time. Deleting the driver's snapshot also makes
basalt-nvidia forget it (`basalt-nvidia forget-snapshot N`); "Undo the last
update" offers only a snapshot that still exists.

### snapper's own cleanup

These rules are the page's. snapper-cleanup.timer applies snapper's number
cleanup by itself (Basalt's template: NUMBER_LIMIT 20, NUMBER_LIMIT_IMPORTANT
5) to every snapshot created with the `number` algorithm, which dnf's and
the assistant's snapshots are. So what the page keeps must also be out of
that cleanup:

- after an update or the NVIDIA driver's install is applied, its pre
  snapshot gets no cleanup algorithm and `basalt-keep=undo` or
  `basalt-keep=driver`; the snapshot that held that role before goes back to
  the number cleanup;
- the first snapshot is created without a cleanup algorithm, and systems set
  up before get it fixed when basalt-snapshots is updated
  (`basalt-snapshots-setup --keep-initial`);
- snapshots taken by hand have none.

Other entries (the newest ones, the rollback's) are kept by the page's
cleanup but snapper's number cleanup may still remove them; the page says so
on each of them.

Systems set up before these roles get them when basalt-assistant is
installed or updated (`basalt snapshots keep-migrate`): the snapshot "Undo
the last update" needs and the NVIDIA driver's rollback snapshot (the one
basalt-nvidia's state names) get their role and leave the number cleanup.
It only modifies snapshots, never deletes one, and does nothing the second
time. "Undo the last update" undoes only the newest update: when the
snapshot taken before it is gone, it says so instead of offering an older
update's snapshot (which would undo both).

### Space without quotas

The kept snapshots (the first one, the undo's and the driver's, up to ten
taken by hand, the rollback's) are never deleted by a cleanup, and with
quotas off nothing says what they hold. The page always shows the root file
system's free space and size, and offers "Measure space": one run of
`btrfs filesystem du` on the kept snapshots by the report unit (`space`),
at most 8 minutes, at idle priority, without turning quotas on. After a
release upgrade the first snapshot holds a whole older system; the page
says so (`old_release`). `scripts/lab/snapshots-keep-test.sh` runs the number
cleanup past the limit on a lab VM and checks this.

## snapshot.create

`snapper -c root create -t single --userdata basalt=manual -d DESCRIPTION`,
without a cleanup algorithm, so snapper never deletes it on its own. The
description is checked by the action itself: letters, digits, spaces and
`.,:;()'!?-_/+#&@`, 1 to 80 characters, not starting with a dash, no
surrounding spaces. It reaches snapper as one argument, never through a
shell. No snapshot is taken around it (it is one), and it is undone by
deleting it. Its guard step checks the limit of ten snapshots taken by hand
again when it is applied, and its expiry. Its check after the apply looks for a snapshot taken by hand
with that description at or after the apply started, so an older one with
the same description does not count. The gate's registry has it as
`snapshot.create`, class C2 (System change): the registry's classes keep
root-level actions at C2 or above, so a person's own rules cannot cover
them.

## Who reads what

- Agents through the desktop shell: the number of snapshots, the oldest and
  newest dates and the total size; nothing else, and no change.
- The system assistant's own MCP server (`basalt-mcp`, started by an
  administrator's MCP client): its snapshot tools return the list with each
  snapshot's description, and its proposal tools the proposals' evidence,
  to that client. This is unchanged here; a description written by hand is
  visible to such a client.
- Any process of an administrator: the page report and the package reports
  in /var/lib/basalt-assistant-reports (descriptions, package names). The
  file report (paths of changed system files) is root's only, read through
  the desktop's read helper, which polkit allows an administrator in an
  active local session; it names paths under /usr, /etc, /opt and /boot
  only.
