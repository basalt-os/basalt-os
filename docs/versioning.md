# Versions and release stages

Basalt OS versions start with the major version of the Fedora release they
are built on, followed by the Basalt release number:

- `44.0` is the first official Basalt OS release on Fedora 44.
- `44.1` is a later fix release on the same base.
- `45.0` is the first official release on Fedora 45.

## Stages before an official release

| Stage | Example | Who it is for |
|---|---|---|
| dev | `44.0-dev.20261005` | the project team; never published as a release |
| alpha | `44.0-alpha.1` | early testers; features may still be missing |
| beta | `44.0-beta.1` | anyone who wants to test; feature freeze, fixes only |
| release candidate | `44.0-rc.1` | becomes the official release if nothing blocks it |
| official | `44.0` | everyone |

## Image names

Images are named `basalt-os-<version>-<edition>-<arch>.iso`, for example
`basalt-os-44.0-alpha.1-desktop-x86_64.iso` or
`basalt-os-44.0-alpha.1-server-x86_64.iso`. Each set comes with a
`SHA256SUMS` file signed by the OpenBasalt release key
(https://obpkg.org/keys/openbasalt-release-key.asc).

## Build inputs

The image and package builds read the version from the `VERSION` file
(`44.0`) and the stage from `BASALT_STAGE`: `dev` (the default), `alpha.N`,
`beta.N`, `rc.N` or `final`. A dev build adds `BASALT_BUILD`, the build
date (default today, UTC): `BASALT_STAGE=alpha.1 make live-iso` names the
image `basalt-os-44.0-alpha.1-server-x86_64.iso`, a plain `make live-iso`
`basalt-os-44.0-dev.20261005-server-x86_64.iso`.

`basalt-release` writes them into `/etc/os-release`:

```
VERSION="44.0 (dev)"
VERSION_ID=44.0
PLATFORM_ID="platform:f44"
BASALT_VERSION=44.0
BASALT_STAGE=dev
BASALT_BUILD=20261005
PRETTY_NAME="Basalt OS 44.0 (dev)"
```

`VERSION_ID`'s major number is the Fedora release; `PLATFORM_ID` and
dnf's `$releasever` carry it as well. An official release has
`VERSION="44.0"` and `BASALT_STAGE=final`.

## Release builds

`BASALT_STAGE` is the release switch, and `dev` is its default: local
and CI builds are development builds unless a stage is named. A release
build of an image (any stage but `dev`):

- installs from the official channel only: the live system and the
  installed system have `basalt` and `basalt-tools` on and
  `basalt-testing` off, and the media carries no basalt-testing tree;
  a development build of the live desktop keeps basalt-testing on;
- takes its packages from signed trees: `LIVE_SOURCE=obpkg` (the
  published channel) or, before a promotion, `LIVE_SOURCE=staging` with
  `LIVE_STAGING_DIR`, a tree signed by `scripts/release/sign.sh` that is
  not uploaded yet, so a release candidate is built and tested first;
- stops unless the image's `basalt-release` was built with the same
  stage: `basalt-release` is rebuilt with `BASALT_STAGE=alpha.1` and
  published with the release.

For the first alpha:

```sh
BASALT_STAGE=alpha.1 LIVE_SOURCE=obpkg make live-desktop-iso
```

names the image `basalt-os-44.0-alpha.1-desktop-x86_64.iso`, its boot
menu "Try Basalt OS 44.0-alpha.1", and the installed system's
`/etc/os-release` has `VERSION="44.0 (alpha.1)"` and
`BASALT_STAGE=alpha.1`. An image built from a staging tree signed with a
throwaway test key gets the suffix `-testkey`, and such an image is never
signed for publishing.

## Where to find them

- Test stages (alpha, beta, release candidates):
  https://obpkg.org/iso/testing/<version>/, for example
  https://obpkg.org/iso/testing/44.0-alpha.1/
- Official releases: https://obpkg.org/iso/<version>/, for example
  https://obpkg.org/iso/44.0/

Each directory holds the images, `SHA256SUMS` and `SHA256SUMS.asc`, and
never changes once published (docs/publishing.md, Installation images).

## Checking an image

`SHA256SUMS.asc` is signed by the releases subkey
`2F99675812FB851DCF037753FF36A935DF30DC8F` of the OpenBasalt release key
(primary key `3601734842BD4E482D19DE4AE4EED5ECA395B302`). With the image,
`SHA256SUMS` and `SHA256SUMS.asc` in one directory:

```sh
curl -fsSLO https://obpkg.org/keys/openbasalt-release-key.asc
gpg --show-keys --with-subkey-fingerprints openbasalt-release-key.asc
gpg --no-default-keyring --keyring ./basalt.kbx --import openbasalt-release-key.asc
gpg --no-default-keyring --keyring ./basalt.kbx --verify SHA256SUMS.asc SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS
```

The second command must list both fingerprints above. The fourth must
say "Good signature" and, in its "using RSA key" line, name
`2F99675812FB851DCF037753FF36A935DF30DC8F`: a good signature by another
subkey of the same key is not a signature of image checksums (gpg also
prints a warning that the key is not certified with a trusted signature,
which is expected for a key you have not signed yourself). The last must
say "OK" for the image.
`scripts/release/verify-iso.sh DIR` does the same and also checks that the
signature was made by that subkey, and that every image listed carries
the version the directory is named after.

The releases subkey expires on 2028-10-03, like the packages subkey.
After that date gpg reports the signature as made by an expired key and
`verify-iso.sh` refuses every published image, older ones included, so the
subkey's expiry must be extended (and the extended public key published at
https://obpkg.org/keys/openbasalt-release-key.asc and shipped in
`basalt-release`) well before then; docs/key-ceremony.md describes the
ceremony.

## Package channels

- `basalt`: stable packages and the packages of official releases.
- `basalt-testing`: packages for test stages; off by default.
- `basalt-tools`: official OpenBasalt tools.

The first published image is 44.0-alpha.1, the desktop edition: see its
[release notes](releases/44.0-alpha.1.md).
