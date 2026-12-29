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
`scripts/release/nonfree-kernels.sh` (no secrets; meant to run on a
schedule, like metadata-expiry.sh) fails when, in a
published channel, the newest kernel of Fedora's fedora and updates
repositories has no module or `kmod-nvidia-open` does not follow it, and
warns about an updates-testing kernel without a module. Build with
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
scripts/release/nonfree-kernels.sh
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
   after `OB_METADATA_VALID_DAYS` days (default 30, see Metadata
   validity);
5. shreds the key material;
6. verifies in a second container that never saw a secret, with the public
   key only: `rpmkeys --checksig` in a clean rpm database (each signature
   must name the packages subkey), `gpg --verify` of each
   `repomd.xml.asc` (VALIDSIG of the subkey, and an expiration within
   `OB_METADATA_VALID_DAYS`), and dnf with `gpgcheck=1` and
   `repo_gpgcheck=1` reading the tree;
7. writes `SIGNED-OK` with the SHA-256 of every file and the time the
   metadata expires.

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
once all of them are in the bucket, each `repomd.xml` and its signature,
so a client never sees metadata that points at missing files.

| Objects | Cache-Control |
|---|---|
| `repomd.xml`, `repomd.xml.asc` | `public, max-age=60` |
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
(default 30, 7 to 90). dnf on Fedora 44 refuses metadata whose signature
has expired ("signature is not alive"), with the settings basalt.repo
already has (`repo_gpgcheck=1`); `scripts/release/tests/metadata-expiry-test.sh`
checks that in CI. An older repository can then be replayed for at most
that long.

The other side of it: every published repository must be signed again
before its metadata expires, with new packages or without. `upload.sh`
refuses a tree whose `SIGNED-OK` does not say when its metadata expires,
or that expires in fewer than `OB_METADATA_MIN_DAYS` days (default 7). A
refresh without new packages starts from an empty input:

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
expired or expires in fewer than 10 days, or when the check cannot run;
the scheduled workflow `.github/workflows/metadata-expiry.yml` runs it
every day, so a failed run is the reminder to sign again. A signature made
before metadata expiry existed never expires: the check reports it as a
warning (an annotation and a line of the job summary asking to sign that
repository again) and does not fail, while `upload.sh` still refuses to
publish a tree without an expiration.

Limits: signatures made before this change never expire, and dnf accepts
them until the packages subkey changes; a client does not yet require the
expiration to be present. The bucket itself does not enforce that a
published object is never replaced (only `upload.sh` does); object lock or
versioning on the bucket is an operator setting.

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
signed with the release key (see docs/installer.md).

## Promoting packages

Packages reach the official channel after basalt-testing. A promotion
copies the published, signed RPMs of basalt-testing into the basalt
channel as they are (no rebuild, no new package signature), with their
source RPMs, together with any new build:

```sh
OB_REPO=basalt scripts/release/merge-published.sh /tmp/promote-in
OB_FROM=basalt-testing OB_REPO=basalt scripts/release/promote.sh /tmp/promote-in scripts/release/promotions/44.0-alpha.1.list
OB_REPO=basalt scripts/release/sign.sh --op /tmp/promote-in /tmp/promote-out
scripts/release/closure-check.sh /tmp/promote-out/basalt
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

## Installation images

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
- `upload.sh` uploads the images first (`Cache-Control: public,
  max-age=2592000, immutable`), then `SHA256SUMS.asc` and `SHA256SUMS`
  (`max-age=60`). A published release directory never changes: a file
  that is already there with other content stops the upload before
  anything is sent, identical files are skipped (an interrupted upload is
  run again), and a tree signed with a test key never goes to the obpkg
  bucket.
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
