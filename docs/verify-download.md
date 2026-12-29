# Verifying a download

Every Basalt OS image comes with a checksum file signed by the OpenBasalt
release key. Checking both tells you that the image is the one the project
published and that it arrived complete. Do it before you write the image
to a USB stick.

<!--
  RELEASE: the checksum and signature file names are placeholders until the
  release tooling is final. Replace {{SUMS_FILE}} (expected: SHA256SUMS) and
  {{SUMS_SIG_FILE}} (expected: SHA256SUMS.asc, a detached ASCII signature)
  everywhere in docs/ and on basalt-os.org/download. If the tooling makes a
  clear-signed file instead, replace the gpg command below with
  `gpg --verify {{SUMS_FILE}}` and `sha256sum --check --ignore-missing` on the
  extracted text.
-->

## What you need

`gpg` (GnuPG) and `sha256sum` (GNU coreutils), which most Linux systems
have. Put these files in one directory: the image, `{{SUMS_FILE}}` and
`{{SUMS_SIG_FILE}}`, all from https://obpkg.org/iso/testing/.

## 1. Get the release key and check its fingerprint

```sh
curl -fsSLO https://obpkg.org/keys/openbasalt-release-key.asc
gpg --show-keys --with-fingerprint --with-subkey-fingerprints openbasalt-release-key.asc
```

The output must show the key `OpenBasalt release key
<openbasalt@openbasalt.org>` with this primary fingerprint:

```
3601 7348 42BD 4E48 2D19  DE4A E4EE D5EC A395 B302
```

and, among its signing subkeys, the one that signs release checksums:

```
2F99 6758 12FB 851D CF03  7753 FF36 A935 DF30 DC8F
```

The same fingerprint is in the [README](../README.md) and on
[basalt-os.org/download](https://basalt-os.org/download/). Compare it with
a copy you got another way than the file itself. If it differs, stop and
tell us.

Then import it:

```sh
gpg --import openbasalt-release-key.asc
```

## 2. Check the signature of the checksums

```sh
gpg --verify {{SUMS_SIG_FILE}} {{SUMS_FILE}}
```

A good result says `using RSA key 2F99675812FB851DCF037753FF36A935DF30DC8F`
and `Good signature from "OpenBasalt release key
<openbasalt@openbasalt.org>"`. GnuPG may add that the key is
not certified with a trusted signature: that only means you have not
signed the key yourself, and the fingerprint check in step 1 is what
counts. `BAD signature`, or a signature from any other key, means the
file must not be used.

## 3. Check the image

```sh
sha256sum --check --ignore-missing {{SUMS_FILE}}
```

It must print the image's name followed by `OK`. `FAILED` means the
download is damaged or is not the published file: download it again, and
tell us if it fails twice.

For 44.0-alpha.1 the line in `{{SUMS_FILE}}` is:

```
{{ISO_SHA256}}  {{ISO_FILE}}
```

## Without GnuPG

If you cannot run `gpg`, comparing the output of `sha256sum {{ISO_FILE}}`
with the SHA-256 on [basalt-os.org/download](https://basalt-os.org/download/)
and in the release notes catches a damaged download. Only the signature
check shows that the checksums themselves come from the project.
