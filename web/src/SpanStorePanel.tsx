import { useEffect, useState } from "react";
import { api, can, number, type Config } from "./api";
import "./traceDrawer.css";

// The span store's status and settings (span_store): what this
// replica's writer did, the stored partitions, and the runtime policy
// (the YAML spans block, overridden here as a whole, applied from the next
// request). The writer's engine (the database, or the analytics
// store) and capacity are read at startup and shown read-only.

type SpansPolicy = {
  sample_rate: number;
  keep_always: string[];
  retention_days: number;
  max_spans_per_request: number;
  max_spans_per_trace: number;
  max_attribute_bytes: number;
  caller_trace: "join" | "link";
  log_link_template: string;
  apm_link_template: string;
  retained_max_traces: number;
};
type SpansWriter = {
  engine?: "database" | "analytics_store";
  queue_size: number;
  batch_size: number;
  flush_interval: string;
  max_connections: number;
};
type SpanSettings = {
  version: number;
  spans: SpansPolicy;
  override: SpansPolicy | null;
  yaml: SpansPolicy;
  sources: Record<string, string>;
  writer: SpansWriter;
  writer_sources: Record<string, string>;
  retention_days_applied: number;
};
type SpanStatus = {
  engine?: "database" | "analytics_store";
  writer: {
    spans: Record<string, Record<string, number>>;
    queue_depth: number;
    queue_size: number;
    queued_requests: number;
    batches: { ok: number; failed: number };
    last_error?: string;
    last_write_at?: string;
    running: boolean;
  };
  storage: {
    partitions: { name: string; day: string; estimated_rows: number }[];
    estimated_spans: number;
    estimated_traces: number;
    retained_traces: number;
    write_lag_seconds?: number;
    unavailable?: string;
  };
  retention_days: number;
};

// Where a setting's value comes from, as the settings API names it.
const sourceLabels: Record<string, string> = {
  default: "default",
  yaml: "YAML",
  console: "console",
  env: "environment",
};

// SettingSource shows one setting's source beside its label, so a reader
// sees which values the console overrides and which the YAML sets.
export function SettingSource({ source }: { source?: string }) {
  if (!source) return null;
  return (
    <span
      className="span-setting-source"
      data-source={source}
      title={`Value from ${sourceLabels[source] ?? source}`}
    >
      {sourceLabels[source] ?? source}
    </span>
  );
}

const keepRules: [string, string][] = [
  ["error", "Errors (5xx, cut streams, failed provider attempts)"],
  ["fallback", "Fallbacks to another target"],
  ["guardrail_flagged", "Guardrail blocked, masked or would have"],
  ["evaluated", "Captured for live evaluation"],
];

const results = [
  "written",
  "sampled_out",
  "dropped_queue_full",
  "dropped_write_failed",
  "dropped_trace_limit",
];

