import { inferenceTarget } from "./playgroundAuth.ts";
import { validInferenceCredential } from "./inferenceCredential.ts";
import { PlaygroundError } from "./playgroundProtocol.ts";

// bearerJSON calls one of the gateway's bearer routes with the key typed in
// the Playground (never the console cookie) and returns its bounded JSON.
// Error bodies are never read: they can carry provider diagnostics.
export async function bearerJSON(
  path: string,
  input: {
    key: string;
    signal: AbortSignal;
    method?: "GET" | "POST";
    body?: unknown;
    requestID?: string;
    limitBytes?: number;
    headers?: Record<string, string>;
  },
  fetcher: typeof fetch = fetch,
): Promise<{ status: number; data?: any; requestID: string }> {
  if (!validInferenceCredential(input.key))
    throw new PlaygroundError("Paste a valid gateway inference key first.");
  if (
    !/^\/v1(beta)?\/[A-Za-z0-9_./%-]+$/.test(path) ||
    path.includes("..") ||
    /%2e/i.test(path)
  )
    throw new PlaygroundError("This route is not available here.");
  const requestID = input.requestID ?? `playground-${crypto.randomUUID()}`;
  input.signal.throwIfAborted();
  const target = inferenceTarget(path, input.key);
  const response = await fetcher(target.url, {
    method: input.method ?? "GET",
    credentials: target.credentials,
    cache: "no-store",
    redirect: "error",
    referrerPolicy: "no-referrer",
    signal: input.signal,
    headers: {
      ...(input.headers ?? {}),
      ...target.headers,
      "X-Request-Id": requestID,
      ...(input.body !== undefined
        ? { "Content-Type": "application/json" }
        : {}),
    },
    body: input.body !== undefined ? JSON.stringify(input.body) : undefined,
  });
  const returned = response.headers.get("X-Request-Id") ?? "";
  const id = /^[A-Za-z0-9._:-]{1,128}$/.test(returned) ? returned : requestID;
  if (!response.ok) {
    await response.body?.cancel();
    return { status: response.status, requestID: id };
  }
  if (
    !response.body ||
    !response.headers
      .get("Content-Type")
      ?.toLowerCase()
      .includes("application/json")
  ) {
    await response.body?.cancel();
    throw new PlaygroundError("The gateway returned an unsupported response.");
  }
  const limit = input.limitBytes ?? 1 << 20;
  const reader = response.body.getReader();
  const chunks: Uint8Array[] = [];
  let size = 0;
  try {
    for (;;) {
      const part = await reader.read();
      if (part.done) break;
      size += part.value.byteLength;
      if (size > limit) {
        await reader.cancel();
        throw new PlaygroundError(
          "The response exceeded the playground display limit.",
        );
      }
      chunks.push(part.value);
    }
  } finally {
    reader.releaseLock();
  }
  const raw = new Uint8Array(size);
  let offset = 0;
  for (const chunk of chunks) {
    raw.set(chunk, offset);
    offset += chunk.byteLength;
  }
  try {
    return {
      status: response.status,
      data: JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(raw)),
      requestID: id,
    };
  } catch {
    throw new PlaygroundError("The gateway returned invalid JSON.");
  }
}

// readBounded reads a whole body, refusing it past limit bytes.
export async function readBounded(
  response: Response,
  limit: number,
): Promise<Uint8Array> {
  if (!response.body) return new Uint8Array();
  const reader = response.body.getReader();
  const chunks: Uint8Array[] = [];
  let size = 0;
  try {
    for (;;) {
      const part = await reader.read();
      if (part.done) break;
      size += part.value.byteLength;
      if (size > limit) {
        await reader.cancel();
        throw new PlaygroundError(
          "The response exceeded the playground display limit.",
        );
      }
      chunks.push(part.value);
    }
  } finally {
    reader.releaseLock();
  }
  const out = new Uint8Array(size);
  let offset = 0;
  for (const c of chunks) {
    out.set(c, offset);
    offset += c.byteLength;
  }
  return out;
}

// bearerFailure is the message for a refused bearer call, by status.
export function bearerFailure(status: number, what: string): string {
  if (status === 401) return "The gateway key is invalid, expired or revoked.";
  if (status === 403) return `This key may not use ${what}.`;
  if (status === 404)
    return `${what} is unavailable for this key or turned off.`;
  if (status === 409) return `${what} changed; reload and try again.`;
  if (status === 422)
    return `The gateway refused this ${what} request before any provider call.`;
  if (status === 429)
    return "A request limit was reached. Wait before trying again.";
  return `The ${what} request failed (HTTP ${status}).`;
}
