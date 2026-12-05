// Pure WebAuthn JSON conversion for native console MFA. The
// server speaks base64url (no padding) for every binary field; the browser
// API speaks ArrayBuffer. Nothing here talks to the network or the
// authenticator, so the module is unit-tested under Node.

const base64urlPattern = /^[A-Za-z0-9_-]*$/;

export function base64urlToBytes(value: string): Uint8Array {
  if (
    typeof value !== "string" ||
    !base64urlPattern.test(value) ||
    value.length % 4 === 1
  )
    throw new TypeError("Invalid base64url value");
  const padded =
    value.replaceAll("-", "+").replaceAll("_", "/") +
    "=".repeat((4 - (value.length % 4)) % 4);
  const binary = atob(padded);
  const out = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) out[i] = binary.charCodeAt(i);
  return out;
}

export function base64urlToBuffer(value: string): ArrayBuffer {
  const bytes = base64urlToBytes(value);
  // A fresh, exactly sized buffer: views over a larger pool would leak
  // unrelated bytes into the ceremony.
  return bytes.buffer.slice(
    bytes.byteOffset,
    bytes.byteOffset + bytes.byteLength,
  ) as ArrayBuffer;
}

export function bufferToBase64url(
  value: ArrayBuffer | ArrayBufferView,
): string {
  const bytes =
    value instanceof ArrayBuffer
      ? new Uint8Array(value)
      : new Uint8Array(value.buffer, value.byteOffset, value.byteLength);
  let binary = "";
  for (let i = 0; i < bytes.length; i += 0x8000)
    binary += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
  return btoa(binary)
    .replaceAll("+", "-")
    .replaceAll("/", "_")
    .replace(/=+$/, "");
}

const object = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
const binary = (v: unknown): v is string =>
  typeof v === "string" &&
  v.length > 0 &&
  base64urlPattern.test(v) &&
  v.length % 4 !== 1;
const optionalString = (v: unknown) => v === undefined || typeof v === "string";
const optionalTimeout = (v: unknown) =>
  v === undefined ||
  (typeof v === "number" && Number.isSafeInteger(v) && v > 0);

function descriptors(raw: unknown): PublicKeyCredentialDescriptor[] | null {
  if (raw === undefined || raw === null) return [];
  if (!Array.isArray(raw) || raw.length > 64) return null;
  const out: PublicKeyCredentialDescriptor[] = [];
  for (const d of raw) {
    if (!object(d) || d.type !== "public-key" || !binary(d.id)) return null;
    if (
      d.transports !== undefined &&
      (!Array.isArray(d.transports) ||
        !d.transports.every((t) => typeof t === "string"))
    )
      return null;
    out.push({
      type: "public-key",
      id: base64urlToBuffer(d.id),
      ...(d.transports
        ? { transports: d.transports as AuthenticatorTransport[] }
        : {}),
    });
  }
  return out;
}

// Accepts either {publicKey:{...}} or the bare options object and returns
// browser creation options, or null when the payload is not a usable
// registration request.
export function creationOptionsFromJSON(
  raw: unknown,
): PublicKeyCredentialCreationOptions | null {
  const p = object(raw) && object(raw.publicKey) ? raw.publicKey : raw;
  if (!object(p) || !binary(p.challenge)) return null;
  const rp = p.rp,
    user = p.user;
  if (
    !object(rp) ||
    typeof rp.name !== "string" ||
    !optionalString(rp.id) ||
    !object(user) ||
    !binary(user.id) ||
    typeof user.name !== "string" ||
    typeof user.displayName !== "string" ||
    !Array.isArray(p.pubKeyCredParams) ||
    p.pubKeyCredParams.length === 0 ||
    !p.pubKeyCredParams.every(
      (c) =>
        object(c) &&
        c.type === "public-key" &&
        typeof c.alg === "number" &&
        Number.isSafeInteger(c.alg),
    ) ||
    !optionalTimeout(p.timeout) ||
    !optionalString(p.attestation) ||
    (p.authenticatorSelection !== undefined &&
      !object(p.authenticatorSelection))
  )
    return null;
  const exclude = descriptors(p.excludeCredentials);
  if (!exclude) return null;
  return {
    challenge: base64urlToBuffer(p.challenge),
    rp: { name: rp.name, ...(rp.id ? { id: rp.id as string } : {}) },
    user: {
      id: base64urlToBuffer(user.id),
      name: user.name,
      displayName: user.displayName,
    },
    pubKeyCredParams: p.pubKeyCredParams.map((c) => ({
      type: "public-key" as const,
      alg: (c as { alg: number }).alg,
    })),
    excludeCredentials: exclude,
    ...(p.authenticatorSelection
      ? {
          authenticatorSelection:
            p.authenticatorSelection as AuthenticatorSelectionCriteria,
        }
      : {}),
    ...(p.timeout ? { timeout: p.timeout as number } : {}),
    ...(p.attestation
      ? { attestation: p.attestation as AttestationConveyancePreference }
      : {}),
  };
}

