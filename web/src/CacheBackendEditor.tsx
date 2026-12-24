import { Help } from "./Help";
import { configParameterCatalog } from "./parameterCatalog.ts";
import { matchingParameterCatalog } from "./parameterCatalog.ts";
import {
  cacheDurationPolicy,
  cacheIntegerPolicy,
  cacheEnumPolicy,
  validCacheInteger,
  validCacheDuration,
} from "./cachePolicy.ts";
import { useEffect, useRef, useState } from "react";
import { Database, RotateCcw, Save } from "lucide-react";
import { api, can, type Config, type CacheSettings } from "./api";
import {
  cacheBackendPayload,
  cachePolicySpecs,
  readCacheSettings,
  type Draft,
} from "./cacheBackend.ts";

type BackendView = {
  backend: "memory" | "redis" | "memcached";
  namespace?: string;
  addresses?: string[];
  timeout: string;
  max_entries: number;
  max_bytes: number;
  max_response_bytes: number;
  max_concurrency: number;
  allow_insecure: boolean;
  tls_enabled: boolean;
  tls_server_name?: string;
  tls_ca_configured: boolean;
  tls_ca_pem?: string;
  client_certificate_configured: boolean;
  endpoint?: string;
  url_configured: boolean;
};
type CacheBackendState = {
  version: number;
  source: "yaml" | "console";
  effective: BackendView;
  base: BackendView;
  process: {
    state: string;
    backend: string;
    source: string;
    last_error?: string;
    applied_at?: string;
  };
  note: string;
  settings?: CacheSettings;
};

// The editor draft starts from the cache_backend block as the API reports it.
function draftFrom(cache_backend: BackendView): Draft {
  return {
    backend: cache_backend.backend,
    namespace: cache_backend.namespace || "",
    addresses: (cache_backend.addresses || []).join(", "),
    timeout: cache_backend.timeout,
    max_entries: cache_backend.max_entries,
    max_bytes: cache_backend.max_bytes,
    max_response_bytes: cache_backend.max_response_bytes,
    max_concurrency: cache_backend.max_concurrency,
    allow_insecure: cache_backend.allow_insecure,
    tls_enabled: cache_backend.tls_enabled,
    tls_server_name: cache_backend.tls_server_name || "",
    tls_ca_pem: cache_backend.tls_ca_pem || "",
    url: "",
    rotate_content_key: false,
  };
}

