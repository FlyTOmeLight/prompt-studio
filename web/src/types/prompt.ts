export type JsonObject = Record<string, unknown>;
export type Kind = "prompt" | "snippet";
export type PromptType = "text" | "chat";
export type Environment = "staging" | "preview" | "production";
export type Action = "promote" | "rollback";
export interface Page<T> {
  items: T[];
  nextCursor?: string;
}
export interface Filters {
  kind?: Kind;
  promptType?: PromptType;
  includeArchived?: boolean;
  query?: string;
  limit?: number;
  cursor?: string;
}
export interface Metadata {
  name: string;
  description: string;
  labels: Record<string, string>;
  prodRequireAdmin: boolean;
  prodRequireEval?: boolean;
}
export type NewAsset = Metadata &
  (
    | { kind: "prompt"; promptType: PromptType }
    | { kind: "snippet"; promptType?: never }
  );
export interface Asset extends Metadata {
  id: string;
  tenantID: string;
  projectID?: string;
  kind: Kind;
  promptType: PromptType | null;
  artifactID: string;
  artifactURI: string;
  latestVersion: number;
  prodRequireEval: boolean;
  archivedAt: string | null;
  createdAt: string;
  updatedAt: string;
}
export type Role = "system" | "user" | "assistant";
export type ChatMessage =
  | { role: Role; template: string }
  | { role: "placeholder"; name: string; required: boolean };
export interface RenderedMessage {
  role: Role;
  content: string;
}
export interface SnippetRef {
  artifactURI: string;
  contentDigest?: string;
}
export interface PromptSource {
  schemaVersion: "prompt/v1";
  templateSyntax: "mustache-strict/v1";
  promptType: PromptType;
  body: { template?: string; messages?: ChatMessage[] };
  snippets?: Record<string, SnippetRef>;
  variablesSchema: JsonObject;
  outputSchema?: JsonObject;
  recommendedModel?: JsonObject & {
    temperature?: number;
    topP?: number;
    maxTokens?: number;
  };
}
export interface SnippetSource {
  schemaVersion: "prompt-snippet/v1";
  category: string;
  content: string;
}
export type Source =
  | { promptSource: PromptSource; snippetSource?: never }
  | { snippetSource: SnippetSource; promptSource?: never };
export interface DraftSummary {
  draftID: string;
  revision: number;
  createdBy?: string;
  updatedAt: string;
}
export type Draft = DraftSummary & Source & { assetID: string; kind: Kind };
export interface VersionSummary {
  versionID: string;
  number: number;
  versionURI: string;
  commitMessage?: string;
  createdBy?: string;
  publishedAt: string;
}
interface Published {
  contentDigest: string;
  commitMessage: string;
}
export type Version = Omit<VersionSummary, "commitMessage"> & {
  assetID: string;
} & (
    | {
        kind: "prompt";
        promptPayload: PromptSource &
          Published & {
            compiledTemplate?: string;
            compiledMessages?: ChatMessage[];
          };
        snippetPayload?: never;
      }
    | {
        kind: "snippet";
        snippetPayload: SnippetSource & Published;
        promptPayload?: never;
      }
  );
export type PublishRequest = (
  | { draftID: string; expectedDraftRevision: number }
  | Source
) & { commitMessage: string; deleteDraftAfterPublish: boolean };
export interface PublishResult {
  version: Version;
  draftRetained: boolean;
  draftRetainedReason?:
    | "DeleteNotRequested"
    | "DraftRevisionConflict"
    | "DraftDeletionFailed";
}
export type Selector =
  | { alias: Environment; versionNumber?: never }
  | { versionNumber: number; alias?: never };
