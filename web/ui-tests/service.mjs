// Runs the built service behind the recording proxies.
import { spawn } from "node:child_process";
import { mkdtemp, rm } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { startProxy } from "./proxy.mjs";

async function freePort() {
  const server = createServer();
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address();
  await new Promise((resolve) => server.close(resolve));
  return port;
}

export async function startService(databaseURL) {
  const contents = await mkdtemp(join(tmpdir(), "sweepy-ui-"));
  const [publicPort, createPort] = [await freePort(), await freePort()];
  const records = [];
  const publicProxy = await startProxy("public", publicPort, records);
  const createProxy = await startProxy("create", createPort, records);
  const service = {
    records, publicProxy, createProxy, log: "",
    public: `http://sweepy.localhost:${publicProxy.port}`,
    create: `http://create.sweepy.localhost:${createProxy.port}`,
  };
  const child = spawn(fileURLToPath(new URL("../../bin/sweepy", import.meta.url)), [], {
    stdio: ["ignore", "pipe", "pipe"],
    env: {
      DATABASE_URL: databaseURL, CONTENT_DIR: contents,
      PUBLIC_LISTEN_ADDR: `127.0.0.1:${publicPort}`, CREATE_LISTEN_ADDR: `127.0.0.1:${createPort}`,
      PUBLIC_BASE_URL: service.public, CREATE_BASE_URL: service.create,
      CREATE_ALLOWED_NETWORKS: "127.0.0.1", STORAGE_MIN_FREE_BYTES: "0",
      CREATE_RATE_PER_MINUTE: "100000", PUBLIC_RATE_PER_MINUTE: "100000",
    },
  });
  const exited = new Promise((resolve) => child.once("close", resolve));
  for (const stream of [child.stdout, child.stderr]) {
    stream.on("data", (chunk) => {
      service.log += chunk;
    });
  }
  service.stop = async () => {
    publicProxy.close();
    createProxy.close();
    child.kill("SIGTERM");
    await exited;
    await rm(contents, { recursive: true, force: true });
  };
  for (let i = 0; ; i++) {
    const ok = await fetch(`http://127.0.0.1:${publicPort}/healthz`).then((r) => r.ok, () => false);
    if (ok) {
      return service;
    }
    if (i === 100 || child.exitCode !== null) {
      await service.stop();
      throw new Error(`the service did not start:\n${service.log}`);
    }
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
}
