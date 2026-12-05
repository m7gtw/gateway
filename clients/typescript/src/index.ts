// Published text prompt client for m7gtw, the TypeScript
// counterpart of clients/python. Server-side only: no inference, retries,
// cache, proxy or credential discovery. Dependency-free; Node 22.18 or later
// (global fetch, erasable TypeScript).

export const VERSION = "0.1.0-dev.0";

const ID = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
const VARIABLE = /^[A-Za-z_][A-Za-z0-9_]{0,63}$/;
const REQUEST_ID = /^[A-Za-z0-9._:-]{1,128}$/;
const TRACE = /^[0-9a-f]{2}-[0-9a-f]{32}-[0-9a-f]{16}-[0-9a-f]{2}$/;
const DIGEST = /^[0-9a-f]{64}$/;
// C0 and C1 controls other than tab, line feed and carriage return.
const CONTROL = /[\u0000-\u0008\u000B\u000C\u000E-\u001F\u007F-\u009F]/;
const CODES = new Set([
  "overloaded",
  "request_timeout",
  "request_too_large",
  "auth_unavailable",
  "invalid_request",
  "invalid_id",
  "invalid_revision",
  "invalid_label",
  "invalid_variables",
  "scope_forbidden",
  "feature_disabled",
  "entitlement_forbidden",
  "prompt_not_found",
  "prompt_unavailable",
  "prompt_revision_conflict",
  "version_conflict",
  "base_changed",
  "storage_unavailable",
  "unauthorized",
  "team_required",
  "rate_limited",
  "gateway_panic",
  "client_closed_request",
]);

/** Safe status and bounded identifiers only; response bodies are never kept. */
export class PromptError extends Error {
  readonly status: number;
  readonly code: string;
  readonly requestId: string | null;
  constructor(status: number, code: string, requestId: string | null = null) {
    const safe = CODES.has(code) ? code : "gateway_error";
    super(`Gateway prompt request failed (status=${status}, code=${safe})`);
    this.name = "PromptError";
    this.status = status;
    this.code = safe;
    this.requestId = requestId;
  }
}

export class PromptProtocolError extends Error {
  constructor() {
    super("Gateway returned an invalid prompt response");
    this.name = "PromptProtocolError";
  }
}

export class PromptTransportError extends Error {
  constructor() {
    super("Gateway prompt transport failed");
    this.name = "PromptTransportError";
  }
}

export type PromptRole = "system" | "user" | "assistant";
export type PromptMessage = Readonly<{ role: PromptRole; content: string }>;
export type PromptVariable = Readonly<{
  required: boolean;
  minLength: number;
  maxLength: number;
  enum: readonly string[];
}>;
export type JSONValue =
  | null
  | boolean
  | number
  | string
  | readonly JSONValue[]
  | { readonly [key: string]: JSONValue };

export type RenderedPrompt = Readonly<{
  id: string;
  revision: number;
  contentHash: string;
  messages: readonly PromptMessage[];
  /** A fresh array for an application's separately authorized model call. */
  asMessages(): { role: PromptRole; content: string }[];
}>;
export type PublishedPrompt = RenderedPrompt &
  Readonly<{
    schemaProfile: "flat_strings_v1";
    variables: Readonly<Record<string, PromptVariable>>;
  }>;
export type TypedPublishedPrompt = RenderedPrompt &
  Readonly<{
    schemaProfile: "json_schema_v1";
    inputSchema: { readonly [key: string]: JSONValue };
  }>;

export type RequestOptions = {
  /** Asserts the current publication; never selects an older revision. */
  revision?: number;
  /** A prompt label (prompt_labels): the revision it points at, published or not. */
  label?: string;
  requestId?: string;
  traceparent?: string;
};

export type ClientOptions = {
  /** Milliseconds, greater than zero and at most 300000. Default 10000. */
  timeoutMs?: number;
  /** 1 to 16777216. Default 1048576. */
  maxResponseBytes?: number;
  /** Required for plain HTTP to a non-loopback host. */
  allowInsecureHttp?: boolean;
};

