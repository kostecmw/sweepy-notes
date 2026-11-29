import assert from "node:assert/strict";
import { test } from "node:test";
import { cleanFileName, formatBytes, formatDuration, formatTime } from "./format.ts";

test("sizes", () => {
  for (const [size, want] of [
    [0, "0 bytes"], [1, "1 byte"], [1023, "1023 bytes"], [1024, "1 KiB"], [1536, "1.5 KiB"],
    [1024 * 1024, "1 MiB"], [26_214_400, "25 MiB"],
  ] as const) {
    assert.equal(formatBytes(size), want);
  }
});

test("durations", () => {
  for (const [seconds, want] of [
    [0, "less than a second"], [0.9, "less than a second"], [1, "1 second"], [59.9, "59 seconds"], [60, "1 minute"],
    [61, "1 minute 1 second"], [299, "4 minutes 59 seconds"], [3600, "1 hour"], [3601, "1 hour"], [5400, "1 hour 30 minutes"],
    [86_400, "1 day"], [2 * 86_400 + 7200 + 59, "2 days 2 hours"], [251_000_000_000, "2905092 days 14 hours"],
  ] as const) {
    assert.equal(formatDuration(seconds), want);
  }
});

test("times up to the last one", () => {
  assert.match(formatTime(0), /19(69|70)/);
  assert.match(formatTime(253_402_300_799), /9999|10000/);
});

test("file names", () => {
  for (const [name, want] of [
    ["report.pdf", "report.pdf"],
    ["отчёт 2026.pdf", "отчёт 2026.pdf"],
    ["日本語.txt", "日本語.txt"],
    [".env", ".env"],
    ["\u202egpj.exe", "gpj.exe"],
    ["a\u200e\u200f\u061c\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069b", "ab"],
    ["a\0\n\r\t\x7f\x85b.txt", "ab.txt"],
    ["a\u2028\u2029\ufeff\u200b\u00ad\u{e0041}\u3164b", "ab"],
    ["../../etc/passwd", ".._.._etc_passwd"],
    ["C:\\x\\y.exe", "C__x_y.exe"],
    ["a<b>|\"?*.txt", "a_b_____.txt"],
    ["invoice.pdf" + " ".repeat(200) + ".exe", "invoice.pdf .exe"],
    ["invoice.pdf\u00a0\u2003\u3000.exe", "invoice.pdf .exe"],
    ["virus.exe. . ", "virus.exe"],
    [" a", "a"],
    ["CON", "_CON"], ["nul.txt", "_nul.txt"], ["com1.x.y", "_com1.x.y"], ["console.log", "console.log"],
    ["", "file"], ["..", "file"], [" ", "file"], ["\u202e", "file"],
  ] as const) {
    assert.equal(cleanFileName(name), want, JSON.stringify(name));
  }
});
