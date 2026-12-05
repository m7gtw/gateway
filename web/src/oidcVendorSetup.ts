import type { OIDCProvider, OIDCProviderCatalog } from "./oidcProviders";

// Match boot-authorized issuer strings exactly. URL normalization must not turn
// a different trust declaration into a vendor profile in this advisory view.
export function oidcVendorSetup(
  issuer: string,
  features: Record<string, boolean>,
) {
  if (issuer === "https://accounts.google.com")
    return {
      name: "Google",
      flag: "google_oidc_login",
      enabled: features.google_oidc_login !== false,
      tenant: null,
      help: "https://developers.google.com/identity/openid-connect/openid-connect",
    } as const;
  const match =
    /^https:\/\/login\.microsoftonline\.com\/([a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12})\/v2\.0$/.exec(
      issuer,
    );
  const tenant = match?.[0] === issuer ? match[1] : null;
  if (tenant && tenant !== "9188040d-6c67-4c5b-b112-36a304b66dad")
    return {
      name: "Microsoft",
      flag: "microsoft_oidc_login",
      enabled: features.microsoft_oidc_login !== false,
      tenant,
      help: "https://learn.microsoft.com/entra/identity-platform/quickstart-register-app",
    } as const;
  return null;
}

export function oidcVendorSignInState(
  item: OIDCProvider,
  catalog: OIDCProviderCatalog,
  features: Record<string, boolean>,
) {
  if (item.effective.disabled) return "disabled by provider policy";
  if (catalog.base_mismatch) return "unavailable until YAML base adoption";
  if (!catalog.enabled.runtime) return "staged (named sign-in disabled)";
  const vendor = oidcVendorSetup(item.trust.issuer_url, features);
  if (vendor && !vendor.enabled) return `unavailable (${vendor.flag} disabled)`;
  return "sign-in enabled by configuration";
}
