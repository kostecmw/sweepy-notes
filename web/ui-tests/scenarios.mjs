import assert from "node:assert/strict";
import { createHash, randomBytes } from "node:crypto";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { download, message, read, readContent, visible } from "./session.mjs";

export const scenarios = new Map();

const MAX_FILES_SIZE = 26_214_400;
const unavailable = { status: 404, headers: { "Content-Type": "application/json" }, body: '{"error":"unavailable"}' };
const json = (status, body, headers = {}) => ({ status, headers: { "Content-Type": "application/json", ...headers }, body: JSON.stringify(body) });
const marker = () => `marker-${randomBytes(12).toString("hex")}`;
const sha = (data) => createHash("sha256").update(data).digest("hex");
const on = (operation, fault) => {
  let done = false;
  return (record) => {
    if (!done && (operation === "PUT" ? record.method === "PUT" : record.url.endsWith(`/${operation}`))) {
      done = true;
      return fault;
    }
    return undefined;
  };
};

scenarios.set("author and recipient", async (s) => {
  const note = {
    text: `${marker()}\n  второй \u{1f98a} <img src=x onerror="document.title='broken'">\n`,
    files: [
      { name: `${marker()}.html`, data: `<script>document.title="broken"</script>${marker()}` },
      { name: "‮gpj.\u0001exe", data: randomBytes(70_000) },
      { name: "empty", data: "" },
    ],
  };
  const author = await s.create(note);
  assert.deepEqual(s.calls(), ["PUT"]);
  assert.match(await author.page.locator("#links-expiry").textContent(), /^Expires in (5 minutes|4 minutes \d+ seconds), on /);
  assert.equal(new URL(author.read).hash.length, 47);
  assert.notEqual(new URL(author.read).hash, new URL(author.manage).hash);
  assert.equal(await author.page.locator("#text").inputValue(), "", "the text stays in the form");

  const manager = await s.open(author.manage);
  await visible(manager, "view-manage");
  assert.equal(await manager.locator("#manage-title").textContent(), "Available");

  const recipient = await s.open(author.read);
  await visible(recipient, "view-read");
  assert.match(await recipient.locator("#read-remaining").textContent(), /^Expires in /);
  assert.match(await recipient.locator("#view-read").textContent(), /only once.*connection.*messenger/s);
  await recipient.reload();
  await visible(recipient, "view-read");
  assert.deepEqual(s.calls(), ["PUT", "status", "status", "status"], "opening a link must not read");

  assert.equal(await readContent(recipient), note.text);
  assert.equal(await recipient.locator("#content-text *").count(), 0, "the text became elements");
  assert.equal(await recipient.title(), "Note – Sweepy Notes");
  const names = [note.files[0].name, "gpj.exe", "empty"];
  assert.deepEqual(await recipient.locator("#content-files bdi").allTextContents(), names);
  const url = recipient.url();
  for (const [i, file] of note.files.entries()) {
    const got = await download(recipient, i);
    assert.equal(got.name, names[i]);
    assert.equal(sha(got.data), sha(file.data));
  }
  assert.equal((await download(recipient, 0)).name, names[0], "a download can be repeated");
  assert.equal(recipient.url(), url);
  assert.equal(s.pages.length, 3, "a file was opened");

  const second = await s.open(author.read);
  assert.match(await message(second, "Already opened"), /^Opened on .*does not prove/);
  await manager.getByRole("button", { name: "Refresh" }).click();
  await manager.locator("#manage-title", { hasText: "Already opened" }).waitFor();
  assert.equal(await manager.getByRole("button", { name: "Revoke" }).count(), 0);
  assert.deepEqual(s.calls("read"), ["read"]);
  const { headers, body } = s.service.records.find((r) => r.url.endsWith("/read"));
  assert.equal(body.length, 0);
  assert.ok(!headers.some((h) => /^(referer|cookie)$/i.test(h)), "headers of the read request");
});

scenarios.set("text only and file only", async (s) => {
  const text = { text: "﻿ x " };
  const a = await s.create(text);
  const reader = await s.open(a.read);
  assert.equal(await readContent(reader), text.text);
  assert.ok(await reader.locator("#content-files-part").isHidden());
  const file = { files: [{ name: "a", data: "1" }] };
  const b = await s.create(file);
  const second = await s.open(b.read);
  await readContent(second);
  assert.ok(await second.locator("#content-text-part").isHidden());
  assert.equal((await download(second, 0)).data.toString(), "1");
});

