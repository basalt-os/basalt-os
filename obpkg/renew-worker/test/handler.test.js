// Offline tests of the renewal Worker's handler (node --test), with
// throwaway keys and an in-memory bucket. test/workerd.test.js runs the
// bundled Worker in workerd as well.
import assert from "node:assert/strict";
import { before, describe, it } from "node:test";
import { createHash } from "node:crypto";
import { readSignature } from "openpgp";
import { createHandler, MAX_SIGNATURE_BYTES } from "../src/handler.js";
import { sameBytes, splitPackets } from "../src/verify.js";
import { doubleSignature, fakeBucket, makeKey, oldFormat, signWith, withMarker } from "./helpers.js";

const NOW = 1_830_000_000;
const DAY = 86400;
const SECRET = "test-bearer-secret-0123456789abcdef0123456789";
const DIR = "basalt-tools/44/x86_64/repodata";
const ASC = `${DIR}/repomd.xml.asc`;
const REPOMD = "<?xml version='1.0'?><repomd><revision>1829000000</revision></repomd>\n";
const OTHERS = {
  [`${DIR}/repomd.xml`]: REPOMD,
  [`${DIR}/primary.xml.zst`]: "primary",
  [`${DIR}/repomd.xml.schedule`]: "schedule",
  "basalt-tools/44/x86_64/Packages/c/conductor-0.3.0-1.x86_64.rpm": "rpm",
  "keys/openbasalt-release-key.asc": "published key",
  "index.html": "install page",
  "basalt/44/x86_64/repodata/repomd.xml": "<repomd>basalt</repomd>\n",
};

// Keys with an expiring subkey are made at the real time (OpenPGP.js reads
// the primary key's expiration at the real time).
const REAL = Math.floor(Date.now() / 1000);
let key, otherKey, shortSubKey;
before(async () => {
  key = await makeKey();
  otherKey = await makeKey({ name: "unknown (THROWAWAY)" });
  // Its signing subkey expires 10 days after it was made.
  shortSubKey = await makeKey({ name: "short subkey (THROWAWAY)", date: new Date((REAL - DAY) * 1000), subkeyExpiry: 10 * DAY });
});

function setup({ initial = OTHERS, secret = SECRET, limiter, now = NOW, k = key, hooks } = {}) {
  const fb = fakeBucket(initial, hooks);
  const handle = createHandler({ publicKey: k.armoredPublic, subkeys: [k.subFpr], now: () => now });
  const env = { BUCKET: fb.bucket, RENEW_BEARER: secret, ...(limiter ? { RENEW_LIMITER: limiter } : {}) };
  return { ...fb, env, handle };
}

function put(path, body, { auth = `Bearer ${SECRET}`, length, headers = {} } = {}) {
  const bytes = typeof body === "string" ? new TextEncoder().encode(body) : body;
  const h = { "content-type": "application/pgp-signature", ...headers };
  if (auth !== null) h.authorization = auth;
  if (length !== null) h["content-length"] = String(length ?? bytes.byteLength);
  return new Request(`https://renew.example.invalid/${path}`, { method: "PUT", body: bytes, headers: h });
}
const get = (path, auth = `Bearer ${SECRET}`) =>
  new Request(`https://renew.example.invalid/${path}`, { headers: auth ? { authorization: auth } : {} });
const openpgpRead = (armoredSignature) => readSignature({ armoredSignature });
const sign = (which, data, created, lifetime, k = key) => signWith(k, which, new TextEncoder().encode(data), { created, lifetime });

async function expectStatus(res, status, pattern) {
  const body = await res.text();
  assert.equal(res.status, status, body);
  if (pattern) assert.match(body, pattern);
  return body;
}
// Nothing but repomd.xml.asc objects ever changes.
function assertOnlyAscWritten(s) {
  for (const c of s.calls.filter((c) => c.startsWith("put "))) assert.match(c, /^put [^ ]+\/repodata\/repomd\.xml\.asc$/);
  for (const [k, v] of Object.entries(OTHERS)) assert.equal(new TextDecoder().decode(s.store.get(k).bytes), v, k);
}

