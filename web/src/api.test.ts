import assert from "node:assert/strict";
import { afterEach, test } from "node:test";
import { ApiError, type ApiErrorCode, getConfig, getStatus, readNote, revoke } from "./api.ts";
import { MAX_CONTAINER_SIZE } from "./protocol/container.ts";

const realFetch = globalThis.fetch;
afterEach(() => {
  globalThis.fetch = realFetch;
});

let calls: { path: string; init: RequestInit }[] = [];
function answer(reply: () => Response | Promise<Response>): void {
  calls = [];
  globalThis.fetch = async (path, init) => {
    calls.push({ path: String(path), init: init ?? {} });
    return reply();
  };
}

async function fails(code: ApiErrorCode, action: () => Promise<unknown>): Promise<ApiError> {
  const error = await action().then(() => assert.fail("succeeded"), (e: unknown) => e);
  assert.ok(error instanceof ApiError, String(error));
  assert.equal(error.code, code);
  assert.equal(error.message, code);
  assert.equal(calls.length, 1, "the request was repeated");
  return error;
}

const good = { state: "available", server_time: 100, expires_at: 400, ended_at: null };
const octets = { headers: { "Content-Type": "application/octet-stream" } };
const ignore = (): void => undefined;

test("requests have the token in a header, no body and no redirects", async () => {
  for (const [operation, name] of [[getStatus, "status"], [revoke, "revoke"]] as const) {
    answer(() => Response.json(good));
    assert.deepEqual(await operation("ID", "TOKEN"), { state: "available", serverTime: 100, expiresAt: 400, endedAt: null });
    assert.equal(calls[0]?.path, `/api/notes/ID/${name}`);
  }
  answer(() => new Response("abc", octets));
  assert.equal(new TextDecoder().decode(await readNote("ID", "TOKEN", ignore)), "abc");
  assert.equal(calls[0]?.path, "/api/notes/ID/read");
  const init = calls[0]?.init;
  assert.equal(init?.method, "POST");
  assert.equal(init?.body, undefined);
  assert.equal(init?.redirect, "error");
  assert.equal(init?.cache, "no-store");
  assert.deepEqual(init?.headers, { Authorization: "Bearer TOKEN" });
});

test("errors of the server", async () => {
  for (const operation of [() => getStatus("i", "t"), () => revoke("i", "t"), () => readNote("i", "t", ignore)]) {
    answer(() => Response.json({ error: "unavailable" }, { status: 404 }));
    await fails("unavailable", operation);
    answer(() => Response.json({ error: "internal" }, { status: 500 }));
    await fails("internal", operation);
    answer(() => Response.json({ error: "rate_limited" }, { status: 429, headers: { "Retry-After": "7" } }));
    assert.equal((await fails("rate_limited", operation)).retryAfter, 7);
    answer(() => Response.json({ error: "rate_limited" }, { status: 429, headers: { "Retry-After": "Wed, 21 Oct" } }));
    assert.equal((await fails("rate_limited", operation)).retryAfter, null);
    answer(() => Response.json({ error: "ended", status: { ...good, state: "issued", ended_at: 200 } }, { status: 410 }));
    assert.equal((await fails("ended", operation)).status?.endedAt, 200);
    answer(() => Promise.reject(new TypeError("no details")));
    await fails("network", operation);
  }
});

test("answers of something else are not trusted", async () => {
  for (const reply of [
    () => new Response("<h1>Bad Gateway</h1>", { status: 502 }),
    () => new Response("Not Found", { status: 404 }),
    () => Response.json(null, { status: 404 }),
    () => Response.json({ error: "constructor" }, { status: 404 }),
    () => Response.json({ error: "unavailable" }),
    () => Response.json({ error: "ended" }, { status: 410 }),
    () => Response.json({ error: "ended", status: good }, { status: 410 }),
    () => Response.json(good, { status: 203 }),
  ]) {
    answer(reply);
    await fails("unexpected", () => getStatus("i", "t"));
  }
  for (const change of [
    { state: "open" }, { state: undefined }, { server_time: "1" }, { server_time: -1 }, { expires_at: 1.5 }, { expires_at: 1e15 },
    { ended_at: undefined }, { ended_at: "x" },
  ]) {
    answer(() => Response.json({ ...good, ...change }));
    await fails("unexpected", () => getStatus("i", "t"));
  }
  for (const headers of [{}, { "Content-Type": "text/html" }]) {
    answer(() => new Response("login", { headers }));
    await fails("unexpected", () => readNote("i", "t", ignore));
  }
});

test("a delivery reports its progress", async () => {
  const seen: [number, number | null][] = [];
  answer(() => new Response(new Uint8Array(1000), { headers: { ...octets.headers, "Content-Length": "1000" } }));
  assert.equal((await readNote("i", "t", (...args) => seen.push(args))).length, 1000);
  assert.deepEqual(seen.at(-1), [1000, 1000]);
});

test("a delivery that breaks is lost", async () => {
  let pulls = 0;
  answer(() => new Response(new ReadableStream({
    pull(controller) {
      if (pulls++ === 0) {
        controller.enqueue(new Uint8Array(10));
      } else {
        controller.error(new Error("reset"));
      }
    },
  }), octets));
  await fails("interrupted", () => readNote("i", "t", ignore));
});

test("an endless delivery is stopped", async () => {
  let cancelled = false;
  answer(() => new Response(new ReadableStream({
    pull(controller) {
      controller.enqueue(new Uint8Array(1 << 20));
    },
    cancel() {
      cancelled = true;
    },
  }), octets));
  assert.ok((await readNote("i", "t", ignore)).length <= MAX_CONTAINER_SIZE);
  assert.ok(cancelled);
});

test("the configuration", async () => {
  answer(() => Response.json({ public_base_url: "https://notes.example", default_ttl: 300 }));
  assert.deepEqual(await getConfig(), { publicBaseURL: "https://notes.example", defaultTTL: 300 });
  for (const change of [
    { public_base_url: "https://notes.example/" }, { public_base_url: "https://notes.example/x" }, { public_base_url: "javascript:alert(1)" },
    { public_base_url: "" }, { public_base_url: 1 }, { default_ttl: 0 }, { default_ttl: "300" },
  ]) {
    answer(() => Response.json({ public_base_url: "https://notes.example", default_ttl: 300, ...change }));
    await fails("unexpected", getConfig);
  }
  answer(() => Response.json({ error: "forbidden" }, { status: 403 }));
  await fails("forbidden", getConfig);
});
