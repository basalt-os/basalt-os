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
| `basalt snapshots changes N [--files] [--json] [--cached]` | root, or `--cached` | what differs between snapshot N and the system now: the packages, or with `--files` the changed files (`snapper status N..0`, the first 500 lines) |
| `basalt snapshots propose rollback N` | root stores | `snapshot.rollback` to N (a post snapshot is refused: roll back to its pre) |
| `basalt snapshots propose delete N,M,...` | root stores | one `snapshot.delete` per snapshot |
| `basalt snapshots propose cleanup --expect N,M,...` | root stores | the cleanup plan as `snapshot.delete` actions, refused when the plan is not exactly the list the preview showed |
| `basalt snapshots propose create --description-hex HEX` | root stores | `snapshot.create`: a snapshot now, with the description given as hexadecimal UTF-8 |

Storing a proposal changes nothing. It is applied like every other
proposal: `basalt apply ID` at a terminal, or from the desktop through
`basalt-apply@ID_CODE.service` (an administrator's password) or the
approval gate.

The root unit `basalt-snapshots-report@INSTANCE.service` runs `refresh`
(instance `list`) or `changes` (instances `packages-N`, `files-N`) through
`basalt-apply-exec` in `basalt_apply_t`, at idle I/O priority. Polkit lets
an administrator at the computer start it without a password. The desktop
reads the results with `--cached`, so its read helper never runs rpm,
snapper or a btrfs change; a test of the command line checks the forms
the helper allows (`TestSnapshotsReadHelperForms`).

Reports: root keeps them in `/var/lib/basalt-assistant`
(`snapshots-page.json`, `snapshots-summaries.json`,
`snapshots-packages-N.json`, `snapshots-files-N.json`, the last 7 of each
kind) and publishes copies for administrators in
`/var/lib/basalt-assistant-reports` (mode 2750 root:wheel).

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
| `newest` | the newest 5 entries |

A delete (not a cleanup) refuses only the running, default and boot menu
snapshots and a running transaction; an important snapshot may be deleted
by name, and the proposal says it is marked important.

## snapshot.create

`snapper -c root create -t single --userdata basalt=manual -d DESCRIPTION`,
without a cleanup algorithm, so snapper never deletes it on its own. The
description is checked by the action itself: letters, digits, spaces and
`.,:;()'!?-_/+#&@`, 1 to 80 characters, not starting with a dash, no
surrounding spaces. It reaches snapper as one argument, never through a
shell. No snapshot is taken around it. The gate's registry has it as
`snapshot.create` (class C2).

## Agents

The system assistant's MCP server keeps its snapshot tools (the list, the
proposals of its closed set) as they were. The desktop's MCP server adds
none: agents read the number of snapshots, their dates and the total size
through the shell, and nothing else.
