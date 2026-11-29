import { type Bytes, concat, decodeUtf8, encodeUtf8 } from "./bytes.ts";
import { ProtocolError } from "./errors.ts";

export const MAX_TEXT_SIZE = 4096;
export const MAX_FILES = 10;
export const MAX_NAME_SIZE = 255;
export const MAX_FILES_SIZE = 26_214_400;
export const MIN_CONTAINER_SIZE = 39;
export const MAX_CONTAINER_SIZE = 26_221_144;

const HEADER = Uint8Array.of(0x53, 0x57, 0x50, 0x59, 1); // "SWPY", version
const MAGIC_SIZE = 4;
export const IV_SIZE = 12;

export interface NoteFile {
  name: string;
  data: Uint8Array;
}

export interface NoteContent {
  text: string;
  files: NoteFile[];
}

/** Checks what the author entered. The sizes are enough, so files need not be read first. */
export function checkLimits(text: string, files: readonly { name: string; size: number }[]): void {
  const textBytes = encodeUtf8(text);
  if (!textBytes) {
    throw new ProtocolError("invalid_text");
  }
  if (textBytes.length > MAX_TEXT_SIZE) {
    throw new ProtocolError("text_too_large");
  }
  if (textBytes.length === 0 && files.length === 0) {
    throw new ProtocolError("empty");
  }
  if (files.length > MAX_FILES) {
    throw new ProtocolError("too_many_files");
  }
  let total = 0;
  for (const file of files) {
    const size = encodeUtf8(file.name)?.length ?? 0;
    if (size < 1 || size > MAX_NAME_SIZE) {
      throw new ProtocolError("invalid_name");
    }
    total += file.size;
  }
  if (total > MAX_FILES_SIZE) {
    throw new ProtocolError("files_too_large");
  }
}

export function encodeContent(content: NoteContent): Bytes {
  checkLimits(content.text, content.files.map((file) => ({ name: file.name, size: file.data.length })));
  const utf8 = new TextEncoder();
  const text = utf8.encode(content.text);
  const parts: Uint8Array[] = [u32(text.length), text, Uint8Array.of(content.files.length)];
  for (const file of content.files) {
    const name = utf8.encode(file.name);
    parts.push(u16(name.length), name, u32(file.data.length));
  }
  return concat(...parts, ...content.files.map((file) => file.data));
}

/** The files are views of the plaintext. */
export function decodeContent(plaintext: Bytes): NoteContent {
  const view = new DataView(plaintext.buffer, plaintext.byteOffset, plaintext.byteLength);
  let offset = 0;
  const take = (size: number): number => {
    if (size > plaintext.length - offset) {
      throw new ProtocolError("corrupt");
    }
    offset += size;
    return offset - size;
  };
  const takeText = (size: number): string => {
    const start = take(size);
    const text = decodeUtf8(plaintext.subarray(start, start + size));
    if (text === null) {
      throw new ProtocolError("corrupt");
    }
    return text;
  };

  const textSize = view.getUint32(take(4));
  if (textSize > MAX_TEXT_SIZE) {
    throw new ProtocolError("corrupt");
  }
  const text = takeText(textSize);
  const count = view.getUint8(take(1));
  if (count > MAX_FILES || (count === 0 && textSize === 0)) {
    throw new ProtocolError("corrupt");
  }
  const entries: { name: string; size: number }[] = [];
  let total = 0;
  for (let i = 0; i < count; i++) {
    const nameSize = view.getUint16(take(2));
    if (nameSize < 1 || nameSize > MAX_NAME_SIZE) {
      throw new ProtocolError("corrupt");
    }
    const name = takeText(nameSize);
    const size = view.getUint32(take(4));
    total += size;
    entries.push({ name, size });
  }
  if (total > MAX_FILES_SIZE || total !== plaintext.length - offset) {
    throw new ProtocolError("corrupt");
  }
  const files = entries.map(({ name, size }) => {
    const start = take(size);
    return { name, data: plaintext.subarray(start, start + size) };
  });
  return { text, files };
}

/** The iv must be fresh: one key encrypts once. Only sealContainer and tests call this. */
export async function encryptPlaintext(key: CryptoKey, id: Bytes, iv: Bytes, plaintext: Bytes): Promise<Bytes> {
  const sealed = await crypto.subtle.encrypt(algorithm(id, iv), key, plaintext);
  return concat(HEADER, iv, new Uint8Array(sealed));
}

export async function sealContainer(key: CryptoKey, id: Bytes, content: NoteContent): Promise<Bytes> {
  const iv = crypto.getRandomValues(new Uint8Array(IV_SIZE));
  return encryptPlaintext(key, id, iv, encodeContent(content));
}

/** Nothing of the content is returned unless all of it is authentic. */
export async function openContainer(key: CryptoKey, id: Bytes, container: Bytes): Promise<NoteContent> {
  if (container.length < MIN_CONTAINER_SIZE || container.length > MAX_CONTAINER_SIZE) {
    throw new ProtocolError("corrupt");
  }
  for (const [i, expected] of HEADER.entries()) {
    if (container[i] !== expected) {
      throw new ProtocolError(i < MAGIC_SIZE ? "corrupt" : "unsupported_version");
    }
  }
  const iv = container.subarray(HEADER.length, HEADER.length + IV_SIZE);
  let plaintext: ArrayBuffer;
  try {
    plaintext = await crypto.subtle.decrypt(algorithm(id, iv), key, container.subarray(HEADER.length + IV_SIZE));
  } catch {
    throw new ProtocolError("corrupt");
  }
  return decodeContent(new Uint8Array(plaintext));
}

function algorithm(id: Bytes, iv: Bytes): AesGcmParams {
  const additionalData = concat(new TextEncoder().encode("sweepy/v1/container"), id, HEADER);
  return { name: "AES-GCM", iv, additionalData, tagLength: 128 };
}

function u16(n: number): Bytes {
  return Uint8Array.of(n >> 8, n);
}

function u32(n: number): Bytes {
  return Uint8Array.of(n >> 24, n >> 16, n >> 8, n);
}
