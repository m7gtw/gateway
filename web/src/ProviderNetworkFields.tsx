import type { ProviderNetwork } from "./api";
import type { ProviderNetworkDefinition } from "./parameterCatalog";
import {
  networkSlots,
  networkProfileError,
  readNetworkFacts,
  type NetworkReferences,
} from "./providerNetwork";
import "./providerNetwork.css";
const labels = {
  ca_file_env: "CA certificate reference",
  client_cert_file_env: "Client certificate reference",
  client_key_file_env: "Client key reference",
  proxy_url_env: "Egress proxy reference",
};
export function ProviderNetworkFields({
  profile,
  references,
  pools = [],
  poolsEnabled = false,
  definition,
  enabled,
  write,
  busy,
  onChange,
}: {
  profile: ProviderNetwork | null;
  references: NetworkReferences | null;
  /** Boot-admitted proxy pools a profile may require. */
  pools?: readonly string[];
  poolsEnabled?: boolean;
  definition: ProviderNetworkDefinition | null;
  enabled: boolean;
  write: boolean;
  busy: boolean;
  onChange: (v: ProviderNetwork | null) => void;
}) {
  const issue = networkProfileError(profile, definition, references, pools);
  const pooled = !!profile?.proxy_pool;
  return (
    <fieldset className="provider-network-fields" disabled={!write || busy}>
      <legend>Provider network</legend>
      <p>
        A complete provider profile replaces the global CA, client certificate
        and proxy selection. Global numeric timeouts and pools still apply.
      </p>
      <label>
        Network policy
        <select
          value={profile === null ? "inherit" : "replace"}
          onChange={(e) => onChange(e.target.value === "inherit" ? null : {})}
        >
          <option value="inherit">Inherit global network policy</option>
          <option value="replace">Complete provider replacement</option>
        </select>
      </label>
      {profile !== null && (
        <>
          <div className="provider-network-grid">
            {(pools.length > 0 || pooled) && (
              <label>
                Required proxy pool
                <select
                  aria-label="Required proxy pool"
                  value={profile.proxy_pool ?? ""}
                  onChange={(e) => {
                    const next = { ...profile };
                    if (e.target.value) {
                      // A required pool never connects directly: it
                      // replaces the single proxy and the bypass list.
                      next.proxy_pool = e.target.value;
                      delete next.proxy_url_env;
                      delete next.no_proxy;
                    } else delete next.proxy_pool;
                    onChange(next);
                  }}
                >
                  <option value="">No pool</option>
                  {[
                    ...pools,
                    ...(pooled && !pools.includes(profile.proxy_pool!)
                      ? [profile.proxy_pool!]
                      : []),
                  ].map((v) => (
                    <option key={v} value={v}>
                      {v}
                    </option>
                  ))}
                </select>
              </label>
            )}
            {networkSlots.map((k) => (
              <label key={k}>
                {labels[k]}
                <select
                  disabled={pooled && k === "proxy_url_env"}
                  value={profile[k] ?? ""}
                  onChange={(e) => {
                    const next = { ...profile };
                    if (e.target.value) next[k] = e.target.value;
                    else delete next[k];
                    onChange(next);
                  }}
                >
                  <option value="">
                    {k === "ca_file_env"
                      ? "System CA roots"
                      : k === "proxy_url_env"
                        ? "Direct connection"
                        : "None"}
                  </option>
                  {references?.[k].map((v) => (
                    <option key={v} value={v}>
                      {v}
                    </option>
                  ))}
                </select>
              </label>
            ))}
          </div>
          <label>
            Do not proxy these destinations
            <textarea
              disabled={pooled}
              value={profile.no_proxy?.join("\n") ?? ""}
              rows={3}
              placeholder="api.example.com&#10;.internal.example.com&#10;10.0.0.0/8"
              onChange={(e) =>
                onChange({
                  ...profile,
                  no_proxy:
                    e.target.value === ""
                      ? [...(definition?.no_proxy.default ?? [])]
                      : e.target.value.split("\n"),
                })
              }
            />
          </label>
          <p>
            One unique literal host, subdomain suffix, IP address or network
            CIDR per line. A leading dot matches subdomains only. Host and IP
            rules may include a port. Bypassing the proxy keeps the selected TLS
            and authentication policy.
          </p>
          <p>
            Empty selections mean system CA roots, no client certificate and a
            direct connection. Only reference names admitted at startup for this
            provider and slot are available.
          </p>
        </>
      )}
      {pooled && (
        <p>
          Every call goes through one member of the pool, chosen by its strategy
          and health. When no member can connect, the call is refused before
          reaching the provider; it is never sent directly.
        </p>
      )}
      {pooled && !poolsEnabled && (
        <p role="status">
          The proxy_pools flag is disabled. Calls for this provider will be
          refused until it is enabled.
        </p>
      )}
      {!enabled && profile !== null && (
        <p role="status">
          The provider network flag is disabled. This profile can be staged;
          provider calls will be refused until the flag is enabled.
        </p>
      )}
      {issue && <p role="alert">{issue}</p>}
      <p>
        Reference values and files are captured for a configuration generation;
        changing their contents requires an explicit rollout or configuration
        publication. Presence does not prove connectivity or certificate
        validity.
      </p>
    </fieldset>
  );
}
export function ProviderNetworkSummary({
  value,
  enabled,
}: {
  value: unknown;
  enabled: boolean;
}) {
  const p = readNetworkFacts(value, enabled);
  return (
    <p className="provider-network-summary">
      {p
        ? `${p.inherits_global ? "Global network policy" : "Provider network replacement"} · ${p.source} · ${p.ca_configured ? "Custom CA" : "System CA roots"} · ${p.mtls_configured ? "mTLS configured" : "No mTLS"} · ${p.proxy_configured ? "Proxy configured" : "Direct"}${p.no_proxy_rules ? ` · ${p.no_proxy_rules} no-proxy rules` : ""}${p.operational_enabled ? "" : " · Flag disabled; calls blocked"}`
        : "Network policy metadata unavailable"}
    </p>
  );
}
