import assert from "node:assert/strict";
import { test } from "node:test";
import { ApiError, type State } from "../api.ts";
import { Countdown, describeEnded, describeFailure } from "./status.ts";

const status = (state: State, endedAt: number | null = 1_800_000_000) => ({ state, serverTime: 1_800_000_100, expiresAt: 1_800_000_200, endedAt });

test("titles are those of the protocol", () => {
  for (const [state, title] of [
    ["available", "Available"], ["issued", "Already opened"], ["expired", "Expired"], ["revoked", "Revoked by the author"],
    ["closed", "Closed by the administrator"],
  ] as const) {
    assert.equal(describeEnded(status(state)).title, title);
  }
  assert.match(describeEnded(status("issued")).text, /^Opened on Jan 1[45], 2027/);
  assert.doesNotMatch(describeEnded(status("issued", null)).text, /Opened on/);
});

test("the wait after too many requests", () => {
  assert.match(describeFailure(new ApiError("rate_limited", null, 90)), /1 minute 30 seconds/);
  assert.match(describeFailure(new ApiError("rate_limited")), /later/);
});

test("the countdown uses server times and the larger passage of both clocks", (t) => {
  // The mock timers of Node.js 24 ignore clearInterval inside the callback.
  let tick: (() => void) | null = null;
  t.mock.method(globalThis, "setInterval", (callback: () => void) => {
    tick = callback;
    return 1;
  });
  t.mock.method(globalThis, "clearInterval", () => {
    tick = null;
  });
  let wall = 5_000_000;
  let monotonic = 70;
  t.mock.method(Date, "now", () => wall);
  t.mock.method(performance, "now", () => monotonic);
  const pass = (seconds: number, clock: "both" | "wall" | "monotonic" = "both"): void => {
    wall += clock === "monotonic" ? 0 : seconds * 1000;
    monotonic += clock === "wall" ? 0 : seconds * 1000;
    tick?.();
  };

  let ticks: number[] = [];
  let ends = 0;
  const countdown = new Countdown();
  const start = (): void => {
    ticks = [];
    ends = 0;
    countdown.start({ ...status("available", null), serverTime: 100, expiresAt: 103 }, (n) => ticks.push(n), () => ends++);
  };

  start();
  pass(1);
  pass(1);
  assert.deepEqual(ticks, [3, 2, 1]);
  pass(1.5);
  assert.equal(ends, 0, "the server may still consider the note available");
  pass(0.5);
  assert.equal(ends, 1);
  assert.equal(tick, null, "stopped");
  assert.deepEqual(ticks, [3, 2, 1, 0]);

  for (const clock of ["wall", "monotonic"] as const) {
    start();
    pass(4, clock);
    assert.equal(ends, 1, clock);
  }
  start();
  wall -= 100_000;
  pass(1);
  assert.deepEqual(ticks, [3, 2], "a clock that was set back");

  start();
  countdown.stop();
  assert.equal(tick, null);
});