class Invalid extends Error {}

function fail(): never {
  throw new Invalid();
}

function revisionOf(value: unknown): number {
  if (typeof value !== "number" || !Number.isInteger(value) || value < 1 || value > 100)
    throw new RangeError("revision must be an integer from 1 to 100");
  return value;
}

function text(value: unknown): string {
  if (typeof value !== "string" || !value.isWellFormed() || CONTROL.test(value)) fail();
  return value;
}

function safeNumber(value: number) {
  if (!Number.isFinite(value) || Math.abs(value) > Number.MAX_SAFE_INTEGER) fail();
}

// Rejects duplicate object keys, which JSON.parse would silently merge.
function noDuplicateKeys(raw: string) {
  const stack: Set<string>[] = [];
  const expectKey: boolean[] = [];
  let i = 0;
  while (i < raw.length) {
    const c = raw[i];
    if (c === '"') {
      let j = i + 1;
      while (j < raw.length && raw[j] !== '"') j += raw[j] === "\\" ? 2 : 1;
      const top = stack.length - 1;
      if (top >= 0 && expectKey[top]) {
        const key = JSON.parse(raw.slice(i, j + 1)) as string;
        if (stack[top].has(key)) fail();
        stack[top].add(key);
        expectKey[top] = false;
      }
      i = j + 1;
      continue;
    }
    if (c === "{") {
      stack.push(new Set());
      expectKey.push(true);
    } else if (c === "[") {
      stack.push(new Set());
      expectKey.push(false);
    } else if (c === "}" || c === "]") {
      stack.pop();
      expectKey.pop();
    } else if (c === ",") {
      const top = stack.length - 1;
      // Only an object (one that had a key) expects a key after a comma.
      if (top >= 0 && stack[top].size > 0) expectKey[top] = true;
    }
    i++;
  }
}

// Code points, as the gateway counts them.
const points = (s: string) => [...s].length;

// A data property even for the name __proto__, which plain assignment would
// turn into a prototype change.
function own(target: Record<string, unknown>, key: string, value: unknown) {
  Object.defineProperty(target, key, { value, enumerable: true, writable: true, configurable: true });
}

function plainObject(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === "object" && !Array.isArray(value);
}

function exactKeys(value: Record<string, unknown>, keys: string[]) {
  const own = Object.keys(value);
  if (own.length !== keys.length || own.some((k) => !keys.includes(k))) fail();
}

function freezeTree(value: unknown, schema: boolean): JSONValue {
  let nodes = 0;
  const visit = (item: unknown, depth: number): JSONValue => {
    nodes++;
    if (nodes > (schema ? 65536 : 4096) || depth > (schema ? 24 : 5)) fail();
    if (item === null || typeof item === "boolean") return item;
    if (typeof item === "string") {
      if (!item.isWellFormed() || (!schema && points(item) > 8192)) fail();
      return item;
    }
    if (typeof item === "number") {
      safeNumber(item);
      return item;
    }
    if (Array.isArray(item)) {
      if (!schema && item.length > 64) fail();
      return Object.freeze(item.map((child) => visit(child, depth + 1)));
    }
    if (plainObject(item)) {
      const out: Record<string, JSONValue> = {};
      for (const [key, child] of Object.entries(item)) {
        if (!key.isWellFormed() || key.length > 8192) fail();
        own(out, key, visit(child, depth + 1));
      }
      return Object.freeze(out);
    }
    return fail();
  };
  return visit(value, 0);
}

const LABEL = /^[a-z][a-z0-9_-]{0,31}$/;