scenarios.set("limits that are accepted", async (s) => {
  const data = randomBytes(MAX_FILES_SIZE);
  const part = MAX_FILES_SIZE / 10;
  const note = {
    text: "ю".repeat(2048),
    files: Array.from({ length: 10 }, (_, i) => ({ name: `${"n".repeat(250)}.${i}`, data: data.subarray(i * part, (i + 1) * part) })),
  };
  const author = await s.create(note);
  assert.equal(s.put().body.length, 33 + 4 + 4096 + 1 + 10 * (2 + 252 + 4) + MAX_FILES_SIZE);
  const recipient = await s.open(author.read);
  assert.equal(await readContent(recipient), note.text);
  for (const i of [0, 9]) {
    assert.equal(sha((await download(recipient, i)).data), sha(note.files[i].data));
  }
});

scenarios.set("limits that are refused", async (s) => {
  const page = await s.openForm();
  const refused = async (note, pattern) => {
    await s.fill(page, { ttl: 300, ...note });
    await s.submit(page);
    await page.locator("#form-error", { hasText: pattern }).waitFor({ state: "visible" });
    await visible(page, "view-form");
    for (let left = await page.getByRole("button", { name: /^Remove/ }).count(); left > 0; left--) {
      await page.getByRole("button", { name: /^Remove/ }).first().click();
    }
  };
  await refused({}, "Enter a text or add a file");
  await s.fill(page, { text: "ю".repeat(2048) });
  assert.equal(await page.locator("#text-size").textContent(), "4096 / 4096 bytes");
  await refused({ text: `${"ю".repeat(2048)}x` }, "too long by 1 byte");
  assert.equal(await page.locator("#text-size.over").textContent(), "4097 / 4096 bytes");
  await refused({ files: Array.from({ length: 11 }, (_, i) => ({ name: String(i), data: "x" })) }, "up to 10 files");
  await refused({ files: [{ name: "a", data: Buffer.alloc(MAX_FILES_SIZE) }, { name: "b", data: "x" }] }, "exceed 25 MiB by 1 byte");
  await refused({ files: [{ name: "я".repeat(128), data: "x" }] }, "too long");
  for (const ttl of ["", "0", "-1", "1.5", "1e3", "x"]) {
    await refused({ text: "x", ttl }, "whole number");
  }
  await refused({ text: "x", ttl: "999999999999", unit: "days" }, "too long");
  assert.deepEqual(s.calls(), [], "refused notes were sent");
  // The same form still works.
  await s.fill(page, { text: "now fine", ttl: 2, unit: "days" });
  await s.submit(page);
  await s.links(page, {});
  const { headers } = s.put();
  assert.equal(headers[headers.findIndex((h) => h.toLowerCase() === "sweepy-ttl") + 1], "172800");
});

scenarios.set("the longest lifetime", async (s) => {
  const ttl = 253_402_300_799 - Math.floor(Date.now() / 1000) - 60;
  const author = await s.create({ text: "x", ttl });
  assert.match(await author.page.locator("#links-expiry").textContent(), /^Expires in 29\d{5} days/);
  await visible(await s.open(author.read), "view-read");
  // The server has the last word about the end of the range.
  const page = await s.openForm();
  await page.evaluate(() => {
    Date.now = () => 0;
  });
  await s.fill(page, { text: "x", ttl: 253_000_000_000 });
  await s.submit(page);
  await page.locator("#form-error", { hasText: "does not accept this lifetime" }).waitFor();
});

scenarios.set("files are added and removed one by one", async (s) => {
  const page = await s.openForm();
  await s.fill(page, { files: [{ name: "a", data: "1" }] });
  await s.fill(page, { files: [{ name: "b", data: "22" }, { name: "c", data: "3" }] });
  await page.getByRole("button", { name: "Remove a" }).click();
  await page.getByRole("button", { name: "Remove c" }).click();
  await s.fill(page, { files: [{ name: "a", data: "4444" }] });
  assert.match(await page.locator("#file-total").textContent(), /^2 \/ 10 files, 6 bytes/);
  await s.submit(page);
  const { read: link } = await s.links(page, {});
  const recipient = await s.open(link);
  await readContent(recipient);
  assert.deepEqual(await recipient.locator("#content-files bdi").allTextContents(), ["b", "a"]);
  assert.equal((await download(recipient, 1)).data.toString(), "4444");
});