describe("accepted", () => {
  it("a valid signature by the accepted subkey over the stored repomd.xml", async () => {
    const s = setup();
    const sig = await sign(0, REPOMD, NOW - DAY);
    const res = await s.handle(put(ASC, sig), s.env);
    const body = JSON.parse(await expectStatus(res, 200));
    assert.equal(body.key, ASC);
    assert.equal(body.created, NOW - DAY);
    assert.equal(body.expires, NOW - DAY + 14 * DAY);
    const o = s.store.get(ASC);
    assert.equal(new TextDecoder().decode(o.bytes), sig);
    assert.deepEqual(o.httpMetadata, { contentType: "application/pgp-signature", cacheControl: "public, max-age=60" });
    assert.match(o.customMetadata.sha256, /^[0-9a-f]{64}$/);
    assert.equal(o.customMetadata.sha256, body.sha256);
    assertOnlyAscWritten(s);
  });

  it("a signature created within the clock skew (4 minutes ahead)", async () => {
    const s = setup();
    await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW + 240)), s.env), 200);
  });

  it("a signature with an old format packet header (as gpg writes it), stored with a new one", async () => {
    const s = setup();
    const sig = await sign(0, REPOMD, NOW - DAY);
    const old = await oldFormat(sig);
    assert.notEqual(old, sig);
    await expectStatus(await s.handle(put(ASC, old), s.env), 200);
    assert.equal(new TextDecoder().decode(s.store.get(ASC).bytes), (await openpgpRead(sig)).armor());
  });

  it("weekly schedule entries as the daily run publishes them, 25 hours after their creation", async () => {
    // Entries every 7 days, each valid 14; the run publishes entry k once it
    // is a day old, replacing entry k-1.
    const T0 = NOW - 30 * DAY;
    let stored = await sign(0, REPOMD, T0);
    for (let k = 1; k <= 4; k++) {
      const at = T0 + 7 * k * DAY + 25 * 3600;
      const s = setup({ initial: { ...OTHERS, [ASC]: stored }, now: at });
      const entry = await sign(0, REPOMD, T0 + 7 * k * DAY);
      await expectStatus(await s.handle(put(ASC, entry), s.env), 200);
      stored = entry;
    }
  });

  it("a wrong armor checksum is ignored; the stored form has a correct one", async () => {
    const s = setup();
    const sig = await sign(0, REPOMD, NOW - DAY);
    const lines = sig.split("\n");
    const crc = lines.findIndex((l) => /^=[A-Za-z0-9+/]{4}$/.test(l));
    assert.ok(crc > 0, "the test signature has a checksum line");
    lines[crc] = lines[crc] === "=AAAA" ? "=BBBB" : "=AAAA";
    await expectStatus(await s.handle(put(ASC, lines.join("\n")), s.env), 200);
    assert.equal(new TextDecoder().decode(s.store.get(ASC).bytes), sig);
  });

  it("a first signature, with none stored: valid now within the skew", async () => {
    const s = setup();
    await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW - 60)), s.env), 200);
  });

  it("the repair after a publish: entry 000 of the new repomd.xml, a minute old", async () => {
    const s = setup({ initial: { ...OTHERS, [ASC]: await sign(0, "<repomd>older</repomd>\n", NOW - 8 * DAY) } });
    await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW - 60)), s.env), 200);
  });

  it("the handover from a 90 day signature to the schedule, once an entry outlasts it", async () => {
    // 90 day signature made 80 days ago (ends in 10 days); an entry a day
    // old that ends in 13 days replaces it.
    const s = setup({ initial: { ...OTHERS, [ASC]: await sign(0, REPOMD, NOW - 80 * DAY, 90 * DAY) } });
    await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW - 25 * 3600)), s.env), 200);
  });

  it("missing signature: written only if still missing (create only)", async () => {
    const s = setup();
    await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW - DAY)), s.env), 200);
    assert.ok(s.store.has(ASC));
  });

  it("stores the verified signature armored again, and reports its checksum", async () => {
    const s = setup();
    const sig = await sign(0, REPOMD, NOW - DAY);
    const body = JSON.parse(await expectStatus(await s.handle(put(ASC, sig.replace(/\n/g, "\r\n") + "\n\n"), s.env), 200));
    const stored = new TextDecoder().decode(s.store.get(ASC).bytes);
    assert.equal(stored, (await openpgpRead(sig)).armor());
    assert.equal(body.sha256, createHash("sha256").update(stored).digest("hex"));
    assert.equal(s.store.get(ASC).customMetadata.sha256, body.sha256);
  });

  it("a newer signature over the same repomd.xml replaces an older one", async () => {
    const s = setup({ initial: { ...OTHERS, [ASC]: await sign(0, REPOMD, NOW - 8 * DAY) } });
    await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW - DAY)), s.env), 200);
  });

  it("a stored signature over another repomd.xml sets no lower bound (the publish repair)", async () => {
    const s = setup({ initial: { ...OTHERS, [ASC]: await sign(0, "<repomd>older</repomd>\n", NOW) } });
    await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW - 2 * DAY)), s.env), 200);
  });

  it("a stored signature by another key, or created in the future, sets no lower bound", async () => {
    for (const stored of [await sign(0, REPOMD, NOW, undefined, otherKey), await sign(0, REPOMD, NOW + 5 * DAY)]) {
      const s = setup({ initial: { ...OTHERS, [ASC]: stored } });
      await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW - 3600)), s.env), 200);
    }
  });

  it("a stored expired signature of the same repomd.xml is replaced by a newer one", async () => {
    const s = setup({ initial: { ...OTHERS, [ASC]: await sign(0, REPOMD, NOW - 20 * DAY) } });
    await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW - DAY)), s.env), 200);
  });

  it("GET of repomd.xml, its signature and its schedule, with Last-Modified", async () => {
    const s = setup();
    for (const name of ["repomd.xml", "repomd.xml.schedule"]) {
      const res = await s.handle(get(`${DIR}/${name}`), s.env);
      assert.equal(res.status, 200);
      assert.ok(res.headers.get("last-modified"));
      assert.equal(await res.text(), OTHERS[`${DIR}/${name}`]);
    }
    await expectStatus(await s.handle(get(ASC), s.env), 404, /no such object/);
    assert.ok(!s.calls.some((c) => c.startsWith("put ")));
  });
});

