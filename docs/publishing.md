# Publishing to obpkg.org

The Basalt OS repository is served from https://obpkg.org/basalt/, a
Cloudflare R2 bucket behind the obpkg.org domain. A publish has three
steps, each on the machine that fits it. The scripts are in
`scripts/release/`.

| Step | Script | Runs on | Holds |
|---|---|---|---|
| Build | `build.sh OUT_DIR` | a build host | no keys |
| Sign | `sign.sh --op IN_DIR OUT_DIR` | the release signer | the packages signing subkey, in memory, for the length of the run |
| Upload | `upload.sh OUT_DIR` | the release signer | the bucket's publish credentials |

Two more keep the published metadata valid between publishes (see
Metadata renewal):

| Step | Script | Runs on | Holds |
|---|---|---|---|
| Renew, every day | `metadata-renew.sh` | the workflow `.github/workflows/metadata-renew.yml` | the renewal key (decrypts signature schedules) and a token that writes to the bucket; no signing key |
| Sign again, all repositories | `renew-sign.sh --op OUT_DIR`, then `upload.sh OUT_DIR` | the release signer | the packages signing subkey, as for Sign |

## Layout

`sign.sh` writes the tree exactly as it appears under https://obpkg.org/:

```
basalt/<releasever>/<arch>/       binary RPMs, repodata/, repodata/repomd.xml.asc
basalt/<releasever>/source/       source RPMs, repodata/, repodata/repomd.xml.asc
```

This is what `basalt.repo` in `basalt-release` reads:
`baseurl=$basalt_repo_url/$releasever/$basearch/` with
`basalt_repo_url=https://obpkg.org/basalt`, `gpgcheck=1` and
`repo_gpgcheck=1`. The public key is published once at
https://obpkg.org/keys/openbasalt-release-key.asc and shipped by
`basalt-release` as `RPM-GPG-KEY-basalt`.

### Other repositories

The same scripts publish the `basalt-tools` repository (OpenBasalt tools
such as Samba Conductor, built in their own repositories) and
`basalt-testing`: set `OB_REPO=basalt-tools` (or `basalt-testing`) for
`sign.sh` and `client-test.sh`. The tree is then

```
basalt-tools/<releasever>/<arch>/   binary and noarch RPMs, repodata/, repodata/repomd.xml.asc
basalt-tools/<releasever>/source/   only when the input has source RPMs
```

matching `baseurl=$basalt_tools_url/$releasever/$basearch/` with
`basalt_tools_url=https://obpkg.org/basalt-tools`, written by the
installer in `basalt-tools.repo` with `gpgcheck=1`, `repo_gpgcheck=1` and
the same key (one packages signing subkey signs every repository).
`sign.sh` takes any directory of unsigned RPMs with a `SHA256SUMS` that
lists exactly them, so a tools build (for Samba Conductor, its x86_64
and noarch RPMs) is signed the same way. `sign.sh` records the repository in
`SIGNED-OK` (`repo:`) and `upload.sh` publishes that repository only.
`client-test.sh` needs the package names for a repository other than
`basalt`; dependencies come from Fedora's repositories in the test
container, as on an installed system.
Where rootless podman cannot reach the network while building (pasta
sandbox errors), build the signer image once by hand with
`podman build --network=host -t localhost/basalt-signer:<releasever>-<digest>`
and the packages `sign.sh` names when it cannot build it (the tag carries a
digest of that package list, so a new tool in the list means a new image);
`sign.sh` reuses an existing image.

### basalt-testing