function parse(raw: string, promptId: string, revision: number | undefined, rendered: boolean, label?: string) {
  try {
    noDuplicateKeys(raw);
    const value: unknown = JSON.parse(raw);
    if (!plainObject(value) || value.id !== promptId) fail();
    const fields = ["id", "revision", "content_hash", "messages"];
    let profile: unknown;
    if (!rendered) {
      profile = value.schema_profile;
      if (profile !== "flat_strings_v1" && profile !== "json_schema_v1") fail();
      fields.push("schema_profile", profile === "json_schema_v1" ? "input_schema" : "variables");
    }
    // A read or render by label answers the label it resolved.
    if (label !== undefined) fields.push("label");
    exactKeys(value, fields);
    if (label !== undefined && value.label !== label) fail();
    const actual = revisionOf(value.revision);
    if (revision !== undefined && actual !== revision) fail();
    const digest = value.content_hash;
    if (typeof digest !== "string" || !DIGEST.test(digest)) fail();
    const source = value.messages;
    if (!Array.isArray(source) || source.length < 1 || source.length > 32) fail();
    let size = 0;
    const messages = source.map((item: unknown): PromptMessage => {
      if (!plainObject(item)) fail();
      exactKeys(item, ["role", "content"]);
      if (item.role !== "system" && item.role !== "user" && item.role !== "assistant") fail();
      const content = text(item.content);
      size += new TextEncoder().encode(content).length;
      return Object.freeze({ role: item.role, content });
    });
    if (size > (rendered ? 128 : 64) * 1024) fail();
    const frozen = Object.freeze(messages);
    const common = {
      id: promptId,
      revision: actual,
      contentHash: digest,
      messages: frozen,
      asMessages: () => frozen.map((m) => ({ role: m.role, content: m.content })),
    };
    if (rendered) return Object.freeze(common) as RenderedPrompt;
    if (profile === "json_schema_v1") {
      const schema = value.input_schema;
      if (!plainObject(schema) || new TextEncoder().encode(JSON.stringify(schema)).length > 65536) fail();
      const tree = freezeTree(schema, true) as { readonly [key: string]: JSONValue };
      if (schema.type !== "object" || schema.additionalProperties !== false || !plainObject(schema.properties) || Object.keys(schema.properties).length > 64) fail();
      return Object.freeze({ ...common, schemaProfile: "json_schema_v1", inputSchema: tree }) as TypedPublishedPrompt;
    }
    const variables = value.variables;
    if (!plainObject(variables) || Object.keys(variables).length > 64) fail();
    const parsed: Record<string, PromptVariable> = {};
    for (const [name, definition] of Object.entries(variables)) {
      if (!VARIABLE.test(name) || !plainObject(definition)) fail();
      const keys = Object.keys(definition);
      if (!["required", "min_length", "max_length"].every((k) => keys.includes(k)) || keys.some((k) => !["required", "min_length", "max_length", "enum"].includes(k))) fail();
      const { required, min_length: low, max_length: high } = definition;
      if (typeof required !== "boolean" || !Number.isInteger(low) || !Number.isInteger(high) || (low as number) < 0 || (low as number) > (high as number) || (high as number) > 8192 || (high as number) < 1) fail();
      const values = definition.enum ?? [];
      if (!Array.isArray(values) || values.length > 100 || new Set(values).size !== values.length) fail();
      for (const item of values) {
        const v = text(item);
        if (points(v) < (low as number) || points(v) > (high as number)) fail();
      }
      own(parsed, name, Object.freeze({ required, minLength: low as number, maxLength: high as number, enum: Object.freeze([...values] as string[]) }));
    }
    return Object.freeze({ ...common, schemaProfile: "flat_strings_v1", variables: Object.freeze(parsed) }) as PublishedPrompt;
  } catch {
    // The parse error may quote private input: never attach it.
  }
  throw new PromptProtocolError();
}

function loopback(host: string) {
  const h = host.replace(/^\[|\]$/g, "").toLowerCase();
  return h === "localhost" || h === "::1" || /^127\.\d{1,3}\.\d{1,3}\.\d{1,3}$/.test(h);
}

