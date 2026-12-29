# Metadata renewal: setting it up

The order of operations to turn on metadata renewal (docs/publishing.md,
Metadata renewal) for every published repository. Only one step uses the
release key; it is marked. Run the commands from a checkout of this
repository on the machine you sign releases on, with `gh` logged in as an
administrator of basalt-os/basalt-os.

Every block below runs from the top directory of that checkout (the one
with `obpkg/` and `scripts/`), in bash or zsh. Blocks that write files or
change directory run in a subshell, `( ... )`: they check the directory
first, stop at the first failing command, and leave your shell where it
was. A block that stops wrote nothing it should not have; fix the cause
and run the whole block again.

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
and `main`. Only then, from the top of the checkout:

```sh
(
set -euo pipefail
test -f obpkg/metadata-pins -a -d scripts/release || { echo "run this from the top directory of the basalt-os checkout" >&2; exit 1; }
export GNUPGHOME="$(mktemp -d /dev/shm/renewal-key.XXXXXX)"
trap 'rm -rf "$GNUPGHOME"' EXIT
gpg --batch --pinentry-mode loopback --passphrase '' --quick-gen-key 'Basalt OS metadata renewal <metadata-renewal@basalt-os.org>' ed25519 cert 3y
fpr="$(gpg --batch --with-colons --list-keys | awk -F: '/^fpr:/ {print $10; exit}')"
gpg --batch --pinentry-mode loopback --passphrase '' --quick-add-key "$fpr" cv25519 encr 3y
gpg --armor --export "$fpr" >obpkg/metadata-renewal-key.asc
grep -q 'BEGIN PGP PUBLIC KEY BLOCK' obpkg/metadata-renewal-key.asc
gpg --batch --armor --export-secret-keys "$fpr" >"$GNUPGHOME/secret.asc"
grep -q 'BEGIN PGP PRIVATE KEY BLOCK' "$GNUPGHOME/secret.asc"
gh secret set OB_RENEW_KEY --env obpkg-renew --repo basalt-os/basalt-os <"$GNUPGHOME/secret.asc"
echo "renewal key $fpr: public part in obpkg/metadata-renewal-key.asc, secret part in the obpkg-renew environment"
)
```

The public part is written and checked before the secret part is sent,
and the temporary keyring (on a tmpfs) is removed when the block ends,
also when it stops early. The block prints the line `renewal key ...`
only when both parts are in place; if it stops before that line, nothing
was sent to GitHub and running the block again makes a new key.

The environment `obpkg-renew` holds the secrets at the level of this
repository, and only the main branch may use it. Do not add required
reviewers to it: the workflow runs every day on its own.

## 2. The renewal Worker (no release key)

The workflow publishes through the renewal Worker (`obpkg/renew-worker`),
a Cloudflare Worker bound to the `obpkg` bucket that writes nothing but a
`repomd.xml.asc` that the release key made over the stored `repomd.xml`,
valid now, newer than the stored one and lasting at least as long
(docs/publishing.md, A narrow write path for the renewal workflow). Once
the Worker is set up and no bucket token is left in the `obpkg-renew`
environment (step 4; the workflow fails while one is left next to the
Worker), the workflow holds no credential that can write anything else in
the bucket. This is the recommended way; a bucket token (2b) is a
fallback that has to be chosen by name.

You deploy it from your own machine, with your own Cloudflare login, from
a checkout of this repository with Node.js 22.19 or newer and `openssl`.
CI never deploys it, and no account ID, token or secret goes into the
repository. The route is `renew.obpkg.org` (in
`obpkg/renew-worker/wrangler.toml`); if you change it, use the same URL
below.

Install, test, log in and deploy, from the top of the checkout:

```sh
(
set -eu
cd obpkg/renew-worker
npm ci
npm test
npm run test:workerd
npx wrangler login
npm run check
npm run deploy
)
```

`npm run check` must list the bindings `env.BUCKET (obpkg)` and
`env.RENEW_LIMITER`. If your login has more than one account, wrangler
asks which one: choose the one with the obpkg.org zone and the `obpkg`
bucket. The deploy creates the custom domain `renew.obpkg.org` and its
certificate.

Then check once, on the real R2, the write conditions the Worker relies
on: a write that creates an object only if it does not exist yet (used
when no signature is stored), and one that replaces it only if it did not
change. The probe (`probe/entry.js`) runs against a scratch bucket made
for it, never the `obpkg` bucket, with `wrangler dev --remote` (on
Cloudflare, not deployed). From the top of the checkout:

