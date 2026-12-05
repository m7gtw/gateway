export function matchesSearch(query: string, ...values: unknown[]): boolean {
  const text = values
    .flat(Infinity)
    .filter(Boolean)
    .join(" ")
    .toLocaleLowerCase();
  return query
    .trim()
    .toLocaleLowerCase()
    .split(/\s+/)
    .every((term) => text.includes(term));
}

export function credentialStatus(
  key: { revoked_at?: string; expires_at?: string },
  now = Date.now(),
): string {
  if (key.revoked_at) return "Revoked";
  if (key.expires_at && Date.parse(key.expires_at) <= now) return "Expired";
  return "Active";
}
