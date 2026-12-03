# Development builds (basalt-dev)

`basalt-dev` is a package channel for one developer: unreleased builds of
a Basalt OS component, made on the developer's build host from a branch or
a commit, installed on the developer's own Basalt OS machine with `dnf`.
It exists so that a fix can be tried on a real machine before it goes
through the release signer and the public basalt-testing repository.

It is not a release channel. Nothing in it is published, it is never
mirrored, and no Basalt OS package or image refers to it.

## Trust model

- The packages and the repository metadata are signed with a development
  key, created on the build host by `scripts/dev/dev-repo.sh key` and kept
  there (`$BASALT_DEV_HOME/gpg`, mode 0700). It is never the OpenBasalt
  release key; the script refuses the release key's fingerprints.
- A machine that enables basalt-dev trusts that key for packages, and
  packages run their scripts as root. Whoever controls the development
  key, or the build host it lives on, can therefore run code as root on
  every machine that enabled the repository. Enable it only on your own
  machines, never on machines of other people, shared machines or servers
  you operate for someone else.
- The client checks packages and metadata (`gpgcheck=1`,
  `repo_gpgcheck=1`) against the key installed once in
  `/etc/pki/rpm-gpg/RPM-GPG-KEY-basalt-dev`. The setup installs the key
  only when its fingerprint matches the one you give it, the one `key`
  printed on the build host.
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

where the released version is what the commit pinned in
`packages/<component>/source.conf` builds into (what basalt-testing
ships). For example `basalt-shell-0.10.6^dev20261203170000.gceff82664586-1.fc44`
or `cotty-0.1.0~git20261116193407.35c0accf85a9^dev20261203170000.gbd19206ffac0-1.fc44`.

rpm sorts a caret version above the version before the caret and below any
later version, so:

| Comparison | Result |
|---|---|
| `0.10.6-1.fc44` (released) and the dev build | the dev build is newer: `dnf upgrade` takes it |
| two dev builds | the later build time is newer |
| the dev build and `0.10.7-1.fc44` or `0.11.0-1.fc44` | the release is newer: `dnf upgrade` takes it, no `--allowerasing` needed |
| the dev build and `0.10.6-2.fc44` | the dev build is newer: a release that only bumps the Release field does not replace it (use the way back below) |

`rpmdev-vercmp` shows each case. `build` also compares the dev version with
the newest package of the same name in the published basalt and
basalt-testing repositories (read with the release public key, as an
installed system reads them) and refuses one that does not sort higher;
`--base VERSION` sets the part before the caret by hand,
`--no-published-check` skips the comparison (offline builds).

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
| `git/<component>/` | a cache of each component's source repository |
| `builds.tsv`, `logs/` | one line per build (time, component, version, commit, ref, source), build logs |

```sh
scripts/dev/dev-repo.sh key                                         # once; prints the fingerprint
scripts/dev/dev-repo.sh build basalt-shell --ref feat/some-branch   # a branch, tag or commit of the component's repository
scripts/dev/dev-repo.sh build cotty --ref ~/src/cotty               # a local clone, at its HEAD (committed work only)
scripts/dev/dev-repo.sh list
scripts/dev/dev-repo.sh prune --keep 3
scripts/dev/dev-repo.sh verify
```

Components today: `basalt-shell` (with basalt-desktop, basalt-greeter and
their subpackages) and `cotty` (with cotty-guard). The build uses the
component's own `packages/<component>/build.sh` with the commit and the
version passed in, so the pinned release commit in `source.conf` does not
change; `scripts/release/build-testing.sh` refuses those overrides.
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
gpgcheck=1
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
dnf command fails until you pull again or disable the repository.

After each new build:

```sh
scripts/dev/dev-repo.sh pull --host BUILD_HOST --remote-dir basalt-dev/repo
sudo dnf upgrade --refresh
```

The first time, dnf shows the basalt-dev key and asks before it imports
it into the rpm database: the fingerprint must be the one you gave setup.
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
--refresh` for the installed packages with a dev version, which moves each
of them to the newest version the enabled repositories have (a downgrade to
the released build; dnf asks first). `enable --apply` turns the repository
on again. A package that exists only in basalt-dev has no released version
to return to: remove it with `dnf remove`.

To remove basalt-dev completely, after `disable --apply`:

```sh
sudo rm /etc/yum.repos.d/basalt-dev.repo /etc/pki/rpm-gpg/RPM-GPG-KEY-basalt-dev
sudo rm -r /srv/basalt-dev
```

and, on the build host, `rm -r "$BASALT_DEV_HOME"` when the key is no
longer wanted anywhere.
