import { useEffect, useState } from "react";
import { api, can, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";

// Secret manager: the credential names the gateway asked
// Vault, Conjur, AWS, Google or Azure for, and whether each resolved.
// Values never reach the browser.

type Entry = {
  name: string;
  location?: string;
  resolved: boolean;
  fetched_at?: string;
  failed_at?: string;
  error?: string;
};
type Status = {
  enabled: boolean;
  kind?: string;
  address?: string;
  path_prefix?: string;
  refresh_seconds?: number;
  // The secret_manager block under its YAML names, read-only: only the
  // selectors the kind uses, never an environment variable name or a value.
  names?: string[];
  paths?: Record<string, string>;
  mount?: string;
  namespace?: string;
  field?: string;
  auth?: string;
  approle_mount?: string;
  account?: string;
  login?: string;
  region?: string;
  profile?: string;
  project?: string;
  credential?: string;
  entries: Entry[];
};
const kinds: Record<string, string> = {
  hashicorp_vault: "HashiCorp Vault (KV v2)",
  cyberark_conjur: "CyberArk Conjur",
  aws_secrets_manager: "AWS Secrets Manager",
  gcp_secret_manager: "Google Secret Manager",
  azure_key_vault: "Azure Key Vault",
};
const errors: Record<string, string> = {
  not_found: "not found (or not readable, for Conjur)",
  credential_unavailable: "Gateway cloud credential unavailable",
  denied: "credential refused",
  unavailable: "unavailable or sealed",
  timeout: "timed out",
  unreachable: "unreachable",
  invalid_response: "unexpected answer",
};
// The gateway could not obtain its own cloud credential to call the secret
// manager. Transient and retried like an outage, so it reads as a warning.
const transient = "credential_unavailable";

// The non-empty selectors the kind uses, "key value" in the YAML's own names.
function selectors(secret_manager: Status): string {
  const keys = [
    ["mount", secret_manager.mount],
    ["namespace", secret_manager.namespace],
    ["field", secret_manager.field],
    ["auth", secret_manager.auth],
    ["approle_mount", secret_manager.approle_mount],
    ["account", secret_manager.account],
    ["login", secret_manager.login],
    ["region", secret_manager.region],
    ["profile", secret_manager.profile],
    ["project", secret_manager.project],
    ["credential", secret_manager.credential],
  ] as const;
  const parts: string[] = keys.flatMap(([k, v]) => (v ? [`${k} ${v}`] : []));
  const paths = Object.entries(secret_manager.paths || {}).map(
    ([name, location]) => `paths ${name} → ${location}`,
  );
  return [...parts, ...paths].join(" · ") || "No selector beyond the defaults";
}

function when(at?: string) {
  return at ? new Date(at).toLocaleString() : "";
}

export function SecretManagerPanel({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [status, setStatus] = useState<Status | null>(null);
  const [revision, setRevision] = useState(0);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const enabled =
    !!config.features.secret_manager && can(config, "providers:read");
  useEffect(() => {
    if (!enabled) return;
    let active = true;
    setLoading(true);
    setError("");
    api<Status>("/secret-manager")
      .then((s) => active && setStatus(s))
      .catch((e: Error) => active && setError(e.message))
      .finally(() => active && setLoading(false));
    return () => {
      active = false;
    };
  }, [enabled, revision]);
  if (!enabled) return null;
  async function refetch() {
    setLoading(true);
    setError("");
    try {
      setStatus(
        await api<Status>(
          "/secret-manager/refresh",
          { method: "POST", body: "{}" },
          csrf,
        ),
      );
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setLoading(false);
    }
  }
  return (
    <InsightPanel
      title="Secret manager"
      description="Credentials whose environment variable and file are empty are read by name from the secret manager, kept in memory and refreshed in the background. The last good value survives an outage. Values are never shown."
      action="Reload status"
      loading={loading}
      onRefresh={() => setRevision((n) => n + 1)}
    >
      {error && (
        <p role="alert" className="insight-error">
          Secret manager status unavailable: {error}
        </p>
      )}
      {status && (
        <>
          <p className="insight-meta">
            {kinds[status.kind || ""] || status.kind} ·{" "}
            <code>{status.address}</code>
            {status.path_prefix && (
              <>
                {" "}
                · prefix <code>{status.path_prefix}</code>
              </>
            )}{" "}
            · refresh every {status.refresh_seconds}s
            {!!status.names?.length &&
              ` · only ${[...status.names, ...Object.keys(status.paths || {})].join(", ")}`}
          </p>
          <p className="insight-meta" aria-label="Secret manager settings">
            {selectors(status)}
            {" · "}secret_manager, restart required to change
          </p>
          {!status.entries.length && (
            <p className="list-empty">
              No credential has been read from the secret manager yet.
            </p>
          )}
          <div className="insight-list" aria-label="Secret manager names">
            {status.entries.map((e) => (
              <div className="insight-row" key={e.name}>
                <div>
                  <h3>
                    <code>{e.name}</code>
                    {e.location && (
                      <>
                        {" "}
                        <small>
                          from <code>{e.location}</code>
                        </small>
                      </>
                    )}
                  </h3>
                  <small>
                    {e.resolved ? "Resolved" : "Not resolved"}
                    {e.fetched_at && ` · read ${when(e.fetched_at)}`}
                    {e.error &&
                      e.error !== transient &&
                      ` · last attempt ${errors[e.error] || e.error}${e.failed_at ? ` at ${when(e.failed_at)}` : ""}${e.resolved ? "; serving the last good value" : ""}`}
                  </small>
                  {e.error === transient && (
                    <div className="identity-warning" role="status">
                      Last attempt: {errors[transient]} — retrying
                      {e.failed_at ? ` (at ${when(e.failed_at)})` : ""}
                      {e.resolved ? "; serving the last good value" : ""}
                    </div>
                  )}
                </div>
              </div>
            ))}
          </div>
          {can(config, "providers:manage") && !!status.entries.length && (
            <div className="insight-meta">
              <button
                className="identity-button"
                disabled={loading}
                onClick={() => void refetch()}
              >
                Fetch all now
              </button>{" "}
              <small>after rotating a secret, instead of waiting</small>
            </div>
          )}
        </>
      )}
    </InsightPanel>
  );
}
