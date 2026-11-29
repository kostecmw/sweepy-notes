// What the scenarios have in common, and the checks that apply to all of them.
import assert from "node:assert/strict";
import { createHash, hkdfSync } from "node:crypto";
import { readFile } from "node:fs/promises";

export class Session {
  constructor(name, browser, service, secrets) {
    this.name = name;
    this.browser = browser;
    this.service = service;
    this.secrets = secrets;
    this.contexts = [];
    this.pages = [];
    this.problems = [];
    this.violations = [];
    this.dialogs = [];
    this.first = service.records.length;
    service.publicProxy.fault = service.createProxy.fault = () => undefined;
  }

  /** A page of a separate visitor: contexts share neither cache nor storage. */
  async visitor(options = {}) {
    const context = await this.browser.newContext({ locale: "en-US", ...options });
    this.contexts.push(context);
    context.on("page", (page) => this.watch(page));
    await context.exposeBinding("reportViolation", (_, text) => this.violations.push(text));
    await context.addInitScript(() => {
      document.addEventListener("securitypolicyviolation", (event) => {
        window.reportViolation(`${event.violatedDirective} ${event.blockedURI} ${event.sample}`);
      });
    });
    const page = await context.newPage();
    page.setDefaultTimeout(20_000);
    return page;
  }

  watch(page) {
    this.pages.push(page);
    page.on("pageerror", (error) => {
      // WebKit reports refused redirects so, although the page handles them.
      if (!(this.name === "webkit" && /due to access control checks/.test(error.message))) {
        this.problems.push(`page error: ${error}`);
      }
    });
    page.on("console", (message) => {
      if (/content.security.policy|trusted/i.test(message.text())) {
        this.violations.push(message.text());
      }
    });
    page.on("dialog", (dialog) => {
      this.dialogs.push(dialog.type());
      void dialog.accept();
    });
    page.on("request", (request) => {
      const url = request.url();
      if (![this.service.public, this.service.create].some((origin) => url.startsWith(`${origin}/`)) && !url.startsWith("blob:")) {
        this.problems.push(`request to another place: ${url}`);
      }
    });
  }

  /** The API requests of this scenario, such as "POST status" */
  calls(...only) {
    return this.service.records.slice(this.first).filter((r) => r.url.startsWith("/api/notes/"))
      .map((r) => (r.method === "PUT" ? "PUT" : r.url.split("/").at(-1)))
      .filter((call) => only.length === 0 || only.includes(call));
  }

  put(index = 0) {
    return this.service.records.slice(this.first).filter((r) => r.method === "PUT")[index];
  }

  onPublic(fault) {
    this.service.publicProxy.fault = fault;
  }

  onCreate(fault) {
    this.service.createProxy.fault = fault;
  }

  async openForm(options) {
    const page = await this.visitor(options);
    await page.goto(`${this.service.create}/`);
    await visible(page, "view-landing");
    await page.getByRole("button", { name: "Create a note" }).click();
    await visible(page, "view-form");
    return page;
  }

  async fill(page, { text = "", files = [], ttl, unit }) {
    await page.locator("#text").fill(text);
    if (files.length > 0) {
      await page.locator("#files").setInputFiles(files.map(({ name, data }) => ({ name, mimeType: "text/html", buffer: Buffer.from(data) })));
    }
    if (ttl !== undefined) {
      if (await page.locator("#extras").isHidden()) {
        await page.locator("#more").click();
      }
      await page.locator("#lifetime").fill(String(ttl));
      await page.locator("#lifetime-unit").selectOption({ label: unit ?? "seconds" });
    }
  }

  submit(page) {
    return page.getByRole("button", { name: "Create note" }).click();
  }

