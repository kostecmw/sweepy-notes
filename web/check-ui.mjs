// Runs the scenarios of the interface in headless browsers: BROWSERS="chrome firefox" by default.
// Chrome is the installed one; firefox and webkit are the builds of Playwright. A browser that is
// not installed is an error. Arguments limit the scenarios to those whose names contain one of them.
// Use scripts/check-ui.sh, which provides the database.
import { chromium, firefox, webkit } from "playwright-core";
import { scenarios } from "./ui-tests/scenarios.mjs";
import { Session, findSecrets } from "./ui-tests/session.mjs";
import { startService } from "./ui-tests/service.mjs";

const browsers = {
  chrome: [chromium, { channel: "chrome" }],
  edge: [chromium, { channel: "msedge" }],
  firefox: [firefox, {}],
  webkit: [webkit, {}],
};
const TIMEOUT = 90_000;

const databaseURL = process.env.SWEEPY_TEST_DATABASE_URL;
if (!databaseURL) {
  console.error("SWEEPY_TEST_DATABASE_URL is not set: run scripts/check-ui.sh");
  process.exit(1);
}
const filters = process.argv.slice(2);
const selected = [...scenarios].filter(([name]) => filters.length === 0 || filters.some((filter) => name.includes(filter)));
let failures = selected.length === 0 ? 1 : 0;
const fail = (browser, name, error) => {
  failures++;
  console.error(`FAIL ${browser}: ${name}: ${error.stack ?? error}`);
};

const service = await startService(databaseURL);
const secrets = new Map();
for (const name of (process.env.BROWSERS || "chrome firefox").split(/[\s,]+/).filter(Boolean)) {
  let browser;
  try {
    const [type, options] = browsers[name] ?? [];
    if (!type) {
      throw new Error("unknown browser");
    }
    browser = await type.launch(options);
  } catch (error) {
    fail(name, "launch", error);
    continue;
  }
  let passed = 0;
  for (const [scenario, run] of selected) {
    const session = new Session(name, browser, service, secrets);
    const start = Date.now();
    let timer;
    try {
      await Promise.race([
        run(session),
        new Promise((_, reject) => {
          timer = setTimeout(() => reject(new Error(`not finished in ${TIMEOUT / 1000} s`)), TIMEOUT);
        }),
      ]);
      await session.checkProblems();
      passed++;
    } catch (error) {
      fail(name, scenario, error);
    } finally {
      clearTimeout(timer);
      if (process.env.VERBOSE) {
        console.log(`${name}: ${scenario}: ${Date.now() - start} ms`);
      }
      await session.close();
    }
  }
  console.log(`${name} (${browser.version()}): ${passed} of ${selected.length} scenarios passed`);
  await browser.close();
}
await service.stop();

// What the service and everything on the way could see
try {
  findSecrets(secrets, service, filters.length === 0);
  console.log(`no secrets in ${service.records.length} requests and ${service.log.length} bytes of logs; looked for ${secrets.size}`);
} catch (error) {
  fail("all", "secrets", error);
}
process.exit(failures ? 1 : 0);
