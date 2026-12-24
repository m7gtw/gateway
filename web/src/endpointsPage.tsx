import { useRecordColumns } from "./DataResourceList";
import { Help } from "./Help";
import "./endpointsPage.css";
import { PageTitle } from "./PageTitle";
import { useEffect, useState } from "react";
import { Check, Copy, ExternalLink } from "lucide-react";
import type { Config, Page } from "./api";
import { ListToolbar } from "./ListToolbar";
import { matchesSearch } from "./listFilters";
import type { Endpoint } from "./endpointCatalog";
import { endpointState, exampleFor } from "./endpointReference";

let cachedEndpoints: Endpoint[] | undefined;

export function EndpointsPage({
  config,
  onNavigate,
}: {
  config: Config | null;
  onNavigate: (page: Page) => void;
}) {
  const [endpoints, setEndpoints] = useState(cachedEndpoints);
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    if (endpoints) return;
    const controller = new AbortController();
    async function load() {
      try {
        const response = await fetch(
          `${import.meta.env.BASE_URL}endpoint-catalog.json`,
          { signal: controller.signal },
        );
        if (!response.ok) throw new Error("Endpoint catalog request failed");
        const data: Endpoint[] = await response.json();
        if (!Array.isArray(data)) throw new Error("Invalid endpoint catalog");
        if (controller.signal.aborted) return;
        cachedEndpoints = data;
        setEndpoints(data);
      } catch {
        if (!controller.signal.aborted) setFailed(true);
      }
    }
    void load();
    return () => controller.abort();
  }, [attempt, endpoints]);

  return (
    <>
      <div className="page-heading">
        <PageTitle title="API reference">
          Explore gateway routes, issue scoped credentials and copy complete
          curl examples for the current configuration.
        </PageTitle>
        <a
          className="identity-button primary"
          href={
            config?.features.docs_site !== false
              ? "/docs/swagger/"
              : "/openapi.yaml"
          }
          target="_blank"
          rel="noreferrer"
        >
          <ExternalLink size={15} />
          {config?.features.docs_site !== false
            ? "API reference (Swagger)"
            : "OpenAPI YAML"}
        </a>
      </div>
      {endpoints ? (
        <EndpointDirectory endpoints={endpoints} config={config} />
      ) : failed ? (
        <div className="identity-message" role="alert">
          Could not load the endpoint catalog.{" "}
          <button
            className="identity-button"
            onClick={() => {
              setFailed(false);
              setAttempt((value) => value + 1);
            }}
          >
            Retry
          </button>
        </div>
      ) : (
        <div className="panel list-empty" role="status">
          Loading endpoints…
        </div>
      )}
      <details className="feature-group">
        <summary>Credentials and contract</summary>
        <div className="identity-actions endpoint-resources">
          <button
            className="identity-button"
            onClick={() => onNavigate("keys")}
            disabled={
              !config?.features.identity_management &&
              !config?.features.api_access_catalog
            }
          >
            Virtual keys
          </button>
          <button
            className="identity-button"
            onClick={() => onNavigate("teams")}
            disabled={!config?.features.team_management}
          >
            Teams
          </button>
          {config?.features.docs_site !== false && (
            <a
              className="identity-button"
              href="/openapi.yaml"
              target="_blank"
              rel="noreferrer"
            >
              <ExternalLink size={15} /> OpenAPI YAML
            </a>
          )}
        </div>
      </details>
    </>
  );
}