export function CacheBackendEditor({
  config,
  csrf,
}: {
  config: Config | null;
  csrf: string;
}) {
  const enabled =
    !!config?.features.cache_backend_management &&
    can(config, "infrastructure:manage");
  const safeEnabled =
    config?.features.ui === true &&
    config.features.boot_settings_view === true &&
    ["admin", "viewer"].includes(config.admin_role) &&
    can(config, "features:read") &&
    can(config, "config:read");
  const catalog = configParameterCatalog(config);
  const catalogValid = matchingParameterCatalog(catalog);
  const access = `${config?.admin_user_id}:${config?.admin_role}:${[...(config?.permissions || [])].sort().join(",")}:${enabled}:${catalogValid}`;
  const latestAccess = useRef(access);
  latestAccess.current = access;
  const [loaded, setLoaded] = useState<{
    access: string;
    value: CacheBackendState;
  } | null>(null);
  const [storedDraft, setDraft] = useState<Draft | null>(null);
  const state =
    enabled && catalogValid && loaded?.access === access ? loaded.value : null;
  const draft = state ? storedDraft : null;
  const setState = (value: CacheBackendState | null) =>
    setLoaded(value ? { access, value } : null);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const request = useRef(0);
  const denied = useRef(false);
  const [managementDenied, setManagementDenied] = useState(false);
  function clearDenied() {
    request.current++;
    denied.current = true;
    setManagementDenied(true);
    setState(null);
    setDraft(null);
    setBusy(false);
    setMessage(
      "Cache management access unavailable. Reload after access is restored.",
    );
  }
  const isDenied = (e: unknown) =>
    [401, 403].includes((e as { status?: number })?.status || 0);
  async function load(reauthorize = false) {
    if (!enabled || !catalogValid || (denied.current && !reauthorize)) return;
    const id = ++request.current;
    try {
      const next = await api<CacheBackendState>("/cache-backend");
      if (id !== request.current || latestAccess.current !== access) return;
      denied.current = false;
      setManagementDenied(false);
      setState(next);
      setDraft(draftFrom(next.effective));
      setMessage("");
    } catch (e) {
      if (id !== request.current || latestAccess.current !== access) return;
      if (isDenied(e)) {
        clearDenied();
        return;
      }
      setState(null);
      setDraft(null);
      setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    if (enabled && catalogValid) void load();
    else {
      request.current++;
      setState(null);
      setDraft(null);
      setBusy(false);
    }
    return () => {
      request.current++;
    };
  }, [enabled, config?.version, access, catalogValid]);
  if (!enabled && !safeEnabled) return null;
  async function save(revert = false) {
    if (!enabled || !catalogValid || denied.current || !state || !draft || busy)
      return;
    if (
      !revert &&
      (
        [
          ["cache_backend.max_entries", draft.max_entries],
          ["cache_backend.max_bytes", draft.max_bytes],
          ["cache_backend.max_response_bytes", draft.max_response_bytes],
          ...(draft.backend === "memory"
            ? []
            : [["cache_backend.max_concurrency", draft.max_concurrency]]),
        ] as [string, number][]
      ).some(([key, value]) => !validCacheInteger(key, value, true))
    ) {
      setMessage("Cache limit is outside its accepted range");
      return;
    }
    if (
      !revert &&
      draft.backend !== "memory" &&
      !validCacheDuration("cache_backend.timeout", draft.timeout, true)
    ) {
      setMessage("Cache timeout is outside its accepted range");
      return;
    }
    const id = ++request.current;
    setBusy(true);
    setMessage("");
    try {
      const next = await api<CacheBackendState>(
        "/cache-backend",
        {
          method: revert ? "DELETE" : "PUT",
          body: JSON.stringify(
            revert
              ? { version: state.version }
              : cacheBackendPayload(draft, state.version),
          ),
        },
        csrf,
      );
      if (id !== request.current || latestAccess.current !== access) return;
      setState(next);
      setDraft(draftFrom(next.effective));
      setMessage(
        revert
          ? "Desired policy restored from YAML. Inspect the installed manager status; replicas follow on their next sync."
          : `Desired policy saved: ${next.effective.backend}. Inspect the installed manager status; replicas follow on their next sync.`,
      );
    } catch (e) {
      if (id !== request.current || latestAccess.current !== access) return;
      if (isDenied(e)) {
        clearDenied();
        return;
      }
      setMessage((e as Error).message);
    } finally {
      if (id === request.current) setBusy(false);
    }
  }
  const set = <K extends keyof Draft>(key: K, value: Draft[K]) =>
    setDraft((d) => (d ? { ...d, [key]: value } : d));
  const remote = draft && draft.backend !== "memory";
  const needsURL =
    draft?.backend === "redis" &&
    !draft.url.trim() &&
    !(
      state?.source === "console" &&
      state.effective.backend === "redis" &&
      state.effective.url_configured
    );
  const safe = safeEnabled
    ? readCacheSettings(
        state?.settings ?? config?.infrastructure?.cache_settings,
        catalog,
      )
    : null;
  return (
    <section
      className="panel settings-panel cache-backend-editor"
      aria-label="Response cache backend"
    >
      <div className="panel-head">
        <div className="panel-title">
          <span className="panel-icon">
            <Database size={18} />
          </span>
          <h3 aria-label="Response cache backend">
            Response cache backend
            <Help>
              Standalone default is per-process memory. Point to your own or a
              managed Redis/Valkey or Memcached and the gateway checks
              connectivity, read, write and CAS before saving; a failing check
              saves nothing. Credentials are encrypted and never shown again.
            </Help>
          </h3>
        </div>
        {enabled && (
          <span className="badge">
            {state?.source === "console" ? "Console override" : "YAML base"}
          </span>
        )}
      </div>

      {safeEnabled && (
        <div className="settings-list" aria-label="Safe response cache policy">
          {!safe ? (
            <p className="feature-help">Cache policy metadata unavailable.</p>
          ) : (
            <>
              <p className="feature-help">
                Desired policy and this process can differ during
                synchronization. Construction is not service health or a
                guarantee that an alias/client uses caching. Memory is the
                default; remote adapters are optional.
              </p>
              <div className="identity-grid">
                {(["configured", "process"] as const).map((layer) => (
                  <div
                    key={layer}
                    aria-label={
                      layer === "configured"
                        ? "Configured cache policy"
                        : "Installed cache policy"
                    }
                  >
                    <h4>
                      {layer === "configured"
                        ? "Configured policy"
                        : "Installed manager policy"}{" "}
                      · {safe[layer].backend || "Unavailable"}
                    </h4>
                    {layer === "process" && (
                      <p className="feature-help">
                        {safe.process.enabled
                          ? "Flag eligible"
                          : "Disabled by flags or unavailable"}{" "}
                        · {safe.process.state}
                      </p>
                    )}
                    <ul>
                      {safe[layer].settings.map((row, index) => (
                        <li key={row.key}>
                          <strong>{cachePolicySpecs[index].label}</strong>:{" "}
                          {layer === "process" &&
                          !row.applicable &&
                          safe.process.backend === "memory"
                            ? "Not used for memory"
                            : (row.value ?? "Unavailable")}
                          <small className="muted">
                            {" "}
                            · default {row.default} ·{" "}
                            {row.source || "Unavailable"} ·{" "}
                            {row.restart_required
                              ? "YAML rollout"
                              : "Console runtime"}
                            {!row.applicable && layer === "configured"
                              ? " · Not used for this backend"
                              : ""}
                          </small>
                        </li>
                      ))}
                    </ul>
                  </div>
                ))}
              </div>
              <p className="feature-help">
                Entry ceilings are policy, not current occupancy or exact shared
                slot capacity. YAML/default changes require a rollout; the
                existing console override applies at runtime. Reverting an
                override is itself a runtime operation.
              </p>
            </>
          )}
        </div>
      )}
      {state && (
        <p className="feature-help" role="status">
          This replica: {state.process.backend} · {state.process.state}
          {state.process.last_error ? ` · ${state.process.last_error}` : ""}
        </p>
      )}
      {message && <div className="identity-message">{message}</div>}
      {enabled && managementDenied && (
        <button className="identity-button" onClick={() => void load(true)}>
          Reload connection access
        </button>
      )}
      {enabled && !managementDenied && draft && state && (
        <>
          <div className="identity-grid">
            <label>
              Backend
              <select
                aria-label="Backend"
                value={draft.backend}
                onChange={(e) =>
                  set("backend", e.target.value as Draft["backend"])
                }
              >
                {cacheEnumPolicy("cache_backend.backend").values.map(
                  (value) => (
                    <option key={value} value={value}>
                      {
                        (
                          {
                            memory: "Memory (per process)",
                            redis: "Redis / Valkey",
                            memcached: "Memcached",
                          } as Record<string, string>
                        )[value]
                      }
                    </option>
                  ),
                )}
              </select>
            </label>
            <label>
              Max entries (0 uses{" "}
              {cacheIntegerPolicy("cache_backend.max_entries").default})
              <input
                type="number"
                min={0}
                max={Number(
                  cacheIntegerPolicy("cache_backend.max_entries").maximum,
                )}
                step={1}
                value={draft.max_entries}
                onChange={(e) => set("max_entries", Number(e.target.value))}
              />
            </label>
            <label>
              Max bytes (0 uses{" "}
              {cacheIntegerPolicy("cache_backend.max_bytes").default})
              <input
                type="number"
                min={0}
                max={Number(
                  cacheIntegerPolicy("cache_backend.max_bytes").maximum,
                )}
                step={1}
                value={draft.max_bytes}
                onChange={(e) => set("max_bytes", Number(e.target.value))}
              />
            </label>
            <label>
              Max response bytes (0 uses{" "}
              {cacheIntegerPolicy("cache_backend.max_response_bytes").default})
              <input
                type="number"
                min={0}
                max={Number(
                  cacheIntegerPolicy("cache_backend.max_response_bytes")
                    .maximum,
                )}
                step={1}
                value={draft.max_response_bytes}
                onChange={(e) =>
                  set("max_response_bytes", Number(e.target.value))
                }
              />
            </label>
            {remote && (
              <label>
                Namespace
                <input
                  value={draft.namespace}
                  maxLength={48}
                  placeholder="gateway_production"
                  onChange={(e) => set("namespace", e.target.value)}
                />
              </label>
            )}
            {draft.backend === "redis" && (
              <label className="identity-wide">
                Connection URL
                <input
                  type="password"
                  autoComplete="off"
                  value={draft.url}
                  placeholder={
                    state.effective.endpoint
                      ? `Keep ${state.effective.endpoint} (type to replace)`
                      : "rediss://user:password@host:6380/0"
                  }
                  onChange={(e) => set("url", e.target.value)}
                />
              </label>
            )}
            {draft.backend === "memcached" && (
              <label className="identity-wide">
                Addresses (host:port, comma separated)
                <input
                  value={draft.addresses}
                  placeholder="cache-1:11211, cache-2:11211"
                  onChange={(e) => set("addresses", e.target.value)}
                />
              </label>
            )}
            {remote && (
              <>
                <label>
                  Operation timeout
                  <input
                    value={draft.timeout}
                    placeholder={
                      cacheDurationPolicy("cache_backend.timeout").default!
                    }
                    onChange={(e) => set("timeout", e.target.value)}
                  />
                </label>
                <label>
                  Max concurrency
                  <input
                    type="number"
                    min={0}
                    max={Number(
                      cacheIntegerPolicy("cache_backend.max_concurrency")
                        .maximum,
                    )}
                    value={draft.max_concurrency}
                    onChange={(e) =>
                      set("max_concurrency", Number(e.target.value))
                    }
                  />
                </label>
                <label>
                  TLS server name
                  <input
                    value={draft.tls_server_name}
                    placeholder="Optional"
                    onChange={(e) => set("tls_server_name", e.target.value)}
                  />
                </label>
                <label className="identity-check-inline">
                  <input
                    type="checkbox"
                    checked={draft.tls_enabled}
                    onChange={(e) => set("tls_enabled", e.target.checked)}
                  />
                  TLS
                </label>
                <label className="identity-check-inline">
                  <input
                    type="checkbox"
                    checked={draft.allow_insecure}
                    onChange={(e) => set("allow_insecure", e.target.checked)}
                  />
                  Allow plaintext (trusted private network only)
                </label>
                <label className="identity-check-inline">
                  <input
                    type="checkbox"
                    checked={draft.rotate_content_key}
                    onChange={(e) =>
                      set("rotate_content_key", e.target.checked)
                    }
                  />
                  Rotate content key (empties the cache)
                </label>
                <label className="identity-wide">
                  CA bundle (PEM, optional)
                  <textarea
                    rows={3}
                    value={draft.tls_ca_pem}
                    placeholder="-----BEGIN CERTIFICATE-----"
                    onChange={(e) => set("tls_ca_pem", e.target.value)}
                  />
                </label>
              </>
            )}
          </div>
          <div className="identity-form-foot">
            <span>
              {state.note} Database, outbound network and client TLS
              certificates stay in YAML/Secrets with a rollout.
            </span>
            <span className="cache-backend-actions">
              {state.source === "console" && (
                <button
                  className="identity-button"
                  disabled={busy}
                  onClick={() => void save(true)}
                >
                  <RotateCcw size={14} /> Revert to YAML
                </button>
              )}
              <button
                className="identity-button primary"
                disabled={busy || needsURL}
                onClick={() => void save()}
              >
                <Save size={14} /> Test and save
              </button>
            </span>
          </div>
        </>
      )}
    </section>
  );
}
