// One-time probe of the R2 conditions the renewal Worker relies on, run by
// the owner against a scratch bucket (wrangler.probe.toml, binding PROBE,
// never the obpkg bucket) with npx wrangler dev --remote, and by
// test/workerd.test.js locally (docs/metadata-renewal-setup.md, step 2).
//
// It leaves nothing behind:
// - one fixed key, so a rerun writes the same object again and a single
//   delete removes it;
// - every object under renew-probe/ (also one left by an earlier run, or by
//   an older probe that used random names) is removed before and after;
// - the work runs under ctx.waitUntil, so the cleanup still finishes when
//   the client goes away mid-request (a disconnect cancels the request's
//   pending work otherwise);
// - any path other than / (a browser's /favicon.ico, for example) and any
//   method other than GET is answered 404 without touching the bucket.
// "empty" says whether the scratch bucket holds no object at all once the
// probe is done, so it can be deleted. Incomplete multipart uploads do not
// show in a listing; the probe never starts one.
const PREFIX = "renew-probe/";
const KEY = `${PREFIX}probe`;

// Delete every object under PREFIX, page by page.
async function clear(bucket) {
  let cursor;
  do {
    const page = await bucket.list({ prefix: PREFIX, cursor });
    const keys = page.objects.map((o) => o.key);
    if (keys.length > 0) await bucket.delete(keys);
    cursor = page.truncated ? page.cursor : undefined;
  } while (cursor);
}

async function probe(bucket) {
  const r = {};
  try {
    await clear(bucket);
    const first = await bucket.put(KEY, "first", { onlyIf: { etagDoesNotMatch: "*" } });
    r.createdWhenMissing = !!first;
    r.refusedWhenPresent = (await bucket.put(KEY, "second", { onlyIf: { etagDoesNotMatch: "*" } })) === null;
    r.refusedOnOtherEtag = (await bucket.put(KEY, "third", { onlyIf: { etagMatches: "00000000000000000000000000000000" } })) === null;
    const now = await bucket.head(KEY);
    r.writtenOnSameEtag = !!now && !!(await bucket.put(KEY, "first", { onlyIf: { etagMatches: now.etag } }));
  } finally {
    await clear(bucket);
  }
  r.removed = (await bucket.head(KEY)) === null;
  r.ok = Object.values(r).every((v) => v === true);
  // Reported apart from ok: an object outside renew-probe/ is not the
  // probe's, but it keeps the scratch bucket from being deleted.
  r.empty = (await bucket.list({ limit: 1 })).objects.length === 0;
  return r;
}

export default {
  fetch(request, env, ctx) {
    if (request.method !== "GET" || new URL(request.url).pathname !== "/") {
      return new Response("not found\n", { status: 404 });
    }
    const run = probe(env.PROBE);
    // Keeps the probe and its cleanup running if the client disconnects.
    ctx.waitUntil(run.catch(() => {}));
    return run.then(
      (r) => new Response(JSON.stringify(r) + "\n", { status: r.ok ? 200 : 500, headers: { "content-type": "application/json" } }),
      (err) => new Response(JSON.stringify({ ok: false, error: String(err) }) + "\n", { status: 500, headers: { "content-type": "application/json" } }),
    );
  },
};
