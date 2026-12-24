import { Check, Copy } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { api, can, number, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";
import examples from "./logDestinationExamples.json" with { type: "json" };
import "./LogDestinationsPanel.css";

// Log destinations: where request metadata goes (S3, GCS, Azure
// Blob, Langfuse, Datadog, HTTP) and how delivery is doing. Counters are
// this process's since start; credentials never reach the browser.

type Destination = {
  id: string;
  type: string;
  target: string;
  queued: number;
  sent: number;
  batches: number;
  dropped: number;
  failed_batches: number;
  last_flush_at?: string;
  last_object?: string;
  last_error?: string;
  last_error_at?: string;
  flush_seconds: number;
  max_batch: number;
};
const types: Record<string, string> = {
  s3: "Amazon S3",
  gcs: "Google Cloud Storage",
  azure_blob: "Azure Blob Storage",
  langfuse: "Langfuse",
  datadog: "Datadog Logs",
  http: "HTTP endpoint",
};
const errors: Record<string, string> = {
  credential_unavailable: "Gateway cloud credential unavailable",
  denied: "credential refused",
  rejected: "batch rejected",
  timeout: "timed out",
  unreachable: "unreachable",
  failed: "failed",
};
// The gateway could not obtain its own cloud credential (instance role,
// workload identity, CLI login). Transient: the batch is kept and retried, so
// it reads as a warning, not as a refusal by the destination.
const transient = "credential_unavailable";

export function LogDestinationsPanel({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [items, setItems] = useState<Destination[] | null>(null);
  const [handoffDrops, setHandoffDrops] = useState<number | null>(null);
  const [itemsAccess, setItemsAccess] = useState("");
  const [resultAccess, setResultAccess] = useState("");
  const [revision, setRevision] = useState(0);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [testing, setTesting] = useState("");
  const [result, setResult] = useState<Record<string, string>>({});
  const enabled =
    !!config.features.log_destinations && can(config, "logs:read");
  const access = `${config.admin_user_id}:${config.admin_role}:${config.permissions.join(",")}:${enabled}:${config.version}:${csrf}`;
  const latest = useRef(access);
  latest.current = access;
  const previousAccess = useRef(access);
  useEffect(() => {
    setItems(null);
    if (previousAccess.current !== access) {
      setResult({});
      previousAccess.current = access;
    }
    setError("");
    setTesting("");
    if (!enabled) {
      setLoading(false);
      return;
    }
    let active = true;
    setLoading(true);
    api<{ data: Destination[]; dropped_during_reconfiguration?: number }>(
      "/log-destinations",
    )
      .then(
        (d) =>
          active &&
          (setItems(d.data),
          setItemsAccess(access),
          setHandoffDrops(
            Number.isSafeInteger(d.dropped_during_reconfiguration) &&
              d.dropped_during_reconfiguration! >= 0
              ? d.dropped_during_reconfiguration!
              : null,
          ),
          setError("")),
      )
      .catch(
        () => active && setError("Unable to load current destination status"),
      )
      .finally(() => active && setLoading(false));
    return () => {
      active = false;
    };
  }, [enabled, access, revision]);
  if (!enabled) return null;
  const visibleItems = itemsAccess === access ? items : null;
  async function test(id: string) {
    const started = access;
    setTesting(id);
    try {
      const out = await api<{ ok: boolean; destination: Destination }>(
        `/log-destinations/${encodeURIComponent(id)}/test`,
        { method: "POST", body: "{}" },
        csrf,
      );
      if (latest.current !== started) return;
      setResultAccess(started);
      setResult((r) => ({
        ...r,
        [id]: `Delivered: ${out.destination.last_object ?? "ok"}`,
      }));
    } catch (e) {
      if (latest.current !== started) return;
      const body = (e as { body?: { error?: string } }).body;
      setResultAccess(started);
      setResult((r) => ({
        ...r,
        [id]: `Not delivered: ${errors[body?.error ?? ""] ?? "Delivery unavailable"}`,
      }));
    } finally {
      if (latest.current === started) {
        setTesting("");
        setRevision((n) => n + 1);
      }
    }
  }
  return (
    <InsightPanel
      title="Log destinations"
      description="Every request's metadata (never prompt or answer) is delivered in batches to these destinations, declared in the log_destinations block. Counters belong to the current worker generation."
      action="Reload"
      loading={loading}
      onRefresh={() => setRevision((n) => n + 1)}
    >
      {error && (
        <p role="alert" className="insight-error">
          Log destinations unavailable: {error}
        </p>
      )}
      {itemsAccess === access && handoffDrops !== null && (
        <p className="feature-help">
          Metadata dropped during configuration handoff: {number(handoffDrops)}{" "}
          (this process).
        </p>
      )}
      {visibleItems && !visibleItems.length && <LogDestinationStarter />}
      <div className="insight-list" aria-label="Log destination list">
        {visibleItems?.map((d) => (
          <div className="insight-row" key={d.id}>
            <div>
              <h3>
                {d.id} · {types[d.type] ?? d.type}
              </h3>
              <small>
                <code>{d.target}</code> · every {d.flush_seconds}s or{" "}
                {number(d.max_batch)} records
              </small>
              <small>
                {number(d.sent)} sent in {number(d.batches)} batches ·{" "}
                {number(d.queued)} queued · {number(d.dropped)} dropped
                {d.failed_batches
                  ? ` · ${number(d.failed_batches)} failed batches`
                  : ""}
              </small>
              {d.last_flush_at && (
                <small>
                  Last delivery {new Date(d.last_flush_at).toLocaleString()}
                  {d.last_object ? ` · ${d.last_object}` : ""}
                </small>
              )}
              {d.last_error === transient && (
                <div className="identity-warning" role="status">
                  Last failure: {errors[transient]} — retrying; records are kept
                  {d.last_error_at
                    ? ` (at ${new Date(d.last_error_at).toLocaleString()})`
                    : ""}
                </div>
              )}
              {d.last_error && d.last_error !== transient && (
                <small className="insight-error">
                  Last failure: {errors[d.last_error] ?? d.last_error}
                  {d.last_error_at
                    ? ` at ${new Date(d.last_error_at).toLocaleString()}`
                    : ""}
                </small>
              )}
              {resultAccess === access && result[d.id] && (
                <small role="status">{result[d.id]}</small>
              )}
            </div>
            {can(config, "alerts:manage") && (
              <span>
                <button
                  className="identity-button"
                  disabled={!!testing}
                  aria-label={`Send a test record to ${d.id}`}
                  onClick={() => void test(d.id)}
                >
                  {testing === d.id ? "Sending…" : "Send test"}
                </button>
              </span>
            )}
          </div>
        ))}
      </div>
    </InsightPanel>
  );
}

// With no destination, the next step: the YAML block for the place the
// records should go, ready to paste (checked against the boot validation
// by TestConsoleLogDestinationExamplesAreValid), and the variables that
// hold its credentials. Credentials stay in the environment, as the block
// is read at startup only.
function LogDestinationStarter() {
  const [type, setType] = useState(examples[0].type);
  const [copied, setCopied] = useState(false);
  const example = examples.find((e) => e.type === type) ?? examples[0];
  return (
    <div className="log-destination-starter">
      <p className="list-empty">No destination declared.</p>
      <label>
        Send request metadata to
        <select
          value={type}
          onChange={(e) => {
            setType(e.target.value);
            setCopied(false);
          }}
        >
          {examples.map((e) => (
            <option key={e.type} value={e.type}>
              {e.label}
            </option>
          ))}
        </select>
      </label>
      <p className="feature-help">
        Add this block at the top level of the gateway's YAML, replace the names
        in it with yours, set <code>features.log_destinations: true</code> (in
        the YAML or under Feature flags), then restart the gateway.{" "}
        {example.env.length > 0 && (
          <>
            Set {example.env.length === 1 ? "the variable" : "the variables"}{" "}
            {example.env.map((name, i) => (
              <span key={name}>
                {i > 0 && " and "}
                <code>{name}</code>
              </span>
            ))}{" "}
            where the gateway runs.{" "}
          </>
        )}
        {example.note}
      </p>
      <pre
        className="log-destination-example"
        tabIndex={0}
        aria-label={`${example.label} destination block`}
      >
        {example.yaml}
      </pre>
      <button
        type="button"
        className="identity-button copy-icon-button"
        aria-label={copied ? "Copied" : "Copy block"}
        title={copied ? "Copied" : "Copy block"}
        onClick={() =>
          void navigator.clipboard
            .writeText(example.yaml)
            .then(() => setCopied(true))
            .catch(() => setCopied(false))
        }
      >
        {copied ? (
          <Check size={14} aria-hidden="true" />
        ) : (
          <Copy size={14} aria-hidden="true" />
        )}
      </button>
    </div>
  );
}
