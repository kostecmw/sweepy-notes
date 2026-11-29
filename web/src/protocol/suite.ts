// The tests of the protocol. They run in Node.js and in browsers, so they use neither's API.
import { type Bytes, concat, decodeBase64url, decodeUtf8, encodeBase64url, encodeUtf8 } from "./bytes.ts";
import {
  IV_SIZE, MAX_CONTAINER_SIZE, MAX_FILES, MAX_FILES_SIZE, MAX_NAME_SIZE, MAX_TEXT_SIZE, MIN_CONTAINER_SIZE,
  type NoteContent, checkLimits, decodeContent, encodeContent, encryptPlaintext, openContainer, sealContainer,
} from "./container.ts";
import { ProtocolError, type ProtocolErrorCode } from "./errors.ts";
import { accessHash, accessToken, deriveEncryptionKey } from "./keys.ts";
import { type Link, buildLink, parseLink } from "./links.ts";
import { openNote, sealNote } from "./note.ts";
import vectors from "./vectors.json" with { type: "json" };

type Vector = (typeof vectors)[number];

export const tests = new Map<string, () => void | Promise<void>>();

function check(condition: boolean, message: string): asserts condition {
  if (!condition) {
    throw new Error(message);
  }
}

function equal(got: unknown, want: unknown, what: string): void {
  check(got === want, `${what}: got ${String(got)}, want ${String(want)}`);
}

async function fails(code: ProtocolErrorCode, what: string, action: () => unknown): Promise<void> {
  let result: unknown;
  try {
    await action();
    result = "success";
  } catch (error) {
    result = error instanceof ProtocolError ? error.code : error;
    check(!(error instanceof ProtocolError) || error.message === error.code, `${what}: the message has details`);
  }
  equal(result, code, what);
}

function hex(bytes: Uint8Array): string {
  return Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
}

function unhex(text: string): Bytes {
  return new Uint8Array((text.match(/../g) ?? []).map((pair) => parseInt(pair, 16)));
}

function utf8(bytes: Uint8Array): string {
  const text = decodeUtf8(bytes);
  check(text !== null, "malformed UTF-8 in a vector");
  return text;
}

function same(a: Uint8Array, b: Uint8Array): boolean {
  return a.length === b.length && a.every((byte, i) => byte === b[i]);
}

function sameContent(got: NoteContent, want: NoteContent, what: string): void {
  check(got.text === want.text, `${what}: text differs`);
  equal(got.files.length, want.files.length, `${what}: files`);
  for (const [i, file] of want.files.entries()) {
    check(got.files[i]?.name === file.name, `${what}: name ${i} differs`);
    check(same(got.files[i]?.data ?? new Uint8Array(1), file.data), `${what}: file ${i} differs`);
  }
}

function vectorContent(v: Vector): NoteContent {
  return {
    text: utf8(unhex(v.text)),
    files: v.files.map((file) => ({ name: utf8(unhex(file.name)), data: unhex(file.data) })),
  };
}

function first(): Vector {
  const v = vectors[0];
  check(v !== undefined, "no vectors");
  return v;
}

/** Random bytes of any size: getRandomValues gives at most 64 KiB at once. */
function randomBytes(size: number): Bytes {
  const out = new Uint8Array(size);
  for (let i = 0; i < size; i += 65536) {
    crypto.getRandomValues(out.subarray(i, i + 65536));
  }
  return out;
}

function largest(): NoteContent {
  const data = randomBytes(MAX_FILES_SIZE);
  const part = Math.floor(MAX_FILES_SIZE / MAX_FILES);
  return {
    text: "ю".repeat(MAX_TEXT_SIZE / 2),
    files: Array.from({ length: MAX_FILES }, (_, i) => ({
      name: "n".repeat(MAX_NAME_SIZE - 1) + String(i),
      data: data.subarray(i * part, i === MAX_FILES - 1 ? MAX_FILES_SIZE : (i + 1) * part),
    })),
  };
}

// Vectors, which an independent implementation in Go computes as well

