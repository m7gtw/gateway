import { useState } from "react";
import {
  Check,
  Copy,
  ExternalLink,
  KeyRound,
  Terminal,
  Users,
} from "lucide-react";
import type { Config, Page } from "./api";
import { ListToolbar } from "./ListToolbar";
import { matchesSearch } from "./listFilters";
import {
  endpoints,
  endpointState,
  exampleFor,
  type Endpoint,
} from "./endpointCatalog";

export function EndpointsPage({
  config,
  onNavigate,
}: {
  config: Config | null;
  onNavigate: (page: Page) => void;
}) {
  const [category, setCategory] = useState<Endpoint["category"]>("Inference");
  const [selected, setSelected] = useState("GET /v1/models");
  const [copied, setCopied] = useState(false);
  const [query, setQuery] = useState("");
  const [method, setMethod] = useState("");
  const [availability, setAvailability] = useState("");
  const categoryItems = endpoints.filter((e) => e.category === category);
  const items = categoryItems.filter(
    (e) =>
      matchesSearch(query, e.title, e.path, e.scope, e.feature) &&
      (!method || e.method === method) &&
      (!availability || endpointState(e, config) === availability),
  );
  const active =
    items.find((e) => `${e.method} ${e.path}` === selected) || items[0];
  const example = active
    ? exampleFor(active, config, window.location.origin)
    : "";
  async function copy() {
    await navigator.clipboard.writeText(example);
    setCopied(true);
    window.setTimeout(() => setCopied(false), 2000);
  }
  return (
    <>
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">DEVELOPER / GATEWAY</div>
          <h1>API reference</h1>
          <p>
            Explore gateway routes, issue scoped credentials and copy complete
            curl examples for the current configuration.
          </p>
        </div>
        <div className="identity-actions">
          {config?.features.docs_site !== false && (
            <a
              className="identity-button primary"
              href="/docs/swagger/"
              target="_blank"
              rel="noreferrer"
            >
              <ExternalLink size={15} /> API reference (Swagger)
            </a>
          )}
          <a
            className="identity-button"
            href="/openapi.yaml"
            target="_blank"
            rel="noreferrer"
          >
            <ExternalLink size={15} /> OpenAPI YAML
          </a>
        </div>
      </div>
      <div className="access-overview">
        <button
          className="panel access-action"
          onClick={() => onNavigate("keys")}
          disabled={
            !config?.features.identity_management &&
            !config?.features.api_access_catalog
          }
        >
          <span className="catalog-glyph">
            <KeyRound size={20} />
          </span>
          <span>
            <strong>Virtual keys</strong>
            <small>Virtual keys, service accounts and route scopes</small>
          </span>
          <span aria-hidden="true">↗</span>
        </button>
        <button
          className="panel access-action"
          onClick={() => onNavigate("teams")}
          disabled={!config?.features.team_management}
        >
          <span className="catalog-glyph">
            <Users size={20} />
          </span>
          <span>
            <strong>Teams</strong>
            <small>Choose an existing team before issuing a key</small>
          </span>
          <span aria-hidden="true">↗</span>
        </button>
      </div>
      <div className="access-section-title">
        <div>
          <div className="eyebrow violet">CONTRACT / ROUTES</div>
          <h2>Endpoint directory</h2>
        </div>
        <span className="count-pill">{endpoints.length} operations</span>
      </div>
      <div className="endpoint-tabs">
        {(["Inference", "Control plane", "System"] as const).map((c) => (
          <button
            key={c}
            className={category === c ? "active" : ""}
            onClick={() => {
              setCategory(c);
              setSelected("");
            }}
          >
            {c}
            <span>{endpoints.filter((e) => e.category === c).length}</span>
          </button>
        ))}
      </div>
      <ListToolbar
        label="Endpoints"
        query={query}
        onQuery={setQuery}
        count={items.length}
        total={categoryItems.length}
        onReset={() => {
          setQuery("");
          setMethod("");
          setAvailability("");
        }}
      >
        <select
          aria-label="HTTP method"
          value={method}
          onChange={(e) => setMethod(e.target.value)}
        >
          <option value="">All methods</option>
          {[...new Set(categoryItems.map((e) => e.method))].map((value) => (
            <option key={value}>{value}</option>
          ))}
        </select>
        <select
          aria-label="Endpoint availability"
          value={availability}
          onChange={(e) => setAvailability(e.target.value)}
        >
          <option value="">All states</option>
          {[...new Set(categoryItems.map((e) => endpointState(e, config)))].map(
            (value) => (
              <option key={value}>{value}</option>
            ),
          )}
        </select>
      </ListToolbar>
      <div className="endpoint-layout">
        <div className="panel endpoint-index">
          {!items.length && (
            <div className="list-empty">No endpoints match these filters.</div>
          )}
          {items.map((e) => (
            <button
              key={`${e.method} ${e.path}`}
              className={active === e ? "active" : ""}
              onClick={() => setSelected(`${e.method} ${e.path}`)}
            >
              <span
                className={e.method === "GET" ? "method-get" : "method-post"}
              >
                {e.method}
              </span>
              <span>
                {e.title}
                <small>{e.path}</small>
              </span>
            </button>
          ))}
        </div>
        {active && (
          <div className="panel endpoint-detail">
            <div className="endpoint-detail-head">
              <span className="catalog-glyph">
                <Terminal size={20} />
              </span>
              <span
                className={
                  endpointState(active, config) === "Available"
                    ? "status-on"
                    : "status-off"
                }
              >
                {endpointState(active, config)}
              </span>
            </div>
            <h2>{active.title}</h2>
            <code className="endpoint-route">
              {active.method} {active.path}
            </code>
            <p>
              {active.scope
                ? `Required key scope: ${active.scope}${active.scope.startsWith("route:") ? " (or route:*)" : ""}.${active.capability ? " The key also needs the model in its allowlist." : ""}`
                : active.publicAuth
                  ? active.path.endsWith("backchannel-logout")
                    ? "Requires a signed logout token from the configured identity provider. No console cookie or CSRF token is used."
                    : "Public authentication endpoint. Follow the configured sign-in flow."
                  : active.category === "Control plane"
                    ? "Bootstrap admin session required; writes also need CSRF and same-origin."
                    : "No bearer key required."}
            </p>
            {active.feature && (
              <p className="endpoint-hint">
                Feature flag: <code>{active.feature}</code>
              </p>
            )}
            {active.category === "Control plane" && !active.publicAuth && (
              <p className="endpoint-hint">
                The example logs in with GATEWAY_ADMIN_TOKEN and uses jq. Set
                this variable locally before running it.
                {active.method === "POST" &&
                  active.path === "/api/v1/admin/keys" &&
                  " A new API key is shown only once in the creation response."}
                {active.method === "PUT" &&
                  active.path === "/api/v1/admin/providers/{id}" &&
                  " Set PROVIDER_API_KEY locally; the provider credential is never returned."}
              </p>
            )}
            {active.category === "Inference" && (
              <p className="endpoint-hint">
                Set GATEWAY_API_KEY locally. A route can exist even when no
                configured model supports its capability.
              </p>
            )}
            <div className="endpoint-code-head">
              <strong>curl example</strong>
              <button className="identity-button" onClick={() => void copy()}>
                {copied ? <Check size={14} /> : <Copy size={14} />}{" "}
                {copied ? "Copied" : "Copy"}
              </button>
            </div>
            <pre>
              <code>{example}</code>
            </pre>
          </div>
        )}
      </div>
    </>
  );
}
