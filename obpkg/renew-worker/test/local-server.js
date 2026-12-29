// A local instance of the renewal Worker's handler for
// scripts/release/tests/renewal-client-test.sh: the same createHandler as
// the deployed Worker, in Node, bound to a bucket stand-in that reads and
// writes the fake S3 state directory of that test (scripts/release/tests/
// fake-s3.py: STATE/objects/<key>, STATE/meta/<key>.json), so dnf clients
// served from that directory see what the Worker wrote. Test use only.
//
//   node test/local-server.js STATE_DIR PORT_FILE PUBKEY_FILE SUBKEYS BEARER_FILE CLOCK_FILE
//
// SUBKEYS is a comma separated list of fingerprints. CLOCK_FILE, when it
// holds an epoch, is the Worker's clock for each request (the test moves
// time forward as metadata-renew.sh's OB_RENEW_NOW does); otherwise the
// real time. Every request is appended to STATE_DIR/worker-requests
// ("METHOD key status").
import { createHash } from "node:crypto";
import { appendFileSync, mkdirSync, readFileSync, renameSync, statSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { dirname, join } from "node:path";
import { Readable } from "node:stream";
import { createHandler } from "../src/handler.js";

const [state, portFile, pubkeyFile, subkeys, bearerFile, clockFile] = process.argv.slice(2);
if (!clockFile) {
  console.error("usage: local-server.js STATE_DIR PORT_FILE PUBKEY_FILE SUBKEYS BEARER_FILE CLOCK_FILE");
  process.exit(2);
}
const objPath = (k) => join(state, "objects", k);
const metaPath = (k) => join(state, "meta", `${k}.json`);

function readMeta(k, bytes) {
  try {
    return JSON.parse(readFileSync(metaPath(k), "utf8"));
  } catch {
    return { etag: createHash("md5").update(bytes).digest("hex"), headers: {} };
  }
}

// The R2 binding's get, head and put, over the fake S3 state directory.
const bucket = {
  async get(k) {
    let bytes;
    try {
      bytes = readFileSync(objPath(k));
    } catch {
      return null;
    }
    const m = readMeta(k, bytes);
    const u8 = new Uint8Array(bytes);
    return {
      key: k,
      size: u8.byteLength,
      etag: m.etag,
      httpEtag: `"${m.etag}"`,
      uploaded: statSync(objPath(k)).mtime,
      httpMetadata: { contentType: m.headers?.["Content-Type"] },
      customMetadata: {},
      body: new Response(u8).body,
      arrayBuffer: async () => u8.slice().buffer,
      text: async () => new TextDecoder().decode(u8),
    };
  },
  async head(k) {
    const o = await this.get(k);
    if (!o) return null;
    const { body, arrayBuffer, text, ...meta } = o;
    return meta;
  },
  async put(k, value, opts = {}) {
    const bytes = Buffer.from(value);
    if (opts.onlyIf?.etagMatches || opts.onlyIf?.etagDoesNotMatch) {
      const cur = await this.get(k);
      if (opts.onlyIf.etagMatches && (!cur || cur.etag !== opts.onlyIf.etagMatches)) return null;
      const not = opts.onlyIf.etagDoesNotMatch;
      if (not && cur && (not === "*" || cur.etag === not)) return null;
    }
    mkdirSync(dirname(objPath(k)), { recursive: true });
    mkdirSync(dirname(metaPath(k)), { recursive: true });
    writeFileSync(`${objPath(k)}.tmp`, bytes);
    renameSync(`${objPath(k)}.tmp`, objPath(k));
    const headers = {
      "Content-Type": opts.httpMetadata?.contentType,
      "Cache-Control": opts.httpMetadata?.cacheControl,
    };
    for (const [name, v] of Object.entries(opts.customMetadata || {})) headers[`x-amz-meta-${name}`] = v;
    writeFileSync(metaPath(k), JSON.stringify({ etag: createHash("md5").update(bytes).digest("hex"), headers }));
    return { key: k };
  },
};

const now = () => {
  try {
    const t = readFileSync(clockFile, "utf8").trim();
    if (/^[0-9]+$/.test(t)) return Number(t);
  } catch {
    // No clock file: the real time.
  }
  return Math.floor(Date.now() / 1000);
};
const handle = createHandler({ publicKey: readFileSync(pubkeyFile, "utf8"), subkeys: subkeys.split(","), now });
const env = { BUCKET: bucket, RENEW_BEARER: readFileSync(bearerFile, "utf8").trim() };

const server = createServer(async (req, res) => {
  const url = `http://${req.headers.host || "127.0.0.1"}${req.url}`;
  const init = { method: req.method, headers: req.headers };
  if (req.method !== "GET" && req.method !== "HEAD") {
    init.body = Readable.toWeb(req);
    init.duplex = "half";
  }
  let out;
  try {
    out = await handle(new Request(url, init), env);
  } catch (e) {
    out = new Response(JSON.stringify({ error: "internal error" }), { status: 500 });
    console.error(e);
  }
  appendFileSync(join(state, "worker-requests"), `${req.method} ${new URL(url).pathname.slice(1)} ${out.status}\n`);
  res.writeHead(out.status, Object.fromEntries(out.headers));
  res.end(Buffer.from(await out.arrayBuffer()));
});
server.listen(0, "127.0.0.1", () => {
  writeFileSync(`${portFile}.tmp`, String(server.address().port));
  renameSync(`${portFile}.tmp`, portFile);
});