for (const v of vectors) {
  tests.set(`vector: ${v.name}`, async () => {
    const id = unhex(v.id);
    const s = unhex(v.s);
    const m = unhex(v.m);
    const content = vectorContent(v);

    equal(buildLink("", { kind: "read", id, secret: s }), v.read_link, "read link");
    equal(buildLink("", { kind: "manage", id, secret: m }), v.manage_link, "manage link");
    equal(await accessToken("read", id, s), encodeBase64url(unhex(v.read_token)), "R");
    equal(await accessToken("manage", id, m), encodeBase64url(unhex(v.manage_token)), "T");
    equal(await accessHash("read", id, s), encodeBase64url(unhex(v.read_hash)), "hash of R");
    equal(await accessHash("manage", id, m), encodeBase64url(unhex(v.manage_hash)), "hash of T");

    const plaintext = encodeContent(content);
    equal(hex(plaintext), v.plaintext, "plaintext");
    sameContent(decodeContent(plaintext), content, "decoded plaintext");
    const container = await encryptPlaintext(await deriveEncryptionKey(id, s, "encrypt"), id, unhex(v.iv), plaintext);
    equal(hex(container), v.container, "container");
    sameContent(await openNote({ kind: "read", id, secret: s }, container), content, "opened container");
  });
}

tests.set("there are enough vectors", () => {
  check(vectors.length >= 7, "vectors are missing");
});

// Round trips

tests.set("a sealed note opens through its link", async () => {
  const content = { text: "secret \u{1f98a}", files: [{ name: "a", data: randomBytes(1000) }, { name: "b", data: new Uint8Array(0) }] };
  const note = await sealNote(content);
  const url = new URL(buildLink("https://public.example", note.readLink));
  equal(url.pathname, `/n/${note.id}`, "path");
  equal(url.hash.length, 1 + 46, "fragment length");
  sameContent(await openNote(parseLink(url), note.container), content, "content");
});

tests.set("the largest container", async () => {
  const content = largest();
  const note = await sealNote(content);
  equal(note.container.length, MAX_CONTAINER_SIZE, "size");
  sameContent(await openNote(note.readLink, note.container), content, "content");
  for (const i of [0, 4, 5, 16, 17, 1_000_000, MAX_CONTAINER_SIZE - 17, MAX_CONTAINER_SIZE - 1]) {
    const damaged = note.container.slice();
    damaged[i]! ^= 1;
    await fails(i === 4 ? "unsupported_version" : "corrupt", `byte ${i}`, () => openNote(note.readLink, damaged));
  }
});

tests.set("one file of the largest size", async () => {
  const content = { text: "", files: [{ name: "f", data: randomBytes(MAX_FILES_SIZE) }] };
  const note = await sealNote(content);
  sameContent(await openNote(note.readLink, note.container), content, "content");
});

tests.set("the hashes of a sealed note belong to its links", async () => {
  const note = await sealNote({ text: "x", files: [] });
  for (const [link, want] of [[note.readLink, note.readHash], [note.manageLink, note.manageHash]] as const) {
    const token = decodeBase64url(await accessToken(link.kind, link.id, link.secret), 32);
    check(token !== null, "malformed token");
    equal(encodeBase64url(new Uint8Array(await crypto.subtle.digest("SHA-256", token))), want, `${link.kind} hash`);
  }
  equal(note.readLink.kind + note.manageLink.kind, "readmanage", "kinds");
  check(!same(note.readLink.secret, note.manageLink.secret), "S and M are equal");
});

tests.set("the smallest container", async () => {
  const note = await sealNote({ text: "x", files: [] });
  equal(note.container.length, MIN_CONTAINER_SIZE, "size");
  sameContent(await openNote(note.readLink, note.container), { text: "x", files: [] }, "content");
});

tests.set("a view with an offset is opened", async () => {
  const note = await sealNote({ text: "offset", files: [{ name: "f", data: Uint8Array.of(1, 2) }] });
  const padded = concat(randomBytes(7), note.container, randomBytes(3));
  const opened = await openNote(note.readLink, padded.subarray(7, 7 + note.container.length));
  equal(opened.text, "offset", "text");
  sameContent(decodeContent(concat(randomBytes(3), unhex(first().plaintext)).subarray(3)), vectorContent(first()), "plaintext");
});

