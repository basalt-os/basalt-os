# Development builds (basalt-dev)

`basalt-dev` is a package channel for one developer: unreleased builds of
a Basalt OS component, made on the developer's build host from a branch or
a commit, installed on the developer's own Basalt OS machine with `dnf`.
It exists so that a fix can be tried on a real machine before it goes
through the release signer and the public basalt-testing repository.

It is not a release channel. Nothing in it is published, it is never
mirrored, and no Basalt OS package or image refers to it. The release
signer (`scripts/release/sign.sh`) refuses a package that carries a dev
mark (`^dev` in the Version, or `.0.dev<time>.g<commit>` in the Release),
and `scripts/repo.sh publish` refuses one for any repository but
basalt-dev, so a dev build copied into a release directory stops there.

## Trust model

- The packages and the repository metadata are signed with a development
  key, created on the build host by `scripts/dev/dev-repo.sh key` and kept
  there (`$BASALT_DEV_HOME/gpg`, mode 0700). It is never the OpenBasalt
  release key; the script refuses the release key's fingerprints.
- A machine that enables basalt-dev trusts that key for its packages, and
  packages run their scripts as root. Whoever controls the development
  key, or the build host it lives on, can therefore run code as root on
  every machine that enabled the repository. Enable it only on your own
  machines, never on machines of other people, shared machines or servers
  you operate for someone else.
- The key is trusted for basalt-dev only. rpm keeps one keyring for every
  repository: a key imported there verifies packages from any of them,
  whatever repository they come from. So the development key never goes
  into it. dnf checks the repository metadata of basalt-dev with the key
  (`repo_gpgcheck=1`), in a keyring of that repository alone
  (`/var/cache/libdnf5/basalt-dev-*/pubring`), and the packages through
  that metadata (`gpgcheck=0`): the signed metadata names each package's
  SHA-256, and dnf refuses a package that does not match it or metadata
  the key did not sign. dnf says so on each install ("skipped OpenPGP
  checks for N packages from repository: basalt-dev"). The key is
  installed once in `/etc/pki/rpm-gpg/RPM-GPG-KEY-basalt-dev`, only when
  its fingerprint matches the one you give setup, the one `key` printed
  on the build host.
- A setup made before this rule (`gpgcheck=1`) let dnf import the key into
  rpm's keyring. Running `setup` again rewrites the repository file and
  takes the key out of rpm's keyring; `disable` and `remove` take it out
  too, and `status` warns while it is there.
- The local copy (`/srv/basalt-dev`) belongs to your user. A program
  running as you can change it, but it cannot make dnf accept a package or
  metadata the development key did not sign; at most it can offer older
  signed dev builds or remove them.
- The build host never connects to the machine: the machine pulls with
  rsync over ssh, as you, when you ask. Nothing listens on the network.
- The release repositories (basalt, basalt-testing, basalt-tools,
  basalt-nonfree) and the release key are untouched. basalt-dev sits next
  to them; dnf takes from it only packages whose version sorts higher.

## Versions

A dev build of a component carries

```
<released version>^dev<UTC build time>.g<commit>
```

where the released version is, for basalt-shell and cotty, what the
commit pinned in `packages/<component>/source.conf` builds into (what
basalt-testing ships), and for a package of the basalt-os tree itself
the newest Version that https://obpkg.org publishes (basalt and
basalt-testing). For example
`basalt-shell-0.10.6^dev20261203170000.gceff82664586-1.fc44`,
`cotty-0.1.0~git20261116193407.35c0accf85a9^dev20261203170000.gbd19206ffac0-1.fc44`
or `basalt-assistant-0.13.5^dev20261204002317.gbc142e8113eb-1.fc44`.

For a package of the basalt-os tree the base is the published Version,
not the Version in the spec at the built commit: a branch often raises
the spec to the next release already, and `0.13.6^dev` would sort above
the official `0.13.6`, so the release would never replace the dev build.
A package that is not published yet (or a build with
`--no-published-check`) falls back to the spec's Version, and the build
says so. The Release field is the spec's.

rpm sorts a caret version above the version before the caret and below any
later version, so:

