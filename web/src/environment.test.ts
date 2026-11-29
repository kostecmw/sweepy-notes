import assert from "node:assert/strict";
import { test } from "node:test";
import { environmentProblem } from "./environment.ts";

test("accepts a secure context with Web Crypto", () => {
  assert.equal(environmentProblem({ isSecureContext: true, crypto: { subtle: {} } }), null);
});

test("rejects an insecure context", () => {
  assert.match(environmentProblem({ isSecureContext: false }) ?? "", /HTTPS/);
});

test("rejects a browser without Web Crypto", () => {
  assert.match(environmentProblem({ isSecureContext: true, crypto: {} }) ?? "", /encryption/);
});
