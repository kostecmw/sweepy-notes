/** Web Crypto does not accept views of shared memory. */
export type Bytes = Uint8Array<ArrayBuffer>;

const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";
const values = new Map(Array.from(alphabet, (c, i) => [c, i]));

/** base64url without padding */
export function encodeBase64url(bytes: Uint8Array): string {
  let out = "";
  let buffer = 0;
  let bits = 0;
  for (const byte of bytes) {
    buffer = ((buffer << 8) | byte) & 0xffff;
    bits += 8;
    while (bits >= 6) {
      bits -= 6;
      out += alphabet.charAt((buffer >> bits) & 63);
    }
  }
  return bits > 0 ? out + alphabet.charAt((buffer << (6 - bits)) & 63) : out;
}

/**
 * Decodes exactly size bytes, or returns null. Unlike atob it accepts no other alphabet,
 * padding, white space or unused bits, so each value has one spelling.
 */
export function decodeBase64url(text: string, size: number): Bytes | null {
  if (text.length !== Math.ceil((size * 8) / 6)) {
    return null;
  }
  const out = new Uint8Array(size);
  let buffer = 0;
  let bits = 0;
  let length = 0;
  for (const c of text) {
    const value = values.get(c);
    if (value === undefined) {
      return null;
    }
    buffer = ((buffer << 6) | value) & 0xffff;
    bits += 6;
    if (bits >= 8) {
      bits -= 8;
      out[length++] = (buffer >> bits) & 255;
    }
  }
  return (buffer & ((1 << bits) - 1)) === 0 ? out : null;
}

export function concat(...parts: Uint8Array[]): Bytes {
  const out = new Uint8Array(parts.reduce((sum, part) => sum + part.length, 0));
  let offset = 0;
  for (const part of parts) {
    out.set(part, offset);
    offset += part.length;
  }
  return out;
}

/** Returns null when the string has lone surrogates, which UTF-8 would silently replace. */
export function encodeUtf8(text: string): Bytes | null {
  return /\p{Surrogate}/u.test(text) ? null : new TextEncoder().encode(text);
}

/** Returns null for malformed UTF-8. A leading byte order mark is kept. */
export function decodeUtf8(bytes: Uint8Array): string | null {
  try {
    return new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(bytes);
  } catch {
    return null;
  }
}
