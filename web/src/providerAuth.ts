import type { ProviderAuth } from "./api";
import { bootstrapEnum, providerAuthPolicy } from "./bootstrapPolicy.ts";
import { matchingParameterCatalog } from "./parameterCatalog.ts";

const protocolLabels: [string, string, string?][] = [
  ["openai", "OpenAI-compatible"],
  ["anthropic", "Anthropic Messages", "anthropic_messages"],
  ["gemini", "Gemini GenerateContent", "gemini_generate_content"],
  [
    "code_assist",
    "Google Code Assist (Antigravity plan)",
    "google_code_assist",
  ],
  ["systemone", "System One decisions", "systemone_decisions"],
  ["cloudflare_ai", "Cloudflare Workers AI · Clef", "systemone_decisions"],
  ["runway", "Runway video jobs", "quota_video"],
  ["bedrock", "Amazon Bedrock Converse"],
  ["sagemaker", "Amazon SageMaker endpoint"],
  ["oci", "OCI Generative AI"],
  ["watsonx", "IBM watsonx.ai"],
  ["sap_ai_core", "SAP AI Core orchestration"],
  ["triton", "NVIDIA Triton generate"],
  ["cohere", "Cohere"],
  ["elevenlabs", "ElevenLabs audio"],
  ["polly", "Amazon Polly speech", "speech_polly"],
  ["azure_speech", "Azure AI Speech", "speech_azure"],
  ["deepgram", "Deepgram audio"],
  ["stability", "Stability AI images"],
  ["replicate", "Replicate predictions"],
  ["fal", "fal media"],
  ["bfl", "Black Forest Labs images"],
];
export const providerProtocols = protocolLabels.filter(([id]) =>
  bootstrapEnum("providers[].protocol").values.includes(id),
);
export const authOptions = Object.fromEntries(
  providerAuthPolicy().contexts.map((c) => [
    c.type,
    Object.freeze([...c.options]),
  ]),
) as Record<string, readonly (keyof ProviderAuth)[]>;
const credentialLabels: Record<string, [string, string][]> = {
  azure_entra: [
    ["", "Automatic (default)"],
    ["auto", "Automatic (explicit)"],
    ["cli", "Azure CLI"],
    ["client_secret", "Client secret from the environment"],
    ["workload_identity", "Workload identity"],
    ["managed_identity", "Managed identity"],
  ],
  gcp_adc: [
    ["", "Application Default Credentials (default)"],
    ["auto", "Application Default Credentials (explicit)"],
  ],
  aws_sigv4: [
    ["", "Automatic (default)"],
    ["auto", "Automatic (explicit)"],
    ["env", "Environment variables"],
    ["web_identity", "Web identity"],
    ["container", "Container credentials"],
    ["instance", "Instance role (IMDSv2)"],
    ["process", "AWS CLI process"],
    ["cli", "AWS CLI (alias)"],
  ],
};
const scopeLabels: Record<string, [string, string][]> = {
  azure_entra: [
    ["", "Cognitive Services (default)"],
    [
      "https://cognitiveservices.azure.com/.default",
      "Cognitive Services (explicit)",
    ],
    ["https://ai.azure.com/.default", "AI Foundry"],
  ],
  gcp_adc: [
    ["", "cloud-platform (default)"],
    [
      "https://www.googleapis.com/auth/cloud-platform",
      "cloud-platform (explicit)",
    ],
  ],
};
function choices(
  field: "credentials" | "scopes",
  labels: Record<string, [string, string][]>,
): Record<string, readonly [string, string][]> {
  return Object.fromEntries(
    providerAuthPolicy()
      .contexts.filter((c) => c[field].length)
      .map((c) => [
        c.type,
        Object.freeze(
          c[field].map((value) => {
            const pair = labels[c.type]?.find(([v]) => v === value);
            if (!pair) throw new Error("Missing provider choice label");
            return Object.freeze([...pair]) as [string, string];
          }),
        ),
      ]),
  );
}
export const credentials = choices("credentials", credentialLabels);
export const scopes = choices("scopes", scopeLabels);
export const usesStaticSecret = (type: string) =>
  providerAuthPolicy().contexts.find((c) => c.type === type)?.static_secret ===
  true;