tests.set("a note never repeats its secrets", async () => {
  const seen = new Set<string>();
  const positions = new Map<string, Set<number>>();
  for (let i = 0; i < 20; i++) {
    const note = await sealNote({ text: "same", files: [] });
    const iv = note.container.subarray(5, 5 + IV_SIZE);
    const values = [note.readLink.secret, note.manageLink.secret, note.readLink.id, iv];
    const sizes = [32, 32, 16, 12];
    for (const [j, value] of values.entries()) {
      equal(value.length, sizes[j], "size");
      for (const [k, byte] of value.entries()) {
        const at = `value ${j}, byte ${k}`;
        positions.set(at, (positions.get(at) ?? new Set()).add(byte));
      }
      seen.add(hex(value));
    }
    seen.add(note.readHash).add(note.manageHash);
    check(same(note.readLink.id, note.manageLink.id), "the links are of different notes");
  }
  equal(seen.size, 20 * 6, "different values");
  for (const [at, bytes] of positions) {
    // Fewer than 5 different bytes in 20 tries have a probability below 1e-25.
    check(bytes.size >= 5, `${at} is not random`);
  }
});

tests.set("the container shows neither content nor secrets", async () => {
  const note = await sealNote({ text: "plain text to look for", files: [{ name: "file name to look for", data: new Uint8Array(100) }] });
  const inside = hex(note.container);
  for (const text of ["plain text", "file name"]) {
    check(!inside.includes(hex(new TextEncoder().encode(text))), text);
  }
  check(!inside.includes("00".repeat(30)), "file data");
  for (const secret of [note.readLink.secret, note.manageLink.secret]) {
    check(!inside.includes(hex(secret.subarray(0, 8))), "secret");
  }
  const request = JSON.stringify([note.id, note.readHash, note.manageHash]);
  for (const secret of [
    encodeBase64url(note.readLink.secret), encodeBase64url(note.manageLink.secret),
    await accessToken("read", note.readLink.id, note.readLink.secret),
    await accessToken("manage", note.manageLink.id, note.manageLink.secret),
  ]) {
    check(!request.includes(secret), "the request of creation has a secret");
  }
});

tests.set("keys cannot be exported and have one use", async () => {
  const v = first();
  for (const usage of ["encrypt", "decrypt"] as const) {
    const key = await deriveEncryptionKey(unhex(v.id), unhex(v.s), usage);
    equal(key.extractable, false, "extractable");
    equal(key.usages.join(), usage, "usages");
  }
});

// Authentication

tests.set("any changed bit of the container is refused", async () => {
  const v = first();
  const container = unhex(v.container);
  const key = await deriveEncryptionKey(unhex(v.id), unhex(v.s), "decrypt");
  for (let i = 0; i < container.length; i++) {
    for (let bit = 0; bit < 8; bit++) {
      const damaged = container.slice();
      damaged[i]! ^= 1 << bit;
      await fails(i === 4 ? "unsupported_version" : "corrupt", `bit ${bit} of byte ${i}`, () => openContainer(key, unhex(v.id), damaged));
    }
  }
});

tests.set("a container of another size is refused", async () => {
  const v = first();
  const container = unhex(v.container);
  const key = await deriveEncryptionKey(unhex(v.id), unhex(v.s), "decrypt");
  for (let size = 0; size < container.length; size++) {
    await fails("corrupt", `${size} bytes`, () => openContainer(key, unhex(v.id), container.slice(0, size)));
  }
  await fails("corrupt", "one byte more", () => openContainer(key, unhex(v.id), concat(container, Uint8Array.of(0))));
  await fails("corrupt", "one byte less at the start", () => openContainer(key, unhex(v.id), container.slice(1)));
  await fails("corrupt", "above the limit", () => openContainer(key, unhex(v.id), concat(container, new Uint8Array(MAX_CONTAINER_SIZE + 1 - container.length))));
});

