// Provider request labels (provider_request_labels): the console side
// of the provider_request_labels block. On Vertex AI targets the gateway
// adds the caller's organization, team and key ID to generateContent calls
// as request labels, which Vertex copies to its billing export.

export type ProviderRequestLabelsSettings = {
  enabled: boolean;
  // The label keys: provider_request_labels.organization, .team and .key_id.
  organization: string;
  team: string;
  key_id: string;
  // provider_request_labels.values: "policy" sends the IDs as they are
  // unless the team's content capture policy says identifiers: hashed;
  // "hashed" always sends a keyed digest.
  values: "policy" | "hashed";
  // Which secret keys the digests: provider_encryption_key and
  // session_signing_key are the same on every replica; process is not.
  digest_key: string;
  max_labels: number;
  max_length: number;
  source: string;
  restart_required: boolean;
};

const digestKeys: Record<string, string> = {
  provider_encryption_key: "keyed by the provider encryption key",
  session_signing_key: "keyed by the session signing key",
  process:
    "keyed by a random key of this process: configure the provider encryption key so every replica and restart writes the same digest",
};

// The effective provider_request_labels block in one line, for the
// Providers page.
export function providerRequestLabelsSummary(config: {
  provider_request_labels?: ProviderRequestLabelsSettings;
}): string {
  const settings = config.provider_request_labels;
  if (!settings) return "";
  const { organization, team, key_id, values, digest_key } = settings;
  const how =
    values === "hashed"
      ? `Every value is a digest, ${digestKeys[digest_key] || "keyed"}.`
      : `Values are the IDs themselves, except for teams whose content capture policy sets identifiers to hashed (a digest, ${digestKeys[digest_key] || "keyed"}).`;
  return `Request labels on Vertex AI: ${organization}, ${team} and ${key_id} carry the caller's organization, team and key ID on generateContent calls. ${how} Set under provider_request_labels in the gateway YAML; applied without a restart.`;
}

// The content capture policy field that forbids plain identifiers.
export type PolicyIdentifiers = "plain" | "hashed";

export const identifierLabels: Record<PolicyIdentifiers, string> = {
  plain: "As they are",
  hashed: "Hashed (a keyed digest)",
};

// identifiersWidening says, in words, when saving a policy would start
// sending a team's identifiers as they are again.
export function identifiersWidening(
  next: PolicyIdentifiers | undefined,
  current: PolicyIdentifiers | undefined,
): string[] {
  return current === "hashed" && next !== "hashed"
    ? [
        "sends this team's organization, team and key IDs to providers as they are, no longer hashed",
      ]
    : [];
}

// Static request labels of a Vertex AI connection (provider_static_labels),
// edited as "name: value" lines. The server validates keys and
// values; empty text sends nothing, which clears them on save.
export function providerLabelsText(labels?: Record<string, string>): string {
  return Object.entries(labels || {})
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([name, value]) => `${name}: ${value}`)
    .join("\n");
}

export function providerLabelsPayload(text: string): {
  request_labels?: Record<string, string>;
} {
  const labels: Record<string, string> = {};
  for (const line of text.split("\n")) {
    const at = line.indexOf(":");
    if (at > 0) labels[line.slice(0, at).trim()] = line.slice(at + 1).trim();
  }
  return Object.keys(labels).length ? { request_labels: labels } : {};
}
