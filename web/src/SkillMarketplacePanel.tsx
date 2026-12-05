import { useEffect, useState } from "react";
import { api } from "./api";

// Read-only view of the installable skills feed and the client
// settings that install from it. The key is always a placeholder: the
// console never shows or stores a key here.
type MarketplaceSettings = {
  enabled: boolean;
  // The skill_marketplace block under its own name.
  skill_marketplace: { public_base_url: string };
  marketplace_url: string;
  marketplace_name: string;
  key_scope: string;
  signing_required: boolean;
};
function valid(v: unknown): v is MarketplaceSettings {
  if (!v || typeof v !== "object") return false;
  const o = v as Record<string, unknown>;
  return (
    typeof o.enabled === "boolean" &&
    !!o.skill_marketplace &&
    typeof (o.skill_marketplace as Record<string, unknown>).public_base_url ===
      "string" &&
    typeof o.marketplace_url === "string" &&
    typeof o.marketplace_name === "string" &&
    /^[a-z0-9-]{1,64}$/.test(o.marketplace_name) &&
    typeof o.key_scope === "string" &&
    typeof o.signing_required === "boolean"
  );
}
export function clientSettings(url: string, name: string) {
  return JSON.stringify(
    {
      extraKnownMarketplaces: {
        [name]: {
          source: {
            source: "url",
            url,
            headers: { Authorization: "Bearer <your gateway key>" },
          },
        },
      },
    },
    null,
    2,
  );
}
export function SkillMarketplacePanel() {
  const [settings, setSettings] = useState<MarketplaceSettings | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    const abort = new AbortController();
    void api<unknown>("/skill-marketplace", { signal: abort.signal })
      .then((value) => {
        if (!valid(value)) throw new Error("Invalid marketplace settings");
        setSettings(value);
      })
      .catch((cause) => {
        if (!abort.signal.aborted) setError((cause as Error).message);
      });
    return () => abort.abort();
  }, []);
  if (error)
    return (
      <p className="error-banner" role="alert">
        {error}
      </p>
    );
  if (!settings) return null;
  return (
    <details className="panel skill-marketplace" open={settings.enabled}>
      <summary>Install skills in a coding-agent client</summary>
      {!settings.enabled || !settings.marketplace_url ? (
        <p className="muted">
          The installable feed is off. The operator turns on{" "}
          <code>skill_marketplace</code> and sets{" "}
          <code>skill_marketplace.public_base_url</code> in the gateway YAML.
        </p>
      ) : (
        <>
          <p>
            The feed lists the published skills granted to the team of the key
            that reads it, never anonymously. Use a key of your team with the{" "}
            <code>{settings.key_scope}</code> scope.
            {settings.signing_required
              ? " Only revisions with a verified signature are listed."
              : ""}
          </p>
          <p className="muted">
            Marketplace URL: <code>{settings.marketplace_url}</code> (from
            skill_marketplace.public_base_url{" "}
            <code>{settings.skill_marketplace.public_base_url}</code>; restart
            required to change)
          </p>
          <p className="muted">
            Add to the user settings file of the client and replace the
            placeholder with your key; the client sends this header with the
            catalog and the archives, and does not expand environment variables
            in it. Keep the file private.
          </p>
          <pre
            className="skill-snippet"
            aria-label="Client marketplace settings"
          >
            {clientSettings(
              settings.marketplace_url,
              settings.marketplace_name,
            )}
          </pre>
          <p className="muted">
            Then install a skill:{" "}
            <code>{`claude plugin install <skill-id>@${settings.marketplace_name}`}</code>
          </p>
        </>
      )}
    </details>
  );
}