tests.set("a wrong key or identifier is refused", async () => {
  const v = first();
  const container = unhex(v.container);
  const link: Link = { kind: "read", id: unhex(v.id), secret: unhex(v.s) };
  equal((await openNote(link, container)).text, "hi", "control");
  for (let i = 0; i < 32; i++) {
    const secret = unhex(v.s);
    secret[i]! ^= 1;
    await fails("corrupt", `byte ${i} of S`, () => openNote({ ...link, secret }, container));
  }
  for (let i = 0; i < 16; i++) {
    const id = unhex(v.id);
    id[i]! ^= 1;
    await fails("corrupt", `byte ${i} of id`, () => openNote({ ...link, id }, container));
    // The identifier is authenticated itself, not only through the key.
    const key = await deriveEncryptionKey(link.id, link.secret, "decrypt");
    await fails("corrupt", `byte ${i} of id with the right key`, () => openContainer(key, id, container));
  }
  await fails("corrupt", "M instead of S", () => openNote({ ...link, secret: unhex(v.m) }, container));
  await fails("invalid_link", "manage link", () => openNote({ ...link, kind: "manage" }, container));
  const other = await sealNote({ text: "other", files: [] });
  await fails("corrupt", "container of another note", () => openNote(link, other.container));
});

tests.set("a newer container version is named", async () => {
  const v = first();
  const key = await deriveEncryptionKey(unhex(v.id), unhex(v.s), "decrypt");
  for (const version of [0, 2, 255]) {
    const container = unhex(v.container);
    container[4] = version;
    await fails("unsupported_version", `version ${version}`, () => openContainer(key, unhex(v.id), container));
  }
});

tests.set("tokens depend on every input", async () => {
  const v = first();
  const id = unhex(v.id);
  const s = unhex(v.s);
  const otherID = unhex(v.id);
  otherID[0]! ^= 1;
  const values = [
    await accessToken("read", id, s), await accessToken("manage", id, s),
    await accessToken("read", otherID, s), await accessToken("read", id, unhex(v.m)),
    await accessHash("read", id, s), encodeBase64url(s), encodeBase64url(unhex(v.container_key)),
  ];
  equal(new Set(values).size, values.length, "different values");
});

// Structure of an authentic plaintext

tests.set("a malformed plaintext is refused", async () => {
  const text = (size: number, bytes: string) => size.toString(16).padStart(8, "0") + bytes;
  const name = (size: number, bytes: string, data: number) =>
    size.toString(16).padStart(4, "0") + bytes + data.toString(16).padStart(8, "0");
  const one = text(1, "78");
  const bad: Record<string, string> = {
    "nothing": "",
    "cut length": "000000",
    "no file count": one,
    "nothing inside": text(0, "") + "00",
    "text longer than the plaintext": text(5, "78") + "00",
    "text of 4 GiB": "ffffffff" + "7800",
    "malformed text": text(1, "ff") + "00",
    "overlong text": text(2, "c080") + "00",
    "surrogate in text": text(3, "eda080") + "00",
    "cut character": text(1, "d0") + "00",
    "byte left": one + "0000",
    "fewer entries": one + "02" + name(1, "61", 0),
    "empty name": one + "01" + name(0, "", 0),
    "name of 256 bytes": one + "01" + name(256, "61".repeat(256), 0),
    "name longer than the plaintext": one + "01" + name(9, "61", 0),
    "malformed name": one + "01" + name(1, "ff", 0),
    "cut size": one + "01" + "000161" + "000000",
    "file longer than the data": one + "01" + name(1, "61", 2) + "00",
    "file shorter than the data": one + "01" + name(1, "61", 1) + "0000",
    "file of 4 GiB": one + "01" + name(1, "61", 0xffffffff) + "00",
    "sizes that wrap around": one + "02" + name(1, "61", 0xffffffff) + name(1, "62", 2) + "00",
    "11 files": one + "0b" + name(1, "61", 0).repeat(11),
    "255 files": one + "ff" + name(1, "61", 0).repeat(255),
    "text above the limit": text(MAX_TEXT_SIZE + 1, "78".repeat(MAX_TEXT_SIZE + 1)) + "00",
  };
  const v = first();
  const id = unhex(v.id);
  const key = await deriveEncryptionKey(id, unhex(v.s), "encrypt");
  for (const [what, bytes] of Object.entries(bad)) {
    await fails("corrupt", what, () => decodeContent(unhex(bytes)));
    const container = await encryptPlaintext(key, id, randomBytes(IV_SIZE), unhex(bytes));
    await fails("corrupt", `${what}, sealed`, () => openNote({ kind: "read", id, secret: unhex(v.s) }, container));
  }
  equal(decodeContent(unhex(one + "00")).text, "x", "control");
  const tooLarge = concat(unhex(one + "01" + name(1, "61", MAX_FILES_SIZE + 1)), new Uint8Array(MAX_FILES_SIZE + 1));
  await fails("corrupt", "files above the limit", () => decodeContent(tooLarge));
});

