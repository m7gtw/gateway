import { bearerFailure, bearerJSON } from "./playgroundBearer.ts";
import { PlaygroundError } from "./playgroundProtocol.ts";

// Prompt registry in the Playground (playground_prompts). Prompts
// and their revisions are read with the console session; a revision is
// rendered with the inference key through the same bearer route an
// application uses, so the key's scope and team decide what renders.

export type PromptSummary = {
  id: string;
  name: string;
  team: string;
  publishedRevision: number;
  currentRevision: number;
};
export type PromptRevisionSummary = { revision: number; createdAt: string };
export type PromptVariableSpec = {
  required: boolean;
  enum?: string[];
  maxLength?: number;
};
export type PromptRevisionDetail = {
  revision: number;
  messages: { role: string; content: string }[];
  variables: Record<string, PromptVariableSpec>;
  typed: boolean;
};
export type RenderedPrompt = {
  id: string;
  revision: number;
  contentHash: string;
  messages: { role: "system" | "user" | "assistant"; content: string }[];
};

export const promptIDPattern = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/;

export function promptSummaries(data: unknown): PromptSummary[] {
  const items = (data as any)?.items;
  if (!Array.isArray(items)) return [];
  return items
    .filter(
      (p: any) =>
        p &&
        typeof p.id === "string" &&
        promptIDPattern.test(p.id) &&
        !p.deleted &&
        !p.disabled,
    )
    .map((p: any) => ({
      id: p.id,
      name: typeof p.name === "string" && p.name ? p.name.slice(0, 128) : p.id,
      team: typeof p.team === "string" ? p.team : "",
      publishedRevision: Number.isInteger(p.published_revision)
        ? p.published_revision
        : 0,
      currentRevision: Number.isInteger(p.current_revision)
        ? p.current_revision
        : 0,
    }));
}

export function revisionSummaries(data: unknown): PromptRevisionSummary[] {
  const items = (data as any)?.items;
  if (!Array.isArray(items)) return [];
  return items
    .filter((v: any) => v && Number.isInteger(v.revision) && v.revision > 0)
    .map((v: any) => ({
      revision: v.revision,
      createdAt: typeof v.created_at === "string" ? v.created_at : "",
    }))
    .sort((a, b) => b.revision - a.revision);
}

export function revisionDetail(data: unknown): PromptRevisionDetail {
  const d = data as any;
  const prompt = d?.prompt ?? {};
  const messages = Array.isArray(prompt.messages)
    ? prompt.messages
        .filter(
          (m: any) =>
            m && typeof m.role === "string" && typeof m.content === "string",
        )
        .map((m: any) => ({ role: m.role, content: m.content }))
    : [];
  const variables: Record<string, PromptVariableSpec> = {};
  if (prompt.variables && typeof prompt.variables === "object")
    for (const [name, v] of Object.entries<any>(prompt.variables))
      if (/^[A-Za-z_][A-Za-z0-9_]{0,63}$/.test(name))
        variables[name] = {
          required: Boolean(v?.required),
          ...(Array.isArray(v?.enum)
            ? { enum: v.enum.filter((e: unknown) => typeof e === "string") }
            : {}),
          ...(Number.isInteger(v?.max_length) && v.max_length > 0
            ? { maxLength: v.max_length }
            : {}),
        };
  const typed = Boolean(
    prompt.input_schema && Object.keys(prompt.input_schema).length,
  );
  return { revision: d?.revision ?? 0, messages, variables, typed };
}

// promptVariables builds the variables object: named string values, or a
// typed prompt's JSON object.
export function promptVariables(
  detail: PromptRevisionDetail,
  values: Record<string, string>,
  json: string,
):
  | { ok: true; variables: Record<string, unknown> }
  | { ok: false; error: string } {
  if (detail.typed) {
    try {
      const v = JSON.parse(json || "{}");
      if (!v || typeof v !== "object" || Array.isArray(v))
        return { ok: false, error: "Variables must be a JSON object." };
      return { ok: true, variables: v };
    } catch {
      return { ok: false, error: "Variables must be valid JSON." };
    }
  }
  const out: Record<string, unknown> = {};
  for (const [name, spec] of Object.entries(detail.variables)) {
    const value = values[name] ?? "";
    if (!value && spec.required)
      return { ok: false, error: `Fill the variable ${name}.` };
    if (value) out[name] = value;
  }
  return { ok: true, variables: out };
}