async function readBounded(response: Response, max: number): Promise<Uint8Array> {
  const chunks: Uint8Array[] = [];
  let total = 0;
  if (!response.body) return new Uint8Array();
  const reader = response.body.getReader();
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    total += value.length;
    if (total > max + 1) {
      await reader.cancel();
      break;
    }
    chunks.push(value);
  }
  const out = new Uint8Array(Math.min(total, max + 1));
  let offset = 0;
  for (const chunk of chunks) {
    const part = chunk.subarray(0, Math.max(0, out.length - offset));
    out.set(part, offset);
    offset += part.length;
  }
  return out;
}

/** Server-side client. HTTPS is required except loopback or allowInsecureHttp. */
export class PromptClient {
  readonly #base: string;
  readonly #key: string;
  readonly #timeout: number;
  readonly #max: number;

  constructor(baseUrl: string, apiKey: string, options: ClientOptions = {}) {
    if (typeof baseUrl !== "string" || /[^\x21-\x7e]/.test(baseUrl) || baseUrl.includes("?") || baseUrl.includes("#") || baseUrl.includes("\\"))
      throw new TypeError("baseUrl must be an absolute HTTP(S) origin or path prefix without query or fragment");
    let url: URL;
    try {
      url = new URL(baseUrl);
    } catch {
      throw new TypeError("invalid baseUrl");
    }
    if ((url.protocol !== "http:" && url.protocol !== "https:") || !url.hostname || url.username || url.password)
      throw new TypeError("baseUrl must not contain credentials, query or fragment");
    const insecure = options.allowInsecureHttp ?? false;
    if (typeof insecure !== "boolean") throw new TypeError("allowInsecureHttp must be a boolean");
    if (url.protocol === "http:" && !loopback(url.hostname) && !insecure)
      throw new TypeError("non-loopback HTTP needs allowInsecureHttp: true");
    if (typeof apiKey !== "string" || apiKey.length < 1 || apiKey.length > 8192 || /[^\x21-\x7e]/.test(apiKey))
      throw new TypeError("apiKey must be explicit printable ASCII without whitespace");
    const timeout = options.timeoutMs ?? 10000;
    if (typeof timeout !== "number" || !Number.isFinite(timeout) || timeout <= 0 || timeout > 300000)
      throw new RangeError("timeoutMs must be finite, greater than zero and at most 300000");
    const max = options.maxResponseBytes ?? 1024 * 1024;
    if (!Number.isInteger(max) || max < 1 || max > 16 * 1024 * 1024)
      throw new RangeError("maxResponseBytes must be 1..16777216");
    this.#base = baseUrl.replace(/\/+$/, "");
    this.#key = apiKey;
    this.#timeout = timeout;
    this.#max = max;
  }

  toString() {
    return "PromptClient(baseUrl=<configured>, apiKey=<redacted>)";
  }

  [Symbol.for("nodejs.util.inspect.custom")]() {
    return this.toString();
  }

  get(promptId: string, options: RequestOptions = {}): Promise<PublishedPrompt | TypedPublishedPrompt> {
    return this.#request(promptId, options, undefined) as Promise<PublishedPrompt | TypedPublishedPrompt>;
  }

  render(promptId: string, variables: Readonly<Record<string, string>>, options: RequestOptions = {}): Promise<RenderedPrompt> {
    if (!plainObject(variables) || Object.keys(variables).length > 64 || Object.entries(variables).some(([k, v]) => !VARIABLE.test(k) || typeof v !== "string" || points(v) > 8192))
      throw new TypeError("variables must contain at most 64 named strings of at most 8192 characters");
    return this.#request(promptId, options, { ...variables }) as Promise<RenderedPrompt>;
  }

