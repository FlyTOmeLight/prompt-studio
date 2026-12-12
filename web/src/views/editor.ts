import type { Source, ChatMessage, JsonObject, Asset } from "../types/prompt";
export function json(text: string, label: string): JsonObject {
  try {
    const obj = JSON.parse(text);
    if (obj && typeof obj === "object" && !Array.isArray(obj)) return obj;
  } catch {}
  throw Error(label + " 需要有效的 JSON 对象");
}
export const pretty = (value: unknown) => JSON.stringify(value, null, 2);
export function emptySource(
  asset: Asset,
  category: string,
  content: string,
): Source {
  if (!asset.promptType)
    return {
      snippetSource: { schemaVersion: "prompt-snippet/v1", category, content },
    };
  return {
    promptSource: {
      schemaVersion: "prompt/v1",
      templateSyntax: "mustache-strict/v1",
      promptType: asset.promptType,
      body:
        asset.promptType === "chat"
          ? { messages: [{ role: "user", template: "" }] }
          : { template: "" },
      variablesSchema: { type: "object", properties: {}, required: [] },
    },
  };
}
export function fields(src: Source) {
  const p = src.promptSource,
    s = src.snippetSource;
  return {
    category: s?.category ?? "",
    content: s?.content ?? "",
    template: p?.body.template ?? "",
    messages: (p?.body.messages ?? []).map((m) => ({ ...m })),
    refs: Object.entries(p?.snippets ?? {}).map(([alias, r]) => ({
      alias,
      artifactURI: r.artifactURI,
    })),
    schema: pretty(p?.variablesSchema ?? {}),
    output: p?.outputSchema ? pretty(p.outputSchema) : "",
    model: { ...p?.recommendedModel } as Record<string, unknown>,
  };
}
export type Editor = ReturnType<typeof fields>;
export function changeRole(
  form: Editor,
  index: number,
  role: ChatMessage["role"],
) {
  const old = form.messages[index];
  form.messages[index] =
    role === "placeholder"
      ? { role, name: "", required: true }
      : { role, template: old.role === "placeholder" ? "" : old.template };
}
export function source(form: Editor, asset: Asset): Source {
  const src = emptySource(asset, form.category, form.content);
  const p = src.promptSource;
  if (!p) return src;
  p.body =
    asset.promptType === "text"
      ? { template: form.template }
      : { messages: form.messages };
  p.variablesSchema = json(form.schema, "variablesSchema");
  if (form.output.trim()) p.outputSchema = json(form.output, "outputSchema");
  if (
    new Set(form.refs.map((r) => r.alias)).size !== form.refs.length ||
    form.refs.some((r) => !r.alias || !r.artifactURI)
  )
    throw Error("片段需要唯一别名和版本 URI");
  p.snippets = Object.fromEntries(
    form.refs.map(({ alias, artifactURI }) => [alias, { artifactURI }]),
  );
  p.recommendedModel = Object.fromEntries(
    Object.entries(form.model).filter(([, v]) => v !== ""),
  );
  return src;
}