describe("refused signatures", () => {
  const cases = [
    ["another key", () => sign(0, REPOMD, NOW - DAY, undefined, otherKey), 422, /metadata signing subkey/],
    ["another signing subkey of the release key", () => sign(1, REPOMD, NOW - DAY), 422, /metadata signing subkey/],
    ["the primary key", () => sign("primary", REPOMD, NOW - DAY), 422, /metadata signing subkey/],
    ["a signature over other bytes", () => sign(0, REPOMD + " ", NOW - DAY), 422, /does not verify/],
    ["an expired signature", () => sign(0, REPOMD, NOW - 15 * DAY), 422, /expired/],
    ["a signature expiring within the hour", () => sign(0, REPOMD, NOW - 14 * DAY + 1800), 422, /expired or about to expire/],
    ["a signature not valid yet", () => sign(0, REPOMD, NOW + 2 * 3600), 422, /not valid yet/],
    ["a signature created more than 5 minutes ahead", () => sign(0, REPOMD, NOW + 600), 422, /not valid yet/],
    ["a text document signature", () => signWith(key, 0, new TextEncoder().encode(REPOMD), { created: NOW - DAY, type: "text" }), 422, /binary document/],
    ["an issuer fingerprint that does not match the issuer key ID", () => signWith(key, 0, new TextEncoder().encode(REPOMD), { created: NOW - DAY, fakeFingerprint: true }), 422, /metadata signing subkey/],
    ["a second armored signature after the first", async () => (await sign(0, REPOMD, NOW - DAY)) + (await sign(0, REPOMD, NOW - 2 * DAY)), 422, /exactly one armored signature/],
    ["data after the armored signature", async () => (await sign(0, REPOMD, NOW - DAY)) + "trailing data\n", 422, /exactly one armored signature/],
    ["an armor header", async () => (await sign(0, REPOMD, NOW - DAY)).replace("-----BEGIN PGP SIGNATURE-----\n", "-----BEGIN PGP SIGNATURE-----\nComment: hello\n"), 422, /exactly one armored signature/],
    ["a marker packet before the signature", async () => withMarker(await sign(0, REPOMD, NOW - DAY)), 422, /exactly one signature/],
    ["a signature without expiration", () => sign(0, REPOMD, NOW - DAY, 0), 422, /without an expiration/],
    ["a signature valid for more than 91 days", () => sign(0, REPOMD, NOW - DAY, 120 * DAY), 422, /longer than 91 days/],
    ["two signatures in one body", () => doubleSignature(key, new TextEncoder().encode(REPOMD), NOW - DAY), 422, /exactly one/],
    ["a body that is not a signature", async () => "hello", 400, /not an armored/],
    ["a damaged armored signature", async () => "-----BEGIN PGP SIGNATURE-----\n\nAAAA\n-----END PGP SIGNATURE-----\n", 422, /not a readable/],
  ];
  for (const [name, make, status, re] of cases) {
    it(name, async () => {
      const s = setup();
      await expectStatus(await s.handle(put(ASC, await make()), s.env), status, re);
      assert.ok(!s.store.has(ASC));
      assertOnlyAscWritten(s);
    });
  }

  it("a signature by a subkey that has expired since", async () => {
    // Made while the subkey was valid, checked 20 days later.
    const s = setup({ k: shortSubKey, now: REAL + 20 * DAY });
    const sig = await sign(0, REPOMD, REAL + 5 * DAY, 30 * DAY, shortSubKey);
    await expectStatus(await s.handle(put(ASC, sig), s.env), 422, /subkey is expired or revoked/);
  });

  it("a signature that outlives its subkey", async () => {
    const s = setup({ k: shortSubKey, now: REAL });
    const sig = await sign(0, REPOMD, REAL - 3600, 14 * DAY, shortSubKey);
    await expectStatus(await s.handle(put(ASC, sig), s.env), 422, /longer than the metadata signing subkey/);
    // Within the subkey's life: accepted.
    const ok = await sign(0, REPOMD, REAL - 3600, 7 * DAY, shortSubKey);
    await expectStatus(await s.handle(put(ASC, ok), s.env), 200);
  });

  it("an older or equal signature than the stored one of the same repomd.xml", async () => {
    const stored = await sign(0, REPOMD, NOW - DAY);
    for (const created of [NOW - 8 * DAY, NOW - DAY]) {
      const s = setup({ initial: { ...OTHERS, [ASC]: stored } });
      await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, created)), s.env), 409, /not newer/);
      assert.equal(new TextDecoder().decode(s.store.get(ASC).bytes), stored);
    }
  });

  it("a stored signature of the same repomd.xml that lasts longer (a 90 day one)", async () => {
    const stored = await sign(0, REPOMD, NOW - 10 * DAY, 90 * DAY);
    const s = setup({ initial: { ...OTHERS, [ASC]: stored } });
    await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW - DAY)), s.env), 409, /expires before the stored signature/);
    assert.equal(new TextDecoder().decode(s.store.get(ASC).bytes), stored);
  });

  it("a stored signature of the same repomd.xml without expiration", async () => {
    const stored = await sign(0, REPOMD, NOW - 10 * DAY, 0);
    const s = setup({ initial: { ...OTHERS, [ASC]: stored } });
    await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW - DAY)), s.env), 409, /never expires; only the owner's upload path/);
  });

  it("an entry less than a day old while a good signature of the same repomd.xml is stored", async () => {
    // Published early, it would be refused by clients whose clock runs late,
    // and the monotonic rule would keep the run from putting the older one back.
    for (const created of [NOW - 23 * 3600, NOW - 60, NOW + 240]) {
      const stored = await sign(0, REPOMD, NOW - 8 * DAY);
      const s = setup({ initial: { ...OTHERS, [ASC]: stored } });
      await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, created)), s.env), 409, /less than a day old/);
      assert.equal(new TextDecoder().decode(s.store.get(ASC).bytes), stored);
    }
    // The same while the stored one has expired (runs were missed).
    const s = setup({ initial: { ...OTHERS, [ASC]: await sign(0, REPOMD, NOW - 20 * DAY) } });
    await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW - 3600)), s.env), 409, /less than a day old/);
  });

  it("a signature created while none was stored, between the read and the write", async () => {
    const other = await sign(0, REPOMD, NOW - 2 * DAY);
    const s = setup({ hooks: { afterGet: (k, seed) => k === ASC && seed(ASC, other) } });
    await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW - DAY)), s.env), 409, /changed during the request/);
    assert.equal(new TextDecoder().decode(s.store.get(ASC).bytes), other);
  });

  it("a stored signature with two packets, or over the size limit, sets no bound", async () => {
    // Only a write outside the Worker can leave one; the Worker replaces it.
    for (const stored of [await doubleSignature(key, new TextEncoder().encode(REPOMD), NOW - 2 * 3600), "x".repeat(MAX_SIGNATURE_BYTES + 1)]) {
      const s = setup({ initial: { ...OTHERS, [ASC]: stored } });
      await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW - 3600)), s.env), 200);
    }
  });

  it("a publish that writes a new repomd.xml and its signature during the request", async () => {
    // A replayed public signature of the old index A, while a publish
    // writes index B and then B's signature between the Worker's reads.
    const B = "<repomd><revision>1829900000</revision></repomd>\n";
    const sigA = await sign(0, REPOMD, NOW - DAY);
    const sigB = await sign(0, B, NOW - 3600);
    let done = false;
    const s = setup({
      initial: { ...OTHERS, [ASC]: await sign(0, REPOMD, NOW - 8 * DAY) },
      hooks: {
        afterGet: (k, seed) => {
          if (k === `${DIR}/repomd.xml` && !done) {
            done = true;
            seed(`${DIR}/repomd.xml`, B);
            seed(ASC, sigB);
          }
        },
      },
    });
    await expectStatus(await s.handle(put(ASC, sigA), s.env), 409, /repomd.xml changed during the request/);
    assert.equal(new TextDecoder().decode(s.store.get(`${DIR}/repomd.xml`).bytes), B);
    assert.equal(new TextDecoder().decode(s.store.get(ASC).bytes), sigB);
  });

  it("a publish that writes only a new repomd.xml during the request", async () => {
    const B = "<repomd><revision>1829900000</revision></repomd>\n";
    const s = setup({
      hooks: { afterGet: (k, seed) => k === ASC && seed(`${DIR}/repomd.xml`, B) },
    });
    await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW - DAY)), s.env), 409, /repomd.xml changed during the request/);
    assert.ok(!s.store.has(ASC));
  });

  it("no repomd.xml stored for that repository", async () => {
    const s = setup();
    await expectStatus(await s.handle(put("basalt-testing/44/x86_64/repodata/repomd.xml.asc", await sign(0, REPOMD, NOW - DAY)), s.env), 409, /no repomd.xml/);
  });

  it("a signature of another repository's repomd.xml", async () => {
    const s = setup();
    const sig = await sign(0, "<repomd>basalt</repomd>\n", NOW - DAY);
    await expectStatus(await s.handle(put(ASC, sig), s.env), 422, /does not verify/);
  });

  it("the stored signature changed during the request", async () => {
    const s = setup({ initial: { ...OTHERS, [ASC]: await sign(0, REPOMD, NOW - 8 * DAY) } });
    const realPut = s.bucket.put;
    const sig = await sign(0, REPOMD, NOW - DAY);
    s.env.BUCKET = {
      get: (k) => s.bucket.get(k),
      head: (k) => s.bucket.head(k),
      put: async (k, v, o) => {
        s.seed(ASC, "changed by someone else");
        return realPut(k, v, o);
      },
    };
    await expectStatus(await s.handle(put(ASC, sig), s.env), 409, /changed during the request/);
  });
});

