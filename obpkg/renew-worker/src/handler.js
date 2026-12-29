// Request handling of the metadata renewal Worker (docs/publishing.md,
// A narrow write path for the renewal workflow).
//
// The only write it ever makes is <repo>/<releasever>/<arch or source>/
// repodata/repomd.xml.asc, and only with a detached OpenPGP signature that
// the embedded release key's metadata signing subkey made over the
// repomd.xml stored next to it, that clients accept now, and that is newer
// than the stored signature of that same repomd.xml. Reads are limited to
// the three objects the renewal script reads (repomd.xml, its signature and
// its schedule), which are public at obpkg.org anyway; the Worker serves
// them straight from the bucket, without the CDN cache.
//
// createHandler({ publicKey, subkeys, now, loader }) returns fetch(request, env):
//   publicKey  armored OpenBasalt release public key (embedded at deploy time)
//   subkeys    fingerprints of the subkeys accepted for metadata signatures
//   now        () => current time in seconds (tests replace it)
//   loader     the key loader, loadVerifier by default (tests replace it)
// env.BUCKET        R2 binding of the obpkg bucket
// env.RENEW_BEARER  Worker secret the caller sends as "Authorization: Bearer"
// env.RENEW_LIMITER optional rate limiting binding

import { loadVerifier, SignatureError } from "./verify.js";

// Repository layout of the published RPM repositories, the same set as
// PIN_PATH_RE in scripts/release/pins.sh (releasever limited to 4 digits).
const REPO_DIR = "(?:basalt|basalt-tools|basalt-testing|basalt-nonfree|basalt-nonfree-testing)/[0-9]{1,4}/(?:x86_64|aarch64|source)/repodata";
const READ_RE = new RegExp(`^/(${REPO_DIR})/(repomd\\.xml|repomd\\.xml\\.asc|repomd\\.xml\\.schedule)$`);
const WRITE_RE = new RegExp(`^/(${REPO_DIR})/repomd\\.xml\\.asc$`);

// Limits: a detached armored RSA 4096 signature is about 900 bytes.
export const MAX_SIGNATURE_BYTES = 8192;
const MAX_REPOMD_BYTES = 1 << 20;
// A signature created up to this far in the future is accepted, for clock
// skew between the machine that signed it (or the renewal run that sends
// it) and Cloudflare; metadata-renew.sh allows the same. Clients refuse a
// signature created after their own time, so this is also how early an
// entry of a schedule can be published. NTP keeps GitHub's runners and
// Cloudflare within a second or so; five minutes leaves room for a
// signing machine whose clock drifts a little, and bounds that early
// window to five minutes.
export const CLOCK_SKEW_SECONDS = 300;
// A signature must still be valid this long after it is written.
export const MIN_REMAINING_SECONDS = 3600;
// How old a signature must be before it replaces a good stored signature
// of the same repomd.xml: the default OB_RENEW_DELAY_HOURS of
// metadata-renew.sh (24 hours), which waits that long after an entry's
// creation time so that clients whose clock runs up to a day late accept
// it too. The two must agree (metadata-renew.sh refuses a shorter delay in
// Worker mode). Without a good stored signature of this index (a first
// publish, the repair after a publish) only CLOCK_SKEW_SECONDS applies.
export const SETTLE_SECONDS = 24 * 3600;
// Longest validity of a metadata signature (renew-sign.sh allows 90 days).
export const MAX_LIFETIME_SECONDS = 91 * 86400;
const MIN_BEARER_LENGTH = 32;

const UPLOAD_HTTP_METADATA = { contentType: "application/pgp-signature", cacheControl: "public, max-age=60" };

function reply(status, body, headers = {}) {
  return new Response(JSON.stringify(body) + "\n", {
    status,
    headers: { "content-type": "application/json", "cache-control": "no-store", ...headers },
  });
}
const fail = (status, error, headers) => reply(status, { error }, headers);

async function sha256Hex(bytes) {
  const d = new Uint8Array(await crypto.subtle.digest("SHA-256", bytes));
  return Array.from(d, (b) => b.toString(16).padStart(2, "0")).join("");
}