export function requestOptionsFromJSON(
  raw: unknown,
): PublicKeyCredentialRequestOptions | null {
  const p = object(raw) && object(raw.publicKey) ? raw.publicKey : raw;
  if (
    !object(p) ||
    !binary(p.challenge) ||
    !optionalString(p.rpId) ||
    !optionalString(p.userVerification) ||
    !optionalTimeout(p.timeout)
  )
    return null;
  const allow = descriptors(p.allowCredentials);
  if (!allow) return null;
  return {
    challenge: base64urlToBuffer(p.challenge),
    ...(p.rpId ? { rpId: p.rpId as string } : {}),
    allowCredentials: allow,
    ...(p.userVerification
      ? { userVerification: p.userVerification as UserVerificationRequirement }
      : {}),
    ...(p.timeout ? { timeout: p.timeout as number } : {}),
  };
}

// Extension outputs may carry binary values (for example PRF results);
// they travel as base64url like every other binary field.
function jsonSafe(value: unknown, depth = 0): unknown {
  if (depth > 8) return null;
  if (value instanceof ArrayBuffer || ArrayBuffer.isView(value))
    return bufferToBase64url(value as ArrayBuffer | ArrayBufferView);
  if (Array.isArray(value)) return value.map((v) => jsonSafe(v, depth + 1));
  if (object(value))
    return Object.fromEntries(
      Object.entries(value).map(([k, v]) => [k, jsonSafe(v, depth + 1)]),
    );
  return value;
}

type CredentialLike = {
  id: string;
  rawId: ArrayBuffer;
  type: string;
  authenticatorAttachment?: string | null;
  getClientExtensionResults?: () => unknown;
};
type AttestationLike = CredentialLike & {
  response: {
    clientDataJSON: ArrayBuffer;
    attestationObject: ArrayBuffer;
    getTransports?: () => string[];
  };
};
type AssertionLike = CredentialLike & {
  response: {
    clientDataJSON: ArrayBuffer;
    authenticatorData: ArrayBuffer;
    signature: ArrayBuffer;
    userHandle: ArrayBuffer | null;
  };
};

export type RegistrationJSON = {
  id: string;
  rawId: string;
  type: string;
  response: {
    clientDataJSON: string;
    attestationObject: string;
    transports?: string[];
  };
  clientExtensionResults: unknown;
  authenticatorAttachment?: string;
};
export type AssertionJSON = {
  id: string;
  rawId: string;
  type: string;
  response: {
    clientDataJSON: string;
    authenticatorData: string;
    signature: string;
    userHandle: string | null;
  };
  clientExtensionResults: unknown;
  authenticatorAttachment?: string;
};

function common(c: CredentialLike) {
  return {
    id: c.id,
    rawId: bufferToBase64url(c.rawId),
    type: c.type,
    clientExtensionResults: jsonSafe(c.getClientExtensionResults?.() ?? {}),
    ...(c.authenticatorAttachment
      ? { authenticatorAttachment: c.authenticatorAttachment }
      : {}),
  };
}

export function registrationToJSON(c: AttestationLike): RegistrationJSON {
  const transports = c.response.getTransports?.();
  const { clientExtensionResults, ...rest } = common(c);
  return {
    ...rest,
    response: {
      clientDataJSON: bufferToBase64url(c.response.clientDataJSON),
      attestationObject: bufferToBase64url(c.response.attestationObject),
      ...(Array.isArray(transports) && transports.length
        ? { transports: [...transports] }
        : {}),
    },
    clientExtensionResults,
  };
}

export function assertionToJSON(c: AssertionLike): AssertionJSON {
  const { clientExtensionResults, ...rest } = common(c);
  return {
    ...rest,
    response: {
      clientDataJSON: bufferToBase64url(c.response.clientDataJSON),
      authenticatorData: bufferToBase64url(c.response.authenticatorData),
      signature: bufferToBase64url(c.response.signature),
      userHandle: c.response.userHandle
        ? bufferToBase64url(c.response.userHandle)
        : null,
    },
    clientExtensionResults,
  };
}

// The browser reports a dismissed or timed-out prompt as NotAllowedError.
// It is never retried automatically: the person decides whether to try again.
export function webauthnErrorMessage(error: unknown): string {
  const name = (error as { name?: string } | null)?.name ?? "";
  switch (name) {
    case "NotAllowedError":
    case "AbortError":
      return "The passkey prompt was cancelled or timed out. Nothing was changed; try again when you are ready.";
    case "InvalidStateError":
      return "This authenticator already holds a passkey for this account. Use another authenticator or remove the existing passkey first.";
    case "SecurityError":
      return "This browser origin is not trusted for passkeys on this gateway. Ask the operator to check the WebAuthn relying-party settings.";
    case "NotSupportedError":
      return "This browser or authenticator does not support the requested passkey options.";
    default:
      return "";
  }
}