// renderPrompt renders one published revision with the inference key
// (POST /v1/prompts/{id}/render); a different current publication is 409.
export async function renderPrompt(
  key: string,
  id: string,
  revision: number,
  variables: Record<string, unknown>,
  signal: AbortSignal,
  fetcher: typeof fetch = fetch,
): Promise<RenderedPrompt> {
  if (!promptIDPattern.test(id) || !Number.isInteger(revision) || revision < 1)
    throw new PlaygroundError("Pick a prompt and a revision.");
  const r = await bearerJSON(
    `/v1/prompts/${encodeURIComponent(id)}/render`,
    { key, signal, method: "POST", body: { revision, variables } },
    fetcher,
  );
  if (r.status === 400)
    throw new PlaygroundError(
      "The variables do not match what the prompt accepts.",
    );
  if (r.status === 409)
    throw new PlaygroundError(
      `Revision ${revision} is no longer the published one. Reload the prompt.`,
    );
  if (r.status !== 200)
    throw new PlaygroundError(bearerFailure(r.status, "prompt rendering"));
  const d = r.data ?? {};
  if (
    !Array.isArray(d.messages) ||
    d.messages.length > 40 ||
    d.messages.some(
      (m: any) =>
        !m ||
        !["system", "user", "assistant"].includes(m.role) ||
        typeof m.content !== "string",
    )
  )
    throw new PlaygroundError("The rendered prompt has an unsupported shape.");
  return {
    id,
    revision: Number.isInteger(d.revision) ? d.revision : revision,
    contentHash: typeof d.content_hash === "string" ? d.content_hash : "",
    messages: d.messages,
  };
}

// The rendered messages as the Chat state: system text, earlier turns and
// the last user message as the prompt to send.
export function promptToChat(messages: RenderedPrompt["messages"]) {
  const system = messages
    .filter((m) => m.role === "system")
    .map((m) => m.content)
    .join("\n\n");
  const turns = messages.filter((m) => m.role !== "system");
  const last = turns[turns.length - 1];
  const prompt = last?.role === "user" ? last.content : "";
  const history = (prompt ? turns.slice(0, -1) : turns).map((m) => ({
    role: m.role as "user" | "assistant",
    content: m.content,
  }));
  return { system, history, prompt };
}

export type PromptRef = {
  id: string;
  revision: number;
  variables: Record<string, unknown>;
};

// --- Prompt variants (playground_prompt_variants) ---

// The session renders any revision it may read, published or not, and a
// variant's request declares the revision it ran.
export function promptDeclaration(
  id: string,
  revision: number,
): Record<string, string> {
  return promptIDPattern.test(id) && Number.isInteger(revision) && revision > 0
    ? {
        "X-Gateway-Prompt-Id": id,
        "X-Gateway-Prompt-Revision": String(revision),
      }
    : {};
}

type SessionFetch = (
  path: string,
  init: RequestInit,
) => Promise<{ status: number; data: any }>;

// sessionFetch calls the admin API with the console session and its CSRF
// token, keeping the status for the caller to explain.
export function sessionFetcher(
  csrf: string,
  fetcher: typeof fetch = fetch,
): SessionFetch {
  return async (path, init) => {
    const res = await fetcher("/api/v1/admin" + path, {
      ...init,
      credentials: "same-origin",
      headers: {
        "Content-Type": "application/json",
        ...(csrf ? { "X-CSRF-Token": csrf } : {}),
        ...init.headers,
      },
    });
    const data = await res.json().catch(() => null);
    return { status: res.status, data };
  };
}

function renderedMessages(d: any): RenderedPrompt["messages"] | null {
  if (
    !Array.isArray(d?.messages) ||
    d.messages.length > 40 ||
    d.messages.some(
      (m: any) =>
        !m ||
        !["system", "user", "assistant"].includes(m.role) ||
        typeof m.content !== "string",
    )
  )
    return null;
  return d.messages;
}