function EndpointDirectory({
  endpoints,
  config,
}: {
  endpoints: Endpoint[];
  config: Config | null;
}) {
  const { visible, menu } = useRecordColumns(
    config?.admin_user_id || config?.admin_role || "",
    "endpoints",
    ["Method", "Availability"],
  );
  const [category, setCategory] = useState<Endpoint["category"]>("Inference");
  const [selected, setSelected] = useState("GET /v1/models");
  const [offset, setOffset] = useState(0);
  const pageSize = 12;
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
  const pageOffset = Math.min(
    offset,
    Math.max(0, Math.floor((items.length - 1) / pageSize) * pageSize),
  );
  const pageItems = items.slice(pageOffset, pageOffset + pageSize);
  const active =
    pageItems.find((e) => `${e.method} ${e.path}` === selected) || pageItems[0];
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
      <div className="access-section-title" data-records-filter>
        <h2>Endpoint directory</h2>
        <span className="count-pill">{endpoints.length} operations</span>
      </div>
      <div className="endpoint-tabs" data-records-filter>
        {(["Inference", "Control plane", "System"] as const).map((c) => (
          <button
            key={c}
            className={category === c ? "active" : ""}
            onClick={() => {
              setCategory(c);
              setOffset(0);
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
        onQuery={(value) => {
          setQuery(value);
          setOffset(0);
        }}
        count={items.length}
        total={categoryItems.length}
        active={!!(query || method || availability)}
        onReset={() => {
          setQuery("");
          setOffset(0);
          setMethod("");
          setAvailability("");
        }}
      >
        <select
          aria-label="HTTP method"
          value={method}
          onChange={(e) => {
            setMethod(e.target.value);
            setOffset(0);
          }}
        >
          <option value="">All methods</option>
          {[...new Set(categoryItems.map((e) => e.method))].map((value) => (
            <option key={value}>{value}</option>
          ))}
        </select>
        <select
          aria-label="Endpoint availability"
          value={availability}
          onChange={(e) => {
            setAvailability(e.target.value);
            setOffset(0);
          }}
        >
          <option value="">All states</option>
          {[...new Set(categoryItems.map((e) => endpointState(e, config)))].map(
            (value) => (
              <option key={value}>{value}</option>
            ),
          )}
        </select>
        {menu}
      </ListToolbar>
      <div className="endpoint-layout">
        <div className="panel endpoint-index" data-records>
          {!items.length && (
            <div className="list-empty">No endpoints match these filters.</div>
          )}
          {pageItems.map((e) => (
            <button
              key={`${e.method} ${e.path}`}
              className={active === e ? "active" : ""}
              aria-pressed={active === e}
              onClick={() => setSelected(`${e.method} ${e.path}`)}
            >
              {visible("Method") && (
                <span
                  className={e.method === "GET" ? "method-get" : "method-post"}
                >
                  {e.method}
                </span>
              )}
              <span className="endpoint-index-title">
                {e.title}
                <small>{e.path}</small>
              </span>
              {visible("Availability") && (
                <span
                  className={
                    endpointState(e, config) === "Available"
                      ? "status-on"
                      : "status-off"
                  }
                >
                  {endpointState(e, config)}
                </span>
              )}
            </button>
          ))}
          {items.length > pageSize && (
            <div className="endpoint-pagination">
              <button
                className="identity-button"
                disabled={!pageOffset}
                onClick={() => setOffset(pageOffset - pageSize)}
              >
                Previous
              </button>
              <span>
                {pageOffset + 1}–{Math.min(pageOffset + pageSize, items.length)}{" "}
                of {items.length}
              </span>
              <button
                className="identity-button"
                disabled={pageOffset + pageSize >= items.length}
                onClick={() => setOffset(pageOffset + pageSize)}
              >
                Next
              </button>
            </div>
          )}
        </div>
        {active && (
          <div className="panel endpoint-detail">
            <div className="heading-with-help">
              <h2>{active.title}</h2>
              <Help label="Endpoint access requirements">
                {active.scope
                  ? `Required key scope: ${active.scope}${active.scope.startsWith("route:") ? " (or route:*)" : ""}.${active.capability ? " The key also needs the model in its allowlist." : ""}`
                  : active.publicAuth
                    ? active.path.endsWith("backchannel-logout")
                      ? "Requires a signed logout token from the configured identity provider. No console cookie or CSRF token is used."
                      : "Public authentication endpoint. Follow the configured sign-in flow."
                    : active.category === "Control plane"
                      ? "Bootstrap admin session required; writes also need CSRF and same-origin."
                      : "No bearer key required."}
              </Help>
            </div>
            <code className="endpoint-route">
              {active.method} {active.path}
            </code>
            {active.feature && (
              <p className="endpoint-hint">
                Feature flag: <code>{active.feature}</code>
              </p>
            )}
            <div className="endpoint-code-head">
              <div className="heading-with-help">
                <strong>curl example</strong>
                {active.category === "Control plane" && !active.publicAuth && (
                  <Help label="Before running the curl example">
                    The example logs in with GATEWAY_ADMIN_TOKEN and uses jq.
                    Set this variable locally before running it.
                    {active.method === "POST" &&
                      active.path === "/api/v1/admin/keys" &&
                      " A new API key is shown only once in the creation response."}
                    {active.method === "PUT" &&
                      active.path === "/api/v1/admin/providers/{id}" &&
                      " Set PROVIDER_API_KEY locally; the provider credential is never returned."}
                  </Help>
                )}
                {active.category === "Inference" && (
                  <Help label="Before running the curl example">
                    Set GATEWAY_API_KEY locally. A route can exist even when no
                    configured model supports its capability.
                  </Help>
                )}
              </div>
              <button
                className="identity-button copy-icon-button"
                aria-label={copied ? "Copied" : "Copy"}
                title={copied ? "Copied" : "Copy"}
                onClick={() => void copy()}
              >
                {copied ? (
                  <Check size={14} aria-hidden="true" />
                ) : (
                  <Copy size={14} aria-hidden="true" />
                )}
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
