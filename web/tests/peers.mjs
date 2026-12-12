// Only the upstream services are simulated. Prompt Studio owns validation,
// compilation, projection, authorization checks and release history.
import { createServer } from "node:http";
import { randomUUID } from "node:crypto";
export function peers() {
  const assets = new Map();
  const agents = new Map();
  return createServer(async (req, res) => {
    const send = (code, obj) => {
      res.writeHead(code, { "content-type": "application/json" });
      res.end(JSON.stringify(obj));
    };
    const fail = (statusCode, code) =>
      send(statusCode, { statusCode, code, message: code });
    try {
      const { pathname, searchParams } = new URL(req.url, "http://localhost");
      const method = req.method;
      let text = "";
      req.setEncoding("utf8");
      for await (const part of req) text += part;
      const body = JSON.parse(text || "{}");
      if (pathname === "/chat/completions" && method === "POST") {
        if (!body.messages?.length || !body.model)
          return fail(400, "InvalidInput");
        return send(200, {
          model: body.model,
          choices: [
            {
              message: {
                content: body.model + " / " + body.messages[0].content,
              },
              finish_reason: "stop",
            },
          ],
          usage: { prompt_tokens: 8, completion_tokens: 4, total_tokens: 12 },
        });
      }
      if (pathname === "/internal/v1/scope/resolve") {
        if (body.api_key !== "e2e-token" || body.tenant_id !== "tenant")
          return fail(401, "Unauthorized");
        return send(200, {
          tenant_id: body.tenant_id,
          project_id: body.project_id,
          user_id: "admin",
          principal: { id: "admin" },
          ownership_state: "active",
        });
      }
      if (pathname === "/internal/v1/access/check") {
        return send(200, {
          tenant_id: body.tenant_id,
          project_id: body.project_id,
          allowed: body.user_id === "admin" && body.tenant_id === "tenant",
        });
      }
      const project = req.headers["x-forge-project-id"] || null;
      const agentRoute = pathname.match(/^\/v1\/agents\/([^/]+)\/rollout$/);
      if (method === "PUT" && agentRoute) {
        if (
          req.headers.authorization !== "Bearer e2e-token" ||
          req.headers["x-forge-tenant-id"] !== "tenant" ||
          project !== "project"
        )
          return fail(403, "OwnerMismatch");
        const [, id] = agentRoute;
        const agent = agents.get(id) ?? {
          id,
          publishedVersion: 3,
          latestVersion: 3,
          canaryVersion: null,
          canaryWeight: 0,
          rolloutRevision: 0,
        };
        if (body.expectedRolloutRevision !== agent.rolloutRevision)
          return fail(409, "RevisionConflict");
        if (body.createCanaryFromPublished) {
          const { artifactURI: uri, defaults } = body.promptOverride ?? {};
          if (
            !uri ||
            (defaults !== undefined &&
              (!defaults ||
                typeof defaults !== "object" ||
                Array.isArray(defaults))) ||
            ![...assets.values()].some(
              (s) =>
                s.artifact.projectID === project &&
                s.versions.some((v) => v.versionUri === uri),
            )
          )
            return fail(400, "InvalidOverride");
          agent.canaryVersion = ++agent.latestVersion;
        } else if (!agent.canaryVersion || body.promptOverride)
          return fail(400, "InvalidCandidate");
        agent.canaryWeight = body.canaryWeight;
        if (body.promoteCanary) {
          agent.publishedVersion = agent.canaryVersion;
          agent.canaryVersion = null;
          agent.canaryWeight = 0;
        }
        agent.rolloutRevision++;
        agents.set(id, agent);
        return send(200, {
          agent,
          migratedSessions: body.forceMigrateActiveSessions ? 2 : 0,
        });
      }
      if (pathname === "/internal/v1/metrics/prompts" && method === "GET") {
        const artifactID = searchParams.get("artifactID");
        if (
          req.headers.authorization !== "Bearer " + "t".repeat(32) ||
          req.headers["x-impersonate-target-tenant-id"] !== "tenant" ||
          req.headers["x-impersonate-target-project-id"] !== "project" ||
          req.headers["x-impersonate-target-user-id"] !== "admin" ||
          assets.get(artifactID)?.artifact.projectID !== "project"
        )
          return fail(403, "PropagationMismatch");
        const base = {
          artifactID,
          promptVersion: "1",
          agentID: "support",
          agentVersion: "3",
          routingBucket: "primary",
          runCount: 20,
          completedCount: 19,
          failedCount: 1,
          canceledCount: 0,
          successRate: 0.95,
          p50DurationMs: 51,
          p95DurationMs: 98,
          totalTokens: 5600,
          totalCostUSD: 0.072,
        };
        const items = [
          base,
          {
            ...base,
            agentVersion: "4",
            routingBucket: "canary",
            promptVersion: "2",
            completedCount: 20,
            failedCount: 0,
            successRate: 1,
            totalCostUSD: 0.061,
          },
          { ...base, agentID: "secondary" },
        ];
        const filter = searchParams.get("agentID");
        return send(200, {
          items: items.filter((g) => !filter || g.agentID === filter),
        });
      }
      const now = new Date().toISOString();
      if (pathname === "/v1/artifacts" && method === "POST") {
        const id = randomUUID();
        const artifact = {
          ...body,
          id,
          tenantID: "tenant",
          projectID: project,
          state: "active",
          artifactUri: `artifact://tenant${project ? "/projects/" + project : ""}/artifacts/${body.type}/${id}`,
          createdAt: now,
          updatedAt: now,
        };
        assets.set(id, {
          artifact,
          drafts: new Map(),
          versions: [],
          aliases: new Map(),
        });
        return send(201, artifact);
      }
      const resolve = pathname === "/v1/resolve";
      const [id, resource, item] = resolve
        ? body.uri.split("/artifacts/")[1].split("/").slice(1)
        : pathname.split("/").slice(3);
      const store = assets.get(id);
      if (!store) return fail(404, "ResourceNotFound");
      const { artifact, drafts, versions, aliases } = store;
      if (project !== artifact.projectID) return fail(403, "ScopeMismatch");
      const version = versions.find((v) => v.id === item);
      if (resolve)
        return send(200, {
          artifact,
          version: resource === "aliases" ? aliases.get(item)?.target : version,
        });
      if (resource === "archive") {
        artifact.state = "archived";
        artifact.updatedAt = now;
        return send(200, artifact);
      }
      if (!resource) return send(200, artifact);
      if (resource === "drafts") {
        if (method === "POST") {
          const draft = {
            ...body,
            id: randomUUID(),
            artifactID: id,
            revision: 1,
            createdAt: now,
            updatedAt: now,
          };
          drafts.set(draft.id, draft);
          return send(201, draft);
        }
        if (!item) return send(200, { items: [...drafts.values()] });
        const d = drafts.get(item);
        if (!d) return fail(404, "DraftNotFound");
        if (method === "GET") return send(200, d);
        if (
          (body.expectedRevision ??
            Number(searchParams.get("expectedRevision"))) !== d.revision
        )
          return fail(409, "RevisionConflict");
        if (method === "DELETE") {
          drafts.delete(item);
          return send(204);
        }
        if (method === "PUT") {
          Object.assign(d, body, { revision: d.revision + 1, updatedAt: now });
          return send(200, { draft: d, appliedRevision: d.revision });
        }
      }
      if (resource === "versions") {
        if (method === "POST") {
          const sequence = versions.length + 1;
          const v = {
            ...body,
            id: "v" + sequence,
            artifactID: id,
            sequence,
            version: String(sequence),
            state: "ready",
            versionUri: artifact.artifactUri + "/versions/v" + sequence,
            createdBy: "admin",
            publishedAt: now,
          };
          versions.unshift(v);
          return send(201, v);
        }
        if (item)
          return version ? send(200, version) : fail(404, "VersionNotFound");
        const number = searchParams.get("number");
        return send(200, {
          items: versions.filter(
            (v) => !number || v.sequence === Number(number),
          ),
        });
      }
      if (resource === "aliases") {
        const alias = aliases.get(item);
        if (method === "GET")
          return alias ? send(200, alias) : fail(404, "AliasNotFound");
        if (method === "PUT") {
          if (body.expectedRevision !== (alias?.revision ?? 0))
            return fail(409, "RevisionConflict");
          const target = versions.find((v) => v.id === body.versionID);
          if (!target) return fail(404, "VersionNotFound");
          const next = {
            name: item,
            artifactID: id,
            revision: body.expectedRevision + 1,
            target,
          };
          aliases.set(item, next);
          // Simulate a lost acknowledgement and intervening change on preview.
          if (item === "preview") {
            next.revision++;
            return fail(503, "OperationOutcomeUnknown");
          }
          return send(200, next);
        }
      }
      console.error("Unexpected peer request", method, pathname);
      fail(404, "ResourceNotFound");
    } catch (e) {
      console.error(e);
      fail(500, "StubFailure");
    }
  });
}
