import { execFileSync, spawn } from "node:child_process";
import { mkdtempSync, rmSync, existsSync } from "node:fs";
import { once } from "node:events";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createServer } from "node:net";
import { setTimeout as wait } from "node:timers/promises";
import { preview } from "vite";
import { chromium } from "playwright";
import { peers } from "./peers.mjs";

async function listen(server) {
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  return server.address().port;
}
async function freePort() {
  const server = createServer();
  const port = await listen(server);
  await new Promise((resolve) => server.close(resolve));
  return port;
}
async function ready(check, service) {
  for (let i = 0; i < 100; i++) {
    if (service?.exitCode != null)
      throw Error("Prompt Studio stopped during startup");
    try {
      if (await check()) return;
    } catch {}
    await wait(200);
  }
  throw Error("Service readiness timeout");
}
const docker = (...args) =>
  execFileSync("docker", args, {
    encoding: "utf8",
    stdio: ["ignore", "pipe", "pipe"],
  }).trim();
export async function workbench(test) {
  const tmp = mkdtempSync(join(tmpdir(), "studio-web-"));
  const upstream = peers();
  let pg, go, web, browser, cleanup;
  function stop() {
    return (cleanup ??= (async () => {
      await browser?.close().catch(console.error);
      await web?.close().catch(console.error);
      if (go?.exitCode === null) {
        const exit = once(go, "exit");
        go.kill("SIGTERM");
        const timer = setTimeout(() => go.kill("SIGKILL"), 4000);
        await exit;
        clearTimeout(timer);
      }
      upstream.closeAllConnections();
      upstream.close();
      rmSync(tmp, { recursive: true, force: true });
      if (pg) {
        docker("rm", "-fv", pg);
        console.log("Removed PostgreSQL container", pg.slice(0, 12));
      }
    })());
  }
  const interrupt = () => stop().finally(() => process.exit(130));
  process.once("SIGINT", interrupt);
  process.once("SIGTERM", interrupt);
  try {
    const bin = join(tmp, "prompt-studio");
    execFileSync(
      "go",
      ["build", "-mod=readonly", "-tags=nomsgpack", "-o", bin, "./cmd/server"],
      { cwd: "..", env: { ...process.env, GOWORK: "off" }, stdio: "inherit" },
    );
    pg = docker(
      "run",
      "-d",
      "-e",
      "POSTGRES_PASSWORD=e2e",
      "-p",
      "127.0.0.1::5432",
      "postgres:17-alpine",
    );
    const pgPort = docker("port", pg, "5432/tcp").split(":").pop();
    await ready(
      () =>
        docker(
          "exec",
          pg,
          "psql",
          "-h",
          "127.0.0.1",
          "-U",
          "postgres",
          "-Atc",
          "SELECT 1",
        ).trim() === "1",
    );
    const endpoint = "http://127.0.0.1:" + (await listen(upstream));
    const host = "127.0.0.1:" + (await freePort());
    const target = "http://" + host;
    go = spawn(bin, [], {
      cwd: "..",
      env: {
        ...process.env,
        PROMPT_STUDIO_LISTEN: host,
        PROMPT_STUDIO_ADMIN_LISTEN: "127.0.0.1:" + (await freePort()),
        PROMPT_STUDIO_DATABASE_URL: `postgres://postgres:e2e@127.0.0.1:${pgPort}/postgres?sslmode=disable`,
        PROMPT_STUDIO_TENANT_ENDPOINT: endpoint,
        PROMPT_STUDIO_AGENTIC_ENDPOINT: endpoint,
        PROMPT_STUDIO_AGENTIC_SERVICE_API_KEY: "",
        PROMPT_STUDIO_LLM_BASE_URL: endpoint,
        PROMPT_STUDIO_LLM_DEFAULT_MODEL: "test-model",
        PROMPT_STUDIO_LLM_API_KEY: "",
        PROMPT_STUDIO_TENANT_SERVICE_API_KEY: "t".repeat(32),
        PROMPT_STUDIO_ARTIFACT_ENDPOINT: endpoint,
        PROMPT_STUDIO_ARTIFACT_SERVICE_API_KEY: "a".repeat(32),
      },
      stdio: ["ignore", "pipe", "pipe"],
    });
    let log = "";
    for (const stream of [go.stdout, go.stderr])
      stream.on("data", (part) => (log = (log + part).slice(-5000)));
    try {
      await ready(
        async () =>
          (
            await fetch(target + "/readyz", {
              signal: AbortSignal.timeout(1000),
            })
          ).ok,
        go,
      );
    } catch (e) {
      console.error(log);
      throw e;
    }
    console.log(
      "Ready: PostgreSQL 17, HTTP peers and real prompt-studio binary",
    );
    process.env.PROMPT_STUDIO_API_TARGET = target;
    web = await preview({
      preview: { host: "127.0.0.1", port: await freePort(), strictPort: true },
    });
    browser = await chromium.launch({
      headless: true,
      ...(existsSync(chromium.executablePath()) ? { channel: "chromium" } : {}),
    });
    const context = await browser.newContext({
      viewport: { width: 1440, height: 960 },
    });
    const page = await context.newPage();
    page.setDefaultTimeout(6500);
    const errors = [];
    page.on("pageerror", (err) => {
      console.error(err);
      errors.push(err);
    });
    page.on("response", async (r) => {
      if (!r.ok() && r.url().includes("/v1/"))
        console.log(
          r.status(),
          r.request().method(),
          new URL(r.url()).pathname,
          await r.text().catch(() => ""),
        );
    });
    await page.goto(web.resolvedUrls.local[0]);
    try {
      await test(page, () =>
        docker(
          "exec",
          pg,
          "psql",
          "-U",
          "postgres",
          "-c",
          "UPDATE prompt_release_audits SET lease_until = now() - interval '1 second' WHERE status='pending' AND alias='preview'",
        ),
      );
      if (errors.length) throw errors[0];
    } catch (e) {
      console.error(
        await page
          .locator("body")
          .innerText()
          .catch(() => ""),
      );
      throw e;
    }
  } finally {
    process.off("SIGINT", interrupt);
    process.off("SIGTERM", interrupt);
    await stop();
  }
}