describe("refused requests", () => {
  it("other methods", async () => {
    const s = setup();
    for (const method of ["DELETE", "POST", "HEAD", "PATCH", "OPTIONS"]) {
      const res = await s.handle(new Request(`https://renew.example.invalid/${ASC}`, { method, headers: { authorization: `Bearer ${SECRET}` } }), s.env);
      assert.equal(res.status, 405, method);
      assert.equal(res.headers.get("allow"), "GET, PUT");
    }
    assert.deepEqual(s.calls, []);
  });

  it("other paths and path tricks", async () => {
    const s = setup();
    const sig = await sign(0, REPOMD, NOW - DAY);
    const paths = [
      `${DIR}/repomd.xml`,
      `${DIR}/repomd.xml.schedule`,
      `${DIR}/primary.xml.zst`,
      `${DIR}/repomd.xml.asc/`,
      `${DIR}/repomd.xml.asc?x=1`,
      `${DIR}/repomd.xml.asc.tmp`,
      `${DIR}/REPOMD.XML.ASC`,
      `${DIR}/repomd%2Exml.asc`,
      `basalt-tools/44/x86_64/repodata%2Frepomd.xml.asc`,
      `basalt-tools/44/x86_64//repodata/repomd.xml.asc`,
      `basalt-tools/44/../44/x86_64/repodata/../../../index.html`,
      `basalt-tools/44/x86_64/%2e%2e/repodata/repomd.xml.asc`,
      `other/44/x86_64/repodata/repomd.xml.asc`,
      `basalt-tools/44/riscv64/repodata/repomd.xml.asc`,
      `basalt-tools/44444/x86_64/repodata/repomd.xml.asc`,
      `basalt-tools/x/x86_64/repodata/repomd.xml.asc`,
      `apt/dists/trixie/InRelease`,
      `keys/openbasalt-release-key.asc`,
      `index.html`,
      ``,
    ];
    for (const p of paths) {
      const res = await s.handle(put(p, sig), s.env);
      assert.equal(res.status, 404, p);
    }
    for (const p of [`${DIR}/primary.xml.zst`, `keys/openbasalt-release-key.asc`, `index.html`, `basalt-tools/44/x86_64/Packages/c/conductor-0.3.0-1.x86_64.rpm`]) {
      assert.equal((await s.handle(get(p), s.env)).status, 404, p);
    }
    assert.deepEqual(s.calls, []);
  });

  it("bad or missing authentication, before any bucket access", async () => {
    const s = setup();
    const sig = await sign(0, REPOMD, NOW - DAY);
    for (const auth of [null, "", "Bearer", "Bearer ", "Bearer wrong", `Basic ${SECRET}`, `Bearer ${SECRET.slice(0, -1)}`, `Bearer ${SECRET}x`, `bearer ${SECRET}`]) {
      await expectStatus(await s.handle(put(ASC, sig, { auth }), s.env), 401, /unauthorized/);
      assert.equal((await s.handle(get(`${DIR}/repomd.xml`, auth), s.env)).status, 401);
    }
    assert.deepEqual(s.calls, []);
  });

  it("no bearer secret configured (or a short one)", async () => {
    for (const secret of [null, "", "short"]) {
      const s = setup({ secret });
      await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW - DAY), { auth: `Bearer ${secret}` }), s.env), 503, /not configured/);
      assert.deepEqual(s.calls, []);
    }
  });

  it("oversize or unsized bodies", async () => {
    const s = setup();
    const big = new Uint8Array(MAX_SIGNATURE_BYTES + 1).fill(65);
    await expectStatus(await s.handle(put(ASC, big), s.env), 413);
    await expectStatus(await s.handle(put(ASC, "x".repeat(10), { length: 99999999 }), s.env), 413);
    await expectStatus(await s.handle(put(ASC, "x".repeat(10), { length: "12abc" }), s.env), 413);
    await expectStatus(await s.handle(put(ASC, "x", { length: null }), s.env), 411);
    assert.deepEqual(s.calls, []);
  });

  it("a body longer than its Content-Length says is cut off at the limit", async () => {
    const s = setup();
    const big = new Uint8Array(MAX_SIGNATURE_BYTES * 4).fill(65);
    // A Request that claims a small length but streams more.
    const stream = new Response(big).body;
    const req = new Request(`https://renew.example.invalid/${ASC}`, {
      method: "PUT",
      body: stream,
      duplex: "half",
      headers: { authorization: `Bearer ${SECRET}`, "content-length": "100" },
    });
    await expectStatus(await s.handle(req, s.env), 413);
  });

  it("rate limited", async () => {
    const s = setup({ limiter: { limit: async () => ({ success: false }) } });
    await expectStatus(await s.handle(put(ASC, await sign(0, REPOMD, NOW - DAY)), s.env), 429);
    assert.deepEqual(s.calls, []);
  });
});