scenarios.set("a file that changes after it was chosen", async (s) => {
  const dir = await mkdtemp(join(tmpdir(), "sweepy-file-"));
  try {
    const path = join(dir, "changing.txt");
    await writeFile(path, "before");
    const page = await s.openForm();
    await page.locator("#files").setInputFiles(path);
    await writeFile(path, "a longer content");
    await s.submit(page);
    await page.locator("#form-error", { hasText: /“changing.txt” (cannot be read|has changed)/ }).waitFor();
    assert.deepEqual(s.calls(), []);
  } finally {
    await rm(dir, { recursive: true });
  }
});

scenarios.set("expiry is shown without a reload", async (s) => {
  const author = await s.create({ text: "x", ttl: 3 });
  const recipient = await s.open(author.read);
  await visible(recipient, "view-read");
  const manager = await s.open(author.manage);
  await visible(manager, "view-manage");
  assert.match(await message(recipient, "Expired"), /^Expired on .*deleted/);
  await manager.locator("#manage-title", { hasText: "Expired" }).waitFor();
  await author.page.locator("#links-expiry", { hasText: /^Expired on/ }).waitFor();
  assert.deepEqual(s.calls("read"), []);
});

scenarios.set("revocation", async (s) => {
  const author = await s.create({ text: "x" });
  const recipient = await s.open(author.read);
  await visible(recipient, "view-read");
  const manager = await s.open(author.manage);
  await manager.getByRole("button", { name: "Revoke" }).click();
  await manager.getByRole("button", { name: "Cancel" }).click();
  assert.deepEqual(s.calls("revoke"), []);
  await manager.getByRole("button", { name: "Revoke" }).click();
  await manager.getByRole("button", { name: "Revoke the note" }).click();
  await manager.locator("#manage-title", { hasText: "Revoked by the author" }).waitFor();
  // The recipient has the old status on the screen.
  await read(recipient);
  await message(recipient, "Revoked by the author");
});

scenarios.set("revocation after reading", async (s) => {
  const author = await s.create({ text: "x" });
  const manager = await s.open(author.manage);
  await visible(manager, "view-manage");
  await readContent(await s.open(author.read));
  await manager.getByRole("button", { name: "Revoke" }).click();
  await manager.getByRole("button", { name: "Revoke the note" }).click();
  await manager.locator("#manage-error", { hasText: "could not be revoked" }).waitFor();
  assert.equal(await manager.locator("#manage-title").textContent(), "Already opened");
});

scenarios.set("other states", async (s) => {
  const author = await s.create({ text: "x" });
  const closed = { state: "closed", server_time: 1_800_000_000, expires_at: 1_800_000_300, ended_at: 1_800_000_000 };
  s.onPublic((r) => (r.url.endsWith("/status") ? json(200, closed) : undefined));
  await message(await s.open(author.read), "Closed by the administrator");
  const manager = await s.open(author.manage);
  await manager.locator("#manage-title", { hasText: "Closed by the administrator" }).waitFor();
});

scenarios.set("a malformed link requests nothing", async (s) => {
  const author = await s.create({ text: "x" });
  for (const link of [author.read, author.manage]) {
    const cut = link.slice(0, -1);
    const bad = [link.split("#")[0], `${link.split("#")[0]}#`, cut, `${link}.`, link.replace("#v1.", "#v2."), link.replace("#v1.", "#"),
      link.replace(/\/([nm])\/./, "/$1/")];
    for (const url of bad) {
      const page = await s.open(url);
      await message(page, "Note is unavailable");
      await page.close();
    }
  }
  assert.deepEqual(s.calls("status", "read", "revoke"), []);
  // The corrected link differs in the fragment only.
  const page = await s.open(author.read.slice(0, -5));
  await message(page, "Note is unavailable");
  await page.goto(author.read);
  assert.equal(await readContent(page), "x");
});