```sh
(
set -eu
cd obpkg/renew-worker
npx wrangler r2 bucket create obpkg-renew-probe
npx wrangler dev --remote --config wrangler.probe.toml
)
```

In a second terminal (any directory), one request:

```sh
curl -sS http://localhost:8787/
```

It must print `"ok":true` (with `createdWhenMissing`,
`refusedWhenPresent`, `refusedOnOtherEtag`, `writtenOnSameEtag` and
`removed` all true) and `"empty":true`. The probe writes a single object,
`renew-probe/probe`, and removes every object under `renew-probe/` before
and after its checks, also when the request is interrupted; it answers
any other path (such as a browser's `/favicon.ico`) without touching the
bucket. Send one request at a time: two at once use the same object and
can make each other report false, and a rerun gives the right answer.
Stop `wrangler dev` with Ctrl+C, then remove the scratch bucket, from the
top of the checkout:

```sh
(
set -eu
cd obpkg/renew-worker
npx wrangler r2 bucket delete obpkg-renew-probe
)
```

If the delete says the bucket is not empty, start `wrangler dev` again
as above and send the request once more: the probe removes what is under
`renew-probe/`, and `"empty":true` means the bucket holds no object. A
bucket that still cannot be deleted then holds an incomplete multipart
upload (the probe never starts one, and listings do not show them): the
R2 dashboard (the bucket, Settings, Object lifecycle rules) can abort
incomplete multipart uploads, or the bucket can be left empty, as it
costs nothing. To remove the probe's own object by name without
`wrangler dev`:

```sh
(
set -eu
cd obpkg/renew-worker
npx wrangler r2 object delete obpkg-renew-probe/renew-probe/probe --remote
)
```

If it does not print `"ok":true`, do not set the bearer secret below:
the workflow keeps reporting only, and the Worker's conditions need a
look before it is used.

The bearer secret: made on a tmpfs, put into the Worker and into the
workflow's environment, and not kept anywhere else (`gh` and `wrangler`
read it from standard input). From the top of the checkout:

```sh
(
set -eu
cd obpkg/renew-worker
umask 077
bearer="$(mktemp /dev/shm/renew-bearer.XXXXXX)"
trap 'shred -u "$bearer"' EXIT
openssl rand -base64 48 | tr -d '\n=' >"$bearer"
test -s "$bearer"
npx wrangler secret put RENEW_BEARER <"$bearer"
gh secret set OB_RENEW_WORKER_TOKEN --env obpkg-renew --repo basalt-os/basalt-os <"$bearer"
gh variable set OB_RENEW_WORKER_URL --env obpkg-renew --repo basalt-os/basalt-os --body https://renew.obpkg.org
curl -sS -o /dev/null -w '%{http_code}\n' https://renew.obpkg.org/basalt/44/x86_64/repodata/repomd.xml
curl -sS -o /dev/null -w '%{http_code}\n' -H @<(printf 'Authorization: Bearer %s\n' "$(cat "$bearer")") https://renew.obpkg.org/basalt/44/x86_64/repodata/repomd.xml
)
```

The first `curl` must print `401` (no secret), the second `200`. No R2
token is needed for the workflow.

A rate limiting rule in front of the Worker. The Worker limits requests
itself, but only once it runs, and every request that reaches it counts
against the account's Workers requests. A rule of the zone stops a flood
before the Worker: in the Cloudflare dashboard, the obpkg.org zone,
Security, WAF, Rate limiting rules, create a rule:

- name: `renew worker`;
- if incoming requests match: Hostname equals `renew.obpkg.org`;
- with the same characteristics: IP;
- when the rate exceeds 60 requests per 10 seconds;
- then: Block, for 10 seconds (the Free plan allows one rule, with a 10
  second period and block duration);
- deploy it.

A daily run makes at most about 50 requests, spread over its run, well
below that. Requests the rule blocks do not reach the Worker. If the
account's Workers requests for the day still run out (the Free plan has a
daily allowance), the Worker answers with an error until the allowance
resets, the renewal run fails (it cannot read through the Worker) and the
usual warnings fire: the failed run, the expiry workflow and the watch.
The published signatures stay valid for at least 5 more days after a
successful run, so a run on a later day catches up.

What each credential allows if it leaks:

