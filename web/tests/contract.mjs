import { readFileSync } from "node:fs";
import assert from "node:assert/strict";
import ts from "typescript";

// Count successful requests against the checked-in API route templates.
export function coverage(page) {
  const { paths, definitions } = JSON.parse(
    readFileSync("../doc/openapi/swagger.json", "utf8"),
  );
  assert.deepEqual(definitions["promptv1.PlaygroundRunRequest"].required, [
    "targets",
  ]);
  assert.deepEqual(definitions["promptv1.GoldenEvalCase"].required.sort(), [
    "grader",
    "id",
  ]);
  console.log("PASS Swagger requires targets, id and grader");
  const operations = Object.entries(paths).flatMap(([path, methods]) =>
    Object.keys(methods).map((method) => ({
      method: method.toUpperCase(),
      path,
      pattern: new RegExp("^" + path.replace(/\{[^}]+\}/g, "[^/]+") + "$"),
    })),
  );
  const pending = new Set(operations);
  const invalid = [];
  page.context().on("response", (response) => {
    const req = response.request();
    const path = new URL(req.url()).pathname;
    const op = operations.find(
      (o) => o.method === req.method() && o.pattern.test(path),
    );
    if (!op) return;
    const headers = req.headers();
    if (
      headers.authorization !== "Bearer e2e-token" ||
      headers["x-forge-tenant-id"] !== "tenant" ||
      (op.method !== "GET" &&
        !/^[a-f0-9-]{36}$/.test(headers["idempotency-key"]))
    )
      invalid.push(op.path);
    if (response.ok()) pending.delete(op);
  });
  return () => {
    assert.deepEqual(invalid, []);
    assert.deepEqual(
      [...pending].map((o) => o.method + " " + o.path),
      [],
    );
    console.log(
      "PASS",
      operations.length,
      "API operations with 2xx responses, authorization, tenant and mutation idempotency headers",
    );
  };
}

// Resolve is a consumer API without a dedicated workbench page. Run both
// selectors in the browser using the same TS client, against the same server.
export async function checkResolve(page) {
  const source = readFileSync("src/api/client.ts", "utf8");
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: {
      target: ts.ScriptTarget.ES2022,
      module: ts.ModuleKind.ESNext,
    },
  });
  const result = await page.evaluate(
    async (url) => {
      const { client } = await import(url);
      const api = client(
        JSON.parse(localStorage.getItem("prompt-studio.scope")),
      );
      const { items } = await api.list({ kind: "prompt", query: "Greeting" });
      const asset = api.asset(items[0].id);
      const version = await asset.resolve({ versionNumber: 1 });
      const alias = await asset.resolvePost({ alias: "production" });
      return [
        version.number,
        alias.number,
        version.versionURI === alias.versionURI,
      ];
    },
    "data:text/javascript;base64," + Buffer.from(outputText).toString("base64"),
  );
  assert.deepEqual(result, [1, 1, true]);
}
