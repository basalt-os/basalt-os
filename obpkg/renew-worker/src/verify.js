// Detached OpenPGP signature checks for the renewal Worker, with OpenPGP.js.
//
// loadVerifier({ publicKey, subkeys }) parses the embedded release public
// key once and returns { check(armoredSignature, data, now, opts) }, which
// resolves to { created, expires } (seconds; expires 0 when the signature
// never expires) for a signature that:
//   - is exactly one signature packet of type binary document;
//   - names as its issuer one of the accepted subkeys (fingerprints), and
//     nothing else: neither the primary key nor another subkey of the
//     release key is accepted, and a key sent by the caller is never used;
//   - verifies over exactly the bytes of data, with that subkey valid
//     (not expired, not revoked, signing capable) at the time checked;
//   - unless opts.ignoreExpiry, has not expired at now.
// Anything else rejects with a SignatureError, whose message is safe to
// return to the caller.

import { createMessage, enums, readKey, readSignature, verify } from "openpgp";

export class SignatureError extends Error {}

const toSeconds = (d) => Math.floor(d.getTime() / 1000);

export async function loadVerifier({ publicKey, subkeys }) {
  const key = await readKey({ armoredKey: publicKey });
  const wanted = new Set(subkeys.map((f) => f.toLowerCase()));
  const accepted = key.subkeys.filter((s) => wanted.has(s.getFingerprint().toLowerCase()));
  if (accepted.length === 0 || accepted.length !== wanted.size) {
    throw new Error("embedded key: an accepted subkey fingerprint is not a subkey of the release key");
  }
  const acceptedIds = accepted.map((s) => s.getKeyID());

  async function check(armoredSignature, data, now, { ignoreExpiry = false } = {}) {
    let signature;
    try {
      signature = await readSignature({ armoredSignature });
    } catch {
      throw new SignatureError("body is not a readable OpenPGP signature");
    }
    const packets = signature.packets;
    if (packets.length !== 1) throw new SignatureError("exactly one signature expected");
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
    const keyExpiry = await subkey.getExpirationTime(date);
    const primaryExpiry = await key.getExpirationTime();
    for (const e of [keyExpiry, primaryExpiry]) {
      if (e === null) throw new SignatureError("the metadata signing subkey is expired or revoked");
      if (e !== Infinity && (!expires || expires * 1000 > e.getTime())) {
        throw new SignatureError("signature valid for longer than the metadata signing subkey");
      }
    }
    return { created, expires };
  }

  return { check };
}
