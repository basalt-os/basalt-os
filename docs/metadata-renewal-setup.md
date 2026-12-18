# Metadata renewal: setting it up

The order of operations to turn on metadata renewal (docs/publishing.md,
Metadata renewal) for every published repository. Only one step uses the
release key; it is marked. Run the commands from a checkout of this
repository on the machine you sign releases on, with `gh` logged in as an
administrator of basalt-os/basalt-os.

Nothing changes on installed systems: they keep the release key and the
repository files they have, so no basalt-release update has to come
first.

If a repository is about to expire before this setup can be done, renew
every repository for 90 days first, without the workflow (the last
section); the setup can follow at any time within those 90 days.

## 1. The renewal key and its environment (no release key)

An encryption key that only the renewal workflow can use. It protects the
signature schedules; it cannot sign anything. Made in memory, its secret
part goes straight into the workflow's environment and is not kept
anywhere else. If it is lost, make a new one and repeat steps 1, 3 and 4.
If it was exposed, do the same, and know that this does not undo the
exposure: schedules already published stay readable to whoever copied
them, and their signatures stay valid until each expires, up to 196 days
after it was signed (docs/publishing.md, Metadata renewal).

The environment is protected first, and checked, before any secret goes
into it. If the workflow ran before this step, GitHub created the
environment without protection; the commands below protect it, and the
workflow refuses to use secrets of an environment without a branch
policy.

```sh
gh api -X PUT repos/basalt-os/basalt-os/environments/obpkg-renew --input - <<<'{"deployment_branch_policy":{"protected_branches":false,"custom_branch_policies":true}}'
gh api -X POST repos/basalt-os/basalt-os/environments/obpkg-renew/deployment-branch-policies -f name=main -f type=branch
gh api repos/basalt-os/basalt-os/environments/obpkg-renew --jq .deployment_branch_policy
gh api repos/basalt-os/basalt-os/environments/obpkg-renew/deployment-branch-policies --jq '.branch_policies[].name'
```

The last two lines must print `{"custom_branch_policies":true,"protected_branches":false}`
and `main`. Only then:

```sh
export GNUPGHOME="$(mktemp -d /dev/shm/renewal-key.XXXXXX)"
gpg --batch --pinentry-mode loopback --passphrase '' --quick-gen-key 'Basalt OS metadata renewal <metadata-renewal@basalt-os.org>' ed25519 cert 3y
fpr="$(gpg --batch --with-colons --list-keys | awk -F: '/^fpr:/ {print $10; exit}')"
gpg --batch --pinentry-mode loopback --passphrase '' --quick-add-key "$fpr" cv25519 encr 3y
gpg --armor --export "$fpr" >obpkg/metadata-renewal-key.asc
gpg --batch --armor --export-secret-keys "$fpr" | gh secret set OB_RENEW_KEY --env obpkg-renew --repo basalt-os/basalt-os
rm -rf "$GNUPGHOME"; unset GNUPGHOME fpr
```

The environment `obpkg-renew` holds the secrets at the level of this
repository, and only the main branch may use it. Do not add required
reviewers to it: the workflow runs every day on its own.

## 2. The bucket token for the workflow (no release key)

In the Cloudflare dashboard, R2, Manage API tokens: create a token with
Object Read and Write, applied to the `obpkg` bucket only, used by nothing
else. Know what it allows: it can overwrite or delete any object in the
bucket, which breaks downloads until the next publish, and it can put back
an older `repomd.xml` with a signature published with it, which clients
accept until that signature expires: 14 days for a signature from a
schedule, up to 90 days for one made without a schedule, and with no end
for one made before metadata expiry existed. dnf itself does not refuse
an older revision; the pins only stop the renewal scripts from renewing
it. It cannot make clients accept anything the
release key did not sign. It is the first bucket write credential kept
outside the release signer; docs/publishing.md describes a narrower write
path that would replace it.

Store its S3 credentials and the account's S3 endpoint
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
that a published `repomd.xml` is not the pinned one, read the revision
dates it prints: a newer one is a publish whose `obpkg/metadata-pins` (as
`upload.sh` updated it) was not committed yet; an older one means someone
put an older index back in the bucket, and nothing should be signed until
that is understood.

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

## 5. The watch outside GitHub (no key, no secret)

GitHub disables scheduled workflows of a public repository after 60 days
without activity; renewal and the expiry check would then stop together.
Install `scripts/release/metadata-watch.sh` as a timer on a machine you
keep running (docs/publishing.md, When GitHub stops the schedule), with
an alert command in `OB_WATCH_HOOK`.

## From then on

- After each publish: commit `obpkg/metadata-pins` (`upload.sh` updates
  it).
- About every six months, when the workflow warns that a schedule ends
  (30 days before; it fails 14 days before): step 3 again, one approval
  for every repository.
- When the watch reports a disabled workflow:
  `gh workflow enable metadata-renew.yml --repo basalt-os/basalt-os` (and
  `metadata-expiry.yml`).
- A new renewal key (lost or exposed): steps 1, 3 and 4.

## Renewing every repository for 90 days, without the workflow

One approval of the release key renews every pinned repository for 90
days, with no renewal key and no workflow secrets. It needs the scripts of
this document's version (`renew-sign.sh`, `signing-key.sh`, `pins.sh`
and `upload.sh`, which uploads a renewal tree) and `obpkg/metadata-pins`
matching what is published; a checkout of the branch that carries them is
enough, before it is merged.

```sh
OB_SCHEDULE_DAYS=0 OB_METADATA_VALID_DAYS=90 scripts/release/renew-sign.sh --op /tmp/renew90-out    # approve the key request once
scripts/release/upload.sh /tmp/renew90-out
scripts/release/metadata-expiry.sh --min-days 10
```

`OB_SCHEDULE_DAYS=0` keeps it from making schedules even when
`obpkg/metadata-renewal-key.asc` exists. What it reads: with `--op`, the
1Password references `OB_OP_KEY_REF` (or `OB_OP_KEY_DOCUMENT` in
`OB_OP_VAULT`) and `OB_OP_PASSPHRASE_REF`; with `--key-file`, the files
named by `OB_SIGNING_KEY_FILE` and `OB_SIGNING_PASSPHRASE_FILE`; then
`upload.sh` reads `OB_R2_ACCESS_KEY_ID_FILE`, `OB_R2_SECRET_ACCESS_KEY_FILE`
and `OB_R2_ENDPOINT_FILE` (or `OB_R2_ENDPOINT`). The last command shows
the new expiration of every repository. Until the setup above is done,
sign this way again before the 90 days end; the renewal workflow, without
its secrets, reports each repository 10 days before.
