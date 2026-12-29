// One-time probe of the R2 conditions the renewal Worker relies on, run by
// the owner against a scratch bucket (wrangler.probe.toml, binding PROBE,
// never the obpkg bucket) with npx wrangler dev --remote, and by
// test/workerd.test.js locally (docs/metadata-renewal-setup.md, step 2).
// It writes one scratch object under renew-probe/ and removes it again.
export default {
  async fetch(request, env) {
    if (request.method !== "GET" || new URL(request.url).pathname !== "/") {
      return new Response("not found\n", { status: 404 });
    }
    const key = `renew-probe/${crypto.randomUUID()}`;
    const r = {};
    try {
      const first = await env.PROBE.put(key, "first", { onlyIf: { etagDoesNotMatch: "*" } });
      r.createdWhenMissing = !!first;
      r.refusedWhenPresent = (await env.PROBE.put(key, "second", { onlyIf: { etagDoesNotMatch: "*" } })) === null;
      r.refusedOnOtherEtag = (await env.PROBE.put(key, "third", { onlyIf: { etagMatches: "00000000000000000000000000000000" } })) === null;
      const now = await env.PROBE.head(key);
      r.writtenOnSameEtag = !!now && !!(await env.PROBE.put(key, "first", { onlyIf: { etagMatches: now.etag } }));
    } finally {
      await env.PROBE.delete(key);
      r.removed = (await env.PROBE.head(key)) === null;
    }
    r.ok = Object.values(r).every((v) => v === true);
    return new Response(JSON.stringify(r) + "\n", { status: r.ok ? 200 : 500, headers: { "content-type": "application/json" } });
  },
};
