// The bundled Worker in workerd (Miniflare), with a local R2 bucket:
// OpenPGP.js runs in the Workers runtime, the R2 binding gets the right
// metadata, the rate limiting binding answers, and the real entry (with the
// embedded release key) refuses a throwaway key's signature. Offline once
// the dev dependencies are installed (npm ci).
//
//   npm run test:workerd
import assert from "node:assert/strict";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { after, before, describe, it } from "node:test";
import { fileURLToPath } from "node:url";
import { build } from "esbuild";
import { convertV4MiniflareOptions, Miniflare } from "miniflare";
import { makeKey, signWith } from "./helpers.js";

const here = fileURLToPath(new URL(".", import.meta.url));
const src = resolve(here, "../src");
const SECRET = "workerd-test-bearer-0123456789abcdef0123456789";
const DIR = "basalt/44/x86_64/repodata";
const ASC = `${DIR}/repomd.xml.asc`;
const REPOMD = "<repomd><revision>1830000000</revision></repomd>\n";
const DAY = 86400;
const now = () => Math.floor(Date.now() / 1000);
let tmp;

// Bundles an entry the way wrangler does (Workers conditions, ESM).
async function bundle(entry) {
  const r = await build({
    entryPoints: [entry],
    bundle: true,
    format: "esm",
    platform: "neutral",
    target: "es2022",
    conditions: ["workerd", "worker", "browser"],
    mainFields: ["browser", "module", "main"],
    write: false,
    logLevel: "silent",
  });
  return r.outputFiles[0].text;
}

async function worker(script, extra = {}) {
  // Miniflare 5 takes the v4 option shape through its converter.
  const mf = new Miniflare(
    convertV4MiniflareOptions({
      modules: true,
      script,
      compatibilityDate: "2026-12-01",
      r2Buckets: ["BUCKET"],
      bindings: { RENEW_BEARER: SECRET },
      ...extra,
    }),
  );
  await mf.ready;
  return { mf, bucket: await mf.getR2Bucket("BUCKET") };
}
const put = (mf, path, body, auth = SECRET) =>
  mf.dispatchFetch(`https://renew.example.invalid/${path}`, {
    method: "PUT",
    body,
    headers: { authorization: `Bearer ${auth}`, "content-type": "application/pgp-signature", "content-length": String(Buffer.byteLength(body)) },
  });

before(() => {
  tmp = mkdtempSync(join(tmpdir(), "renew-worker-"));
});
after(() => rmSync(tmp, { recursive: true, force: true }));