describe("packet helpers", () => {
  it("sameBytes", () => {
    const a = new Uint8Array([1, 2, 3]);
    assert.equal(sameBytes(a, new Uint8Array([1, 2, 3])), true);
    assert.equal(sameBytes(a, new Uint8Array([1, 2, 4])), false);
    assert.equal(sameBytes(a, new Uint8Array([1, 2])), false);
    assert.equal(sameBytes(a, new Uint8Array([1, 2, 3, 0])), false);
    assert.equal(sameBytes(new Uint8Array(0), new Uint8Array(0)), true);
    assert.equal(sameBytes(a.subarray(1), new Uint8Array([2, 3])), true);
  });

  it("splitPackets: both header formats, and refusals", () => {
    const body = new Uint8Array(300).fill(7);
    // new format, two-octet length (300 = 192 + 108: 0xc0 + (108 >> 8), 108 & 0xff)
    const nf = new Uint8Array([0xc2, 0xc0, 108, ...body]);
    assert.deepEqual(splitPackets(nf).map((p) => [p.tag, p.body.length]), [[2, 300]]);
    // old format, two-octet length
    const of = new Uint8Array([0x89, 0x01, 0x2c, ...body]);
    assert.deepEqual(splitPackets(of).map((p) => [p.tag, p.body.length]), [[2, 300]]);
    // marker packet then a signature packet
    assert.deepEqual(splitPackets(new Uint8Array([0xa8, 3, 0x50, 0x47, 0x50, 0xc2, 1, 9])).map((p) => p.tag), [10, 2]);
    assert.equal(splitPackets(new Uint8Array([0x89, 0x01])), null); // truncated length
    assert.equal(splitPackets(new Uint8Array([0xc2, 5, 1, 2])), null); // truncated body
    assert.equal(splitPackets(new Uint8Array([0x8b, 1, 2])), null); // old format, indeterminate length
    assert.equal(splitPackets(new Uint8Array([0xc2, 0xe0, 1])), null); // new format, partial length
    assert.equal(splitPackets(new Uint8Array([0x42, 1, 2])), null); // no packet tag bit
  });
});

