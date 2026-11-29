// Runs the tests of the protocol in a browser and reports to web/check-browser.mjs.
import { tests } from "./suite.ts";

const results: { name: string; error: string | null; ms: number }[] = [];
for (const [name, run] of tests) {
  const start = performance.now();
  let error: string | null = null;
  try {
    await run();
  } catch (e) {
    error = String(e);
  }
  results.push({ name, error, ms: Math.round(performance.now() - start) });
}
await fetch("/result", { method: "POST", body: JSON.stringify({ secure: isSecureContext, results }) });