export function SpanStorePanel({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [settings, setSettings] = useState<SpanSettings | null>(null);
  const [status, setStatus] = useState<SpanStatus | null>(null);
  const [draft, setDraft] = useState<SpansPolicy | null>(null);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const [reload, setReload] = useState(0);
  const editable = can(config, "features:manage");
  useEffect(() => {
    const controller = new AbortController();
    api<SpanSettings>("/span-store/settings", { signal: controller.signal })
      .then((s) => {
        setSettings(s);
        setDraft(structuredClone(s.spans));
      })
      .catch((e: Error) => {
        if (!controller.signal.aborted) setMessage(e.message);
      });
    api<SpanStatus>("/span-store", { signal: controller.signal })
      .then(setStatus)
      .catch(() => undefined);
    return () => controller.abort();
  }, [reload]);
  if (!settings || !draft)
    return (
      <section className="panel span-store-panel" aria-label="Span store">
        <h3>Span store</h3>
        {message ? (
          <p className="error-banner" role="alert">
            {message}
          </p>
        ) : (
          <p className="drawer-intro">Loading…</p>
        )}
      </section>
    );
  const spans = settings.spans;
  const writer = settings.writer;
  const save = (revert: boolean) => {
    setBusy(true);
    setMessage("");
    api<void>(
      "/span-store/settings",
      {
        method: revert ? "DELETE" : "PUT",
        body: JSON.stringify(
          revert
            ? { version: settings.version }
            : { version: settings.version, spans: draft },
        ),
      },
      csrf,
    )
      .then(() => {
        setMessage(
          revert
            ? "Reverted to the YAML spans block."
            : "Saved; applies from the next request.",
        );
        setReload((n) => n + 1);
      })
      .catch((e: Error) => setMessage(e.message))
      .finally(() => setBusy(false));
  };
  const set = <K extends keyof SpansPolicy>(key: K, value: SpansPolicy[K]) =>
    setDraft({ ...draft, [key]: value });
  const counts = status?.writer.spans ?? {};
  // Where spans are written and read: a startup setting.
  const analyticsEngine = writer.engine === "analytics_store";
  return (
    <details className="panel span-store-panel">
      <summary>
        <h3>Span store</h3>
        <span className="drawer-intro">
          {spans.sample_rate === 1
            ? "Every request"
            : `${Math.round(spans.sample_rate * 1000) / 10}% of traces`}{" "}
          · kept {settings.retention_days_applied} days (
          {sourceLabels[settings.sources.retention_days] ??
            settings.sources.retention_days}
          ) ·{" "}
          {!status
            ? "status unavailable"
            : status.storage.unavailable
              ? "storage unavailable: the analytics store could not be read"
              : `${number(status.storage.estimated_spans)} spans in ${status.storage.partitions.length} daily partitions${analyticsEngine ? " of the analytics store" : ""}`}
        </span>
      </summary>
      {status && (
        <div className="span-store-status">
          <p className="drawer-intro">
            This replica's writer: {status.writer.queue_depth} of{" "}
            {number(status.writer.queue_size)} requests queued ·{" "}
            {number(status.writer.batches.ok)} batches written
            {status.writer.batches.failed
              ? `, ${number(status.writer.batches.failed)} failed`
              : ""}
            {status.writer.last_error
              ? ` · last error ${status.writer.last_error}`
              : ""}
            {status.storage.retained_traces
              ? ` · ${number(status.storage.retained_traces)} annotated traces kept past retention`
              : ""}
          </p>
          <div
            className="span-store-counts"
            role="table"
            aria-label="Spans by kind and result"
          >
            <div role="row" className="span-store-count-head">
              <span role="columnheader">Kind</span>
              {results.map((r) => (
                <span role="columnheader" key={r}>
                  {r.replace(/_/g, " ")}
                </span>
              ))}
            </div>
            {Object.entries(counts).map(([kind, byResult]) => (
              <div role="row" key={kind}>
                <span role="cell">{kind.replace(/_/g, " ")}</span>
                {results.map((r) => (
                  <span role="cell" data-label={r.replace(/_/g, " ")} key={r}>
                    {number(byResult[r] ?? 0)}
                  </span>
                ))}
              </div>
            ))}
          </div>
        </div>
      )}
      <form
        className="span-store-form"
        onSubmit={(e) => {
          e.preventDefault();
          save(false);
        }}
      >
        <fieldset disabled={!editable || busy}>
          <legend>
            Runtime policy{" "}
            <small>
              ({settings.override ? "console override" : "YAML spans block"};
              applies from the next request)
            </small>
          </legend>
          <label>
            <span className="span-setting-label">
              Sample rate (0–1){" "}
              <SettingSource source={settings.sources.sample_rate} />
            </span>
            <input
              type="number"
              min={0}
              max={1}
              step={0.01}
              value={draft.sample_rate}
              onChange={(e) => set("sample_rate", Number(e.target.value))}
            />
          </label>
          <label>
            <span className="span-setting-label">
              Retention (days){" "}
              <SettingSource source={settings.sources.retention_days} />
            </span>
            <input
              type="number"
              min={1}
              max={3650}
              value={draft.retention_days}
              onChange={(e) => set("retention_days", Number(e.target.value))}
            />
          </label>
          <label>
            <span className="span-setting-label">
              Spans per request{" "}
              <SettingSource source={settings.sources.max_spans_per_request} />
            </span>
            <input
              type="number"
              min={1}
              max={1024}
              value={draft.max_spans_per_request}
              onChange={(e) =>
                set("max_spans_per_request", Number(e.target.value))
              }
            />
          </label>
          <label>
            <span className="span-setting-label">
              Spans per trace{" "}
              <SettingSource source={settings.sources.max_spans_per_trace} />
            </span>
            <input
              type="number"
              min={1}
              max={100000}
              value={draft.max_spans_per_trace}
              onChange={(e) =>
                set("max_spans_per_trace", Number(e.target.value))
              }
            />
          </label>
          <label>
            <span className="span-setting-label">
              Attribute bytes per span{" "}
              <SettingSource source={settings.sources.max_attribute_bytes} />
            </span>
            <input
              type="number"
              min={256}
              max={16384}
              value={draft.max_attribute_bytes}
              onChange={(e) =>
                set("max_attribute_bytes", Number(e.target.value))
              }
            />
          </label>
          <label>
            <span className="span-setting-label">
              Annotated traces kept past retention{" "}
              <SettingSource source={settings.sources.retained_max_traces} />
            </span>
            <input
              type="number"
              min={0}
              max={1000000}
              value={draft.retained_max_traces}
              onChange={(e) =>
                set("retained_max_traces", Number(e.target.value))
              }
            />
          </label>
          <label>
            <span className="span-setting-label">
              Caller trace ids{" "}
              <SettingSource source={settings.sources.caller_trace} />
            </span>
            <select
              value={draft.caller_trace}
              onChange={(e) =>
                set("caller_trace", e.target.value as "join" | "link")
              }
            >
              <option value="join">Join the caller's trace</option>
              <option value="link">Link it, keep a gateway trace id</option>
            </select>
          </label>
          <label className="span-store-wide">
            <span className="span-setting-label">
              Logs link template{" "}
              <SettingSource source={settings.sources.log_link_template} />
            </span>
            <input
              type="url"
              placeholder="https://logs.example.com/?q=trace_id:{trace_id}"
              value={draft.log_link_template}
              onChange={(e) => set("log_link_template", e.target.value)}
            />
          </label>
          <label className="span-store-wide">
            <span className="span-setting-label">
              APM link template{" "}
              <SettingSource source={settings.sources.apm_link_template} />
            </span>
            <input
              type="url"
              placeholder="https://apm.example.com/trace/{caller_trace_id}"
              value={draft.apm_link_template}
              onChange={(e) => set("apm_link_template", e.target.value)}
            />
          </label>
          <div
            className="span-store-wide span-store-keep"
            role="group"
            aria-label="Always keep"
          >
            <span>
              Always keep, even when sampled out{" "}
              <SettingSource source={settings.sources.keep_always} />
            </span>
            {keepRules.map(([rule, label]) => (
              <label key={rule} className="checkbox">
                <input
                  type="checkbox"
                  checked={draft.keep_always.includes(rule)}
                  onChange={(e) =>
                    set(
                      "keep_always",
                      e.target.checked
                        ? [...draft.keep_always, rule]
                        : draft.keep_always.filter((v) => v !== rule),
                    )
                  }
                />{" "}
                {label}
              </label>
            ))}
          </div>
          <div className="span-store-actions span-store-wide">
            <button type="submit">Save policy</button>
            {settings.override && (
              <button
                type="button"
                className="secondary"
                onClick={() => save(true)}
              >
                Revert to YAML
              </button>
            )}
          </div>
        </fieldset>
        {!editable && (
          <p className="drawer-intro">
            Changing the policy needs features:manage.
          </p>
        )}
      </form>
      {message && (
        <p className="drawer-intro" role="status">
          {message}
        </p>
      )}
      <p className="drawer-intro span-store-writer">
        Writer (startup, restart to change): spans stored in{" "}
        {analyticsEngine ? "the analytics store" : "the database"}{" "}
        <SettingSource source={settings.writer_sources.engine} /> · queue{" "}
        {number(writer.queue_size)} requests{" "}
        <SettingSource source={settings.writer_sources.queue_size} /> · batches
        of {number(writer.batch_size)} spans{" "}
        <SettingSource source={settings.writer_sources.batch_size} /> · every{" "}
        {writer.flush_interval}{" "}
        <SettingSource source={settings.writer_sources.flush_interval} />
        {analyticsEngine ? (
          "."
        ) : (
          <>
            {" "}
            · {writer.max_connections} connections{" "}
            <SettingSource source={settings.writer_sources.max_connections} />.
          </>
        )}
      </p>
    </details>
  );
}