// Constant time comparison: both sides are hashed first, so the loop
// always runs over 32 bytes whatever the lengths are.
async function bearerMatches(header, secret) {
  const enc = new TextEncoder();
  const given = typeof header === "string" && header.startsWith("Bearer ") ? header.slice(7) : "";
  const a = new Uint8Array(await crypto.subtle.digest("SHA-256", enc.encode(given)));
  const b = new Uint8Array(await crypto.subtle.digest("SHA-256", enc.encode(secret)));
  let diff = given.length === 0 ? 1 : 0;
  for (let i = 0; i < a.length; i++) diff |= a[i] ^ b[i];
  return diff === 0;
}

// Reads at most max bytes of the body; null when it is longer.
async function readCapped(request, max) {
  if (!request.body) return new Uint8Array(0);
  const reader = request.body.getReader();
  const parts = [];
  let size = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    size += value.byteLength;
    if (size > max) {
      await reader.cancel().catch(() => {});
      return null;
    }
    parts.push(value);
  }
  const out = new Uint8Array(size);
  let off = 0;
  for (const p of parts) {
    out.set(p, off);
    off += p.byteLength;
  }
  return out;
}

export function createHandler({ publicKey, subkeys, now = () => Math.floor(Date.now() / 1000), loader = loadVerifier }) {
  // Parsed once per isolate; a failure is not kept, so the next request
  // tries again (and fails closed until the key loads).
  let verifier;
  const getVerifier = () =>
    (verifier ??= loader({ publicKey, subkeys }).catch((e) => {
      verifier = undefined;
      throw e;
    }));

  async function handleGet(env, key) {
    const obj = await env.BUCKET.get(key);
    if (!obj) return fail(404, "no such object");
    return new Response(obj.body, {
      status: 200,
      headers: {
        "content-type": obj.httpMetadata?.contentType || "application/octet-stream",
        "content-length": String(obj.size),
        "last-modified": obj.uploaded.toUTCString(),
        etag: obj.httpEtag,
        "cache-control": "no-store",
      },
    });
  }

  async function handlePut(request, env, dir, key) {
    const lengthHeader = request.headers.get("content-length");
    if (lengthHeader === null) return fail(411, "Content-Length required");
    if (!/^[0-9]{1,6}$/.test(lengthHeader) || Number(lengthHeader) > MAX_SIGNATURE_BYTES) {
      return fail(413, `body larger than ${MAX_SIGNATURE_BYTES} bytes`);
    }
    const body = await readCapped(request, MAX_SIGNATURE_BYTES);
    if (body === null) return fail(413, `body larger than ${MAX_SIGNATURE_BYTES} bytes`);
    const text = new TextDecoder("utf-8", { fatal: false }).decode(body);
    if (!text.startsWith("-----BEGIN PGP SIGNATURE-----")) return fail(400, "body is not an armored OpenPGP signature");

    const repomdObj = await env.BUCKET.get(`${dir}/repomd.xml`);
    if (!repomdObj) return fail(409, "no repomd.xml stored for this repository");
    if (repomdObj.size > MAX_REPOMD_BYTES) return fail(409, "the stored repomd.xml is too large");
    const repomd = new Uint8Array(await repomdObj.arrayBuffer());

    const t = now();
    const v = await getVerifier();
    let sig;
    try {
      sig = await v.check(text, repomd, t);
    } catch (e) {
      if (e instanceof SignatureError) return fail(422, e.message);
      throw e;
    }
    if (sig.created > t + CLOCK_SKEW_SECONDS) return fail(422, "signature not valid yet (creation time in the future)");
    if (!sig.expires) return fail(422, "signature without an expiration time");
    if (sig.expires - sig.created > MAX_LIFETIME_SECONDS) return fail(422, "signature valid for longer than 91 days");
    if (sig.expires <= t + MIN_REMAINING_SECONDS) return fail(422, "signature expired or about to expire");

    // Monotonic: when the stored signature is a good one of this same
    // repomd.xml (expired or not), the new one must be at least
    // SETTLE_SECONDS old, created later and not expire earlier, so a write
    // never shortens what clients accept and never runs ahead of clients
    // with a late clock (a stored signature without expiration is never
    // replaced here). A stored signature over another repomd.xml, by
    // another key, created in the future (which clients refuse), with more
    // than one packet or larger than MAX_SIGNATURE_BYTES sets no bound:
    // the Worker never stores such an object (it stores one packet,
    // armored again), so only a write outside it (the owner's upload.sh)
    // can leave one.
    const stored = await env.BUCKET.get(key);
    // The write is conditional: on the stored signature not having changed,
    // or, with none stored, on there still being none (create only).
    const onlyIf = stored ? { etagMatches: stored.etag } : { etagDoesNotMatch: "*" };
    if (stored) {
      if (stored.size <= MAX_SIGNATURE_BYTES) {
        const storedText = await stored.text();
        let prev = null;
        try {
          prev = await v.check(storedText, repomd, t, { ignoreExpiry: true, strict: false });
        } catch (e) {
          if (!(e instanceof SignatureError)) throw e;
        }
        if (prev && prev.created <= t + CLOCK_SKEW_SECONDS) {
          if (!prev.expires) {
            return fail(409, "the stored signature of this repomd.xml never expires; only the owner's upload path (renew-sign.sh and upload.sh) replaces it");
          }
          if (sig.created > t - SETTLE_SECONDS) {
            return fail(409, "signature less than a day old; a good signature of this repomd.xml is stored, and the renewal run publishes the next one a day after its creation time");
          }
          if (sig.created <= prev.created) return fail(409, "signature not newer than the stored signature of this repomd.xml");
          if (sig.expires < prev.expires) return fail(409, "signature expires before the stored signature of this repomd.xml");
        }
      } else {
        await stored.body?.cancel?.();
      }
    }

    // A publish may have written a new repomd.xml (and then its own
    // signature) since the bytes above were read: the signature checked
    // against them must not land next to another index. A publish that
    // writes repomd.xml after this point also writes its own signature
    // after it (upload.sh), which replaces this one; one that already wrote
    // its signature makes the conditional write below fail, and so does one
    // that created the first signature while none was stored.
    const current = await env.BUCKET.head(`${dir}/repomd.xml`);
    if (!current || current.etag !== repomdObj.etag) {
      return fail(409, "repomd.xml changed during the request; try again");
    }

    // Only the verified signature packet is stored, armored again.
    const canonical = new TextEncoder().encode(sig.canonical);
    const sha256 = await sha256Hex(canonical);
    const written = await env.BUCKET.put(key, canonical, {
      httpMetadata: UPLOAD_HTTP_METADATA,
      customMetadata: { sha256 },
      onlyIf,
    });
    // R2 answers null when the condition fails; anything but an object is
    // taken as not written (fail closed).
    if (!written || typeof written !== "object") return fail(409, "the stored signature changed during the request; try again");
    return reply(200, { key, sha256, created: sig.created, expires: sig.expires });
  }

  return async function fetch(request, env) {
    const method = request.method;
    if (method !== "GET" && method !== "PUT") return fail(405, "method not allowed", { allow: "GET, PUT" });
    let url;
    try {
      url = new URL(request.url);
    } catch {
      return fail(400, "bad request");
    }
    if (url.search || url.hash) return fail(404, "not found");
    const re = method === "PUT" ? WRITE_RE : READ_RE;
    const m = re.exec(url.pathname);
    if (!m) return fail(404, "not found");

    if (env.RENEW_LIMITER) {
      const ip = request.headers.get("cf-connecting-ip") || "unknown";
      const { success } = await env.RENEW_LIMITER.limit({ key: ip });
      if (!success) return fail(429, "too many requests", { "retry-after": "60" });
    }
    const secret = typeof env.RENEW_BEARER === "string" ? env.RENEW_BEARER : "";
    if (secret.length < MIN_BEARER_LENGTH) return fail(503, "not configured");
    if (!(await bearerMatches(request.headers.get("authorization"), secret))) {
      return fail(401, "unauthorized", { "www-authenticate": "Bearer" });
    }

    if (method === "GET") return handleGet(env, url.pathname.slice(1));
    return handlePut(request, env, m[1], url.pathname.slice(1));
  };
}
