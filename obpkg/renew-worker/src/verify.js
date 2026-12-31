// Detached OpenPGP signature checks for the renewal Worker, with OpenPGP.js.
//
// loadVerifier({ publicKey, subkeys }) parses the embedded release public
// key once and returns { check(armoredSignature, data, now, opts) }, which
// resolves to { created, expires, canonical } (seconds; expires 0 when the
// signature never expires; canonical is the signature armored again by
// OpenPGP.js, the only form the Worker stores) for a signature that:
//   - is exactly one armor block of type signature, with no armor header
//     and nothing but white space after it, whose binary content is
//     exactly one signature packet (no marker or other packet) of type
//     binary document (opts.strict, the default; a stored signature is
//     read with strict false, which takes the first signature packet);
//   - names as its issuer one of the accepted subkeys (fingerprints), and
//     nothing else: neither the primary key nor another subkey of the
//     release key is accepted, and a key sent by the caller is never used;
//   - verifies over exactly the bytes of data, with that subkey valid
//     (not expired, not revoked, signing capable) at the time checked;
//   - unless opts.ignoreExpiry: has not expired at now, and does not
//     outlive the subkey or the primary key.
// Anything else rejects with a SignatureError, whose message is safe to
// return to the caller.

import { createMessage, enums, readKey, readSignature, unarmor, verify } from "openpgp";

export class SignatureError extends Error {}

const toSeconds = (d) => Math.floor(d.getTime() / 1000);
const BEGIN = "-----BEGIN PGP SIGNATURE-----";
const END = "-----END PGP SIGNATURE-----";

export function sameBytes(a, b) {
  if (a.byteLength !== b.byteLength) return false;
  for (let i = 0; i < a.byteLength; i++) if (a[i] !== b[i]) return false;
  return true;
}

// The packets of a binary OpenPGP stream as [{ tag, body }], in either
// header format (gpg writes the old one, OpenPGP.js the new one); null for
// a stream that is not a sequence of complete packets with definite
// lengths (partial or indeterminate lengths are not used for signatures).
export function splitPackets(bytes) {
  const out = [];
  let i = 0;
  while (i < bytes.length) {
    const b0 = bytes[i++];
    if (!(b0 & 0x80)) return null;
    let tag, len;
    if (b0 & 0x40) {
      tag = b0 & 0x3f;
      if (i >= bytes.length) return null;
      const b1 = bytes[i++];
      if (b1 < 192) len = b1;
      else if (b1 < 224) {
        if (i >= bytes.length) return null;
        len = ((b1 - 192) << 8) + bytes[i++] + 192;
      } else if (b1 === 255) {
        if (i + 4 > bytes.length) return null;
        len = ((bytes[i] << 24) >>> 0) + (bytes[i + 1] << 16) + (bytes[i + 2] << 8) + bytes[i + 3];
        i += 4;
      } else return null;
    } else {
      tag = (b0 >> 2) & 0x0f;
      const n = [1, 2, 4][b0 & 3];
      if (!n || i + n > bytes.length) return null;
      len = 0;
      for (let k = 0; k < n; k++) len = len * 256 + bytes[i + k];
      i += n;
    }
    if (i + len > bytes.length) return null;
    out.push({ tag, body: bytes.subarray(i, i + len) });
    i += len;
  }
  return out;
}

// The text form: one block, BEGIN line, an empty line (no armor headers),
// base64 lines, an optional checksum line, END line, then only white space.
function strictArmorShape(text) {
  if (text.split(BEGIN).length !== 2 || text.split(END).length !== 2) return false;
  const lines = text.replace(/\s+$/, "").split(/\r?\n/);
  if (lines[0] !== BEGIN || lines[1] !== "" || lines[lines.length - 1] !== END) return false;
  return lines.slice(2, -1).every((l) => /^[A-Za-z0-9+/]+={0,2}$/.test(l) || /^=[A-Za-z0-9+/]{4}$/.test(l));
}

