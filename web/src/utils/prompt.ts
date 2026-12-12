import { createTwoFilesPatch } from "diff";
import { html as diffHtml } from "diff2html";
import type {
  Asset,
  ChatMessage,
  Environment,
  JsonObject,
  PromptSource,
  PromptType,
  SnippetSource,
  Version,
} from "../types/prompt";

export interface VariableSpec {
  name: string;
  type: "string" | "integer" | "number" | "boolean" | "array" | "object";
  required: boolean;
  defaultValue?: unknown;
  enumValues?: string[];
}

export function defaultPromptSource(promptType: PromptType): PromptSource {
  return {
    schemaVersion: "prompt/v1",
    templateSyntax: "mustache-strict/v1",
    promptType,
    body:
      promptType === "text"
        ? { template: "You are a helpful assistant." }
        : {
            messages: [
              { role: "system", template: "You are a helpful assistant." },
            ],
          },
    variablesSchema: { type: "object", properties: {}, required: [] },
  };
}

export function defaultSnippetSource(): SnippetSource {
  return {
    schemaVersion: "prompt-snippet/v1",
    category: "guidelines",
    content: "Follow organization safety and quality guidelines.",
  };
}

export function clonePromptSource(src: PromptSource): PromptSource {
  return JSON.parse(JSON.stringify(src)) as PromptSource;
}

function scanMustache(texts: string[]) {
  const vars: string[] = [];
  const snippets: string[] = [];
  const seenVars = new Set<string>();
  const seenSnips = new Set<string>();

  for (const text of texts) {
    let i = 0;
    while (i < text.length) {
      if (text[i] === "\\" && text.slice(i + 1, i + 3) === "{{") {
        i += 3;
        continue;
      }
      if (text.slice(i, i + 2) === "{{") {
        const end = text.indexOf("}}", i + 2);
        if (end < 0) break;
        const inner = text.slice(i + 2, end).trim();
        if (inner.startsWith(">")) {
          const key = inner.slice(1).trim();
          if (key && !seenSnips.has(key)) {
            seenSnips.add(key);
            snippets.push(key);
          }
        } else if (
          inner &&
          !inner.startsWith("#") &&
          !inner.startsWith("/") &&
          !inner.startsWith("!")
        ) {
          if (!seenVars.has(inner)) {
            seenVars.add(inner);
            vars.push(inner);
          }
        }
        i = end + 2;
        continue;
      }
      i += 1;
    }
  }
  return { vars, snippets };
}

export function promptTexts(src: PromptSource): string[] {
  if (src.promptType === "text") return [src.body.template ?? ""];
  return (src.body.messages ?? [])
    .filter(
      (m): m is Extract<ChatMessage, { template: string }> =>
        m.role !== "placeholder",
    )
    .map((m) => m.template ?? "");
}

export function extractTemplateTokens(src: PromptSource) {
  return scanMustache(promptTexts(src));
}

export function extractPlaceholders(src: PromptSource) {
  if (src.promptType !== "chat") return [];
  return (src.body.messages ?? []).filter(
    (m): m is Extract<ChatMessage, { role: "placeholder" }> =>
      m.role === "placeholder",
  );
}

export function readSchemaVariables(
  schema: JsonObject | undefined,
  detectedNames: string[] = [],
): VariableSpec[] {
  const props =
    schema &&
    typeof schema.properties === "object" &&
    schema.properties !== null
      ? (schema.properties as Record<string, Record<string, unknown>>)
      : {};
  const requiredSet = new Set(
    Array.isArray(schema?.required)
      ? schema.required.filter((x): x is string => typeof x === "string")
      : [],
  );
  const order = [...detectedNames];
  for (const name of Object.keys(props)) {
    if (!order.includes(name)) order.push(name);
  }
  return order.map((name) => {
    const def = props[name] ?? {};
    const rawType = typeof def.type === "string" ? def.type : "string";
    const type = (
      ["string", "integer", "number", "boolean", "array", "object"].includes(
        rawType,
      )
        ? rawType
        : "string"
    ) as VariableSpec["type"];
    const enumValues = Array.isArray(def.enum)
      ? def.enum.map((v) => String(v))
      : undefined;
    return {
      name,
      type,
      required: requiredSet.has(name),
      defaultValue: def.default,
      enumValues,
    };
  });
}