| Comparison | Result |
|---|---|
| `0.10.6-1.fc44` (released) and the dev build | the dev build is newer: `dnf upgrade` takes it |
| two dev builds | the later build time is newer |
| the dev build and `0.10.7-1.fc44` or `0.11.0-1.fc44` | the release is newer: `dnf upgrade` takes it, no `--allowerasing` needed |
| the dev build and `0.10.6-2.fc44` | the dev build is newer: a release that only bumps the Release field does not replace it (use the way back below) |

The last row matters for packages of the basalt-os tree, whose fixes
often ship as a new Release of the same Version (basalt-security
`0.1.0-3` to `0.1.0-4`): after such a release, return to the released
packages with `disable --apply` and `enable --apply` again, or build again
from a later commit.

`rpmdev-vercmp` shows each case. `build` also compares the dev version with
the newest package of the same name in the published basalt and
basalt-testing repositories (read with the release public key, as an
installed system reads them) and refuses one that does not sort higher;
`--base VERSION` sets the part before the caret by hand,
`--no-published-check` skips the comparison (offline builds).

### Packages that wrap a pinned upstream release

Some packages of the basalt-os tree build an upstream release whose
version their `build.sh` pins together with the archive's SHA-256, and
check against the spec: scenefx (Fedora's package plus upstream fixes),
swayfx and basalt-voice-piper. Their Version is the upstream one (a
literal, or a `%global` of the spec such as `%{tag}`), and their build
script refuses any other, so a dev build keeps it and carries the mark in
the Release instead:

```
<spec's Release>.0.dev<UTC build time>.g<commit>%{?dist}
```

for example `scenefx-0.5-2.0.dev20261204120000.g3b0d9b7c1e2f.fc44` or
`basalt-voice-piper-1.8.0-1.0.dev20261204120000.g3b0d9b7c1e2f.fc44`.
`build` finds these packages itself: the spec's Version, with the spec's
`%global` and `%define` macros expanded, is the value of a variable that
`packages/NAME/build.sh` sets, and that script checks a SHA-256
(`sha256sum -c`). A build script that pins only a part of the package
(basalt-llm's llama.cpp, basalt-voice's whisper.cpp) does not count:
those packages keep the caret scheme. `--base` does not apply to them.

The `0` segment is there because rpm sorts a number above letters but
compares letters with letters: `2.dev<time>` would sort below `2.fc44`
("dev" before "fc"), `2.0.dev<time>` sorts above it.

| Comparison | Result |
|---|---|
| Fedora's `scenefx-0.5-1.fc44` and the dev build `0.5-2.0.dev<time>.g<commit>` | the dev build is newer: `dnf upgrade` replaces Fedora's package |
| the same Version-Release, `0.5-2.fc44` (ours once released, or a Fedora update) | the dev build is newer: it stays installed |
| a `Requires: scenefx >= 0.5-2` (swayfx 0.6-2) | satisfied by the dev build |
| two dev builds | the later build time is newer |
| the dev build and `0.5-3.fc44`, `0.5-2.1.fc44`, `0.5.1-1.fc44` or `0.6-1.fc44` | the release is newer: `dnf upgrade` takes it |
| the dev build and Fedora's `0.5-1.fc44` after `disable` | `dnf distro-sync` moves back to the newest released build, a downgrade |

The second row is the counterpart of the caret scheme's last row: the
official build of the very Release the dev build was made from does not
replace it. Return to the released packages with `disable --apply`, or
build again once the spec's Release has moved on. Here the published
comparison also reads Fedora's repositories (fedora, updates): a dev build
of a package Fedora ships must sort above Fedora's, or it would never be
installed.

## Build host

Needs podman (rootful, `sudo podman` by default, as for the other build
scripts), rpm, gpg, git and openssl. Everything lives under
`BASALT_DEV_HOME` (default `~/basalt-dev`):

| Path | Content |
|---|---|
| `gpg/` | the development key, its passphrase and fingerprint (0700, files 0600) |
| `repo/<releasever>/<arch>/` | signed packages, `repodata/`, `repodata/repomd.xml.asc` |
| `repo/<releasever>/source/` | source packages |
| `repo/RPM-GPG-KEY-basalt-dev` | the public key |
| `git/<component>/` | a cache of each component's source repository (`git/basalt-os/` for the packages of the basalt-os tree) |
| `builds.tsv`, `logs/` | one line per build (time, component, version, commit, ref, source; the version is Version-Release for a build marked in its Release), build logs |

```sh
scripts/dev/dev-repo.sh key                                         # once; prints the fingerprint
scripts/dev/dev-repo.sh build basalt-shell --ref feat/some-branch   # a branch, tag or commit of the component's repository
scripts/dev/dev-repo.sh build cotty --ref ~/src/cotty               # a local clone, at its HEAD (committed work only)
scripts/dev/dev-repo.sh build basalt-assistant --ref feat/some-branch  # a package of the basalt-os tree, at a branch of basalt-os
scripts/dev/dev-repo.sh build --changed --ref feat/some-branch      # every basalt-os package the branch changes
scripts/dev/dev-repo.sh build scenefx --ref fix/some-branch --wait  # queue behind a build that is running
scripts/dev/dev-repo.sh list
scripts/dev/dev-repo.sh prune --keep 3
scripts/dev/dev-repo.sh verify
```

`build` and `prune` take a lock on `BASALT_DEV_HOME`, so two runs never
sign or index the repository at the same time. Without `--wait` a second
run fails at once and says so; with `--wait` it waits until the other run
ends, with `--wait=SECONDS` up to that many seconds. A waiting build has
fetched nothing yet: it builds the ref as it is when it gets the lock.

Components from their own repositories: `basalt-shell` (with
basalt-desktop, basalt-greeter and their subpackages) and `cotty` (with
cotty-guard). The build uses the component's own
`packages/<component>/build.sh` with the commit and the version passed
in, so the pinned release commit in `source.conf` does not change;
`scripts/release/build-testing.sh` refuses those overrides.

Packages of the basalt-os tree itself are found, not listed: every
`packages/NAME/` with a spec `NAME.spec` at the built commit is a
component (basalt-assistant, basalt-gate, basalt-security,
basalt-snapshots and the others), unless one of these holds, in which
case `build` refuses it and says why:

- it is built from another repository (`source.conf`): of those only
  basalt-shell and cotty are components;
- it ships dnf repository definitions or keys (`*.repo` files:
  basalt-release, basalt-nonfree-release), since a dev build would change
  what the machine trusts;
- it builds kernel modules, or belongs to the NVIDIA driver set
  (`packages/nvidia`: basalt-nvidia, `kmod-*` and the rest): under Secure
  Boot the kernel loads only modules signed with a key it trusts, the
  NVIDIA modules are signed with the basalt-nonfree module signing key,
  and that key lives only on the release signer (docs/key-ceremony.md),
  never on a build host. A dev build could only carry unsigned modules,
  which the kernel refuses, or modules signed with another key, which
  would have to be enrolled as a machine owner key and would then be
  trusted for every module. basalt-nvidia ships the module signing
  certificate itself, so a dev build of it would change which modules the
  machine trusts. Those packages ship in basalt-nonfree; test them with
  the release flow (docs/nvidia.md). The lab fixtures (`packages/lab`) are
  not packages;
- its Version is not a literal in the spec and no `build.sh` of its own
  pins it, so it comes from build time data (basalt-knowledge,
  basalt-vsm-planner: data packages of `scripts/data-package.sh`), or its
  Release is not a plain number with `%{?dist}`.

`scripts/dev/tests/dev-repo-test.sh` (run by `make ci-lint`) checks the
ordering of both schemes with rpm's own comparison, which packages get
which scheme, the refusals and the lock.

`--ref` names a branch, tag or commit of basalt-os (fetched from
`https://github.com/basalt-os/basalt-os.git`, or from `--src DIR|URL`),
or a path to a local clone, built at its HEAD. The build checks the
commit out in a throwaway tree under `BASALT_DEV_HOME/tmp`, writes the dev
version (or the dev Release) into that tree's spec and runs the package's own
`packages/NAME/build.sh` from the same tree (as `scripts/build-rpms.sh`
does), or, for a package with no build script, rpmbuild on the spec with
every file next to it as a source and `tree/` as the tarball (as
`scripts/build-rpms.sh` builds basalt-logos and the other small
packages). So the build scripts are those of the built commit, and the
checkout that runs `dev-repo.sh` is not touched.

`build --changed --ref REF` builds every package directory of the tree
that REF changes since it left `--since` (default `main`; the comparison
starts at their merge base, so later commits on main do not count). It
lists each changed directory and why it skips the ones it refuses. Only
files under `packages/NAME/` count: a change to a shared script such as
`scripts/lib.sh` does not mark a package as changed.

Signing and metadata are `scripts/repo.sh` with the development key.

## Developer's machine

Needs rsync, ssh access to the build host as the user that owns
`BASALT_DEV_HOME`, and gpg. The host and the repository path on it come
from options or from `BASALT_DEV_HOST` and `BASALT_DEV_REMOTE_DIR`
(relative to the remote home, default `basalt-dev/repo`).

One time, as your user (the script calls sudo for the root steps and
prints each command first; without `--apply` it only prints them):

```sh
scripts/dev/dev-repo.sh setup --host BUILD_HOST --remote-dir basalt-dev/repo --fingerprint FINGERPRINT --apply
```

1. installs rsync if it is missing;
2. creates `/srv/basalt-dev`, owned by you (on Basalt OS `/srv` is its own
   subvolume, so a rollback does not touch it);
3. pulls the repository;
4. installs the key as `/etc/pki/rpm-gpg/RPM-GPG-KEY-basalt-dev` after
   checking its fingerprint, and checks the metadata signature with it;
5. writes `/etc/yum.repos.d/basalt-dev.repo`:

```ini
[basalt-dev]
name=Basalt OS development builds $releasever - $basearch
baseurl=file:///srv/basalt-dev/$releasever/$basearch/
enabled=1
gpgcheck=0
repo_gpgcheck=1
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-basalt-dev
metadata_expire=0
skip_if_unavailable=False
```

`skip_if_unavailable=False` makes a bad tree stop dnf with an error: with
it set to true, dnf 5 reports the bad metadata signature, leaves basalt-dev
out and goes on, so an install would quietly resolve against the released
repositories instead (and may downgrade a dev build to satisfy a
dependency). The cost: while `/srv/basalt-dev` is missing or broken, every
dnf command fails, security updates and the assistant's update check
included, until you pull again or disable the repository; `status` warns
when the tree does not verify while the repository is on.

After each new build:

```sh
scripts/dev/dev-repo.sh pull --host BUILD_HOST --remote-dir basalt-dev/repo
sudo dnf upgrade --refresh
```

The first time, dnf shows the basalt-dev key and asks before it adds it
to the keyring of the basalt-dev repository (not to rpm's): the
fingerprint must be the one you gave setup.
`dnf upgrade` takes the dev build of every installed package that has one;
`sudo dnf upgrade basalt-shell` limits it to one. `scripts/dev/dev-repo.sh
status` shows the repository file, the key, the local tree and the dev
builds installed. dnf's snapshots (snapper) are taken as for any other
transaction, so `basalt-rollback` also undoes a dev build.

## The way back

```sh
scripts/dev/dev-repo.sh disable --apply
```

sets `enabled=0` in `basalt-dev.repo` and runs `sudo dnf distro-sync
--refresh` for the installed packages with a dev mark (in the Version or
the Release), which moves each
of them to the newest version the enabled repositories have (a downgrade to
the released build; dnf asks first). `enable --apply` turns the repository
on again. A package that exists only in basalt-dev has no released version
to return to: remove it with `dnf remove`. `disable` also takes the
development key out of rpm's keyring if an older setup put it there.

To remove basalt-dev completely:

```sh
scripts/dev/dev-repo.sh remove --apply
```

does what `disable` does, then removes dnf's copy of the repository with
its keyring (`/var/cache/libdnf5/basalt-dev-*`), the repository file, the
key file and `/srv/basalt-dev`. By hand, the same is:

```sh
sudo rpmkeys --list                   # a basalt-dev key here: sudo rpmkeys --delete FINGERPRINT
sudo find /var/cache/libdnf5 -maxdepth 1 -name 'basalt-dev-*' -exec rm -rf {} +
sudo rm /etc/yum.repos.d/basalt-dev.repo /etc/pki/rpm-gpg/RPM-GPG-KEY-basalt-dev
sudo rm -r /srv/basalt-dev
```

and, on the build host, `rm -r "$BASALT_DEV_HOME"` when the key is no
longer wanted anywhere.