export async function loadVerifier({ publicKey, subkeys }) {
  const key = await readKey({ armoredKey: publicKey });
  const wanted = new Set(subkeys.map((f) => f.toLowerCase()));
  const accepted = key.subkeys.filter((s) => wanted.has(s.getFingerprint().toLowerCase()));
  if (accepted.length === 0 || accepted.length !== wanted.size) {
    throw new Error("embedded key: an accepted subkey fingerprint is not a subkey of the release key");
  }
  const acceptedIds = accepted.map((s) => s.getKeyID());

  async function check(armoredSignature, data, now, { ignoreExpiry = false, strict = true } = {}) {
    if (strict && !strictArmorShape(armoredSignature)) {
      throw new SignatureError("body must be exactly one armored signature, without armor headers or other data");
    }
    let signature;
    try {
      signature = await readSignature({ armoredSignature });
    } catch {
      throw new SignatureError("body is not a readable OpenPGP signature");
    }
    const packets = signature.packets;
    if (packets.length !== 1) throw new SignatureError("exactly one signature expected");
    if (strict) {
      // Packets OpenPGP.js skips while reading (marker, padding) are refused
      // here. The armor checksum (CRC24) is not checked (OpenPGP.js ignores
      // it, as RFC 9580 allows): it guards only against transport damage,
      // the signature itself is verified below, and what is stored is
      // armored again with a checksum of its own.
      let raw;
      try {
        raw = (await unarmor(armoredSignature)).data;
      } catch {
        throw new SignatureError("body is not a readable OpenPGP signature");
      }
      // Exactly one packet, a signature packet, whose body is the one
      // OpenPGP.js read (and armors again for storage).
      const list = splitPackets(raw);
      if (!list || list.length !== 1 || list[0].tag !== enums.packet.signature || !sameBytes(list[0].body, packets[0].write())) {
        throw new SignatureError("exactly one signature expected");
      }
    }
    const p = packets[0];
    if (p.signatureType !== enums.signature.binary) throw new SignatureError("not a signature of a binary document");
    const issuer = acceptedIds.find((id) => p.issuerKeyID && id.equals(p.issuerKeyID));
    if (!issuer) throw new SignatureError("not made by the metadata signing subkey");
    if (p.issuerFingerprint) {
      const hex = Array.from(p.issuerFingerprint, (b) => b.toString(16).padStart(2, "0")).join("");
      if (!wanted.has(hex)) throw new SignatureError("not made by the metadata signing subkey");
    }
    if (!(p.created instanceof Date)) throw new SignatureError("signature without a creation time");
    const created = toSeconds(p.created);
    const lifetime = p.signatureNeverExpires || !p.signatureExpirationTime ? 0 : p.signatureExpirationTime;
    const expires = lifetime ? created + lifetime : 0;
    if (!ignoreExpiry && expires && expires <= now) throw new SignatureError("signature expired or about to expire");

    // The time the signature (and the subkey) is checked at: now, or its
    // creation time when that is later (within the caller's skew) or when
    // expiry is ignored (a stored signature, expired or not).
    const at = ignoreExpiry ? created : Math.max(now, created);
    let result;
    try {
      const message = await createMessage({ binary: data });
      result = await verify({ message, signature, verificationKeys: [key], date: new Date(at * 1000), expectSigned: true });
    } catch {
      throw new SignatureError("signature does not verify over the stored repomd.xml with the metadata signing subkey");
    }
    if (result.signatures.length !== 1 || !result.signatures[0].keyID.equals(issuer)) {
      throw new SignatureError("not made by the metadata signing subkey");
    }
    // OpenPGP.js checks the subkey at the signature's creation time only.
    // Clients also refuse a signature whose key is expired or revoked now,
    // or that outlives its key (sign-schedule.sh stops at the subkey's
    // expiration for that reason), so the same is required here.
    const subkey = accepted.find((s) => s.getKeyID().equals(issuer));
    const date = new Date(at * 1000);
    try {
      await key.verifyPrimaryKey(date);
      await subkey.verify(date);
    } catch {
      throw new SignatureError("the metadata signing subkey is expired or revoked");
    }
    if (!ignoreExpiry) {
      const keyExpiry = await subkey.getExpirationTime(date);
      const primaryExpiry = await key.getExpirationTime();
      for (const e of [keyExpiry, primaryExpiry]) {
        if (e === null) throw new SignatureError("the metadata signing subkey is expired or revoked");
        if (e !== Infinity && (!expires || expires * 1000 > e.getTime())) {
          throw new SignatureError("signature valid for longer than the metadata signing subkey");
        }
      }
    }
    return { created, expires, canonical: signature.armor() };
  }

  return { check };
}
