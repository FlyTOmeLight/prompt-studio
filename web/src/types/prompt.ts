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
  targetVersion: number;
  force: boolean;
  reason: string;
}
export interface Audit {
  id: string;
  tenantID: string;
  projectID?: string;
  assetID: string;
  alias: Environment;
  action: Action;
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
export interface Resolution {
  resolvedStatus: "succeeded" | "failed";
  reason: string;
  toAliasRevision?: number;
}
