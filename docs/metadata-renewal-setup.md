# Metadata renewal: setting it up

The order of operations to turn on metadata renewal (docs/publishing.md,
Metadata renewal) for every published repository. Only one step uses the
release key; it is marked. Run the commands from a checkout of this
repository on the machine you sign releases on, with `gh` logged in as an
administrator of basalt-os/basalt-os.

Nothing changes on installed systems: they keep the release key and the
repository files they have, so no basalt-release update has to come
first.

## 1. The renewal key (no release key)

An encryption key that only the renewal workflow can use. It protects the
signature schedules; it cannot sign anything. Made in memory, its secret
part goes straight into the workflow's environment and is not kept
anywhere else: if it is ever lost or exposed, make a new one and repeat
steps 1 to 4.

```sh
export GNUPGHOME="$(mktemp -d /dev/shm/renewal-key.XXXXXX)"
gpg --batch --pinentry-mode loopback --passphrase '' --quick-gen-key 'Basalt OS metadata renewal <metadata-renewal@basalt-os.org>' ed25519 cert 3y
fpr="$(gpg --batch --with-colons --list-keys | awk -F: '/^fpr:/ {print $10; exit}')"
gpg --batch --pinentry-mode loopback --passphrase '' --quick-add-key "$fpr" cv25519 encr 3y
gpg --armor --export "$fpr" >obpkg/metadata-renewal-key.asc
gh api -X PUT repos/basalt-os/basalt-os/environments/obpkg-renew --input - <<<'{"deployment_branch_policy":{"protected_branches":false,"custom_branch_policies":true}}'
gh api -X POST repos/basalt-os/basalt-os/environments/obpkg-renew/deployment-branch-policies -f name=main -f type=branch
gpg --batch --armor --export-secret-keys "$fpr" | gh secret set OB_RENEW_KEY --env obpkg-renew --repo basalt-os/basalt-os
rm -rf "$GNUPGHOME"; unset GNUPGHOME fpr
```

The environment `obpkg-renew` holds the secrets at the level of this
repository, and only the main branch may use it. Do not add required
reviewers to it: the workflow runs every day on its own.

## 2. The bucket token for the workflow (no release key)

In the Cloudflare dashboard, R2, Manage API tokens: create a token with
Object Read and Write, applied to the `obpkg` bucket only, used by nothing
else. Then store its S3 credentials and the account's S3 endpoint
(`https://<account id>.r2.cloudflarestorage.com`); `gh` asks for each
value without echoing it:

```sh
gh secret set OB_R2_RENEW_ACCESS_KEY_ID --env obpkg-renew --repo basalt-os/basalt-os
gh secret set OB_R2_RENEW_SECRET_ACCESS_KEY --env obpkg-renew --repo basalt-os/basalt-os
gh secret set OB_R2_ENDPOINT --env obpkg-renew --repo basalt-os/basalt-os
```

## 3. Sign every repository again: the one step with the release key

This is the only step that needs the release key, and it is used once for
every repository. `renew-sign.sh` first reads each repository pinned in
`obpkg/metadata-pins` from obpkg.org and checks it against its pin and its
current release signature; only then does it ask for the key. If it says
that a published `repomd.xml` is not the pinned one (something was
published since the pins were written), run
`scripts/release/pin-published.sh`, review `git diff obpkg/metadata-pins`
and run it again.

```sh
scripts/release/renew-sign.sh --op /tmp/renew-out    # approve the key request once
scripts/release/upload.sh /tmp/renew-out             # the bucket credentials, as for every publish
```

With `--key-file` instead of `--op`, the key and passphrase come from
0600 files on a tmpfs, as for `sign.sh`. The output ends with the date
until which the metadata is valid and the date until which the workflow
can renew it.

## 4. Commit, then run the workflow once

```sh
git add obpkg/metadata-renewal-key.asc obpkg/metadata-pins
git commit -m "obpkg: metadata renewal key and pins"
```

Push it through a pull request as usual. Once it is on main:

```sh
gh workflow run metadata-renew.yml --repo basalt-os/basalt-os
gh run watch --repo basalt-os/basalt-os "$(gh run list --workflow metadata-renew.yml --repo basalt-os/basalt-os --limit 1 --json databaseId --jq '.[0].databaseId')"
```

The first run publishes nothing (the signatures from step 3 are the
newest) and lists, for each repository, until when it is valid and until
when it can be renewed.

## From then on

- After each publish: commit `obpkg/metadata-pins` (`upload.sh` updates
  it).
- About every six months, when the workflow warns that a schedule ends
  (30 days before; it fails 14 days before): step 3 again, one approval
  for every repository.
- A new renewal key (lost or exposed): steps 1, 3 and 4.
