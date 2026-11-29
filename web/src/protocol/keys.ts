import { type Bytes, encodeBase64url } from "./bytes.ts";

type Label = "encryption" | "read" | "manage";

function params(id: Bytes, label: Label): HkdfParams {
  return { name: "HKDF", hash: "SHA-256", salt: id, info: new TextEncoder().encode(`sweepy/v1/${label}`) };
}

function importSecret(secret: Bytes): Promise<CryptoKey> {
  return crypto.subtle.importKey("raw", secret, "HKDF", false, ["deriveKey", "deriveBits"]);
}

/** K for one direction only. It cannot be exported. */
export async function deriveEncryptionKey(id: Bytes, readSecret: Bytes, usage: "encrypt" | "decrypt"): Promise<CryptoKey> {
  return crypto.subtle.deriveKey(
    params(id, "encryption"), await importSecret(readSecret), { name: "AES-GCM", length: 256 }, false, [usage],
  );
}

/** R from S, or T from M. */
async function deriveToken(id: Bytes, secret: Bytes, label: "read" | "manage"): Promise<Bytes> {
  return new Uint8Array(await crypto.subtle.deriveBits(params(id, label), await importSecret(secret), 256));
}

/** The token as it is sent in the Authorization header. */
export async function accessToken(kind: "read" | "manage", id: Bytes, secret: Bytes): Promise<string> {
  return encodeBase64url(await deriveToken(id, secret, kind));
}

/** The hash of the token as it is sent when a note is created. */
export async function accessHash(kind: "read" | "manage", id: Bytes, secret: Bytes): Promise<string> {
  return encodeBase64url(new Uint8Array(await crypto.subtle.digest("SHA-256", await deriveToken(id, secret, kind))));
}
