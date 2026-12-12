import type {
  Action,
  AgentRolloutRequest,
  AgentRolloutResponse,
  PromptMetricsResponse,
  PlaygroundRequest,
  PlaygroundCell,
  EvalRun,
  GoldenEvalRequest,
  Alias,
  Asset,
  Audit,
  Compatibility,
  Dependents,
  Draft,
  DraftSummary,
  Environment,
  Filters,
  JsonObject,
  Metadata,
  NewAsset,
  Page,
  PublishRequest,
  PublishResult,
  ReleaseRequest,
  RenderRequest,
  RenderResult,
  Resolution,
  Selector,
  Source,
  Version,
  VersionSummary,
} from "../types/prompt";
export interface Scope {
  token: string;
  tenant: string;
  project: string;
}
export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    readonly requestId?: string,
    readonly details?: JsonObject & { field?: string },
  ) {
    super(message);
    this.name = "ApiError";
  }
}
export function describe(e: unknown) {
  if (e instanceof ApiError)
    return [e.code, e.details?.field, e.message, e.requestId]
      .filter(Boolean)
      .join(" · ");
  return e instanceof Error ? e.message : String(e);
}
const segment = encodeURIComponent;
function query(params: object) {
  const q = new URLSearchParams();
  for (const [key, value] of Object.entries(params))
    if (value !== undefined && value !== "") q.set(key, String(value));
  return q.size ? "?" + q : "";
}
function idempotencyKey() {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function")
    return crypto.randomUUID();
  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  bytes[6] = (bytes[6] & 0x0f) | 0x40;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join(
    "",
  );
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}
export function client(scope: Scope) {
  async function request<T>(
    path: string,
    method = "GET",
    data?: unknown,
  ): Promise<T> {
    const headers = new Headers({
      Authorization: "Bearer " + scope.token,
      "x-forge-tenant-id": scope.tenant,
    });
    if (scope.project) headers.set("x-forge-project-id", scope.project);
    if (method !== "GET") headers.set("Idempotency-Key", idempotencyKey());
    if (data !== undefined) headers.set("Content-Type", "application/json");
    const res = await fetch("/v1" + path, {
      method,
      headers,
      body: JSON.stringify(data),
      redirect: "error",
      credentials: "omit",
    });
    if (res.status === 204) return undefined as T;
    if (!res.ok) {
      const err = await res.json().catch(() => null);
      throw new ApiError(
        res.status,
        err?.code ?? "HTTP " + res.status,
        err?.message ?? res.statusText,
        err?.requestId,
        err?.details,
      );
    }
    return res.json();
  }
  function runPlayground(data: PlaygroundRequest) {
    return request<{ cells: PlaygroundCell[] }>(
      "/playground/run",
      "POST",
      data,
    );
  }
  function asset(id: string) {
    const path = "/prompts/" + segment(id);
    const draftPath = (key: string) => path + "/drafts/" + segment(key);
    const aliasPath = (name: Environment) => path + "/aliases/" + name;
    return {
      get: () => request<Asset>(path),
      update: (data: Partial<Metadata>) => request<Asset>(path, "PATCH", data),
      archive: () => request<Asset>(path + "/archive", "POST"),
      dependents: () => request<Dependents>(path + "/dependents"),
      drafts: (cursor?: string) =>
        request<Page<DraftSummary>>(path + "/drafts" + query({ cursor })),
      draft: (key: string) => request<Draft>(draftPath(key)),
      createDraft: (data: Source | { sourceVersionNumber: number }) =>
        request<Draft>(path + "/drafts", "POST", data),
      save: (key: string, expectedRevision: number, data: Source) =>
        request<Draft>(draftPath(key), "PUT", { ...data, expectedRevision }),
      deleteDraft: (key: string, expectedRevision: number) =>
        request<void>(draftPath(key) + query({ expectedRevision }), "DELETE"),
      versions: (cursor?: string) =>
        request<Page<VersionSummary>>(path + "/versions" + query({ cursor })),
      version: (number: number) =>
        request<Version>(path + "/versions/" + number),
      publish: (data: PublishRequest) =>
        request<PublishResult>(path + "/versions", "POST", data),
      render: (data: RenderRequest) =>
        request<RenderResult>(path + "/render", "POST", data),
      resolve: (s: Selector) =>
        request<Version>(
          path +
            "/resolve" +
            query({ version: s.versionNumber, alias: s.alias }),
        ),
      resolvePost: (s: Selector) =>
        request<Version>(path + "/resolve", "POST", s),
      runPlayground,
      runGoldenEval: (number: number, data: GoldenEvalRequest) =>
        request<EvalRun>(
          path + "/versions/" + number + "/evals/golden",
          "POST",
          data,
        ),
      listVersionEvals: (number: number, cursor?: string) =>
        request<Page<EvalRun>>(
          path + "/versions/" + number + "/evals" + query({ cursor }),
        ),
      getEvalRun: (id: string) =>
        request<EvalRun>(path + "/evals/" + segment(id)),
      agentRollout: (data: AgentRolloutRequest) =>
        request<AgentRolloutResponse>(path + "/agent-rollout", "POST", data),
      metrics: (
        filters: { agentID?: string; since?: string; until?: string } = {},
      ) => request<PromptMetricsResponse>(path + "/metrics" + query(filters)),
      aliases: () => request<{ items: Alias[] }>(path + "/aliases"),
      compatibility: (name: Environment, targetVersion: number) =>
        request<Compatibility>(aliasPath(name) + "/compatibility", "POST", {
          targetVersion,
        }),
      release: (name: Environment, action: Action, data: ReleaseRequest) =>
        request<Audit>(aliasPath(name) + "/" + action, "POST", data),
      audits: (alias?: Environment, cursor?: string) =>
        request<Page<Audit>>(path + "/audits" + query({ alias, cursor })),
      resolveAudit: (auditID: string, data: Resolution) =>
        request<Audit>(
          path + "/audits/" + segment(auditID) + "/resolve",
          "POST",
          data,
        ),
    };
  }
  return {
    asset,
    runPlayground,
    list: (filters: Filters) =>
      request<Page<Asset>>("/prompts" + query(filters)),
    create: (data: NewAsset) => request<Asset>("/prompts", "POST", data),
  };
}
export type Client = ReturnType<typeof client>;
export type AssetApi = ReturnType<Client["asset"]>;
export async function allPages<T>(
  fetchPage: (cursor?: string) => Promise<Page<T>>,
) {
  const rows: T[] = [];
  let cursor: string | undefined;
  do {
    const page = await fetchPage(cursor);
    rows.push(...(page.items ?? []));
    cursor = page.nextCursor;
  } while (cursor);
  return rows;
}