export function authTypesForProtocol(protocol: string): string[] {
  return providerAuthPolicy()
    .contexts.filter((c) => c.protocols.includes(protocol))
    .map((c) => c.type);
}
export function resetAuthForProtocol(
  protocol: string,
  previous: ProviderAuth,
): ProviderAuth {
  const types = authTypesForProtocol(protocol);
  return { type: types.includes(previous.type) ? previous.type : types[0] };
}

// A newer or malformed snapshot must not become an edit that drops fields.
// This checks supported metadata only; endpoint trust remains on the server.
export function readProviderAuth(
  value: unknown,
  protocol: string,
  catalog?: unknown,
): ProviderAuth {
  const invalid = () => {
    throw new Error(
      "Unsupported authentication settings. This connection is read-only; review its configuration with a compatible API before editing.",
    );
  };
  if (!matchingParameterCatalog(catalog)) return invalid();
  if (!providerProtocols.some(([id]) => id === protocol)) return invalid();
  if (value === undefined) value = { type: "bearer" };
  if (!value || typeof value !== "object" || Array.isArray(value))
    return invalid();
  const raw = value as Record<string, unknown>;
  const keys = [
    "type",
    "header",
    "credential",
    "scope",
    "region",
    "service",
    "profile",
    "compartment",
    "project",
    "token_url",
    "client_id",
  ];
  if (
    Object.keys(raw).some(
      (key) => !keys.includes(key) || typeof raw[key] !== "string",
    )
  )
    return invalid();
  const type = raw.type === undefined || raw.type === "" ? "bearer" : raw.type;
  if (
    typeof type !== "string" ||
    !Object.hasOwn(authOptions, type) ||
    !authTypesForProtocol(protocol).includes(type)
  )
    return invalid();
  const out: ProviderAuth = { type };
  for (const key of keys.filter(
    (key) => key !== "type",
  ) as (keyof ProviderAuth)[]) {
    const field = raw[key];
    if (field === undefined || field === "") continue;
    if (!authOptions[type].includes(key) || typeof field !== "string")
      return invalid();
    out[key] = field;
  }
  if (
    out.header &&
    (!/^[A-Za-z][A-Za-z0-9-]{0,63}$/.test(out.header) ||
      ["host", "content-length"].includes(out.header.toLowerCase()))
  )
    return invalid();
  if (
    out.credential &&
    !credentials[type]?.some(([value]) => value === out.credential)
  )
    return invalid();
  if (out.scope && !scopes[type]?.some(([value]) => value === out.scope))
    return invalid();
  if (
    out.region &&
    !(
      type === "oci_api_key"
        ? /^[a-z]{2}-[a-z]+-[0-9]$/
        : /^[a-z]{2}(-gov)?-[a-z]+-[0-9]$/
    ).test(out.region)
  )
    return invalid();
  if (
    out.service &&
    out.service !==
      (providerAuthPolicy().contexts.find((c) => c.type === type)
        ?.service_overrides[protocol] ||
        providerAuthPolicy().contexts.find((c) => c.type === type)
          ?.default_service)
  )
    return invalid();
  if (out.profile && !/^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$/.test(out.profile))
    return invalid();
  if (
    out.compartment &&
    !/^ocid1\.(compartment|tenancy)\.oc1\.[a-z0-9-]*\.[a-z0-9]{20,80}$/.test(
      out.compartment,
    )
  )
    return invalid();
  if (
    out.project &&
    !/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(
      out.project,
    )
  )
    return invalid();
  if (
    out.token_url &&
    !/^https:\/\/[a-z0-9][a-z0-9-]{0,62}\.authentication\.[a-z0-9.-]+\.hana\.ondemand\.com\/oauth\/token$/.test(
      out.token_url,
    )
  )
    return invalid();
  if (out.client_id && !/^[A-Za-z0-9!|._:-]{1,256}$/.test(out.client_id))
    return invalid();
  return out;
}
export function providerAuthPayload(
  auth: ProviderAuth,
  protocol: string,
  catalog?: unknown,
): ProviderAuth {
  try {
    // Explicit bearer must override a cloud preset, rather than inherit it.
    return readProviderAuth(auth, protocol, catalog);
  } catch {
    throw new Error(
      "Authentication options are invalid for the selected type or protocol.",
    );
  }
}
export function requiresFreshSecret(
  existingID: string | null,
  originalType: string,
  newType: string,
): boolean {
  return (
    usesStaticSecret(newType) &&
    (!existingID || !usesStaticSecret(originalType))
  );
}