- The bearer secret (`OB_RENEW_WORKER_TOKEN`, and `RENEW_BEARER` in the
  Worker): read `repomd.xml`, its signature and its schedule, which are
  public anyway, and publish as `repomd.xml.asc` a signature that the
  release key already made over the stored `repomd.xml`, valid now. Alone
  it can only send signatures that were published before, and the Worker
  takes one only when it is newer than the stored signature and expires
  no earlier, or when the stored signature is not a good one of the
  stored `repomd.xml` (missing, by another key, over another index). As
  the published signature is the newest one, a replay is refused; where
  the stored signature is not a good one, a replay can only put back a
  signature of that same `repomd.xml` that clients accept. A stored
  object that the Worker would never write (more than one packet, or
  larger than 8 KiB; only a write outside the Worker, such as your own
  `upload.sh`, can leave one) also counts as not a good one. Together
  with the renewal key it can publish the schedule's signatures no
  earlier than the workflow does: while a good signature of the
  `repomd.xml` is stored, the Worker takes a new one only once it is a
  day old, as the workflow waits a day so that clients whose clock runs
  late accept it. Only where no good signature is stored (a first
  publish, right after a publish, or after someone else removed it) does
  it take one from five minutes before its creation time; clients refuse
  a signature created after their own time, so those with a correct
  clock refuse the metadata for at most those five minutes, and those
  with a late clock until their clock reaches that creation time. It
  cannot write, overwrite or delete any other object.
- The renewal key (`OB_RENEW_KEY`): decrypts the schedules (step 1).
- Your Cloudflare login on your machine: the whole account. It is never
  in CI; `npx wrangler logout` ends it on that machine.

To rotate the bearer secret (for example after it may have leaked), run
the same block again, outside the daily run at 05:41 UTC; a run between the two `secret` commands fails with HTTP 401
and the next one works.

## 2b. Fallback: a bucket token for the workflow (no release key)

Use this only when the Worker cannot be used: the workflow uses a bucket
token only when it is chosen by name (the environment variable
`OB_RENEW_UPLOAD` set to `s3`) and the Worker settings are not there.
Without the Worker settings and without that choice, a run with renewal
secrets fails instead of falling back. In the Cloudflare
dashboard, R2, Manage API tokens: create a token with Object Read and
Write, applied to the `obpkg` bucket only, used by nothing else. Know what
it allows: it can overwrite or delete any object in the bucket, which
breaks downloads until the next publish, and it can put back an older
`repomd.xml` with a signature published with it, which clients accept
until that signature expires: 14 days for a signature from a schedule, up
to 90 days for one made without a schedule, and with no end for one made
before metadata expiry existed. dnf itself does not refuse an older
revision; the pins only stop the renewal scripts from renewing it. It
cannot make clients accept anything the release key did not sign.

Store its S3 credentials and the account's S3 endpoint
(`https://<account id>.r2.cloudflarestorage.com`); `gh` asks for each
value without echoing it:

```sh
gh secret set OB_R2_RENEW_ACCESS_KEY_ID --env obpkg-renew --repo basalt-os/basalt-os
gh secret set OB_R2_RENEW_SECRET_ACCESS_KEY --env obpkg-renew --repo basalt-os/basalt-os
gh secret set OB_R2_ENDPOINT --env obpkg-renew --repo basalt-os/basalt-os
```

Then choose it, and remove the Worker settings (a run with both fails);
each run then warns that it renews with the bucket token:

```sh
gh variable set OB_RENEW_UPLOAD --env obpkg-renew --repo basalt-os/basalt-os --body s3
gh variable delete OB_RENEW_WORKER_URL --env obpkg-renew --repo basalt-os/basalt-os
gh secret delete OB_RENEW_WORKER_TOKEN --env obpkg-renew --repo basalt-os/basalt-os
```

Back to the Worker: delete the variable `OB_RENEW_UPLOAD` and the three
token secrets (step 4), revoke the token in the dashboard, and set the
Worker's secret and variable again (step 2).

Run by hand, `metadata-renew.sh` follows the same rule: the Worker when
`OB_RENEW_WORKER_URL` is set, the S3 API only with `OB_RENEW_UPLOAD=s3`
and the `OB_R2_*` credentials, and it refuses the credentials without
that choice or next to the Worker.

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

From the top of the checkout (approve the key request once; `upload.sh`
uses the bucket credentials, as for every publish):

```sh
(
set -eu
test -f obpkg/metadata-pins || { echo "run this from the top directory of the basalt-os checkout" >&2; exit 1; }
scripts/release/renew-sign.sh --op /tmp/renew-out
scripts/release/upload.sh /tmp/renew-out
)
```

With `--key-file` instead of `--op`, the key and passphrase come from
0600 files on a tmpfs, as for `sign.sh`. The output ends with the date
until which the metadata is valid and the date until which the workflow
can renew it.

## 4. Commit, then run the workflow once