Pre-release packages go to `basalt-testing`, which `basalt-release` ships
off by default (`[basalt-testing]`, `gpgcheck=1`, `repo_gpgcheck=1`, the
same key; `dnf config-manager setopt basalt-testing.enabled=1` turns it
on). Today it holds the desktop shell, built from
[basalt-os/basalt-shell](https://github.com/basalt-os/basalt-shell) at the
commit pinned in `packages/basalt-shell/source.conf`, and `basalt-voice`
(whisper.cpp speech to text for push to talk, see `docs/voice.md`; its
speech models are downloaded on the machine, never published here).
`scripts/release/build-testing.sh OUT_DIR` builds that set apart from the
basalt set (it refuses a local source or commit override), then the usual
steps with `OB_REPO=basalt-testing`:

```sh
scripts/release/build-testing.sh /tmp/testing-in
OB_REPO=basalt-testing scripts/release/sign.sh --op /tmp/testing-in /tmp/testing-out
OB_REPO=basalt-testing CLIENT_TEST_DEPS_URL=https://obpkg.org/basalt scripts/release/client-test.sh /tmp/testing-out packages/basalt-release/RPM-GPG-KEY-basalt basalt-shell basalt-shell-selinux basalt-voice
scripts/release/upload.sh /tmp/testing-out
```

`CLIENT_TEST_DEPS_URL` adds the published basalt repository to the test
container, because `basalt-shell-selinux` needs `basalt-agent-selinux`.
Leave it out when the packages under test also exist in basalt, such as
`basalt-installer` (basalt carries an older version): the client test's
tampered metadata check would then be answered by the basalt repository
and fail with "dnf accepted a tampered repomd.xml". For the installer:

```sh
packages/basalt-installer/build.sh
mkdir -p /tmp/inst-in && cp build/rpms/44/basalt-installer*-<version>-*.rpm /tmp/inst-in/ && (cd /tmp/inst-in && sha256sum *.rpm > SHA256SUMS)
OB_REPO=basalt-testing scripts/release/merge-published.sh /tmp/inst-in
OB_REPO=basalt-testing scripts/release/sign.sh --op /tmp/inst-in /tmp/inst-out
OB_REPO=basalt-testing scripts/release/client-test.sh /tmp/inst-out packages/basalt-release/RPM-GPG-KEY-basalt basalt-installer basalt-installer-gui
scripts/release/upload.sh /tmp/inst-out
make release-live-desktop-iso
```

### basalt-nonfree

Non-free drivers that may be redistributed, today the NVIDIA driver
(docs/nvidia.md), go to `basalt-nonfree`, which `basalt-nonfree-release`
(in the basalt repository) defines off by default. Its kernel modules need
one more step, on the release signer, between two builds:

```sh
scripts/release/build-nonfree.sh modules /tmp/nvidia-modules
scripts/release/sign-modules.sh --op /tmp/nvidia-modules /tmp/nvidia-sigs
scripts/release/build-nonfree.sh packages /tmp/nvidia-sigs /tmp/nonfree-in
OB_REPO=basalt-nonfree scripts/release/merge-published.sh /tmp/nonfree-in
OB_REPO=basalt-nonfree scripts/release/sign.sh --op /tmp/nonfree-in /tmp/nonfree-out
OB_REPO=basalt-nonfree CLIENT_TEST_DEPS_URL=https://obpkg.org/basalt scripts/release/client-test.sh /tmp/nonfree-out packages/basalt-release/RPM-GPG-KEY-basalt nvidia-driver-compute
scripts/release/upload.sh /tmp/nonfree-out
```

- `build-nonfree.sh modules` builds the open kernel modules for every
  kernel of the release, unsigned, without network, in a build image made
  for the driver version; `sign-modules.sh` (modes `--op`, `--key-file`,
  `--test-key`, like `sign.sh`) signs them with the basalt-nonfree module
  signing key in a container without network and returns signatures
  only; `build-nonfree.sh packages` builds every package, checks that each
  module it builds is byte-identical to the one signed before it appends
  the signature, runs `packages/nvidia/check-identical.sh` (NVIDIA files
  byte-identical to the `.run`, the Agreement in every NVIDIA package,
  signed modules) and rpmlint.
- The source packages carry the corresponding source: the `.run`, the open
  module archive with the signatures, the open tools' archives. They are
  published in `basalt-nonfree/<releasever>/source/` next to the binaries.
- `merge-published.sh` keeps the modules of older kernels that are still
  published; a newer `kmod-nvidia-open` (the package that follows the
  newest kernel) is published together with the module of a new kernel.
- A new Fedora kernel needs a new build of the module stages, a signing
  and a publish; until then dnf holds the kernel back on machines with the
  NVIDIA driver (docs/nvidia.md, Kernel updates).

### basalt-nonfree-testing

Everything that is not official goes to a testing channel first. New
builds of the non-free drivers are published to `basalt-nonfree-testing`
(off by default, defined by `basalt-nonfree-release` next to
basalt-nonfree; never mixed into basalt-testing, so the license
separation holds), tested on real hardware, and only then published to
`basalt-nonfree`. The steps are the ones above with
`OB_REPO=basalt-nonfree-testing` (build-nonfree.sh records it in
`BUILD-INFO.txt`):

```sh
scripts/release/build-nonfree.sh modules /tmp/nvidia-modules
scripts/release/sign-modules.sh --op /tmp/nvidia-modules /tmp/nvidia-sigs
OB_REPO=basalt-nonfree-testing scripts/release/build-nonfree.sh packages /tmp/nvidia-sigs /tmp/nonfree-testing-in
OB_REPO=basalt-nonfree-testing scripts/release/merge-published.sh /tmp/nonfree-testing-in
OB_REPO=basalt-nonfree-testing scripts/release/sign.sh --op /tmp/nonfree-testing-in /tmp/nonfree-testing-out
OB_REPO=basalt-nonfree-testing CLIENT_TEST_DEPS_URL=https://obpkg.org/basalt scripts/release/client-test.sh /tmp/nonfree-testing-out packages/basalt-release/RPM-GPG-KEY-basalt nvidia-driver-compute
scripts/release/upload.sh /tmp/nonfree-testing-out
```

Testers turn it on in Settings, Updates and channels (docs/updates.md),
which asks for their consent to preview builds. A system that follows
basalt-testing gets the driver from this channel (`basalt drivers`,
docs/nvidia.md, Installing).

New Fedora kernels need their modules quickly: a new install takes the
newest kernel of Fedora's updates, and `basalt drivers` offers the driver
only when the channel has the module for the running kernel.
`scripts/release/nonfree-kernel-check.sh` (no secrets) fails when, in a
published channel, a kernel of Fedora's updates repository has no module
or `kmod-nvidia-open` does not follow the newest stable kernel, and
reports an updates-testing kernel without a module (exit 3). The
scheduled workflow `.github/workflows/nonfree-kernels.yml` runs it every
day and keeps one issue per waiting kernel with the commands below
(docs/nvidia.md, Kernel module alert). Build with
`NONFREE_TESTING_KERNELS=1`, so the module is ready before the kernel
reaches updates. A build lists the kernels it builds in `KERNELS`; a module
already published for one of them is kept byte-identical by
merge-published.sh (the newly built one is dropped), so building again for
an older kernel costs only a signature.

When that kernel then reaches updates, its module is already published and
only `kmod-nvidia-open` has to follow it. `build-nonfree.sh follower` builds
just that package and `basalt-nvidia`, for the newest kernel of Fedora's
fedora and updates repositories whose module the channel already has. No
module is built, so neither `sign-modules.sh` nor the module signing key is
needed:

```sh
OB_REPO=basalt-nonfree-testing scripts/release/build-nonfree.sh follower /tmp/follower-in
OB_REPO=basalt-nonfree-testing scripts/release/merge-published.sh /tmp/follower-in
OB_REPO=basalt-nonfree-testing scripts/release/sign.sh --op /tmp/follower-in /tmp/follower-out
OB_REPO=basalt-nonfree-testing CLIENT_TEST_DEPS_URL=https://obpkg.org/basalt scripts/release/client-test.sh /tmp/follower-out packages/basalt-release/RPM-GPG-KEY-basalt nvidia-driver-compute
scripts/release/upload.sh /tmp/follower-out
scripts/release/nonfree-kernel-check.sh
```

It refuses a kernel without a published module and an updates-testing
kernel: no system could install that follower. The modules of older
kernels stay published.

## Build

`build.sh` builds every package from a clean checkout of a commit:
`scripts/build-rpms.sh` (with `basalt-nonfree-release`, whose
repository must point at https://obpkg.org/basalt-nonfree and be off,
and `basalt-models`, the desktop's consented model downloads), `basalt-llm`, `scenefx` (Fedora's scenefx
plus upstream fixes not in a release yet, built before swayfx, which
requires it), `swayfx` (the desktop session's
compositor: SwayFX from its pinned release archive, Provides and
Conflicts with Fedora's sway, no Obsoletes, so switching stays explicit
with `dnf swap`), and the data packages
`basalt-knowledge` and `basalt-vsm-planner` (from `BASALT_ARTIFACTS_DIR` or
`BASALT_ARTIFACTS_URL`). It ignores `.env` and refuses the lab overrides
(development repository key, lab module certificates, lab repository
URLs), runs rpmlint, checks that `basalt-release` carries the release key
and the obpkg.org URL, and writes `SHA256SUMS` and `BUILD-INFO.txt`.

## Sign

`sign.sh` runs every tool in a Fedora container started with
`--network none` (the tool image is built before any key material
exists):

1. checks the input against `SHA256SUMS`, and that nothing is signed yet;
2. checks that `packages/basalt-release/RPM-GPG-KEY-basalt` equals the key
   published at obpkg.org;
3. reads the export of the packages signing subkey
   (`gpg --export-secret-subkeys`) and its passphrase into a 0700
   directory on a tmpfs: with `--op` from 1Password (`OB_OP_KEY_REF`, an
   `op://` reference, or `OB_OP_KEY_DOCUMENT`, a document item; and
   `OB_OP_PASSPHRASE_REF`), with `--key-file` from two
   0600 files on a tmpfs (`OB_SIGNING_KEY_FILE`,
   `OB_SIGNING_PASSPHRASE_FILE`);
4. imports it into a keyring on a tmpfs inside the container, refuses an
   export that contains the secret primary key, and signs with exactly
   the packages subkey (`302461D26520E077D07FFCA9AA27C62C36CCFC4B!`):
   `rpmsign --addsign` on every binary and source RPM, `createrepo_c`,
   the AppStream catalog of the binary tree, so software centers list
   the components its packages describe (`appstream-catalog.sh`,
   docs/appstream.md),
   and a detached armored signature of each `repomd.xml` that expires
   after `OB_METADATA_VALID_DAYS` days (default 14 with the renewal key,
   30 without, see Metadata validity); with the renewal key, the
   signature schedule of each `repomd.xml` (`repomd.xml.schedule`, see
   Metadata renewal);
5. shreds the key material;
6. verifies in a second container that never saw a secret, with the public
   key only: `rpmkeys --checksig` in a clean rpm database (each signature
   must name the packages subkey), `gpg --verify` of each
   `repomd.xml.asc` (VALIDSIG of the subkey, and an expiration within
   `OB_METADATA_VALID_DAYS`), and dnf with `gpgcheck=1` and
   `repo_gpgcheck=1` reading the tree;
7. writes `SIGNED-OK` with the SHA-256 of every file, the time the
   metadata expires and, with a schedule, until when it can be renewed.

Secret material is never on a command line, never printed and never
written outside the tmpfs.

`sign.sh --test-key` does the same with a throwaway key generated in the
container (same shape: certify-only primary, signing subkey, subkey-only
export). Its public key lands next to the tree as
`OUT_DIR.test-pubkey.asc` for client tests. A test tree is refused by
`upload.sh` for the obpkg bucket.

## Upload

`upload.sh` checks the tree against `SIGNED-OK`, then uploads the RPMs
and repodata blobs first (`OB_UPLOAD_JOBS` at a time, default 4) and,
once all of them are in the bucket, each `repomd.xml.schedule` (when the
tree has one), `repomd.xml` and its signature, so a client never sees
metadata that points at missing files. After an RPM repository is
published to the obpkg bucket it sets that repository's lines in
`obpkg/metadata-pins` to the new `repomd.xml` files: commit that change
(Metadata renewal).

| Objects | Cache-Control |
|---|---|
| `repomd.xml`, `repomd.xml.asc`, `repomd.xml.schedule` | `public, max-age=60` |
| RPMs, repodata blobs (content-addressed names) | `public, max-age=2592000, immutable` |

This matches the obpkg.org cache rules (repository metadata 60 seconds,
artifacts 30 days at the edge). A published RPM or blob is never
replaced: an existing object with different content stops the upload;
an identical one is skipped. One listing of each repository directory
(`ListObjectsV2`) gives the ETag and size of every published object, so a
publish that keeps a hundred published RPMs makes a few requests instead
of one per RPM. The script uploads every object in a single part, whose
ETag is the MD5 of the content; an object with another ETag form is
compared through its `sha256` metadata (set on every upload) or, without
it, downloaded and compared. Any difference stops the upload before
anything is sent. A new object gets one more check (HEAD) right before
its upload, for an object published since the listing.
`scripts/release/tests/upload-test.sh` (`make upload-test`, and in
`scripts/ci/lint.sh`) runs `upload.sh` against a local fake S3 endpoint.

Credentials come from 0600 files named by
`OB_R2_ACCESS_KEY_ID_FILE`, `OB_R2_SECRET_ACCESS_KEY_FILE` and
`OB_R2_ENDPOINT_FILE` (or `OB_R2_ENDPOINT`); the AWS CLI configuration is
written to a tmpfs and shredded. `upload.sh --dry-run` prints the plan
without credentials.

## Metadata validity

A valid signature alone does not say that metadata is current: someone
who controls the bucket, the CDN or the path to a client could keep
serving an older, validly signed `repomd.xml` and hold machines on old
packages (a freeze or rollback). So every `repomd.xml.asc` carries a
signature expiration time, `OB_METADATA_VALID_DAYS` after signing
(7 to 90; default 14 with the renewal key, 30 without). dnf on Fedora 44
refuses metadata whose signature has expired ("signature is not alive"),
with the settings basalt.repo already has (`repo_gpgcheck=1`);
`scripts/release/tests/metadata-expiry-test.sh` checks that in CI. An
older repository can then be replayed for at most that long.

The other side of it: every published repository needs a current
signature, with new packages or without. Metadata renewal (below) gives
it one every 7 days without anyone signing. `upload.sh` refuses a tree
whose `SIGNED-OK` does not say when its metadata expires, or that
expires in fewer than `OB_METADATA_MIN_DAYS` days (default 7). Without
renewal, a refresh without new packages can also start from an empty
input (`renew-sign.sh` does the same for every repository at once,
without downloading packages):

```sh
mkdir /tmp/refresh-in && : >/tmp/refresh-in/SHA256SUMS
OB_REPO=basalt scripts/release/merge-published.sh /tmp/refresh-in
scripts/release/sign.sh --op /tmp/refresh-in /tmp/refresh-out
scripts/release/upload.sh /tmp/refresh-out
```

`merge-published.sh` accepts a published signature that has already
expired (the content is still authentic), so a repository that expired
is refreshed the same way. `scripts/release/metadata-expiry.sh` reads the
published repositories with the public key and fails when a signature has
expired, has a creation time in the future, or expires in fewer than 10
days (4 for a repository with a signature schedule, see Metadata
renewal), or when the check cannot run; the scheduled workflow
`.github/workflows/metadata-expiry.yml` runs it every day, with no
secrets, so a renewal that stopped shows up as a failed run. A signature made
before metadata expiry existed never expires: the check reports it as a
warning (an annotation and a line of the job summary asking to sign that
repository again) and does not fail, while `upload.sh` still refuses to
publish a tree without an expiration.

Limits: signatures made before this change never expire, and dnf accepts
them until the packages subkey changes; a client does not yet require the
expiration to be present. The bucket itself does not enforce that a
published object is never replaced (only `upload.sh` does); object lock or
versioning on the bucket is an operator setting.

## Metadata renewal

Signing again by hand every few weeks does not scale, and the signing key
stays offline. So the release key signs ahead of time: whenever it signs
a `repomd.xml` (`sign.sh`, `renew-sign.sh`) and the public renewal key
`obpkg/metadata-renewal-key.asc` is in the checkout, it also makes the
signatures of that same `repomd.xml` for the next `OB_SCHEDULE_DAYS`
days (default 182): signature k is created at the time of the first one
plus 7 × k days and expires 14 days after its creation
(`sign-schedule.sh`). The signature published now is entry 000 of the
schedule. The schedule stops where the packages signing subkey expires
(a signature must not outlive its key), with a warning, so a signing run
close to that date still works. These signatures are encrypted to the
renewal key and published next to the metadata as
`repodata/repomd.xml.schedule`.

A client refuses a signature before its creation time ("not alive") as
well as after it expires, so each signature of a schedule is good only
for its own two weeks, whoever holds it. Every day the workflow
`.github/workflows/metadata-renew.yml` runs `metadata-renew.sh`, which:

- reads `repomd.xml`, its signature and its schedule from the bucket
  through the renewal Worker (or, as a fallback, the bucket's S3 API),
  not through the CDN, and only for a `repomd.xml` pinned in
  `obpkg/metadata-pins`;
- leaves alone a `repomd.xml` written in the last hour, since a publish
  may be under way;
- decrypts the schedule, checks every signature in it with the public
  release key, and publishes as `repomd.xml.asc` the newest signature
  that clients accept now (created at least a day earlier, so clients
  with a clock a day late accept it too), when it is newer than the
  published one or when the published one is not valid now (expired, by
  another key, or created in the future);
- reads `repomd.xml` again right before and right after that upload, and
  fails loudly if a publish changed it at the same moment, saying whether
  the publish's own signature is in place or `upload.sh` has to run
  again;
- goes on with the other repositories when one cannot be read, and fails
  at the end.

A new signature is published every 7 days and each is valid for 14, so a
week of missed runs still leaves clients with valid metadata. Nothing
changes on installed systems: they keep the one key and the repository
files they have.

What the workflow's secrets allow, and what they do not:

- It holds no signing key. Nothing it holds makes clients accept metadata
  or a package that the release key did not sign.
- The renewal key decrypts the schedules: with it someone can publish a
  signature that the release key already made for that exact
  `repomd.xml`, only within that signature's two weeks.
- The renewal Worker's bearer secret lets someone publish, as
  `repomd.xml.asc`, only a signature that the release key already made
  over the `repomd.xml` stored in the bucket, valid now, newer than the
  published one and expiring no earlier (see A narrow write path for the
  renewal workflow). It writes no other object. Alone it has only
  signatures that were published before: they are refused while the
  published signature is a good one of the stored `repomd.xml`, and
  otherwise they can only put back a signature of that same index that
  clients accept.
- With the renewal key and the bearer secret, someone can publish the
  current schedule's signatures no earlier than the workflow does while
  a good signature of the `repomd.xml` is stored (the Worker then takes
  one only a day after its creation time, as the workflow waits a day for
  clients whose clock runs late). Where none is stored (a first publish,
  right after a publish, or after someone else removed it) the Worker
  takes one from five minutes before its creation time, so clients refuse
  the metadata for at most those minutes, or, with a late clock, until it
  reaches that creation time. A stored object the Worker would never
  write (more than one packet, or over 8 KiB, which only a write outside
  the Worker can leave) counts as none. And someone can keep
  clients on the current metadata until its schedule ends, up to 196
  days (182 + 14) after it was signed. The same freeze that a long
  signature validity allows, never an installed package, and never an
  earlier `repomd.xml`: the Worker only signs off on the stored one.
- In the fallback mode, chosen by name (`OB_RENEW_UPLOAD=s3`), the
  workflow holds a bucket token instead of the bearer secret. It has Object Read and Write on the whole bucket: with
  it someone can overwrite or delete any object (packages, repository
  metadata, the APT tree), which breaks downloads until the next publish,
  and can put back an older `repomd.xml` together with a signature that
  was published with it, which clients accept until that signature
  expires: 14 days for a signature from a schedule, up to 90 days for one
  made without a schedule, and with no end for a signature made before
  metadata expiry existed (see Metadata validity). With the renewal key
  as well, also an earlier `repomd.xml` whose schedule they kept a copy
  of, until that schedule ends.
- A renewal key that was exposed is not undone by making a new one: the
  schedules already published stay readable to whoever copied them, and
  their signatures stay valid until each expires, up to 196 days after
  they were signed. A new renewal key protects the schedules signed after
  it; only waiting, or a new packages signing subkey (shipped in a
  basalt-release update), ends the old ones sooner.
- The pins stop the workflow itself from reviving an older `repomd.xml`
  that someone put back in the bucket: it renews only the pinned file,
  and the pins change only through a commit. `renew-sign.sh` and
  `pin-published.sh` refuse a `repomd.xml` whose revision (the time its
  metadata was made) is not newer than the pinned one. The pins only
  bind these scripts: dnf itself does not refuse an older revision, only
  an expired or invalid signature.

Why not a second, online key that signs only `repomd.xml`: dnf reads the
keys of a repository from one `gpgkey=` list and trusts every key of that
list for the repository metadata and for packages alike. On the first
transaction it imports all of them into rpm's keyring, which is shared by
every repository, and with `-y` (as automatic updates run) it accepts a
package signed by any of them. A key that can sign the metadata could
then get a package installed. `scripts/release/tests/renewal-client-test.sh`
checks that behaviour.

### When GitHub stops the schedule

GitHub disables the scheduled workflows of a public repository after 60
days without activity in it. Then neither the renewal nor the daily
expiry check runs, and nothing in GitHub says so loudly: the metadata
would expire about two weeks later. `scripts/release/metadata-watch.sh`
watches from outside GitHub, with public data only and no secret: it runs
the expiry check against obpkg.org and asks GitHub's public API whether
both workflows are active and whether the renewal ran in the last 50
hours without failing. Every fetch gives up after a minute, so a server
that never answers cannot hold it. On a problem it runs `OB_WATCH_HOOK`
(any command, with the report on its standard input, for example one
that sends a mail or a phone alert); without it a problem only reaches
the journal, and the watch says so when it starts. When all is well it
touches `OB_WATCH_OK_FILE` and runs `OB_WATCH_OK_HOOK`, when set: a
heartbeat for something else to check, so that a watch machine that
stopped is noticed too. `scripts/release/watch/` has a systemd user
service and timer for it (twice a day): the service is stopped after 15
minutes, and any failure it did not report itself (a timeout, a crash, a
failed hook) starts `basalt-metadata-watch-failure.service`, which runs
the hook. To install them on a machine you keep running, with a checkout
at `~/src/basalt-os`:

```sh
mkdir -p ~/.config/systemd/user
cp scripts/release/watch/basalt-metadata-watch.service scripts/release/watch/basalt-metadata-watch-failure.service scripts/release/watch/basalt-metadata-watch.timer ~/.config/systemd/user/
printf 'OB_WATCH_HOOK=%s\nOB_WATCH_OK_FILE=%s\n' 'your-alert-command' "$HOME/.cache/basalt-metadata-watch.ok" >~/.config/basalt-metadata-watch.env
systemctl --user daemon-reload
systemctl --user enable --now basalt-metadata-watch.timer
loginctl enable-linger "$USER"
```

A disabled workflow is enabled again with
`gh workflow enable metadata-renew.yml --repo basalt-os/basalt-os` (and the
same for `metadata-expiry.yml` and `nonfree-kernels.yml`). The NVIDIA
kernel module check has its own watch outside GitHub,
`scripts/release/nonfree-kernel-watch.sh`, with the same hook convention
(docs/nvidia.md, Kernel module alert). No commits are made just to keep the
repository active.

### What to do, and how often

- Publishing packages: as before (`sign.sh`, `upload.sh`). The new
  metadata comes with its schedule. Commit `obpkg/metadata-pins`, which
  `upload.sh` updated; until it is committed the workflow reports that
  repository and renews nothing for it. With the renewal key the first
  signature is valid 14 days and `upload.sh` wants 7 of them left, so a
  signed tree has to be uploaded within 7 days (sign it again after
  that).
- When a schedule ends: the workflow warns 30 days before and fails 14
  days before. Sign every repository again with one key approval:

  ```sh
  scripts/release/renew-sign.sh --op /tmp/renew-out
  scripts/release/upload.sh /tmp/renew-out
  ```

  `renew-sign.sh` reads each pinned `repomd.xml` from obpkg.org, checks
  it against its pin and its release signature before any key material is
  read, signs it again with a new schedule, and verifies the result with
  the public key. `upload.sh` uploads only the schedules and then the
  signatures, and only while the published `repomd.xml` is still the one
  that was signed.
- Without the renewal key (no `obpkg/metadata-renewal-key.asc`, or
  `OB_SCHEDULE_DAYS=0`) the same two commands with
  `OB_METADATA_VALID_DAYS=90` renew every repository for 90 days; the
  workflow, without its secrets, then only reports, and fails 10 days
  before a signature expires.
- `scripts/release/pin-published.sh` writes the pins of a repository from
  what is published, checking each signature and refusing a `repomd.xml`
  older than its pin; it is for the first pins of a repository. It trusts
  the bucket as it is: review the change before committing it.

Thresholds: the expiry workflow fails 10 days before a signature without
a schedule expires (someone has to sign it) and 4 days before one with a
schedule expires. A schedule's signature is due a day after its creation
time and the daily renewal publishes it within the next day, so the one
it replaces still has at least 14 - 7 - 1 - 1 = 5 days; the extra day
covers a renewal run that starts late.

Setting it up (once) is in [metadata-renewal-setup.md](metadata-renewal-setup.md).
`scripts/release/tests/metadata-renew-test.sh` (in CI) tests the
schedules, the workflow script, the pins, the watch and the renewal
uploads; `scripts/release/tests/renewal-client-test.sh` (on a build host
with podman) runs real dnf clients configured by basalt-release's
repository files against them, with their clocks moved forward.

### A narrow write path for the renewal workflow

The workflow publishes through a small Cloudflare Worker,
`obpkg/renew-worker`, on its own route (`renew.obpkg.org`) and bound to
the bucket (an R2 binding), instead of a token that can write the whole
bucket. It is the recommended setup (metadata-renewal-setup.md, step 2).
A bucket token stays available as a fallback that has to be chosen by
name (`OB_RENEW_UPLOAD=s3`, step 2b): `metadata-renew.sh` and the
workflow use the Worker when it is configured, refuse a bucket token
next to it, and never fall back to a token on their own.

The Worker accepts a `GET` of `repomd.xml`, `repomd.xml.asc` and
`repomd.xml.schedule` (public objects, served from the bucket without the
CDN cache) and a `PUT` of
`<repo>/<releasever>/<arch or source>/repodata/repomd.xml.asc`, for the
repositories of `PIN_PATH_RE` in `scripts/release/pins.sh`, and nothing
else: no other object, method, list or delete. For a `PUT` it reads the
stored `repomd.xml` through the binding and writes the body only when it
is a detached signature over exactly those bytes that:

- is made by the release key's packages subkey, checked against the
  release public key compiled into the Worker at deploy time
  (`src/release-key.js`, generated from
  `packages/basalt-release/RPM-GPG-KEY-basalt` by `embed-key.sh`, checked
  by the lint); the primary key, other subkeys and any key the caller
  sends are not accepted;
- is valid now: created at most five minutes ahead of the Worker's clock
  (clients refuse a signature created after their own time, so this is
  also how early a schedule entry can be published; NTP keeps GitHub's
  runners and Cloudflare within about a second), not expired and not
  expiring within the hour, with an expiration no later than the
  subkey's and at most 91 days after its creation, by a subkey that is
  valid now;
- is newer than the stored signature when that one is a good signature
  of the same `repomd.xml`, expired or not: at least a day old (the
  Worker's `SETTLE_SECONDS`, which must agree with `metadata-renew.sh`'s
  `OB_RENEW_DELAY_HOURS`; the script refuses a shorter delay in Worker
  mode), a later creation time and an expiration no earlier, so an older
  entry of a schedule cannot replace a newer one, a write never shortens
  what clients accept, and no entry is published before clients with a
  late clock accept it (a stored signature without expiration is not
  replaced through the Worker: the owner's upload replaces it). A stored
  signature over another `repomd.xml` (after a publish), by another key,
  created more than five minutes in the future, with more than one packet
  or over 8 KiB sets no such bound; the Worker never stores the last two,
  only a write outside it can;
- is exactly one armored signature: one armor block without armor
  headers or anything after it, holding one signature packet and no other
  packet.

Right before the write it reads the stored `repomd.xml`'s metadata again
and refuses (409) when it changed since its bytes were checked: a publish
writes `repomd.xml` before its signature (`upload.sh`), so a signature of
the earlier index never lands next to the new one; a publish whose
signature was written in between makes the conditional write fail, and
one that writes `repomd.xml` after that check also writes its signature
after it. The write is conditional in every case: on the stored signature
being unchanged, or, when none is stored, on there still being none
(create only), so two writes at once never both land. The setup checks
these R2 conditions once on the real bucket service
(metadata-renewal-setup.md, step 2). It stores only the verified signature packet, armored again,
with the content type, cache control and `sha256` metadata that the S3
upload sets, and answers with that `sha256`; `metadata-renew.sh` reads
the object back and checks it is the one reported, with the same
signature it sent. The caller authenticates with a bearer secret (a
Worker secret, compared in constant time); that is enough because the
signature checks are the control: a leaked bearer secret can only publish
a signature the release key already made over the stored index, valid
now. Requests are refused before any bucket access when the method, the
path or the secret is wrong or the body is larger than 8 KiB, and a rate
limit per client address (120 a minute) bounds the rest. That limit only
applies once the Worker runs, so a rate limiting rule of the zone on the
Worker's hostname (metadata-renewal-setup.md, step 2) stops a flood
before it reaches the Worker.

The pins and the checks before and after each write in
`metadata-renew.sh` stay as they are. The APT tree (`InRelease`,
`Release.gpg`) is not renewed by this workflow, so the Worker has no path
for it. CI never deploys the Worker; it holds no Cloudflare credential.
`obpkg/renew-worker` has offline tests of these rules, a test of the
bundled Worker in workerd, and `renewal-client-test.sh` runs the renewal
through a local instance with real dnf clients.

## Client test

`client-test.sh SOURCE KEY [PACKAGE...]` installs packages in a fresh
Fedora container with `gpgcheck=1` and `repo_gpgcheck=1`, from a signed
tree (served on 127.0.0.1 for the test) or from a URL such as
https://obpkg.org/basalt, then checks that dnf refuses a tampered
`repomd.xml` (local trees) and a different key.

## APT repository (Debian and Ubuntu)

https://obpkg.org/apt/ carries OpenBasalt packages for Debian 13,
Ubuntu 26.04 and Ubuntu 24.04 (today Samba Conductor, built in its own
repositories). The packages are static builds, identical for every
supported release, so there is one suite for all of them: `stable`, and
`testing` for release candidates, component `main`, architectures amd64
and arm64. Per-release suites (trixie, noble and so on) would only multiply
metadata. The same three steps apply, with the APT variants of the sign
and client test scripts:

```sh
OB_APT_SUITE=stable scripts/release/merge-published-apt.sh /tmp/apt-in
OB_APT_SUITE=stable scripts/release/sign-apt.sh --op /tmp/apt-in /tmp/apt-out
scripts/release/client-test-apt.sh /tmp/apt-out packages/basalt-release/RPM-GPG-KEY-basalt conductor
scripts/release/upload.sh /tmp/apt-out
```

The input is a directory of unsigned .deb files with a `SHA256SUMS` that
lists exactly them, each under its canonical name
(`<package>_<version>_<arch>.deb`). The tree is

```
apt/pool/main/<letter>/<package>/<package>_<version>_<arch>.deb
apt/dists/<suite>/InRelease, Release, Release.gpg
apt/dists/<suite>/main/binary-<arch>/Packages, Packages.gz, Packages.xz, Release
apt/dists/<suite>/main/binary-<arch>/by-hash/SHA256/<sha256>
```

- `sign-apt.sh` keeps the key handling of `sign.sh` (subkey export only,
  tmpfs, a Debian 13 container with `--network none`), indexes the pool
  with `apt-ftparchive` and signs `Release` twice with exactly the packages
  subkey: `InRelease` (clear-signed) and `Release.gpg` (detached). It
  verifies in a second container with the public key only: gpgv (apt's
  verifier on Ubuntu 24.04) and sqv (Debian 13, Ubuntu 26.04), the
  `VALIDSIG` of the subkey, every checksum of `Release` and of the
  `Packages` files, and apt itself reading the tree offline through a
  `Signed-By` keyring. `SIGNED-OK` records `repo: apt` and the suite.
  `--test-key` works as in `sign.sh`.
- `Release` sets `Acquire-By-Hash: yes`: apt fetches each index by its
  SHA-256 from `by-hash/`, whose objects never change, so a client never
  combines a new `InRelease` with a `Packages` file still cached at the
  edge.
- `upload.sh` sends the .deb files and the `by-hash/` objects (in
  parallel), then the other index files, and `Release`, `Release.gpg` and
  `InRelease` last.
  .deb files and `by-hash/` objects are immutable (30 days, never
  replaced: different content stops the upload); the rest of `dists/` is
  metadata (60 seconds).
- `merge-published-apt.sh` is the APT form of `merge-published.sh`: it
  checks the published `InRelease` (packages subkey, release key), each
  `Packages` index against it and each .deb against its index, and puts
  every published .deb byte-identical into the input (`PUBLISHED`,
  `POOL-PATHS`), so the new index keeps every older version
  (`apt install <package>=<version>` goes back to one). A built .deb with
  the name of a published one is replaced by the published file; a
  changed package needs a new version.
- `client-test-apt.sh SOURCE KEY PACKAGE...` sets the repository up in
  fresh Debian 13, Ubuntu 26.04 and Ubuntu 24.04 containers as the
  obpkg.org page documents (the key dearmored into
  `/etc/apt/keyrings/openbasalt.gpg`, a deb822 `.sources` file with
  `Signed-By`), installs the packages, runs `<binary> version`, and checks
  that apt refuses a tampered `InRelease` (local trees) and another key.

## Images from the published repositories

`scripts/release/mirror-published.sh OUT_DIR` (with `OB_REPO`) copies a
published repository byte-identical: it checks the signature of
`repomd.xml` (packages subkey, release key), every metadata file against
the signed `repomd.xml` and every RPM against the signed primary metadata.
`LIVE_SOURCE=obpkg` image builds use it, so an image holds only packages
signed with the release key (see docs/installer.md). The copy carries the
`repomd.xml.asc` published at that moment, not the signature schedule:
with metadata renewal that signature is valid for 14 days at most, so a
copy served to clients as a repository has to be made again within that
time (it used to be 30 days).

## Promoting packages

Packages reach the official channel after basalt-testing. A promotion
copies the published, signed RPMs of basalt-testing into the basalt
channel as they are (no rebuild, no new package signature), with their
source RPMs, together with any new build:

```sh
OB_REPO=basalt scripts/release/merge-published.sh /tmp/promote-in
OB_FROM=basalt-testing OB_REPO=basalt scripts/release/promote.sh /tmp/promote-in scripts/release/promotions/44.0-alpha.1.list
OB_REPO=basalt scripts/release/sign.sh --op /tmp/promote-in /tmp/promote-out
scripts/release/closure-check.sh --expect scripts/release/promotions/44.0-alpha.1.list --expect scripts/release/promotions/44.0-alpha.1.builds.list /tmp/promote-out/basalt
OB_REPO=basalt scripts/release/client-test.sh /tmp/promote-out packages/basalt-release/RPM-GPG-KEY-basalt basalt-release basalt-desktop basalt-installer-gui
scripts/release/upload.sh /tmp/promote-out
```

- `/tmp/promote-in` starts with the new builds (unsigned, with their
  `SHA256SUMS`), or with an empty `SHA256SUMS` when nothing is rebuilt.
- `promote.sh` reads the list (`<name> <version>-<release> <arch>` per
  line), mirrors basalt-testing with `mirror-published.sh` (binary and
  source trees, every file checked against the signed metadata) and adds
  each listed RPM and its source RPM to the input and to `PUBLISHED`, so
  `sign.sh` checks their signature by the packages subkey and indexes
  them in basalt.
- `closure-check.sh TREE` resolves, in a Fedora container, the live
  desktop image's packages and an installed desktop's packages (the
  installer's list in
  `packages/basalt-installer/internal/steps/testdata/packages-desktop-standard.txt`)
  against Fedora and TREE alone, basalt-testing off, with the metadata
  signature checked. It fails when anything the desktop needs is missing
  from TREE, before anything is uploaded. With `--testing TESTING_TREE`
  (a mirror of basalt-testing) it prints the packages that only
  basalt-testing provides: the list for the next promotion.
- Resolving is not enough: the basalt channel already holds older builds
  of many promoted names, so a dropped line or a partial promotion would
  still resolve, to the old build. `--expect LIST` (the promotion list
  and the list of the release's new builds,
  `scripts/release/promotions/<version>.builds.list`) fails when a listed
  package is not in TREE, when TREE's newest build of it is another
  version, or when dnf resolved another version for either desktop.
- With `OB_REPO=basalt`, `sign.sh` refuses a new `basalt-release` whose
  os-release says `BASALT_STAGE=dev`: build it with the release's stage
  (`BASALT_STAGE=alpha.1 scripts/release/build.sh`). Its name, version and
  release are the same for every stage, so the check reads the file in
  the package (published builds in `PUBLISHED` are kept as they are).

## Installation images

### Order of a release

The packages first, then the image, never the other way round:

1. Promote and sign the basalt tree, check it (`closure-check.sh
   --expect`, `client-test.sh`).
2. Optionally build and test a release candidate image from that tree
   before it is uploaded (`LIVE_SOURCE=staging`).
3. Upload the basalt tree (`upload.sh /tmp/promote-out`).
4. Build the image to publish from the published channel
   (`BASALT_STAGE=alpha.1 LIVE_SOURCE=obpkg make live-desktop-iso`), or
   keep the staging image of step 2 if the tree uploaded in step 3 is the
   one it was built from, unchanged (not signed again).
5. Sign the image checksums, verify, upload the image.

`build-live.sh` writes `<image>.provenance` next to each image: the
source mode, the sha256 of the staging tree's `SIGNED-OK` and of every
`repomd.xml` the image was built from. `sign-iso.sh` requires it (it must
name this image and its checksum, and a signed tree: an image built from a
local repository or from a staging tree signed with a test key is
refused) and publishes it next to the image. Before an upload to the
obpkg bucket, `upload.sh` fetches each of those `repomd.xml` files from
https://obpkg.org and refuses the image unless every one matches: an
image built from a staging tree that was not uploaded yet, or that was
signed again after the image was built (a new `repomd.xml`), is not
published, and an installed system never points at a channel without the
packages on its media. An image built with `LIVE_SOURCE=obpkg` records
the published `repomd.xml` and passes while the channel has not changed
since; after a later publish of the channel, build the image again.

Images are built from signed trees only (docs/versioning.md, Release
builds), then their checksums are signed with the releases subkey of the
release key (`2F99675812FB851DCF037753FF36A935DF30DC8F`, the subkey that
signs nothing but image checksums) and uploaded:

```sh
scripts/release/sign-iso.sh --op build/live /tmp/iso-out
scripts/release/verify-iso.sh /tmp/iso-out/iso/testing/44.0-alpha.1
scripts/release/upload.sh /tmp/iso-out
scripts/release/verify-iso.sh https://obpkg.org/iso/testing/44.0-alpha.1/
```

- `sign-iso.sh` (modes `--op`, `--key-file`, `--test-key`, like
  `sign.sh`) takes the images of one release version from the build
  directory, refuses development images and test variants (a `LIVE_NAME`
  suffix), writes `SHA256SUMS` and `SHA256SUMS.asc` (a detached signature
  that does not expire) and lays them out as served:
  `iso/testing/<version>/` for alpha, beta and release candidate images,
  `iso/<version>/` for an official release. The secret export must hold
  the releases subkey; an export without it (the packages subkey alone,
  for example) is refused before anything is signed, and the key files are
  shredded when the script exits. The signature is checked with the
  public key alone before `SIGNED-OK` is written.
- `upload.sh`, before anything goes to the obpkg bucket, verifies the
  release the way a person does (`verify-iso.sh` with the release key in
  this repository and the releases subkey), instead of trusting the
  `mode:` line of `SIGNED-OK`, and checks the provenance against
  https://obpkg.org (above). It then uploads the images and their
  provenance first (images `Cache-Control: public, max-age=2592000,
  immutable`), then `SHA256SUMS.asc` and `SHA256SUMS` (`max-age=60`).
  Every object of an image release is created only if it does not exist
  yet (`If-None-Match: *`), so two uploads cannot overwrite each other. A
  published release directory never changes: a file that is already
  there with other content stops the upload before anything is sent;
  identical files are skipped, so an interrupted upload is completed by
  running `upload.sh` again on the same OUT_DIR. A tree signed with a test
  key never goes to the obpkg bucket. An image goes up in one PUT, which
  is limited to about 5 GiB: a larger image would need a multipart
  upload, which this script does not do.
- `verify-iso.sh` is what a person runs on a download, or the owner on the
  published directory (only the sums and their signature unless an image
  name is given). docs/versioning.md has the same check by hand.
- `scripts/release/tests/iso-release-test.sh` (`make iso-release-test`,
  part of `make ci-lint`) runs these steps with throwaway keys and the fake
  S3 endpoint.

## Later publishes

The metadata from `sign.sh` lists only the packages of its input. A later
publish that keeps older versions available starts from the whole
published package set: `merge-published.sh` runs between the build and
the signature.

```sh
scripts/release/build.sh /tmp/release-in
OB_REPO=basalt scripts/release/merge-published.sh /tmp/release-in
scripts/release/sign.sh --op /tmp/release-in /tmp/release-out
```

It reads `<repo>/<releasever>/{<arch>,source}/` from https://obpkg.org,
checks the signature of each `repomd.xml` (packages subkey, release key)
and every file against the checksums of that signed metadata, and puts
each published RPM, already signed, byte-identical into the input. A
built RPM with the same file name as a published one is replaced by the
published file (a published file is never replaced, so a changed package
needs a new release number; the script warns). `IN_DIR/PUBLISHED` lists
the published RPMs and `SHA256SUMS` is rewritten. `sign.sh` keeps those
RPMs as they are (no new signature), checks their signature with the
release key and indexes them with the new ones; `upload.sh` skips them as
already published and identical. A repository that is not published yet
adds nothing. In a `--test-key` dry run the tree then carries two keys:
client tests take both (`cat OUT_DIR.test-pubkey.asc
packages/basalt-release/RPM-GPG-KEY-basalt`).
