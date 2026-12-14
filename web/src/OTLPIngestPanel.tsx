import { useEffect, useState } from "react";
import { api, can, type Config } from "./api";
import { SettingSource } from "./SpanStorePanel";
import "./traceDrawer.css";
import "./traces.css";

// The OTLP ingest settings (otlp_ingest): where an application
// sends its spans, the runtime policy (the YAML otlp_ingest block,
// overridden here as a whole, applied from the next upload) and the
// instrumentation issues the ingest records, from the API's own table.

type IngestPolicy = {
  max_request_bytes: number;
  max_spans_per_request: number;
  max_traces_per_request: number;
  max_concurrent_uploads: number;
  keep: "genai" | "genai_and_ancestors";
};
type Issue = { code: string; attribute?: string; effect: string; fix: string };
type IngestSettings = {
  version: number;
  otlp_ingest: IngestPolicy;
  override: IngestPolicy | null;
  yaml: IngestPolicy;
  sources: Record<string, string>;
  endpoint: string;
  encodings: string[];
  subkinds: string[];
  issue_codes: Issue[];
  transcript_ingest: boolean;
};

type NumberField = {
  source: string;
  label: string;
  min: number;
  max: number;
  value: (d: IngestPolicy) => number;
  set: (d: IngestPolicy, v: number) => IngestPolicy;
};
const numberFields: NumberField[] = [
  {
    source: "max_request_bytes",
    label: "Largest upload (bytes)",
    min: 1024,
    max: 33554432,
    value: (d) => d.max_request_bytes,
    set: (d, v) => ({ ...d, max_request_bytes: v }),
  },
  {
    source: "max_spans_per_request",
    label: "Spans per upload",
    min: 1,
    max: 10000,
    value: (d) => d.max_spans_per_request,
    set: (d, v) => ({ ...d, max_spans_per_request: v }),
  },
  {
    source: "max_traces_per_request",
    label: "Traces per upload",
    min: 1,
    max: 1000,
    value: (d) => d.max_traces_per_request,
    set: (d, v) => ({ ...d, max_traces_per_request: v }),
  },
  {
    source: "max_concurrent_uploads",
    label: "Uploads at once (per replica)",
    min: 1,
    max: 256,
    value: (d) => d.max_concurrent_uploads,
    set: (d, v) => ({ ...d, max_concurrent_uploads: v }),
  },
];

export function OTLPIngestPanel({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [settings, setSettings] = useState<IngestSettings | null>(null);
  const [draft, setDraft] = useState<IngestPolicy | null>(null);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const [reload, setReload] = useState(0);
  const editable = can(config, "features:manage");
  useEffect(() => {
    const controller = new AbortController();
    api<IngestSettings>("/otlp-ingest/settings", { signal: controller.signal })
      .then((s) => {
        setSettings(s);
        setDraft(structuredClone(s.otlp_ingest));
      })
      .catch((e: Error) => {
        if (!controller.signal.aborted) setMessage(e.message);
      });
    return () => controller.abort();
  }, [reload]);
  if (!settings || !draft)
    return (
      <section className="panel span-store-panel" aria-label="OTLP ingest">
        <h3>OTLP ingest</h3>
        {message ? (
          <p className="error-banner" role="alert">
            {message}
          </p>
        ) : (
          <p className="drawer-intro">Loading…</p>
        )}
      </section>
    );
  const save = (revert: boolean) => {
    setBusy(true);
    setMessage("");
    api<void>(
      "/otlp-ingest/settings",
      {
        method: revert ? "DELETE" : "PUT",
        body: JSON.stringify(
          revert
            ? { version: settings.version }
            : { version: settings.version, otlp_ingest: draft },
        ),
      },
      csrf,
    )
      .then(() => {
        setMessage(
          revert
            ? "Reverted to the YAML otlp_ingest block."
            : "Saved; applies from the next upload.",
        );
        setReload((n) => n + 1);
      })
      .catch((e: Error) => setMessage(e.message))
      .finally(() => setBusy(false));
  };
  const origin = typeof window === "undefined" ? "" : window.location.origin;
  return (
    <details className="panel span-store-panel otlp-ingest-panel">
      <summary>
        <h3>OTLP ingest</h3>
        <span className="drawer-intro">
          Application spans at <code>{settings.endpoint}</code> · up to{" "}
          {draft.max_spans_per_request} spans per upload · keeps{" "}
          {settings.otlp_ingest.keep === "genai"
            ? "GenAI spans"
            : "GenAI spans and their connectors"}
        </span>
      </summary>
      <p className="drawer-intro">
        Export with any OpenTelemetry SDK:{" "}
        <code>
          OTEL_EXPORTER_OTLP_TRACES_ENDPOINT={origin}
          {settings.endpoint}
        </code>{" "}
        and <code>Authorization=Bearer &lt;key with traces:write&gt;</code>, as{" "}
        {settings.encodings.join(" or ")}.
        {settings.transcript_ingest &&
          " Agent transcript uploads add the header X-Gateway-Ingest: transcript."}
      </p>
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
              (
              {settings.override
                ? "console override"
                : "YAML otlp_ingest block"}
              ; applies from the next upload)
            </small>
          </legend>
          {numberFields.map((f) => (
            <label key={f.source}>
              <span className="span-setting-label">
                {f.label} <SettingSource source={settings.sources[f.source]} />
              </span>
              <input
                type="number"
                min={f.min}
                max={f.max}
                value={f.value(draft)}
                onChange={(e) => setDraft(f.set(draft, Number(e.target.value)))}
              />
            </label>
          ))}
          <label>
            <span className="span-setting-label">
              Keep <SettingSource source={settings.sources.keep} />
            </span>
            <select
              value={draft.keep}
              onChange={(e) =>
                setDraft({
                  ...draft,
                  keep: e.target.value as IngestPolicy["keep"],
                })
              }
            >
              <option value="genai_and_ancestors">
                GenAI spans and the spans that connect them
              </option>
              <option value="genai">GenAI spans only</option>
            </select>
          </label>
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
      <details className="otlp-issue-codes">
        <summary>
          Instrumentation issues the ingest records (
          {settings.issue_codes.length})
        </summary>
        <dl className="span-attributes">
          {settings.issue_codes.map((i) => (
            <div key={i.code}>
              <dt>
                <code>{i.code}</code>
                {i.attribute ? ` · ${i.attribute}` : ""}
              </dt>
              <dd>
                {i.effect}. Fix: {i.fix}.
              </dd>
            </div>
          ))}
        </dl>
      </details>
    </details>
  );
}
