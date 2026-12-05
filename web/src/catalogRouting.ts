import type { Config, Model } from "./api";

type RoutableCatalogSource = "openrouter" | "deepinfra";

const catalogBases: Record<RoutableCatalogSource, string> = {
  openrouter: "https://openrouter.ai/api/v1",
  deepinfra: "https://api.deepinfra.com/v1/openai",
};
const accountCatalogBases: Record<string, { base: string; protocol: string }> =
  {
    groq: { base: "https://api.groq.com/openai/v1", protocol: "openai" },
    xai: { base: "https://api.x.ai/v1", protocol: "openai" },
    openai: { base: "https://api.openai.com/v1", protocol: "openai" },
    anthropic: { base: "https://api.anthropic.com/v1", protocol: "anthropic" },
    gemini: {
      base: "https://generativelanguage.googleapis.com/v1beta",
      protocol: "gemini",
    },
  };

function normalizedBaseURL(value: string): string | null {
  try {
    const url = new URL(value);
    if (
      url.protocol !== "https:" ||
      url.username ||
      url.password ||
      url.search ||
      url.hash
    )
      return null;
    return `${url.origin}${url.pathname.replace(/\/+$/, "")}`;
  } catch {
    return null;
  }
}

export function catalogProvider(
  source: string,
  providers: Config["providers"],
): Config["providers"][number] | undefined {
  if (source !== "openrouter" && source !== "deepinfra") return undefined;
  const expected = catalogBases[source];
  return providers.find(
    (provider) =>
      provider.protocol === "openai" &&
      normalizedBaseURL(provider.base_url) === expected,
  );
}

export function accountCatalogProvider(
  source: string,
  providers: Config["providers"],
): Config["providers"][number] | undefined {
  return accountCatalogProviders(source, providers)[0];
}

export function accountCatalogProviders(
  source: string,
  providers: Config["providers"],
): Config["providers"] {
  const expected = accountCatalogBases[source];
  if (!expected) return [];
  return providers.filter(
    (provider) =>
      provider.protocol === expected.protocol &&
      normalizedBaseURL(provider.base_url) === expected.base &&
      provider.credential_configured !== false,
  );
}

export function catalogAliasDraft(modelID: string, providerID: string): Model {
  return {
    id: "",
    targets: [{ provider: providerID, model: modelID }],
    capabilities: ["chat"],
    disabled: true,
  };
}