From the top of the checkout:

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
Its log says `bucket access: the renewal Worker at https://renew.obpkg.org`.

If a bucket token for the workflow was made before the Worker existed,
remove it now (the run fails while its secrets are next to the Worker's):
delete the three secrets, then the token itself in the Cloudflare
dashboard (R2, Manage API tokens), so no copy of it can be used:

```sh
gh secret delete OB_R2_RENEW_ACCESS_KEY_ID --env obpkg-renew --repo basalt-os/basalt-os
gh secret delete OB_R2_RENEW_SECRET_ACCESS_KEY --env obpkg-renew --repo basalt-os/basalt-os
gh secret delete OB_R2_ENDPOINT --env obpkg-renew --repo basalt-os/basalt-os
```

Delete the variable `OB_RENEW_UPLOAD` too, if it was set
(`gh variable delete OB_RENEW_UPLOAD --env obpkg-renew --repo basalt-os/basalt-os`).

A signature published by hand that lasts longer than the schedule's (a 90
day one, last section) is not replaced by a schedule entry that expires
earlier: neither the Worker nor the workflow shortens what clients
accept. The schedule takes over once its entries outlast it; to switch
sooner, sign again with the renewal key (step 3: `renew-sign.sh` and
`upload.sh`, your own path with the bucket credentials, which writes the
new signature directly).

When the run fails with a refusal from the Worker:

- "the stored signature of this repomd.xml never expires": a signature
  made before metadata expiry existed is published. The Worker never
  replaces it (that would be a shorter validity), also after its subkey
  expired. Sign again with step 3 (`renew-sign.sh`, then `upload.sh`):
  your own upload replaces it, and the workflow renews from then on.
- "signature less than a day old": the run was started with
  `OB_RENEW_DELAY_HOURS` under 24, which `metadata-renew.sh` refuses in
  Worker mode; the Worker takes an entry a day after its creation time
  while a good signature of the same `repomd.xml` is stored. The next
  daily run publishes it.
- "repomd.xml changed during the request" or "the stored signature
  changed during the request": a publish ran at the same time. Commit
  `obpkg/metadata-pins` from that publish; the next run renews it.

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
- A new bearer secret for the renewal Worker: the rotation in step 2.
- A change of the release key's packages signing subkey (the current
  subkeys expire on 2028-10-03), see below.

## The Worker's embedded key, when the signing subkey changes

The Worker accepts signatures only from the subkeys listed in
`obpkg/renew-worker/src/release-key.js`, next to a copy of
`packages/basalt-release/RPM-GPG-KEY-basalt`. The lint fails when the two
differ, so a new key file in a basalt-release update also needs this
step. When the key ceremony adds a new packages signing subkey (or
extends the current one), and before the first publish signed with it:

From the top of the checkout:

```sh
(
set -eu
obpkg/renew-worker/embed-key.sh 302461D26520E077D07FFCA9AA27C62C36CCFC4B <new subkey fingerprint>
git add obpkg/renew-worker/src/release-key.js packages/basalt-release/RPM-GPG-KEY-basalt
git commit -m "renew-worker: accept the new packages signing subkey"
cd obpkg/renew-worker
npm test
npm run deploy
)
```

With both fingerprints the Worker accepts the schedules of either subkey
while the change is under way. When nothing signed by the old subkey is
published any more (its last schedule ended, or it expired), list only the
new one and deploy again:

```sh
(
set -eu
obpkg/renew-worker/embed-key.sh <new subkey fingerprint>
cd obpkg/renew-worker
npm run deploy
)
```

The scripts' default `OB_SIGNING_SUBKEY` changes in the same change of
subkey. A subkey that expired is refused by the Worker, as by clients.

## Renewing every repository for 90 days, without the workflow

One approval of the release key renews every pinned repository for 90
days, with no renewal key and no workflow secrets. It needs the scripts of
this document's version (`renew-sign.sh`, `signing-key.sh`, `pins.sh`
and `upload.sh`, which uploads a renewal tree) and `obpkg/metadata-pins`
matching what is published; a checkout of the branch that carries them is
enough, before it is merged.

From the top of the checkout (approve the key request once):

```sh
(
set -eu
test -f obpkg/metadata-pins || { echo "run this from the top directory of the basalt-os checkout" >&2; exit 1; }
OB_SCHEDULE_DAYS=0 OB_METADATA_VALID_DAYS=90 scripts/release/renew-sign.sh --op /tmp/renew90-out
scripts/release/upload.sh /tmp/renew90-out
scripts/release/metadata-expiry.sh --min-days 10
)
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
