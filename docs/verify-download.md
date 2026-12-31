# Verifying a download

Every Basalt OS image comes with a checksum file signed by the OpenBasalt
release key. Checking both tells you that the image is the one the project
published and that it arrived complete. Do it before you write the image
to a USB stick. The same steps are in [versioning.md](versioning.md),
"Checking an image".

## What you need

`gpg` (GnuPG) and `sha256sum` (GNU coreutils), which most Linux systems
have. Put these files in one directory: the image, `SHA256SUMS` and
`SHA256SUMS.asc`, all from https://obpkg.org/iso/testing/44.0-alpha.1/.

## 1. Get the release key and check its fingerprints

```sh
curl -fsSLO https://obpkg.org/keys/openbasalt-release-key.asc
gpg --show-keys --with-subkey-fingerprints openbasalt-release-key.asc
```

The output must show the key `OpenBasalt release key
<openbasalt@openbasalt.org>` with this primary fingerprint:

```
3601734842BD4E482D19DE4AE4EED5ECA395B302
```

and, among its subkeys, the releases subkey that signs image checksums:

```
2F99675812FB851DCF037753FF36A935DF30DC8F
```

The same fingerprints are in [versioning.md](versioning.md) and on
[basalt-os.org/download](https://basalt-os.org/download/). Compare them
with a copy you got another way than the file itself. If they differ,
stop and tell us.

Then import the key into a keyring of its own, in the current directory,
so your own GnuPG keyring is not touched:

```sh
gpg --no-default-keyring --keyring ./basalt.kbx --import openbasalt-release-key.asc
```

## 2. Check the signature of the checksums

```sh
gpg --no-default-keyring --keyring ./basalt.kbx --verify SHA256SUMS.asc SHA256SUMS
```

It must say "Good signature" and, in its "using RSA key" line, name
`2F99675812FB851DCF037753FF36A935DF30DC8F`. A good signature by another
subkey of the same key is not a signature of image checksums. GnuPG also
prints a warning that the key is not certified with a trusted signature:
that is expected for a key you have not signed yourself, and the
fingerprint check in step 1 is what counts. `BAD signature`, or a
signature from any other key, means the files must not be used.

## 3. Check the image

```sh
sha256sum --ignore-missing -c SHA256SUMS
```

It must print the image's name followed by `OK`. `FAILED` means the
download is damaged or is not the published file: download it again, and
tell us if it fails twice.

For 44.0-alpha.1 the line in `SHA256SUMS` is:

```
edf858f2fa02621cc55c58fb25084c5c0a816bd078642de2b138b42b2232fd49  basalt-os-44.0-alpha.1-desktop-x86_64.iso
```

## With the script from this repository

From a checkout of this repository, `scripts/release/verify-iso.sh` does
the same checks with a temporary keyring. It also checks that the
signature was made by the releases subkey of that primary key, and that
every image listed carries the version the directory is named after:

```sh
scripts/release/verify-iso.sh DIR
scripts/release/verify-iso.sh https://obpkg.org/iso/testing/44.0-alpha.1/ basalt-os-44.0-alpha.1-desktop-x86_64.iso
```

The first form checks the images in `DIR`, next to `SHA256SUMS` and
`SHA256SUMS.asc`. The second downloads the signed checksums and the image
into the current directory and checks them.

## Without GnuPG

If you cannot run `gpg`, comparing the output of
`sha256sum basalt-os-44.0-alpha.1-desktop-x86_64.iso` with the SHA-256 on
[basalt-os.org/download](https://basalt-os.org/download/) and in the
[release notes](releases/44.0-alpha.1.md) catches a damaged download.
Only the signature check shows that the checksums themselves come from
the project.
