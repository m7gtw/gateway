export type LoginProvider = { id: string; label: string; login_url: string };
// Public discovery is a finite same-origin route catalog, never a URL supplied
// by a federated claim or an administrator-controlled redirect destination.
export function readLoginProviders(value: unknown): LoginProvider[] | null {
  if (!Array.isArray(value) || value.length > 10) return null;
  const seen = new Set<string>();
  const admitted: LoginProvider[] = [];
  for (const p of value) {
    if (
      !p ||
      typeof p !== "object" ||
      Array.isArray(p) ||
      Object.keys(p).length !== 3 ||
      !["id", "label", "login_url"].every((k) => Object.hasOwn(p, k)) ||
      typeof p.id !== "string" ||
      seen.has(p.id) ||
      typeof p.label !== "string" ||
      !p.label.trim() ||
      new TextEncoder().encode(p.label).length > 80 ||
      /\p{Cc}/u.test(p.label) ||
      typeof p.login_url !== "string"
    )
      continue;
    const expected =
      p.id === "oidc"
        ? "/api/v1/admin/auth/oidc/start"
        : p.id === "saml"
          ? "/api/v1/admin/saml/start"
          : /^[a-z][a-z0-9_-]{0,63}$/.test(p.id)
            ? `/api/v1/admin/auth/oidc/${p.id}/start`
            : "";
    if (!expected || p.login_url !== expected) continue;
    seen.add(p.id);
    admitted.push({ id: p.id, label: p.label, login_url: p.login_url });
  }
  return admitted;
}