scenarios.set("a wrong link does not consume the note", async (s) => {
  const author = await s.create({ text: "x" });
  const flip = (c) => (c === "A" ? "B" : "A");
  const changed = author.read.replace(/(#v1\.)(.)/, (_, prefix, c) => prefix + flip(c));
  const otherID = author.read.replace(/(\/n\/)(.)/, (_, prefix, c) => prefix + flip(c));
  const { hash } = new URL(author.manage);
  for (const url of [changed, otherID, author.read.split("#")[0] + hash, author.manage.split("#")[0] + new URL(author.read).hash]) {
    await message(await s.open(url), "Note is unavailable");
  }
  // The manage secret on the page of the recipient gives a token of another kind, so no reading.
  assert.deepEqual(s.calls("read"), []);
  assert.equal(await readContent(await s.open(author.read)), "x");
});

scenarios.set("a browser without Web Crypto requests nothing", async (s) => {
  const author = await s.create({ text: "x" });
  const before = s.calls().length;
  for (const breakIt of [
    () => Object.defineProperty(Crypto.prototype, "subtle", { get: () => undefined }),
    () => Object.defineProperty(window, "isSecureContext", { get: () => false }),
    () => {
      SubtleCrypto.prototype.decrypt = () => Promise.reject(new Error("not supported"));
    },
  ]) {
    const page = await s.visitor();
    await page.addInitScript(breakIt);
    await page.goto(author.read);
    assert.match(await message(page, "This browser cannot open the note"), /not opened/);
    await page.goto(author.manage);
    await message(page, "This browser cannot open the note");
    await page.goto(s.service.create);
    await message(page, "Notes cannot be created here");
  }
  assert.equal(s.calls().length, before);
  await visible(await s.open(author.read), "view-read");
});

scenarios.set("an impatient recipient reads once", async (s) => {
  const author = await s.create({ text: "patience" });
  let go;
  const wait = new Promise((resolve) => {
    go = resolve;
  });
  s.onPublic((r) => (r.url.endsWith("/read") ? { wait } : undefined));
  const page = await s.open(author.read);
  await visible(page, "view-read");
  await page.evaluate(() => {
    const button = document.getElementById("read");
    button.click();
    button.click();
    button.dispatchEvent(new MouseEvent("click"));
  });
  await visible(page, "view-progress");
  go();
  await visible(page, "view-content");
  assert.deepEqual(s.calls("read"), ["read"]);
  assert.equal(await page.locator("#content-text").textContent(), "patience");
});

scenarios.set("two recipients at the same time", async (s) => {
  const author = await s.create({ text: "only one" });
  const pages = [await s.open(author.read), await s.open(author.read)];
  await Promise.all(pages.map((page) => read(page)));
  await Promise.all(pages.map((page) => page.locator("#view-content:visible, #view-message:visible").waitFor()));
  const opened = await Promise.all(pages.map((page) => page.locator("#view-content").isVisible()));
  assert.equal(opened.filter(Boolean).length, 1);
  await message(pages[opened.indexOf(false)], "Already opened");
});

scenarios.set("a connection that breaks while the note is delivered", async (s) => {
  const author = await s.create({ text: marker(), files: [{ name: "f", data: randomBytes(300_000) }] });
  s.onPublic(on("read", "cut"));
  const page = await s.open(author.read);
  await read(page);
  assert.match(await message(page, "The note is lost"), /cannot be delivered again/);
  assert.equal(await page.locator("#content-text").textContent(), "");
  assert.deepEqual(s.calls("read"), ["read"], "reading was repeated");
  await message(await s.open(author.read), "Already opened");
});

scenarios.set("a connection that breaks before the answer", async (s) => {
  const author = await s.create({ text: "x" });
  s.onPublic(on("read", "drop answer"));
  const page = await s.open(author.read);
  await read(page);
  // Whether the browser repeats the request itself or the page asks for the status
  assert.match(await message(page, "Already opened"), /Ask the author to create a new note/);
  
});

scenarios.set("an answer that is lost together with all repeats", async (s) => {
  const author = await s.create({ text: "x" });
  let reads = 0;
  s.onPublic((r) => (r.url.endsWith("/read") ? (reads++ === 0 ? "drop answer" : "drop") : undefined));
  const page = await s.open(author.read);
  await read(page);
  assert.match(await message(page, "Already opened"), /connection failed while the note was being opened/);
  assert.equal(s.calls().at(-1), "status");
});

scenarios.set("a note that expires while it is delivered", async (s) => {
  const author = await s.create({ text: "in time", ttl: 4 });
  const page = await s.open(author.read);
  await visible(page, "view-read");
  s.onPublic(on("read", { hold: new Promise((resolve) => setTimeout(resolve, 7000)) }));
  await read(page);
  await page.waitForTimeout(6000);
  await visible(page, "view-progress");
  await visible(page, "view-content");
  assert.equal(await page.locator("#content-text").textContent(), "in time");
  assert.deepEqual(s.calls("status", "read"), ["status", "read"]);
});

scenarios.set("a read request that never arrived", async (s) => {
  const author = await s.create({ text: "still here" });
  s.onPublic((r) => (r.url.endsWith("/read") ? "drop" : undefined));
  const page = await s.open(author.read);
  await read(page);
  await page.locator("#read-error", { hasText: "still available" }).waitFor();
  s.onPublic(() => undefined);
  assert.equal(await readContent(page), "still here");
});

scenarios.set("a read request whose outcome is unknown", async (s) => {
  const author = await s.create({ text: "found" });
  let broken = false;
  s.onPublic((r) => {
    broken ||= r.url.endsWith("/read");
    return broken ? "drop" : undefined;
  });
  const page = await s.open(author.read);
  await read(page);
  assert.match(await message(page, "The status is unknown"), /may have been opened/);
  s.onPublic(() => undefined);
  await page.getByRole("button", { name: "Check the status" }).click();
  assert.equal(await readContent(page), "found");
});

scenarios.set("answers to reading", async (s) => {
  const author = await s.create({ text: "finally" });
  const page = await s.open(author.read);
  for (const [answer, pattern] of [
    [json(429, { error: "rate_limited" }, { "Retry-After": "90" }), /in 1 minute 30 seconds.*not opened/],
    [json(503, { error: "temporarily_unavailable" }), /not opened/],
    [json(500, { error: "internal" }), /still available/],
    [{ status: 502, headers: { "Content-Type": "text/html" }, body: "<h1>Bad Gateway</h1>" }, /still available/],
    [{ status: 200, headers: { "Content-Type": "text/html" }, body: "<h1>Log in</h1>" }, /still available/],
    [{ status: 302, headers: { Location: "/" } }, /still available/],
  ]) {
    s.onPublic(on("read", answer));
    await read(page);
    await page.locator("#read-error", { hasText: pattern }).waitFor();
  }
  s.onPublic(on("read", unavailable));
  await read(page);
  await message(page, "Note is unavailable");
  await page.reload();
  assert.equal(await readContent(page), "finally");
});

scenarios.set("a damaged container shows nothing", async (s) => {
  for (const change of [
    (body) => (body[body.length - 1] ^= 1, body), (body) => (body[4] = 2, body), (body) => body.subarray(0, 100), () => Buffer.from("<html>"),
    (body) => Buffer.concat([body, Buffer.alloc(1)]),
  ]) {
    const secret = marker();
    const author = await s.create({ text: secret, files: [{ name: "f", data: "x".repeat(200) }] });
    s.onPublic(on("read", { change }));
    const page = await s.open(author.read);
    await read(page);
    assert.match(await message(page, "The note cannot be decrypted"), /cannot be delivered again/);
    assert.ok(!(await page.content()).includes(secret));
    assert.equal(await page.locator("#content-files li").count(), 0);
    s.onPublic(() => undefined);
  }
});

scenarios.set("a lost answer to creation is repeated with the same note", async (s) => {
  const page = await s.openForm();
  const note = { text: marker() };
  await s.fill(page, note);
  s.onCreate((r) => (r.method === "PUT" ? "drop answer" : undefined));
  await s.submit(page);
  await page.locator("#failed-text", { hasText: "does not answer" }).waitFor();
  s.onCreate(() => undefined);
  await page.getByRole("button", { name: "Try again" }).click();
  const links = await s.links(page, note);
  // Browsers repeat a request themselves when a connection they reuse is closed before the answer.
  const puts = s.service.records.slice(s.first).filter((r) => r.method === "PUT");
  assert.ok(puts.length >= 2);
  assert.deepEqual(new Set(puts.map((r) => r.url)).size, 1);
  assert.deepEqual(new Set(puts.map((r) => sha(r.body))).size, 1);
  assert.deepEqual(puts.map((r) => r.status).sort(), [...puts.slice(1).map(() => 200), 201]);
  assert.equal(await readContent(await s.open(links.read)), note.text);
});

scenarios.set("answers to creation", async (s) => {
  const page = await s.openForm();
  await s.fill(page, { text: "kept", files: [{ name: "a", data: "1" }] });
  const failed = page.locator("#failed-text");
  let first = true;
  for (const [answer, pattern] of [
    ["drop", /does not answer/],
    [json(403, { error: "forbidden" }), /internal network or VPN/],
    [json(429, { error: "rate_limited" }, { "Retry-After": "5" }), /in 5 seconds/],
    [json(507, { error: "storage_full" }), /no space/],
    [json(408, { error: "timeout" }), /too slow/],
    [json(409, { error: "conflict" }), /identifier/],
    [json(400, { error: "invalid_request" }), /refused/],
    [json(500, { error: "internal" }), /unexpected/],
    [{ status: 502, headers: {}, body: "<h1>" }, /unexpected/],
    [{ status: 201, headers: {}, body: "" }, /unexpected/],
  ]) {
    s.onCreate((r) => (r.method === "PUT" ? answer : undefined));
    await (first ? s.submit(page) : page.getByRole("button", { name: "Try again" }).click());
    await failed.filter({ hasText: pattern }).waitFor();
    await visible(page, "view-failed");
    first = false;
  }
  await page.getByRole("button", { name: "Back to the note" }).click();
  assert.equal(await page.locator("#text").inputValue(), "kept");
  assert.equal(await page.locator("#file-list li").count(), 1);
  s.onCreate(on("PUT", json(422, { error: "invalid_ttl" })));
  await s.submit(page);
  await page.locator("#form-error", { hasText: "lifetime" }).waitFor();
  s.onCreate(on("PUT", json(200, { state: "expired", server_time: 20, expires_at: 10, ended_at: 10 })));
  await s.submit(page);
  await page.locator("#form-error", { hasText: "Create it again" }).waitFor();
  s.onCreate(() => undefined);
  await s.submit(page);
  const { read: link } = await s.links(page, {});
  assert.equal(await readContent(await s.open(link)), "kept");
});

scenarios.set("a refused configuration", async (s) => {
  s.onCreate((r) => (r.url === "/api/config" ? json(403, { error: "forbidden" }) : undefined));
  const page = await s.visitor();
  await page.goto(s.service.create);
  await message(page, "Sweepy Notes is not available");
  s.onCreate(() => undefined);
  await page.getByRole("button", { name: "Try again" }).click();
  await visible(page, "view-landing");
  await page.getByRole("button", { name: "Create a note" }).click();
  await visible(page, "view-form");
  assert.equal(await page.locator("#lifetime-unit option").count(), 4);
  assert.equal(await page.locator("#lifetime").inputValue(), "5");
  assert.equal(await page.locator("#lifetime-unit option:checked").textContent(), "minutes");
});

scenarios.set("files and the lifetime are folded", async (s) => {
  const page = await s.openForm();
  const more = page.locator("#more");
  assert.ok(await page.locator("#extras").isHidden());
  assert.equal(await more.getAttribute("aria-expanded"), "false");
  assert.equal(await page.locator("#more-summary").textContent(), "Files · 5 minutes");
  await more.click();
  assert.ok(await page.locator("#lifetime").isVisible());
  await page.locator("#lifetime").fill("1");
  await page.locator("#lifetime-unit").selectOption({ label: "hours" });
  await page.locator("#files").setInputFiles([{ name: "a", mimeType: "text/plain", buffer: Buffer.from("1") }]);
  await more.click();
  assert.ok(await page.locator("#extras").isHidden());
  assert.equal(await page.locator("#more-summary").textContent(), "1 file · 1 hour");
  // A problem with the lifetime unfolds it.
  await page.locator("#more").click();
  await page.locator("#lifetime").fill("0");
  await more.click();
  await s.submit(page);
  await page.locator("#form-error", { hasText: "whole number" }).waitFor();
  assert.ok(await page.locator("#lifetime").isVisible());
  // A new note starts folded.
  await page.locator("#lifetime").fill("5");
  await page.locator("#lifetime-unit").selectOption({ label: "minutes" });
  await s.submit(page);
  await s.links(page, {});
  await page.getByRole("button", { name: "Create another note" }).click();
  assert.ok(await page.locator("#extras").isHidden());
  assert.equal(await page.locator("#more-summary").textContent(), "Files · 5 minutes");
});

scenarios.set("status failures", async (s) => {
  const author = await s.create({ text: "x" });
  for (const [link, view] of [[author.read, "view-read"], [author.manage, "view-manage"]]) {
    s.onPublic((r) => (r.url.endsWith("/status") ? "drop" : undefined));
    const page = await s.open(link);
    await message(page, "The status is unknown");
    s.onPublic(() => undefined);
    await page.getByRole("button", { name: "Check the status" }).click();
    await visible(page, view);
  }
});

scenarios.set("copying", async (s) => {
  const chrome = s.name === "chrome" || s.name === "edge";
  const permissions = chrome ? { permissions: ["clipboard-read", "clipboard-write"] } : {};
  const author = await s.create({ text: "copy me" }, permissions);
  const copied = async (page, id, want) => {
    const button = page.locator(`#${id}`);
    await button.click();
    await button.filter({ hasText: /Copied|Press/ }).waitFor();
    if (chrome) {
      assert.equal(await page.evaluate(() => navigator.clipboard.readText()), want);
    }
    await button.filter({ hasText: /^Copy$/ }).waitFor();
  };
  await copied(author.page, "read-copy", author.read);
  await copied(author.page, "manage-copy", author.manage);
  const recipient = await s.open(author.read, permissions);
  await readContent(recipient);
  await copied(recipient, "content-copy", "copy me");

  const denied = await s.create({ text: "select me" });
  await denied.page.evaluate(() => {
    navigator.clipboard.writeText = () => Promise.reject(new Error("denied"));
  });
  await denied.page.locator("#read-copy").click();
  await denied.page.locator("#read-copy", { hasText: "Press" }).waitFor();
  assert.equal(await denied.page.evaluate(() => {
    const input = document.activeElement;
    return input.value.slice(input.selectionStart, input.selectionEnd);
  }), denied.read);
});

scenarios.set("the page of the status and a new note", async (s) => {
  const author = await s.create({ text: "x" });
  const opened = author.page.context().waitForEvent("page");
  await author.page.getByRole("link", { name: "Check the status" }).click();
  const manager = await opened;
  await visible(manager, "view-manage");
  assert.equal(await manager.evaluate(() => [window.opener, document.referrer].join()), ",");
  await author.page.getByRole("button", { name: "Create another note" }).click();
  await visible(author.page, "view-form");
  assert.equal(await author.page.locator("#read-link").inputValue(), "");
  assert.equal(await author.page.locator("#manage-open").getAttribute("href"), null);
});

scenarios.set("leaving a page with a note asks first", async (s) => {
  const leave = async (page) => {
    s.dialogs.length = 0;
    await page.goto("about:blank").catch(() => undefined);
    return s.dialogs.join();
  };
  const author = await s.create({ text: "x" });
  assert.equal(await leave(author.page), "beforeunload", "links that were not copied");
  const recipient = await s.open(author.read);
  await visible(recipient, "view-read");
  await recipient.mouse.click(5, 5);
  assert.equal(await leave(recipient), "", "nothing is lost before reading");
  await recipient.goto(author.read);
  await readContent(recipient);
  assert.equal(await leave(recipient), "beforeunload", "the content");
});

scenarios.set("the landing page leads to the form by a button only", async (s) => {
  const page = await s.visitor();
  await page.goto(s.service.create);
  await visible(page, "view-landing");
  assert.match(await page.locator("#view-landing").textContent(), /encrypted in your browser/);
  assert.equal(await page.locator("a[href]").count(), 0, "a link on the landing page");
  const url = page.url();
  await page.getByRole("button", { name: "Create a note" }).click();
  await visible(page, "view-form");
  assert.equal(page.url(), url, "the form got an address");
  assert.deepEqual(s.calls(), []);
});

scenarios.set("pages without a link", async (s) => {
  const page = await s.visitor();
  await page.goto(s.service.public);
  await message(page, "Open a link");
  assert.deepEqual(s.calls(), []);
});

scenarios.set("the policy is enforced and violations are noticed", async (s) => {
  for (const origin of [s.service.create, s.service.public]) {
    const page = await s.visitor();
    await page.goto(origin);
    await page.evaluate(() => {
      const script = document.createElement("script");
      try {
        script.append("document.title = 'broken'");
        document.body.append(script);
      } catch {
        // trusted types
      }
      const image = new Image();
      image.src = "data:image/gif;base64,R0lGODlhAQABAAAAACw=";
      document.body.append(image);
    });
    await page.waitForTimeout(500);
    assert.notEqual(await page.title(), "broken");
    assert.ok(s.violations.length >= 2, `${origin}: violations are not noticed`);
    s.violations.length = 0;
    assert.equal(await page.evaluate(() => {
      try {
        document.body.innerHTML = "<b>x</b>";
        return "allowed";
      } catch {
        return "refused";
      }
    }), "refused", "markup from a string");
    await page.waitForTimeout(200);
    s.violations.length = 0;
  }
});
