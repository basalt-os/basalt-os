// Test helpers: throwaway OpenPGP keys and signatures made with OpenPGP.js,
// and an in-memory stand-in for the R2 binding that records every call.
// The keys are generated per run and never leave the test process.
import * as openpgp from "openpgp";

const { enums } = openpgp;

// A key shaped like the release key for these tests: a primary key and two
// signing subkeys; only the first subkey is meant to be accepted.
// type "rsa" makes RSA 4096 keys, the algorithm of the release key.
export async function makeKey({ name = "renew worker test (THROWAWAY)", date, subkeyExpiry, type = "ecc" } = {}) {
  const sub = subkeyExpiry ? { sign: true, keyExpirationTime: subkeyExpiry } : { sign: true };
  const { privateKey, publicKey } = await openpgp.generateKey({
    type,
    ...(type === "rsa" ? { rsaBits: 4096 } : {}),
    userIDs: [{ name, email: "throwaway@example.invalid" }],
    subkeys: [sub, { sign: true }],
    format: "object",
    ...(date ? { date } : {}),
  });
  return {
    privateKey,
    armoredPublic: publicKey.armor(),
    primaryFpr: privateKey.getFingerprint().toUpperCase(),
    subFpr: privateKey.subkeys[0].getFingerprint().toUpperCase(),
    otherSubFpr: privateKey.subkeys[1].getFingerprint().toUpperCase(),
  };
}

// signWith(key, which, data, { created, lifetime }): an armored detached
// signature of data by the primary key ("primary") or subkey 0 or 1, created
// at `created` (seconds), expiring `lifetime` seconds later (0: never).
export async function signWith(key, which, data, { created, lifetime = 14 * 86400 } = {}) {
  const keyPacket = which === "primary" ? key.privateKey.keyPacket : key.privateKey.subkeys[which].keyPacket;
  const p = new openpgp.SignaturePacket();
  p.signatureType = enums.signature.binary;
  p.publicKeyAlgorithm = keyPacket.algorithm;
  p.hashAlgorithm = enums.hash.sha256;
  if (lifetime) p.signatureExpirationTime = lifetime;
  const lit = new openpgp.LiteralDataPacket();
  lit.setBytes(data, enums.literal.binary);
  await p.sign(keyPacket, lit, new Date(created * 1000), true, openpgp.config);
  const list = new openpgp.PacketList();
  list.push(p);
  return new openpgp.Signature(list).armor();
}

// Two signatures in one armor block (must be refused).
export async function doubleSignature(key, data, created) {
  const a = await openpgp.readSignature({ armoredSignature: await signWith(key, 0, data, { created }) });
  const b = await openpgp.readSignature({ armoredSignature: await signWith(key, 0, data, { created: created - 60 }) });
  const list = new openpgp.PacketList();
  list.push(a.packets[0], b.packets[0]);
  return new openpgp.Signature(list).armor();
}

const enc = new TextEncoder();
const toBytes = (v) => (typeof v === "string" ? enc.encode(v) : new Uint8Array(v));

// An R2 bucket in memory: get, put (with onlyIf.etagMatches) and nothing
// else; any other method throws, so a test fails if the Worker tries one.
export function fakeBucket(initial = {}) {
  const store = new Map();
  const calls = [];
  let n = 0;
  const put = (key, value, opts = {}) => {
    const bytes = toBytes(value);
    n += 1;
    store.set(key, {
      bytes,
      etag: `etag-${n}`,
      uploaded: new Date(1_800_000_000_000 + n * 1000),
      httpMetadata: opts.httpMetadata || {},
      customMetadata: opts.customMetadata || {},
    });
  };
  for (const [k, v] of Object.entries(initial)) put(k, v);
  const object = (key, o) => ({
    key,
    size: o.bytes.byteLength,
    etag: o.etag,
    httpEtag: `"${o.etag}"`,
    uploaded: o.uploaded,
    httpMetadata: o.httpMetadata,
    customMetadata: o.customMetadata,
    body: new Response(o.bytes).body,
    arrayBuffer: async () => o.bytes.slice().buffer,
    text: async () => new TextDecoder().decode(o.bytes),
  });
  const api = {
    async get(key) {
      calls.push(`get ${key}`);
      const o = store.get(key);
      return o ? object(key, o) : null;
    },
    async put(key, value, opts = {}) {
      calls.push(`put ${key}`);
      const cur = store.get(key);
      if (opts.onlyIf?.etagMatches && (!cur || cur.etag !== opts.onlyIf.etagMatches)) return null;
      put(key, value, opts);
      return { key };
    },
  };
  const bucket = new Proxy(api, {
    get(target, prop) {
      if (prop in target) return target[prop];
      if (typeof prop === "symbol" || prop === "then") return undefined;
      throw new Error(`the Worker called bucket.${String(prop)}`);
    },
  });
  return { bucket, store, calls, seed: put };
}
