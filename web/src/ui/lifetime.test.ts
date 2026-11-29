import assert from "node:assert/strict";
import { test } from "node:test";
import { parseLifetime, splitLifetime } from "./lifetime.ts";

test("the default lifetime uses the largest unit", () => {
  for (const [seconds, value, unit] of [
    [1, 1, 1], [59, 59, 1], [60, 1, 60], [90, 90, 1], [300, 5, 60], [3600, 1, 3600], [5400, 90, 60], [86_400, 1, 86_400],
    [999_999_999_999, 999_999_999_999, 1],
  ] as const) {
    assert.deepEqual(splitLifetime(seconds), { value, unit });
  }
});

test("lifetimes", () => {
  const now = 1_800_000_000;
  for (const [text, unit, want] of [
    ["1", 1, 1], ["5", 60, 300], [" 7 ", 86_400, 604_800], ["007", 1, 7], ["251602300799", 1, 251_602_300_799],
    ["2912063", 86_400, 251_602_243_200],
  ] as const) {
    assert.equal(parseLifetime(text, unit, now), want);
  }
  for (const text of ["", " ", "0", "00", "-1", "+1", "1.5", "1,5", "1e3", "0x1", "a", "1 2", "٣", "Infinity", "NaN"]) {
    assert.match(String(parseLifetime(text, 60, now)), /whole number/, text);
  }
  for (const [text, unit] of [["251602300800", 1], ["2912064", 86_400], ["999999999999", 86_400], ["9".repeat(400), 1]] as const) {
    assert.match(String(parseLifetime(text, unit, now)), /too long/, text);
  }
});