describe("embedded key", () => {
  it("a key that failed to load is loaded again on the next request", async () => {
    let calls = 0;
    const handle = createHandler({
      publicKey: key.armoredPublic,
      subkeys: [key.subFpr],
      now: () => NOW,
      loader: async (opts) => {
        calls += 1;
        if (calls === 1) throw new Error("transient failure");
        return (await import("../src/verify.js")).loadVerifier(opts);
      },
    });
    const s = setup();
    const sig = await sign(0, REPOMD, NOW - DAY);
    await assert.rejects(handle(put(ASC, sig), s.env), /transient failure/);
    assert.ok(!s.store.has(ASC));
    await expectStatus(await handle(put(ASC, sig), s.env), 200);
    assert.equal(calls, 2);
  });

  it("refuses a subkey list that names a fingerprint not in the key", async () => {
    const handle = createHandler({ publicKey: key.armoredPublic, subkeys: [otherKey.subFpr], now: () => NOW });
    const s = setup();
    await assert.rejects(handle(put(ASC, await sign(0, REPOMD, NOW - DAY)), s.env), /not a subkey of the release key/);
  });

  it("the committed release key module lists signing subkeys of the release key", async () => {
    const { METADATA_SUBKEYS, RELEASE_PUBLIC_KEY } = await import("../src/release-key.js");
    const handle = createHandler({ publicKey: RELEASE_PUBLIC_KEY, subkeys: METADATA_SUBKEYS, now: () => NOW });
    const s = setup();
    // A throwaway key's signature is refused by the real embedded key.
    await expectStatus(await handle(put(ASC, await sign(0, REPOMD, NOW - DAY)), s.env), 422, /metadata signing subkey/);
  });
});