describe("workerd: throwaway key compiled in", () => {
  let key, mf, bucket, script;
  before(async () => {
    key = await makeKey({ date: new Date((now() - 10 * DAY) * 1000) });
    writeFileSync(join(tmp, "key.js"), `export const RELEASE_PUBLIC_KEY = ${JSON.stringify(key.armoredPublic)};\nexport const METADATA_SUBKEYS = ${JSON.stringify([key.subFpr])};\n`);
    writeFileSync(
      join(tmp, "entry.js"),
      `import { createHandler } from ${JSON.stringify(join(src, "handler.js"))};\n` +
        `import { RELEASE_PUBLIC_KEY, METADATA_SUBKEYS } from "./key.js";\n` +
        `const h = createHandler({ publicKey: RELEASE_PUBLIC_KEY, subkeys: METADATA_SUBKEYS });\n` +
        `export default { fetch: (r, env) => h(r, env) };\n`,
    );
    script = await bundle(join(tmp, "entry.js"));
    ({ mf, bucket } = await worker(script));
    await bucket.put(`${DIR}/repomd.xml`, REPOMD);
    await bucket.put("index.html", "install page");
  });
  after(() => mf?.dispose());

  it("accepts a valid signature and writes it with the upload metadata", async () => {
    const sig = await signWith(key, 0, new TextEncoder().encode(REPOMD), { created: now() - DAY });
    const res = await put(mf, ASC, sig);
    assert.equal(res.status, 200, await res.clone().text());
    const o = await bucket.get(ASC);
    assert.equal(await o.text(), sig);
    assert.equal(o.httpMetadata.contentType, "application/pgp-signature");
    assert.equal(o.httpMetadata.cacheControl, "public, max-age=60");
    assert.equal(o.customMetadata.sha256, (await res.json()).sha256);
  });

  it("refuses an older one, one less than a day old, another subkey, other bytes", async () => {
    const data = new TextEncoder().encode(REPOMD);
    for (const [sig, status] of [
      [await signWith(key, 0, data, { created: now() - 3 * DAY }), 409],
      [await signWith(key, 0, data, { created: now() - 3600 }), 409],
      [await signWith(key, 1, data, { created: now() - 60 }), 422],
      [await signWith(key, 0, new TextEncoder().encode("other"), { created: now() - 60 }), 422],
    ]) {
      const res = await put(mf, ASC, sig);
      assert.equal(res.status, status, await res.text());
    }
  });

  it("refuses data after the signature, and stores the signature armored again", async () => {
    // Another repository, with no signature stored yet (create only).
    const dir2 = "basalt-testing/44/x86_64/repodata";
    await bucket.put(`${dir2}/repomd.xml`, REPOMD);
    const data = new TextEncoder().encode(REPOMD);
    const sig = await signWith(key, 0, data, { created: now() - DAY / 2 });
    let res = await put(mf, `${dir2}/repomd.xml.asc`, sig + "trailing data\n");
    assert.equal(res.status, 422, await res.text());
    // CRLF line ends and a trailing blank line: accepted, stored canonical.
    res = await put(mf, `${dir2}/repomd.xml.asc`, sig.replace(/\n/g, "\r\n") + "\r\n");
    const body = await res.json();
    assert.equal(res.status, 200, JSON.stringify(body));
    const o = await bucket.get(`${dir2}/repomd.xml.asc`);
    assert.equal(await o.text(), sig);
    assert.equal(o.customMetadata.sha256, body.sha256);
  });

  it("serves the reads with Last-Modified and refuses others", async () => {
    const res = await mf.dispatchFetch(`https://renew.example.invalid/${DIR}/repomd.xml`, { headers: { authorization: `Bearer ${SECRET}` } });
    assert.equal(res.status, 200);
    assert.ok(res.headers.get("last-modified"));
    assert.equal(await res.text(), REPOMD);
    const other = await mf.dispatchFetch("https://renew.example.invalid/index.html", { headers: { authorization: `Bearer ${SECRET}` } });
    assert.equal(other.status, 404);
    await other.text();
    const del = await mf.dispatchFetch(`https://renew.example.invalid/${ASC}`, { method: "DELETE", headers: { authorization: `Bearer ${SECRET}` } });
    assert.equal(del.status, 405);
    await del.text();
    assert.equal(await (await bucket.get("index.html")).text(), "install page");
  });

  it("the rate limiting binding answers 429 past its limit", async () => {
    const limited = await worker(script, { ratelimits: { RENEW_LIMITER: { namespace_id: "1", simple: { limit: 2, period: 60 } } } });
    try {
      const codes = [];
      for (let i = 0; i < 4; i++) {
        const r = await limited.mf.dispatchFetch(`https://renew.example.invalid/${DIR}/repomd.xml`, { headers: { authorization: "Bearer wrong" } });
        codes.push(r.status);
        await r.text();
      }
      assert.deepEqual(codes.slice(0, 2), [401, 401]);
      assert.ok(codes.slice(2).includes(429), String(codes));
    } finally {
      await limited.mf.dispose();
    }
  });
});

