import { test } from "node:test";
import { tests } from "./suite.ts";

for (const [name, run] of tests) {
  test(name, run);
}