export function upsertSchemaVariable(
  schema: JsonObject | undefined,
  spec: VariableSpec,
): JsonObject {
  const next: JsonObject = schema
    ? (JSON.parse(JSON.stringify(schema)) as JsonObject)
    : {};
  if (!next.type) next.type = "object";
  const props =
    typeof next.properties === "object" && next.properties !== null
      ? { ...(next.properties as Record<string, Record<string, unknown>>) }
      : {};
  const existing =
    typeof props[spec.name] === "object" && props[spec.name] !== null
      ? { ...props[spec.name] }
      : {};
  existing.type = spec.type;
  if (spec.defaultValue !== undefined && spec.defaultValue !== "") {
    existing.default = coerceValue(spec.defaultValue, spec.type);
  } else {
    delete existing.default;
  }
  if (spec.enumValues && spec.enumValues.length > 0) {
    existing.enum = spec.enumValues.map((v) => coerceValue(v, spec.type));
  } else {
    delete existing.enum;
  }
  props[spec.name] = existing;
  next.properties = props;

  const req = new Set(
    Array.isArray(next.required)
      ? next.required.filter((x): x is string => typeof x === "string")
      : [],
  );
  if (spec.required) req.add(spec.name);
  else req.delete(spec.name);
  next.required = [...req];
  return next;
}

export function removeSchemaVariable(
  schema: JsonObject | undefined,
  name: string,
): JsonObject {
  const next: JsonObject = schema
    ? (JSON.parse(JSON.stringify(schema)) as JsonObject)
    : { type: "object", properties: {}, required: [] };
  if (typeof next.properties === "object" && next.properties !== null) {
    const props = {
      ...(next.properties as Record<string, Record<string, unknown>>),
    };
    delete props[name];
    next.properties = props;
  }
  if (Array.isArray(next.required)) {
    next.required = next.required.filter((x) => x !== name);
  }
  return next;
}

export function coerceValue(raw: unknown, type: VariableSpec["type"]): unknown {
  if (typeof raw !== "string") return raw;
  const trimmed = raw.trim();
  if (type === "integer") {
    const n = Number.parseInt(trimmed, 10);
    return Number.isNaN(n) ? raw : n;
  }
  if (type === "number") {
    const n = Number(trimmed);
    return Number.isNaN(n) ? raw : n;
  }
  if (type === "boolean") {
    if (trimmed === "true") return true;
    if (trimmed === "false") return false;
    return raw;
  }
  if (type === "array" || type === "object") {
    try {
      return JSON.parse(trimmed);
    } catch {
      return raw;
    }
  }
  return raw;
}

export function slugifySnippetAlias(name: string): string {
  const slug = name
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "_")
    .replace(/^_+|_+$/g, "");
  return slug || "snippet";
}

export function snippetVersionFromURI(uri: string): number | null {
  const m = uri.match(/\/versions\/v(\d+)$/);
  return m ? Number(m[1]) : null;
}

export function buildSnippetVersionURI(
  asset: Asset,
  versionNumber: number,
): string {
  return `${asset.artifactURI}/versions/v${versionNumber}`;
}

export function formatShortTime(iso?: string | null): string {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function envLabel(env: Environment | string): string {
  if (env === "production") return "生产";
  if (env === "staging") return "预发";
  if (env === "preview") return "预览";
  if (env.startsWith("agent:")) return `Agent ${env.slice(6)}`;
  return env;
}

export function envPillClass(env: Environment | string): string {
  if (env === "production") return "pill-green";
  if (env === "staging") return "pill-blue";
  if (env === "preview") return "pill-cyan";
  return "pill-amber";
}

export function versionTextForDiff(v: Version, expanded = false): string {
  if (v.kind === "snippet") return v.snippetPayload.content;
  const p = v.promptPayload;
  if (p.promptType === "text") {
    return expanded && p.compiledTemplate
      ? p.compiledTemplate
      : (p.body.template ?? "");
  }
  const msgs =
    expanded && p.compiledMessages
      ? p.compiledMessages
      : (p.body.messages ?? []);
  return msgs
    .map((m) =>
      m.role === "placeholder"
        ? `[placeholder:${m.name}${m.required ? " required" : ""}]`
        : `[${m.role}]\n${m.template}`,
    )
    .join("\n\n");
}

export function renderDiffHtml(
  leftLabel: string,
  leftText: string,
  rightLabel: string,
  rightText: string,
  mode: "side-by-side" | "line-by-line",
): string {
  const patch = createTwoFilesPatch(
    leftLabel,
    rightLabel,
    leftText,
    rightText,
    "",
    "",
    { context: 3 },
  );
  return diffHtml(patch, {
    drawFileList: false,
    matching: "lines",
    outputFormat: mode,
  });
}

export function isRecord(v: unknown): v is JsonObject {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

export function parseJsonObject(raw: string, label: string): JsonObject {
  const trimmed = raw.trim();
  if (!trimmed) return {};
  let parsed: unknown;
  try {
    parsed = JSON.parse(trimmed);
  } catch {
    throw new Error(`${label} 不是合法的 JSON`);
  }
  if (!isRecord(parsed)) {
    throw new Error(`${label} 必须是 JSON 对象`);
  }
  return parsed;
}
