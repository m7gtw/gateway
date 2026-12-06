import { retryAfterSeconds, type MFAResult } from "./nativeMFA.ts";
import {
  assertionToJSON,
  creationOptionsFromJSON,
  registrationToJSON,
  requestOptionsFromJSON,
} from "./webauthnCodec.ts";

// A pending sign-in proves itself with the challenge header (and its
// HttpOnly cookie); an authenticated session uses the normal CSRF header.
// The two are never sent together.
export type MFAAuth = { challenge: string } | { csrf: string };
export type MFAError = Error & {
  status: number;
  code: string;
  retryAfter: number | null;
  name: string;
};

export async function mfaRequest<T>(
  path: string,
  auth: MFAAuth | null,
  method: "GET" | "POST" | "DELETE" = "POST",
  body?: unknown,
  signal?: AbortSignal,
): Promise<{ status: number; data: T }> {
  const headers: Record<string, string> = {
    "Content-Type": "application/json",
  };
  if (auth && "challenge" in auth) headers["X-MFA-Challenge"] = auth.challenge;
  else if (auth?.csrf) headers["X-CSRF-Token"] = auth.csrf;
  const res = await fetch("/api/v1/admin" + path, {
    method,
    credentials: "same-origin",
    cache: "no-store",
    headers,
    signal,
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
  });
  if (!res.ok) {
    const data = await res.json().catch(() => null);
    throw Object.assign(
      new Error(data?.error?.message || `Request failed (${res.status})`),
      {
        status: res.status,
        code: String(data?.error?.code ?? ""),
        retryAfter: retryAfterSeconds(res.headers.get("Retry-After")),
      },
    ) as MFAError;
  }
  if (res.status === 204) return { status: 204, data: undefined as T };
  return { status: res.status, data: (await res.json()) as T };
}

const invalidRequest = () =>
  Object.assign(
    new Error("The gateway sent an unusable passkey request. Try again."),
    { status: 0, code: "invalid_webauthn_options", retryAfter: null },
  ) as MFAError;

export const passkeysSupported = () =>
  typeof window !== "undefined" &&
  typeof window.PublicKeyCredential !== "undefined" &&
  !!navigator.credentials;

// One registration ceremony. Browser errors (NotAllowedError when the person
// dismisses the prompt) propagate unchanged and are never retried here.
export async function registerPasskey(
  auth: MFAAuth,
  name: string,
  signal?: AbortSignal,
): Promise<MFAResult> {
  const { data } = await mfaRequest<unknown>(
    "/mfa/webauthn/register/options",
    auth,
    "POST",
    {},
    signal,
  );
  const publicKey = creationOptionsFromJSON(data);
  if (!publicKey) throw invalidRequest();
  const credential = (await navigator.credentials.create({
    publicKey,
    signal,
  })) as PublicKeyCredential | null;
  if (!credential) throw invalidRequest();
  const result = await mfaRequest<MFAResult>(
    "/mfa/webauthn/register/finish",
    auth,
    "POST",
    {
      ...(name.trim() ? { name: name.trim() } : {}),
      credential: registrationToJSON(
        credential as unknown as Parameters<typeof registrationToJSON>[0],
      ),
    },
    signal,
  );
  return result.data ?? {};
}

export async function authenticatePasskey(
  auth: MFAAuth,
  signal?: AbortSignal,
): Promise<MFAResult> {
  const { data } = await mfaRequest<unknown>(
    "/mfa/webauthn/authenticate/options",
    auth,
    "POST",
    {},
    signal,
  );
  const publicKey = requestOptionsFromJSON(data);
  if (!publicKey) throw invalidRequest();
  const credential = (await navigator.credentials.get({
    publicKey,
    signal,
  })) as PublicKeyCredential | null;
  if (!credential) throw invalidRequest();
  const result = await mfaRequest<MFAResult>(
    "/mfa/webauthn/authenticate/finish",
    auth,
    "POST",
    {
      credential: assertionToJSON(
        credential as unknown as Parameters<typeof assertionToJSON>[0],
      ),
    },
    signal,
  );
  return result.data ?? {};
}

// The bootstrap read: 200 is a session, 202 a pending MFA sign-in, 503 a
// session the gateway could not check (its database did not answer: the
// person stays signed in), anything else means signed out.
export async function readSession(): Promise<
  | { kind: "session"; csrf: string }
  | { kind: "pending"; view: unknown }
  | { kind: "unavailable"; message: string }
  | { kind: "none" }
> {
  try {
    const res = await fetch("/api/v1/admin/session", {
      credentials: "same-origin",
      cache: "no-store",
    });
    if (res.status === 202) return { kind: "pending", view: await res.json() };
    if (res.status === 503) {
      const data = await res.json().catch(() => null);
      const message = data?.error?.message;
      return {
        kind: "unavailable",
        message: typeof message === "string" ? message : "",
      };
    }
    if (!res.ok) return { kind: "none" };
    const data = await res.json();
    return typeof data?.csrf_token === "string" && data.csrf_token
      ? { kind: "session", csrf: data.csrf_token }
      : { kind: "none" };
  } catch {
    return { kind: "none" };
  }
}