// Limits of the author

tests.set("limits of the content", async () => {
  const file = (size: number, name = "f") => ({ name, size });
  const good: [string, { name: string; size: number }[]][] = [
    ["x", []],
    ["", [file(0)]],
    ["x".repeat(MAX_TEXT_SIZE), []],
    ["ю".repeat(MAX_TEXT_SIZE / 2), []],
    ["\u{1f98a}".repeat(MAX_TEXT_SIZE / 4), []],
    ["", [file(MAX_FILES_SIZE)]],
    ["", [file(MAX_FILES_SIZE - 1), file(1)]],
    ["", Array.from({ length: MAX_FILES }, () => file(1))],
    ["", [file(1, "n".repeat(MAX_NAME_SIZE))]],
  ];
  for (const [text, files] of good) {
    checkLimits(text, files);
  }
  const bad: [ProtocolErrorCode, string, { name: string; size: number }[]][] = [
    ["empty", "", []],
    ["text_too_large", "x".repeat(MAX_TEXT_SIZE + 1), []],
    ["text_too_large", "ю".repeat(MAX_TEXT_SIZE / 2) + "x", []],
    ["text_too_large", "\u{1f98a}".repeat(MAX_TEXT_SIZE / 4) + "x", []],
    ["invalid_text", "a\ud800", []],
    ["invalid_text", "\udc00a", []],
    ["files_too_large", "", [file(MAX_FILES_SIZE + 1)]],
    ["files_too_large", "", [file(MAX_FILES_SIZE), file(1)]],
    ["too_many_files", "", Array.from({ length: MAX_FILES + 1 }, () => file(1))],
    ["invalid_name", "", [file(1, "")]],
    ["invalid_name", "", [file(1, "n".repeat(MAX_NAME_SIZE + 1))]],
    ["invalid_name", "", [file(1, "я".repeat(128))]],
    ["invalid_name", "", [file(1, "a\ud800")]],
  ];
  for (const [code, text, files] of bad) {
    await fails(code, `${text.length} characters, ${files.length} files`, () => checkLimits(text, files));
    if (code !== "files_too_large") {
      await fails(code, "encoding", () => encodeContent({ text, files: files.map((f) => ({ name: f.name, data: new Uint8Array(1) })) }));
    }
  }
  await fails("files_too_large", "encoding", () => encodeContent({ text: "", files: [{ name: "f", data: new Uint8Array(MAX_FILES_SIZE + 1) }] }));
  const key = await deriveEncryptionKey(randomBytes(16), randomBytes(32), "encrypt");
  await fails("empty", "sealing", () => sealContainer(key, randomBytes(16), { text: "", files: [] }));
});

// Links and encodings