  /** Remembers the links and everything that must stay secret. */
  async links(page, note) {
    await visible(page, "view-links");
    const read = await page.locator("#read-link").inputValue();
    const manage = await page.locator("#manage-link").inputValue();
    for (const [kind, link] of [["read", read], ["manage", manage]]) {
      const url = new URL(link);
      assert.equal(url.origin, this.service.public);
      const id = Buffer.from(url.pathname.slice(3), "base64url");
      const text = url.hash.slice(4);
      const secret = Buffer.from(text, "base64url");
      const derive = (label) => Buffer.from(hkdfSync("sha256", secret, id, `sweepy/v1/${label}`, 32));
      const token = derive(kind);
      this.secrets.set(text, { what: `${kind} secret`, forms: bytesForms(secret) });
      this.secrets.set(token.toString("base64url"), { what: `${kind} token`, forms: bytesForms(token), token: true });
      this.secrets.set(`${text} hash`, { what: `hash of the ${kind} token`, forms: bytesForms(createHash("sha256").update(token).digest()), hash: true });
      if (kind === "read") {
        this.secrets.set(`${text} key`, { what: "encryption key", forms: bytesForms(derive("encryption")) });
      }
    }
    for (const value of [note.text, ...(note.files ?? []).flatMap((file) => [file.name, file.data])]) {
      if (value && value.length >= 8) {
        const bytes = Buffer.from(value).subarray(0, 64);
        this.secrets.set(`content ${bytes.toString("hex")}`, {
          what: "content",
          forms: [bytes, Buffer.from(bytes.toString("base64").slice(0, -4)), Buffer.from(bytes.toString("hex")),
            ...(typeof value === "string" ? [Buffer.from(value.slice(0, 20), "utf16le"), Buffer.from(encodeURIComponent(value.toWellFormed()).slice(0, 60))] : [])],
        });
      }
    }
    return { read, manage };
  }

  async create(note, options) {
    const page = await this.openForm(options);
    await this.fill(page, note);
    await this.submit(page);
    return { page, ...(await this.links(page, note)) };
  }

  async open(link, options) {
    const page = await this.visitor(options);
    await page.goto(link);
    return page;
  }

  async checkProblems() {
    assert.deepEqual(this.violations, [], "violations of the policy");
    assert.deepEqual(this.problems, [], "problems");
    for (const page of this.pages.filter((p) => !p.isClosed() && p.url().startsWith("http"))) {
      const kept = await page.evaluate(async () => [localStorage.length, sessionStorage.length, document.cookie,
        (await indexedDB.databases()).length, (await caches.keys()).length, JSON.stringify(history.state)].join()).catch((e) => String(e));
      assert.equal(kept, "0,0,,0,0,null", "something is stored in the browser");
    }
  }

  async close() {
    for (const context of this.contexts) {
      await context.close();
    }
  }
}

function bytesForms(bytes) {
  return [bytes, Buffer.from(bytes.toString("base64url")), Buffer.from(bytes.toString("base64")), Buffer.from(bytes.toString("hex"))];
}

export function findSecrets(secrets, service, complete) {
  let tokensSeen = 0;
  let hashesSeen = 0;
  const log = Buffer.from(service.log);
  for (const record of service.records) {
    const headers = [];
    let authorization = "";
    for (let i = 0; i < record.headers.length; i += 2) {
      if (record.headers[i].toLowerCase() === "authorization" && record.listener === "public") {
        authorization = record.headers[i + 1];
      } else {
        headers.push(record.headers[i], record.headers[i + 1]);
      }
    }
    record.rest = Buffer.concat([Buffer.from(`${record.method} ${record.url}\n${headers.join("\n")}\n`), record.body]);
    record.authorization = authorization;
  }
  for (const [value, secret] of secrets) {
    for (const form of secret.forms) {
      assert.ok(!log.includes(form), `${secret.what} in the log`);
      for (const record of service.records) {
        if (secret.hash && record.method === "PUT") {
          hashesSeen += record.rest.includes(form) ? 1 : 0;
          continue;
        }
        assert.ok(!record.rest.includes(form), `${secret.what} in ${record.method} ${record.url}`);
        if (!secret.token) {
          assert.ok(!record.authorization.includes(form.toString("latin1")), `${secret.what} in Authorization`);
        }
      }
    }
    if (secret.token) {
      tokensSeen += service.records.filter((record) => record.authorization === `Bearer ${value}`).length;
    }
  }
  // Proof that the search can find something
  assert.ok(!complete || tokensSeen > 0 && hashesSeen > 0 && log.includes("POST /api/notes/{id}/read"), "nothing was found at all");
}

export async function visible(page, view) {
  await page.locator(`#${view}`).waitFor({ state: "visible" });
  assert.equal(await page.locator("[data-view]:visible").count(), 1, "views at the same time");
}

export async function message(page, title) {
  await page.locator("#message-title", { hasText: title }).waitFor({ state: "visible" });
  await visible(page, "view-message");
  return page.locator("#message-text").textContent();
}

export async function download(page, index) {
  const waiting = page.waitForEvent("download");
  await page.locator("#content-files a").nth(index).click();
  const file = await waiting;
  return { name: file.suggestedFilename(), data: await readFile(await file.path()) };
}

export async function read(page) {
  await visible(page, "view-read");
  await page.getByRole("button", { name: "Read" }).click();
}

export async function readContent(page) {
  await read(page);
  await visible(page, "view-content");
  return page.locator("#content-text").textContent();
}