  renderJson(promptId: string, variables: Readonly<Record<string, JSONValue>>, options: RequestOptions = {}): Promise<RenderedPrompt> {
    let valid = false;
    try {
      if (plainObject(variables) && Object.keys(variables).length <= 64 && Object.keys(variables).every((k) => VARIABLE.test(k))) {
        freezeTree(variables, false);
        valid = true;
      }
    } catch {
      valid = false;
    }
    if (!valid) throw new TypeError("variables must be a bounded safe JSON object");
    return this.#request(promptId, options, variables) as Promise<RenderedPrompt>;
  }

  async #request(promptId: string, options: RequestOptions, variables: Record<string, unknown> | undefined) {
    if (typeof promptId !== "string" || !ID.test(promptId)) throw new TypeError("invalid promptId");
    const { revision, label, requestId, traceparent } = options;
    if (revision !== undefined) revisionOf(revision);
    if (label !== undefined && (typeof label !== "string" || !LABEL.test(label)))
      throw new TypeError("label must be 1-32 lowercase letters, digits, - or _, starting with a letter");
    const headers: Record<string, string> = { Authorization: "Bearer " + this.#key, Accept: "application/json" };
    if (requestId !== undefined) {
      if (typeof requestId !== "string" || !REQUEST_ID.test(requestId)) throw new TypeError("invalid requestId");
      headers["X-Request-Id"] = requestId;
    }
    if (traceparent !== undefined) {
      if (typeof traceparent !== "string" || !TRACE.test(traceparent) || traceparent.startsWith("ff-") || traceparent.slice(3, 35) === "0".repeat(32) || traceparent.slice(36, 52) === "0".repeat(16))
        throw new TypeError("invalid traceparent");
      headers.traceparent = traceparent;
    }
    let path = "/v1/prompts/" + promptId;
    let body: string | undefined;
    if (variables === undefined) {
      const query: string[] = [];
      if (revision !== undefined) query.push("revision=" + revision);
      if (label !== undefined) query.push("label=" + label);
      if (query.length) path += "?" + query.join("&");
    } else {
      path += "/render";
      const payload: Record<string, unknown> = { variables };
      if (revision !== undefined) payload.revision = revision;
      if (label !== undefined) payload.label = label;
      body = JSON.stringify(payload);
      if (!body.isWellFormed()) throw new TypeError("variables must be valid Unicode");
      if (new TextEncoder().encode(body).length > 256 * 1024) throw new RangeError("render request exceeds 256KiB");
      headers["Content-Type"] = "application/json";
    }
    let response: Response;
    let raw: Uint8Array;
    try {
      response = await fetch(this.#base + path, {
        method: variables === undefined ? "GET" : "POST",
        headers,
        body,
        redirect: "manual",
        signal: AbortSignal.timeout(this.#timeout),
      });
      raw = await readBounded(response, this.#max);
    } catch {
      // A transport error may carry a private URL: never chain it.
      throw new PromptTransportError();
    }
    let rid = response.headers.get("X-Request-Id");
    if (rid === null || !REQUEST_ID.test(rid) || rid.includes(this.#key)) rid = null;
    if (response.status !== 200) {
      let code = "gateway_error";
      if (raw.length <= this.#max) {
        try {
          const error = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(raw));
          if (CODES.has(error?.error?.code)) code = error.error.code;
        } catch {
          code = "gateway_error";
        }
      }
      throw new PromptError(response.status, code, rid);
    }
    const media = (response.headers.get("Content-Type") ?? "").split(";", 1)[0].trim().toLowerCase();
    if (raw.length > this.#max || media !== "application/json") throw new PromptProtocolError();
    let decoded: string;
    try {
      decoded = new TextDecoder("utf-8", { fatal: true }).decode(raw);
    } catch {
      throw new PromptProtocolError();
    }
    return parse(decoded, promptId, revision, variables !== undefined, label);
  }
}

// --- Traces, evaluations and evaluators ---

const TRACE_ID = /^[0-9a-f]{32}$/;
const ERROR_CODE = /^[a-z][a-z0-9_]{0,63}$/;

/** A refused call: status, the gateway's error code and request ID only. */
export class GatewayError extends Error {
  readonly status: number;
  readonly code: string;
  readonly requestId: string | null;
  constructor(status: number, code: string, requestId: string | null = null) {
    super(`Gateway request failed (status=${status}, code=${code})`);
    this.name = "GatewayError";
    this.status = status;
    this.code = code;
    this.requestId = requestId;
  }
}

export interface ScoreOptions {
  value?: number | boolean;
  stringValue?: string;
  dataType?: string;
  traceId?: string;
  spanId?: string;
  requestId?: string;
  sessionId?: string;
  /** A run item, "<run_id>/<item_id>". */
  runItem?: string;
  metricType?: string;
  assessment?: string;
  source?: string;
  comment?: string;
  evaluatorId?: string;
}

export interface ListTracesOptions {
  q?: string;
  scope?: "traces" | "spans";
  from?: string;
  to?: string;
  limit?: number;
  cursor?: string;
  fields?: string[];
}

/**
 * Traces, evaluations and evaluators of one team, by its key: OTLP ingest
 * (traces:write), trace and span reads (traces:read), results
 * (evaluations:read, scores:write) and evaluators as code
 * (evaluators:read, evaluators:write). The same transport rules as
 * PromptClient; an error never keeps a response body.
 */
export class ObservabilityClient {
  readonly #base: string;
  readonly #key: string;
  readonly #timeout: number;
  readonly #max: number;

  constructor(baseUrl: string, apiKey: string, options: ClientOptions = {}) {
    // PromptClient validates the origin, the key and the bounds.
    new PromptClient(baseUrl, apiKey, options);
    this.#base = baseUrl.replace(/\/+$/, "");
    this.#key = apiKey;
    this.#timeout = options.timeoutMs ?? 10000;
    this.#max = options.maxResponseBytes ?? 4 * 1024 * 1024;
  }

  toString() {
    return "ObservabilityClient(baseUrl=<configured>, apiKey=<redacted>)";
  }

  [Symbol.for("nodejs.util.inspect.custom")]() {
    return this.toString();
  }

  async #call(method: string, path: string, query?: Record<string, string | number | undefined>, body?: string | Uint8Array, contentType = "application/json"): Promise<unknown> {
    let url = this.#base + path;
    if (query) {
      const params = new URLSearchParams();
      for (const [k, v] of Object.entries(query)) if (v !== undefined && v !== "") params.set(k, String(v));
      const text = params.toString();
      if (text) url += "?" + text;
    }
    const headers: Record<string, string> = { Authorization: "Bearer " + this.#key, Accept: "application/json" };
    if (body !== undefined) headers["Content-Type"] = contentType;
    let response: Response;
    let raw: Uint8Array;
    try {
      response = await fetch(url, { method, headers, body: body as BodyInit | undefined, redirect: "manual", signal: AbortSignal.timeout(this.#timeout) });
      raw = await readBounded(response, this.#max);
    } catch {
      throw new PromptTransportError();
    }
    let rid = response.headers.get("X-Request-Id");
    if (rid === null || !REQUEST_ID.test(rid) || rid.includes(this.#key)) rid = null;
    if (response.status >= 400) {
      let code = "gateway_error";
      try {
        const candidate = JSON.parse(new TextDecoder().decode(raw))?.error?.code;
        if (typeof candidate === "string" && ERROR_CODE.test(candidate)) code = candidate;
      } catch {
        code = "gateway_error";
      }
      throw new GatewayError(response.status, code, rid);
    }
    if (raw.length > this.#max) throw new GatewayError(response.status, "response_too_large", rid);
    if (raw.length === 0) return {};
    const media = (response.headers.get("Content-Type") ?? "").split(";", 1)[0].trim().toLowerCase();
    if (media !== "application/json") return { protobuf: raw };
    try {
      return JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(raw));
    } catch {
      throw new GatewayError(response.status, "invalid_response", rid);
    }
  }

  /** POST an OTLP trace export: an object (JSON) or protobuf bytes. */
  ingestSpans(exportRequest: object | Uint8Array): Promise<unknown> {
    if (exportRequest instanceof Uint8Array) return this.#call("POST", "/v1/traces", undefined, exportRequest, "application/x-protobuf");
    return this.#call("POST", "/v1/traces", undefined, JSON.stringify(exportRequest));
  }

  getTrace(traceId: string, fields?: string[]): Promise<any> {
    if (typeof traceId !== "string" || !TRACE_ID.test(traceId)) throw new TypeError("traceId is 32 lowercase hex characters");
    return this.#call("GET", "/v1/traces/" + traceId, fields ? { fields: fields.join(",") } : undefined);
  }

  listTraces(options: ListTracesOptions = {}): Promise<any> {
    const limit = options.limit ?? 50;
    if (!Number.isInteger(limit) || limit < 1 || limit > 200) throw new RangeError("limit is 1 to 200");
    return this.#call("GET", "/v1/traces", { scope: options.scope ?? "traces", q: options.q, from: options.from, to: options.to, limit, cursor: options.cursor, fields: options.fields?.join(",") });
  }

  /** Every span matching q, page after page by cursor. */
  async *iterSpans(options: Omit<ListTracesOptions, "scope" | "cursor"> = {}, maxPages = 1000): AsyncGenerator<any> {
    let cursor: string | undefined;
    for (let i = 0; i < maxPages; i++) {
      const page = await this.listTraces({ ...options, scope: "spans", limit: options.limit ?? 200, cursor });
      yield* page.data ?? [];
      if (!page.has_more) return;
      cursor = page.next_cursor;
    }
  }

  listEvaluations(terms: Record<string, string | number | undefined> = {}): Promise<any> {
    return this.#call("GET", "/v1/evaluations", terms);
  }

  submitScore(name: string, o: ScoreOptions = {}): Promise<any> {
    if (typeof name !== "string" || name.length < 1 || name.length > 80) throw new TypeError("name is 1 to 80 characters");
    const body: Record<string, unknown> = { name, source: o.source ?? "api" };
    if (typeof o.value === "boolean") Object.assign(body, { value: o.value ? 1 : 0, data_type: o.dataType ?? "boolean" });
    else if (o.value !== undefined) Object.assign(body, { value: o.value, data_type: o.dataType ?? "numeric" });
    if (o.stringValue !== undefined) Object.assign(body, { string_value: o.stringValue, data_type: o.dataType ?? "categorical" });
    const map: Array<[keyof ScoreOptions, string]> = [["traceId", "trace_id"], ["spanId", "span_id"], ["requestId", "request_id"], ["sessionId", "session_id"], ["metricType", "metric_type"], ["assessment", "assessment"], ["comment", "comment"], ["evaluatorId", "evaluator_id"]];
    for (const [from, to] of map) if (o[from] !== undefined) body[to] = o[from];
    if (o.runItem !== undefined) body.target = { type: "run_item", id: o.runItem };
    return this.#call("POST", "/v1/scores", undefined, JSON.stringify(body));
  }

  async listEvaluators(): Promise<any[]> {
    return ((await this.#call("GET", "/v1/evaluators")) as any).data ?? [];
  }

  getEvaluator(name: string): Promise<any> {
    return this.#call("GET", "/v1/evaluators/" + encodeURIComponent(name));
  }

  /** A new draft version of the team's evaluator with this name. */
  putEvaluator(name: string, definition: object): Promise<any> {
    return this.#call("PUT", "/v1/evaluators/" + encodeURIComponent(name), undefined, JSON.stringify(definition));
  }

  publishEvaluator(name: string, version?: number): Promise<any> {
    return this.#call("POST", "/v1/evaluators/" + encodeURIComponent(name) + "/publish", undefined, version ? JSON.stringify({ version }) : undefined);
  }
}