describe("workerd: an RSA 4096 key, the release key's algorithm", () => {
  it("accepts its subkey's signature, refuses its other subkey's", async () => {
    const key = await makeKey({ type: "rsa", date: new Date((now() - 10 * DAY) * 1000) });
    writeFileSync(join(tmp, "rsa-key.js"), `export const RELEASE_PUBLIC_KEY = ${JSON.stringify(key.armoredPublic)};\nexport const METADATA_SUBKEYS = ${JSON.stringify([key.subFpr])};\n`);
    writeFileSync(
      join(tmp, "rsa-entry.js"),
      `import { createHandler } from ${JSON.stringify(join(src, "handler.js"))};\n` +
        `import { RELEASE_PUBLIC_KEY, METADATA_SUBKEYS } from "./rsa-key.js";\n` +
        `const h = createHandler({ publicKey: RELEASE_PUBLIC_KEY, subkeys: METADATA_SUBKEYS });\n` +
        `export default { fetch: (r, env) => h(r, env) };\n`,
    );
    const { mf, bucket } = await worker(await bundle(join(tmp, "rsa-entry.js")));
    try {
      await bucket.put(`${DIR}/repomd.xml`, REPOMD);
      const data = new TextEncoder().encode(REPOMD);
      let res = await put(mf, ASC, await signWith(key, 1, data, { created: now() - DAY }));
      assert.equal(res.status, 422, await res.text());
      res = await put(mf, ASC, await signWith(key, 0, data, { created: now() - DAY }));
      assert.equal(res.status, 200, await res.text());
    } finally {
      await mf.dispose();
    }
  });
});

describe("workerd: the R2 conditions the Worker relies on (probe/entry.js)", () => {
  it("create only when missing, refused when present or on another etag", async () => {
    const script = await bundle(resolve(here, "../probe/entry.js"));
    const mf = new Miniflare(convertV4MiniflareOptions({ modules: true, script, compatibilityDate: "2026-12-01", r2Buckets: ["PROBE"] }));
    try {
      await mf.ready;
      const res = await mf.dispatchFetch("https://probe.example.invalid/");
      const body = await res.json();
      assert.equal(res.status, 200, JSON.stringify(body));
      assert.deepEqual(body, { createdWhenMissing: true, refusedWhenPresent: true, refusedOnOtherEtag: true, writtenOnSameEtag: true, removed: true, ok: true, empty: true });
      // A leftover object (an interrupted earlier run, or an older probe's
      // random name) is removed, and a rerun gives the same answer.
      const bucket = await mf.getR2Bucket("PROBE");
      await bucket.put("renew-probe/probe", "left");
      await bucket.put("renew-probe/0b6f3c1e-left-by-an-older-probe", "left");
      const again = await mf.dispatchFetch("https://probe.example.invalid/");
      assert.deepEqual(await again.json(), body);
      assert.equal((await bucket.list()).objects.length, 0);
      // Other paths never touch the bucket.
      const favicon = await mf.dispatchFetch("https://probe.example.invalid/favicon.ico");
      assert.equal(favicon.status, 404);
      await favicon.text();
      assert.equal((await bucket.list()).objects.length, 0);
    } finally {
      await mf.dispose();
    }
  });
});

describe("workerd: the real entry with the embedded release key", () => {
  it("boots, refuses bad auth and a throwaway key's signature", async () => {
    const script = await bundle(join(src, "index.js"));
    const { mf, bucket } = await worker(script);
    try {
      await bucket.put(`${DIR}/repomd.xml`, REPOMD);
      const key = await makeKey({ date: new Date((now() - 10 * DAY) * 1000) });
      const sig = await signWith(key, 0, new TextEncoder().encode(REPOMD), { created: now() - DAY });
      let res = await put(mf, ASC, sig, "wrong-secret");
      assert.equal(res.status, 401);
      await res.text();
      res = await put(mf, ASC, sig);
      assert.equal(res.status, 422);
      assert.match(await res.text(), /metadata signing subkey/);
      assert.equal(await bucket.get(ASC), null);
    } finally {
      await mf.dispose();
    }
  });
});
