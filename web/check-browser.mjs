// Runs the tests of the protocol in real headless browsers: BROWSERS="chrome firefox" by default.
// A browser that is not installed is an error; leave it out of BROWSERS to skip it.
import { build } from "esbuild";
import { spawn } from "node:child_process";
import { accessSync, constants } from "node:fs";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { delimiter, join } from "node:path";
import { fileURLToPath } from "node:url";

const TIMEOUT = 120_000;

const known = {
  chrome: {
    programs: ["google-chrome", "chromium", "chromium-browser"],
    args: (profile, url) => ["--headless=new", "--no-first-run", "--no-default-browser-check", "--disable-gpu", `--user-data-dir=${profile}`, url],
  },
  edge: {
    programs: ["microsoft-edge"],
    args: (profile, url) => ["--headless=new", "--no-first-run", "--disable-gpu", `--user-data-dir=${profile}`, url],
  },
  firefox: {
    // /usr/bin/firefox of Ubuntu is a wrapper that changes desktop settings, so the snap goes first.
    programs: ["/snap/bin/firefox", "firefox"],
    args: (profile, url) => ["--headless", "--no-remote", "--profile", profile, url],
  },
};

function find(programs) {
  for (const program of programs) {
    const candidates = program.includes("/") ? [program] : (process.env.PATH ?? "").split(delimiter).map((dir) => join(dir, program));
    for (const path of candidates) {
      try {
        accessSync(path, constants.X_OK);
        return path;
      } catch {
        // try the next one
      }
    }
  }
  return null;
}

const bundle = await build({
  entryPoints: [fileURLToPath(new URL("src/protocol/browser.ts", import.meta.url))],
  bundle: true, write: false, format: "esm", target: "es2022", charset: "utf8",
});
const script = bundle.outputFiles[0].contents;

/** Set for each browser. */
let report = () => {};

const server = createServer((request, response) => {
  // The policy of internal/server/middleware.go
  response.setHeader("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; " +
    "base-uri 'none'; form-action 'none'; frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types 'none'");
  response.setHeader("Referrer-Policy", "no-referrer");
  response.setHeader("X-Content-Type-Options", "nosniff");
  if (request.method === "POST" && request.url === "/result") {
    const chunks = [];
    request.on("data", (chunk) => chunks.push(chunk));
    request.on("end", () => {
      response.end();
      report({ agent: request.headers["user-agent"] ?? "", ...JSON.parse(Buffer.concat(chunks).toString()) });
    });
  } else if (request.url === "/app.js") {
    response.setHeader("Content-Type", "text/javascript");
    response.end(script);
  } else if (request.url === "/") {
    response.setHeader("Content-Type", "text/html; charset=utf-8");
    response.end('<!doctype html><title>test</title><script type="module" src="/app.js"></script>');
  } else {
    response.statusCode = 404;
    response.end();
  }
});
await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
const url = `http://sweepy.localhost:${server.address().port}/`;

// The snap of Firefox sees neither /tmp nor hidden directories of the home directory.
const modules = fileURLToPath(new URL("node_modules/", import.meta.url));
await mkdir(modules, { recursive: true });

async function run(name) {
  const browser = known[name];
  const program = browser && find(browser.programs);
  if (!program) {
    console.error(`FAIL ${name}: ${browser ? "not installed" : "unknown browser"}`);
    return false;
  }
  const profile = await mkdtemp(join(modules, "browser-profile-"));
  if (name === "firefox") {
    // Without these preferences the first start opens other pages and talks to the network.
    await writeFile(join(profile, "user.js"), [
      ["browser.aboutwelcome.enabled", false], ["datareporting.policy.dataSubmissionEnabled", false],
      ["app.normandy.enabled", false], ["browser.shell.checkDefaultBrowser", false], ["toolkit.telemetry.enabled", false],
    ].map(([key, value]) => `user_pref(${JSON.stringify(key)}, ${JSON.stringify(value)});\n`).join(""));
  }
  const child = spawn(program, browser.args(profile, url), { stdio: "ignore", detached: true });
  const exited = new Promise((resolve) => child.once("close", resolve));
  let timer;
  try {
    const got = await new Promise((resolve, reject) => {
      report = resolve;
      timer = setTimeout(() => reject(new Error(`no result in ${TIMEOUT / 1000} s`)), TIMEOUT);
      child.once("error", reject);
      child.once("close", (code) => reject(new Error(`exited with code ${code}`)));
    });
    const failed = got.results.filter((result) => result.error !== null);
    for (const result of failed) {
      console.error(`FAIL ${name}: ${result.name}: ${result.error}`);
    }
    const version = /(Edg|Firefox|Chrome|HeadlessChrome)\/[\d.]+/.exec(got.agent)?.[0] ?? got.agent;
    const largest = got.results.find((result) => result.name === "the largest container")?.ms;
    console.log(`${name} (${version}): ${got.results.length - failed.length} passed, ${failed.length} failed, ` +
      `largest container ${largest} ms, secure context ${got.secure}`);
    return failed.length === 0 && got.results.length > 0 && got.secure;
  } catch (error) {
    console.error(`FAIL ${name}: ${error.message}`);
    return false;
  } finally {
    clearTimeout(timer);
    try {
      process.kill(-child.pid, "SIGTERM");
    } catch {
      // it has already exited
    }
    await Promise.race([exited, new Promise((resolve) => setTimeout(resolve, 5000))]);
    await rm(profile, { recursive: true, force: true, maxRetries: 10, retryDelay: 300 });
  }
}

let ok = true;
for (const name of (process.env.BROWSERS || "chrome firefox").split(/[\s,]+/).filter(Boolean)) {
  ok = (await run(name)) && ok;
}
server.close();
server.closeAllConnections();
process.exit(ok ? 0 : 1);