export type RenderRequest = (Selector | { draftID: string }) & {
  variables: JsonObject;
  placeholders?: Record<string, RenderedMessage[]>;
};
export interface RenderResult {
  promptType: PromptType;
  systemPrompt?: string;
  messages?: RenderedMessage[];
  outputSchema?: JsonObject;
  variablesDigest: string;
  manifest: { variablesDigest: string; snippetURIs: string[] };
}
export interface Dependent {
  projectID?: string;
  promptAssetID: string;
  promptName: string;
  promptVersion: number;
  aliases: Environment[];
  snippetAlias: string;
  snippetVersionURI: string;
}
export interface Dependents {
  activeItems: Dependent[];
  historicalItems: Dependent[];
}
export interface Alias {
  alias: Environment;
  revision: number;
  versionNumber: number | null;
  versionID: string | null;
  versionURI: string | null;
  updatedAt: string | null;
}
export interface Issue {
  code: string;
  field: string;
  message: string;
}
export interface Compatibility {
  currentVersion: number | null;
  targetVersion: number;
  compatible: boolean;
  breakingChanges: Issue[];
  warnings: Issue[];
}
export interface ReleaseRequest {
  evalRunId?: string;
  targetVersion: number;
  force: boolean;
  reason: string;
}
export interface Audit {
  evalRunId?: string;
  id: string;
  tenantID: string;
  projectID?: string;
  assetID: string;
  alias: Environment | `agent:${string}`;
  action: Action | AgentAction;
  targetAgentID?: string;
  canaryWeight?: number;
  forceMigrateActiveSessions?: boolean;
  subAgentName?: string;
  status: "pending" | "succeeded" | "failed" | "unknown";
  leaseUntil: string | null;
  fromVersion: number | null;
  fromAliasRevision: number;
  toVersion: number;
  toAliasRevision: number | null;
  force: boolean;
  reason: string;
  resolutionReason?: string;
  actorID: string;
  requestKey: string;
  createdAt: string;
  resolvedAt: string | null;
}
export type PlaygroundTarget = { label?: string } & (
  | ({ assetID: string } & (Selector | { draftID: string }))
  | { promptType: PromptType; promptSource: PromptSource }
);
export interface PlaygroundRequest {
  targets: PlaygroundTarget[];
  models?: {
    model: string;
    temperature?: number;
    maxTokens?: number;
    topP?: number;
  }[];
  variables: JsonObject;
  placeholders?: Record<string, RenderedMessage[]>;
  userInput?: string;
}
export interface PlaygroundCell {
  targetIndex: number;
  targetLabel: string;
  model: string;
  renderedText?: string;
  renderedMessages?: RenderedMessage[];
  manifest?: RenderResult["manifest"];
  output?: string;
  finishReason?: string;
  promptTokens: number;
  completionTokens: number;
  totalTokens: number;
  latencyMs: number;
  error?: string;
}
export interface GoldenEvalCase {
  id: string;
  variables?: JsonObject;
  placeholders?: Record<string, RenderedMessage[]>;
  userInput?: string;
  grader: "exact_match" | "contains" | "regex" | "json_schema" | "non_empty";
  expected?: string;
  expectedSchema?: JsonObject;
  caseInsensitive?: boolean;
}
export type GoldenEvalRequest = {
  model?: string;
  temperature?: number;
  maxTokens?: number;
  passThreshold?: number;
  baselineVersion?: number;
} & ({ cases: GoldenEvalCase[] } | { datasetURI: string });
export interface EvalRun {
  id: string;
  assetID: string;
  versionNumber: number;
  versionURI: string;
  baselineVersionURI?: string;
  datasetURI?: string;
  source: string;
  status: "running" | "passed" | "failed" | "error" | "insufficient_evidence";
  createdAt: string;
  finishedAt?: string;
  createdBy: string;
  summary: {
    error?: string;
    llmCalls: number;
    llmSuccesses: number;
    model: string;
    passThreshold: number;
    passRate: number;
    passedCount: number;
    failedCount: number;
    errorCount: number;
    baselinePassRate?: number;
    passRateDelta?: number;
    results?: {
      id: string;
      grader: string;
      passed: boolean;
      output?: string;
      error?: string;
      baselinePassed?: boolean;
      baselineError?: string;
    }[];
  };
}

export interface Resolution {
  resolvedStatus: "succeeded" | "failed";
  reason: string;
  toAliasRevision?: number;
}

export type AgentAction =
  | "agent_canary_start"
  | "agent_canary_adjust"
  | "agent_canary_promote"
  | "agent_canary_rollback";
export interface AgentRolloutRequest {
  agentID: string;
  action: AgentAction;
  expectedRolloutRevision: number;
  targetVersion?: number;
  subAgentName?: string;
  promptDefaults?: JsonObject;
  canaryWeight: number;
  forceMigrateActiveSessions?: boolean;
  force?: boolean;
  reason?: string;
  evalRunId?: string;
}
export interface AgentRolloutResponse {
  audit: Audit;
  agent: {
    id: string;
    publishedVersion: number;
    latestVersion: number;
    canaryVersion: number | null;
    canaryWeight: number;
    rolloutRevision: number;
  } | null;
  migratedSessions?: number | null;
}
export interface PromptMetricGroup {
  artifactID: string;
  promptVersion: string;
  agentID: string;
  agentVersion: string;
  routingBucket: string;
  runCount: number;
  completedCount: number;
  failedCount: number;
  canceledCount: number;
  successRate: number;
  p50DurationMs: number;
  p95DurationMs: number;
  totalTokens: number;
  totalCostUSD: number;
}
export interface PromptMetricsResponse {
  assetID: string;
  artifactID: string;
  since: string;
  until: string;
  items: PromptMetricGroup[];
}