// renderRevision renders one stored revision with the session (POST
// /api/v1/admin/prompts/{id}/versions/{revision}/render): no provider call,
// nothing stored.
export async function renderRevision(
  call: SessionFetch,
  id: string,
  revision: number,
  variables: Record<string, unknown>,
  signal: AbortSignal,
): Promise<RenderedPrompt & { team: string }> {
  if (!promptIDPattern.test(id) || !Number.isInteger(revision) || revision < 1)
    throw new PlaygroundError("Pick a prompt and a revision.");
  const r = await call(
    `/prompts/${encodeURIComponent(id)}/versions/${revision}/render`,
    { method: "POST", body: JSON.stringify({ variables }), signal },
  );
  if (r.status === 400 || r.status === 422)
    throw new PlaygroundError(
      `The variables do not match what revision ${revision} accepts.`,
    );
  if (r.status === 403 || r.status === 404)
    throw new PlaygroundError(
      `Revision ${revision} is not one your console role may read.`,
    );
  if (r.status !== 200)
    throw new PlaygroundError("The revision could not be rendered.");
  const messages = renderedMessages(r.data);
  if (!messages)
    throw new PlaygroundError("The rendered prompt has an unsupported shape.");
  return {
    id,
    team: typeof r.data.team === "string" ? r.data.team : "",
    revision: Number.isInteger(r.data.revision) ? r.data.revision : revision,
    contentHash:
      typeof r.data.content_hash === "string" ? r.data.content_hash : "",
    messages,
  };
}

export type RequestVariables = {
  revision: number;
  team: string;
  variables: Record<string, string>;
  missing: string;
};

// requestVariables reads back a request's revision and variables (GET
// /api/v1/admin/prompts/{id}/requests/{request}/variables); the read of its
// content is audited by the gateway.
export async function requestVariables(
  call: SessionFetch,
  id: string,
  requestID: string,
  signal: AbortSignal,
): Promise<RequestVariables> {
  if (!promptIDPattern.test(id) || !/^[A-Za-z0-9._:-]{1,128}$/.test(requestID))
    throw new PlaygroundError("This link names no prompt request.");
  const r = await call(
    `/prompts/${encodeURIComponent(id)}/requests/${encodeURIComponent(requestID)}/variables`,
    { method: "GET", signal },
  );
  if (r.status === 403)
    throw new PlaygroundError(
      "Reading this request's variables needs the sent content view of its team.",
    );
  if (r.status === 404)
    throw new PlaygroundError(
      "No request of your teams recorded this prompt revision.",
    );
  if (r.status !== 200)
    throw new PlaygroundError("The request's variables are unavailable.");
  const variables: Record<string, string> = {};
  if (r.data?.variables && typeof r.data.variables === "object")
    for (const [k, v] of Object.entries(r.data.variables))
      if (typeof v === "string") variables[k] = v;
  return {
    revision: Number.isInteger(r.data?.revision) ? r.data.revision : 0,
    team: typeof r.data?.team === "string" ? r.data.team : "",
    variables,
    missing: typeof r.data?.missing === "string" ? r.data.missing : "",
  };
}

// experimentLink opens a new experiment of a variant in Evals: its
// prompt, revision, team and model.
export function experimentLink(
  id: string,
  revision: number,
  team: string,
  model: string,
) {
  const q = new URLSearchParams({
    tab: "experiments",
    prompt_id: id,
    prompt_revision: String(revision),
    team,
    ...(model ? { model } : {}),
  });
  return `#/evals?${q.toString()}`;
}

// playgroundLink reopens a request in the Playground's variants.
export function playgroundLink(id: string, revision: number, request: string) {
  const q = new URLSearchParams({
    prompt: id,
    revision: String(revision),
    request,
  });
  return `#/playground?${q.toString()}`;
}

// parsePlaygroundHash reads #/playground?prompt=&revision=&request=.
export function parsePlaygroundHash(hash: string) {
  if (!hash.startsWith("#/playground?")) return null;
  const q = new URLSearchParams(hash.slice("#/playground?".length));
  const prompt = q.get("prompt") ?? "";
  const revision = Math.trunc(Number(q.get("revision")) || 0);
  const request = q.get("request") ?? "";
  if (
    !promptIDPattern.test(prompt) ||
    revision < 1 ||
    revision > 100 ||
    !/^[A-Za-z0-9._:-]{1,128}$/.test(request)
  )
    return null;
  return { prompt, revision, request };
}