tests.set("a malformed link is refused", async () => {
  const id = "AAECAwQFBgcICQoLDA0ODw";
  const secret = "ICEiIyQlJicoKSorLC0uLzAxMjM0NTY3ODk6Ozw9Pj8";
  const link = parseLink({ pathname: `/n/${id}`, hash: `#v1.${secret}` });
  equal(link.kind, "read", "kind");
  equal(hex(link.id), first().id, "id");
  equal(hex(link.secret), first().s, "secret");
  equal(parseLink({ pathname: `/m/${id}`, hash: `#v1.${secret}` }).kind, "manage", "kind");

  const hashes = [
    "", "#", "#v1", "#v1.", `#${secret}`, `#v1${secret}`, `v1.${secret}`, `#V1.${secret}`, `#v01.${secret}`, `#v0.${secret}`, `#v.${secret}`,
    `#x#v1.${secret}`, `#v1.${secret}=`, `#v1.${secret}A`, `#v1. ${secret.slice(1)}`, `#v1.${secret} `, `#v1.${secret}\n`, `#v1.${secret.slice(0, 42)}\n`,
    `#v1.${secret.slice(0, 42)}9`, `#v1.${secret.slice(0, 42)}+`, `#v1.${secret.slice(0, 42)}/`, `#v1.${secret.slice(0, 40)}%41`,
    `#v1.${secret.slice(0, 42)}я`, ...Array.from({ length: secret.length }, (_, i) => `#v1.${secret.slice(0, i)}`),
  ];
  for (const hash of hashes) {
    await fails("invalid_link", `fragment ${JSON.stringify(hash)}`, () => parseLink({ pathname: `/n/${id}`, hash }));
  }
  for (const hash of [`#v2.${secret}`, "#v2.", "#v10.x", `#v11.${secret}`]) {
    await fails("unsupported_version", hash, () => parseLink({ pathname: `/n/${id}`, hash }));
  }
  const paths = [
    "", "/", "/n", "/n/", `/${id}`, `/x/${id}`, `/N/${id}`, `/n/${id}/`, `/n/${id}/x`, `//n/${id}`, `/a/n/${id}`, `/n/${id}A`, `/n/${id.slice(1)}`,
    "/n/AAECAwQFBgcICQoLDA0ODx", `/n/${id.slice(0, 21)}=`, `/n/${id.slice(0, 21)}%`, `/n/${id}\n`,
  ];
  for (const pathname of paths) {
    await fails("invalid_link", `path ${JSON.stringify(pathname)}`, () => parseLink({ pathname, hash: `#v1.${secret}` }));
  }
});

tests.set("base64url has one spelling per value", () => {
  for (let size = 0; size < 70; size++) {
    const bytes = randomBytes(size);
    const text = encodeBase64url(bytes);
    // An independent encoder
    equal(text, btoa(String.fromCharCode(...bytes)).replaceAll("+", "-").replaceAll("/", "_").replaceAll("=", ""), "text");
    const back = decodeBase64url(text, size);
    check(back !== null && same(back, bytes), `${size} bytes`);
    check(decodeBase64url(text, size + 1) === null, "longer");
    check(size === 0 || decodeBase64url(text, size - 1) === null, "shorter");
  }
  let accepted = 0;
  for (let code = 0; code < 0x300; code++) {
    const text = "AAECAwQFBgcICQoLDA0OD" + String.fromCharCode(code);
    const bytes = decodeBase64url(text, 16);
    if (bytes !== null) {
      accepted++;
      equal(encodeBase64url(bytes), text, "spelling");
    }
  }
  equal(accepted, 4, "accepted last characters");
});

tests.set("UTF-8 is strict", () => {
  equal(decodeUtf8(Uint8Array.of(0xef, 0xbb, 0xbf, 0x61)), "\ufeffa", "byte order mark");
  for (const bytes of [[0xff], [0xc0, 0x80], [0xed, 0xa0, 0x80], [0xd0], [0xf4, 0x90, 0x80, 0x80]]) {
    equal(decodeUtf8(Uint8Array.from(bytes)), null, String(bytes));
  }
  equal(encodeUtf8("\u{1f98a}")?.length, 4, "pair of surrogates");
  equal(encodeUtf8("\udd8a\ud83e"), null, "wrong order");
});
