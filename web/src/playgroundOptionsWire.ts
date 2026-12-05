import { bearerFailure, bearerJSON } from "./playgroundBearer.ts";
import { PlaygroundError } from "./playgroundProtocol.ts";

// Per-request options of the Playground Chat
// (playground_request_options): guardrails the session may add, usage tags
// from the allowed list and context from a vector store the key may search.

export type SelectableGuardrail = {
  id: string;
  name: string;
  mode: string;
  stages: string[];
  models: string[];
};
export type RequestOptionsView = {
  guardrails: SelectableGuardrail[];
  tags: Record<string, string[]>;
};

export function requestOptionsView(value: unknown): RequestOptionsView | null {
  const v = value as any;
  if (!v || typeof v !== "object") return null;
  const guardrails = Array.isArray(v.guardrails)
    ? v.guardrails
        .filter(
          (g: any) =>
            g &&
            typeof g.id === "string" &&
            /^[a-z][a-z0-9_-]{0,63}$/.test(g.id),
        )
        .map((g: any) => ({
          id: g.id,
          name: typeof g.name === "string" ? g.name : g.id,
          mode: typeof g.mode === "string" ? g.mode : "",
          stages: Array.isArray(g.stages) ? g.stages.map(String) : ["input"],
          models: Array.isArray(g.models) ? g.models.map(String) : [],
        }))
    : [];
  const tags: Record<string, string[]> = {};
  if (v.tags && typeof v.tags === "object")
    for (const [name, values] of Object.entries<any>(v.tags))
      if (tagToken.test(name) && Array.isArray(values))
        tags[name] = values.filter(
          (x: unknown) => typeof x === "string" && tagToken.test(x),
        );
  return { guardrails, tags };
}

const tagToken = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/;
export const vectorLimits = { queryCharacters: 2000, contextCharacters: 6000 };

// requestHeaders turns the chosen guardrails and tags into the two request
// headers; nothing is sent when nothing is chosen.
export function requestHeaders(
  guardrails: string[],
  tags: Record<string, string>,
): Record<string, string> {
  const out: Record<string, string> = {};
  if (guardrails.length) out["X-Gateway-Add-Guardrails"] = guardrails.join(",");
  const set = Object.entries(tags).filter(([, v]) => v);
  if (set.length)
    out["X-Gateway-Tags"] = JSON.stringify(Object.fromEntries(set));
  return out;
}

export type VectorStore = { id: string; name: string };
export type VectorHit = { filename: string; score: number; text: string };

export async function listVectorStores(
  key: string,
  signal: AbortSignal,
  fetcher: typeof fetch = fetch,
): Promise<VectorStore[]> {
  const r = await bearerJSON("/v1/vector_stores", { key, signal }, fetcher);
  if (r.status !== 200)
    throw new PlaygroundError(bearerFailure(r.status, "vector stores"));
  const data = r.data?.data;
  if (!Array.isArray(data))
    throw new PlaygroundError("The vector store list is invalid.");
  return data
    .filter(
      (s: any) =>
        s && typeof s.id === "string" && /^[A-Za-z0-9_-]{1,128}$/.test(s.id),
    )
    .slice(0, 100)
    .map((s: any) => ({
      id: s.id,
      name: typeof s.name === "string" && s.name ? s.name.slice(0, 128) : s.id,
    }));
}

// searchVectorStore runs one search with the user's message as the query.
export async function searchVectorStore(
  key: string,
  store: string,
  query: string,
  maxResults: number,
  signal: AbortSignal,
  fetcher: typeof fetch = fetch,
): Promise<VectorHit[]> {
  if (!/^[A-Za-z0-9_-]{1,128}$/.test(store))
    throw new PlaygroundError("Pick a vector store.");
  const r = await bearerJSON(
    `/v1/vector_stores/${encodeURIComponent(store)}/search`,
    {
      key,
      signal,
      method: "POST",
      body: {
        query: query.slice(0, vectorLimits.queryCharacters),
        max_num_results: maxResults,
      },
    },
    fetcher,
  );
  if (r.status !== 200)
    throw new PlaygroundError(bearerFailure(r.status, "vector store search"));
  const data = r.data?.data;
  if (!Array.isArray(data))
    throw new PlaygroundError("The search answer is invalid.");
  return data.slice(0, 20).map((h: any) => ({
    filename: typeof h?.filename === "string" ? h.filename.slice(0, 256) : "",
    score: typeof h?.score === "number" ? h.score : 0,
    text: Array.isArray(h?.content)
      ? h.content
          .filter((c: any) => c?.type === "text" && typeof c.text === "string")
          .map((c: any) => c.text)
          .join("\n")
      : "",
  }));
}

// contextBlock is the retrieved text added to the system prompt, bounded.
export function contextBlock(store: string, hits: VectorHit[]): string {
  if (!hits.length) return "";
  let out = `Context retrieved from vector store ${store}:`;
  for (const [i, h] of hits.entries()) {
    const item = `\n\n[${i + 1}] ${h.filename}\n${h.text}`;
    if (out.length + item.length > vectorLimits.contextCharacters) break;
    out += item;
  }
  return out;
}

// withContext appends the context to the system prompt, cut so the whole
// stays within the system prompt limit.
export function withContext(
  system: string,
  context: string,
  limit = 8000,
): string {
  if (!context) return system;
  const head = system.trim() ? `${system.trim()}\n\n` : "";
  return (head + context).slice(0, Math.max(head.length, limit));
}

// Only these request headers may be added by the request options, and
// the prompt revision a Playground variant declares.
export const optionHeaderNames = [
  "X-Gateway-Add-Guardrails",
  "X-Gateway-Tags",
  "X-Gateway-Prompt-Id",
  "X-Gateway-Prompt-Revision",
];
export function optionHeaders(headers?: Record<string, string>) {
  const out: Record<string, string> = {};
  for (const name of optionHeaderNames)
    if (headers?.[name] && !/[\r\n]/.test(headers[name]))
      out[name] = headers[name];
  return out;
}
