import { PageTitle } from "./PageTitle";
import { Help } from "./Help";
import { FormerTeamOptions } from "./formerTeams";
import { AboutPanel } from "./AboutPanel";
import { FilterPanel } from "./FilterPanel";
import { UsageTagFields } from "./UsageTagFields";
import "./usageTags.css";
import { useEffect, useState } from "react";
import { api, can, number, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";
import { teamScoped } from "./analyticsQuery";
import {
  durableUsageQuery,
  initialDurableFilters,
  type DurableFilters,
  type DurableUsageReport,
} from "./durableUsage";
import "./durability.css";

const date = (value: string) => new Date(value).toLocaleString();
export function DurabilityPage({ config }: { config: Config | null }) {
  const [draft, setDraft] = useState(() => initialDurableFilters(config));
  const [active, setActive] = useState(() => initialDurableFilters(config));
  const [anchor, setAnchor] = useState(() => new Date());
  const [offset, setOffset] = useState(0);
  const [revision, setRevision] = useState(0);
  const [report, setReport] = useState<DurableUsageReport | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const enabled =
    !!config?.features.durable_usage && can(config, "analytics:read");
  useEffect(() => {
    if (!enabled) {
      setReport(null);
      return;
    }
    const controller = new AbortController();
    let live = true;
    setLoading(true);
    setError("");
    setReport(null);
    try {
      const query = durableUsageQuery(active, anchor, offset);
      void api<DurableUsageReport>(`/durable-usage?${query}`, {
        signal: controller.signal,
      })
        .then((value) => {
          if (live) setReport(value);
        })
        .catch((cause: Error) => {
          if (live) setError(cause.message);
        })
        .finally(() => {
          if (live) setLoading(false);
        });
    } catch (cause) {
      setError((cause as Error).message);
      setLoading(false);
    }
    return () => {
      live = false;
      controller.abort();
    };
  }, [
    enabled,
    active,
    anchor,
    offset,
    revision,
    config?.version,
    config?.features.usage_tags,
  ]);
  function field(name: keyof DurableFilters, value: string) {
    setDraft((previous) => ({ ...previous, [name]: value }));
  }
  function apply() {
    const now = new Date();
    try {
      durableUsageQuery(draft, now);
      setActive({ ...draft });
      setAnchor(now);
      setOffset(0);
      setError("");
    } catch (cause) {
      setError((cause as Error).message);
    }
  }
  if (!config) return <p>Loading durability configuration…</p>;
  return (
    <div className="durability-page">
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">OBSERVABILITY / LOGS</div>
          <PageTitle title="Delivery receipts">
            Proof that every accepted inference request was recorded, from the
            moment it was accepted to its final outcome.
          </PageTitle>
        </div>
      </div>
      {!enabled ? (
        <section className="panel durability-notice">
          <h2>
            {config.features.durable_usage
              ? "Usage access required"
              : "Durable usage is disabled"}
          </h2>
          <p>
            {config.features.durable_usage
              ? "Your session does not have permission to read inference receipts."
              : "Enable the durable_usage operational feature to persist a receipt before dispatch. Existing receipts are retained when disabled."}
          </p>
        </section>
      ) : (
        <>
          <FilterPanel
            className="durability-filters"
            label="Receipt filters"
            active={
              (Object.keys(active) as (keyof typeof active)[]).filter(
                (key) =>
                  !["range", "from", "to"].includes(key) &&
                  active[key] !== initialDurableFilters(config)[key],
              ).length
            }
            summary="Exact filters on receipt metadata"
            onSubmit={apply}
          >
            <div className="durability-filter-grid">
              <label>
                Time range
                <select
                  aria-label="Receipt time range"
                  value={draft.range}
                  onChange={(event) => field("range", event.target.value)}
                >
                  {[
                    ["15m", "Last 15 minutes"],
                    ["1h", "Last hour"],
                    ["24h", "Last 24 hours"],
                    ["7d", "Last 7 days"],
                    ["30d", "Last 30 days"],
                    ["90d", "Last 90 days"],
                    ["custom", "Custom range"],
                  ].map(([value, label]) => (
                    <option key={value} value={value}>
                      {label}
                    </option>
                  ))}
                </select>
              </label>
              {draft.range === "custom" && (
                <>
                  <label>
                    From
                    <input
                      aria-label="Receipt from"
                      type="datetime-local"
                      value={draft.from}
                      onChange={(event) => field("from", event.target.value)}
                    />
                  </label>
                  <label>
                    To
                    <input
                      aria-label="Receipt to"
                      type="datetime-local"
                      value={draft.to}
                      onChange={(event) => field("to", event.target.value)}
                    />
                  </label>
                </>
              )}
              <label>
                State
                <select
                  aria-label="Receipt state"
                  value={draft.state}
                  onChange={(event) => field("state", event.target.value)}
                >
                  <option value="">All states</option>
                  <option value="pending">Pending</option>
                  <option value="completed">Completed observation</option>
                  <option value="indeterminate">Indeterminate</option>
                </select>
              </label>
              <label>
                Team
                {teamScoped(config) ? (
                  <select
                    aria-label="Receipt team"
                    value={draft.team}
                    onChange={(event) => field("team", event.target.value)}
                  >
                    {config.viewer_team_ids.map((id) => (
                      <option key={id} value={id}>
                        {id}
                      </option>
                    ))}
                    <FormerTeamOptions config={config} />
                  </select>
                ) : (
                  <input
                    aria-label="Receipt team"
                    value={draft.team}
                    onChange={(event) => field("team", event.target.value)}
                    placeholder="Exact team ID"
                    maxLength={256}
                  />
                )}
              </label>
              {(
                [
                  ["request_id", "Request ID", "Exact X-Request-Id"],
                  [
                    "internal_event_id",
                    "Receipt ID",
                    "32-character internal event ID",
                  ],
                  ["key_id", "Key ID", "Exact key ID"],
                  ["principal", "Principal", "Exact principal"],
                  ["model", "Model", "Exact public alias"],
                  ["provider", "Provider", "Known after final observation"],
                  ["operation", "Operation", "Exact operation, e.g. chat"],
                ] as const
              ).map(([key, label, placeholder]) => (
                <label key={key}>
                  {label}
                  <input
                    aria-label={`Receipt ${label.toLowerCase()}`}
                    value={draft[key]}
                    onChange={(event) => field(key, event.target.value)}
                    placeholder={placeholder}
                    maxLength={
                      key === "internal_event_id"
                        ? 32
                        : key === "request_id"
                          ? 128
                          : 256
                    }
                    autoComplete="off"
                  />
                </label>
              ))}
              <UsageTagFields
                enabled={!!config.features.usage_tags}
                tags={draft.tags}
                onTags={(value) => field("tags", value)}
              />
            </div>
            <div className="durability-filter-actions">
              <p>
                Exact filters run on authorized receipt metadata before
                pagination.
              </p>
              <button
                className="identity-button"
                type="button"
                onClick={() => {
                  const reset = initialDurableFilters(config);
                  setDraft(reset);
                  setActive(reset);
                  setOffset(0);
                  setAnchor(new Date());
                }}
              >
                Reset filters
              </button>
              <button className="primary" type="submit" disabled={loading}>
                Apply receipt filters
              </button>
            </div>
          </FilterPanel>
          {error && (
            <p role="alert" className="insight-error">
              Receipt query unavailable: {error}
            </p>
          )}
          {report && (
            <section
              className="panel durability-results"
              data-records
              aria-label="Inference receipts"
            >
              <header>
                <h2>Inference receipts</h2>
                <span>{report.items.length} on this page</span>
              </header>
              {!report.items.length ? (
                <p className="list-empty">
                  No receipts match this selection. Missing receipts are not
                  evidence of zero traffic.
                </p>
              ) : (
                <div
                  className="durability-table-scroll"
                  tabIndex={0}
                  role="region"
                  aria-label="Receipt metadata table"
                >
                  <table>
                    <thead>
                      <tr>
                        <th>Accepted / identity</th>
                        <th>State / observation</th>
                        <th>Route / ownership</th>
                        <th>Correlation</th>
                      </tr>
                    </thead>
                    <tbody>
                      {report.items.map((item) => (
                        <tr key={item.internal_event_id}>
                          <td>
                            <strong>{date(item.accepted_at)}</strong>
                            <code>{item.internal_event_id}</code>
                            <small>Principal: {item.principal || "—"}</small>
                            <small>Key: {item.key_id}</small>
                          </td>
                          <td>
                            <span
                              className={`durability-state durability-state-${item.state}`}
                            >
                              {item.state}
                            </span>
                            <small>{item.reason.replaceAll("_", " ")}</small>
                            <small>
                              HTTP {item.status ?? "unobserved"} ·{" "}
                              {item.duration_ms === null
                                ? "duration unobserved"
                                : `${number(item.duration_ms)} ms`}
                            </small>
                            <small>
                              {item.finalized_at
                                ? `Finalized ${date(item.finalized_at)}`
                                : `Lease until ${date(item.lease_until)}`}
                            </small>
                            {item.quota_reservation_id && (
                              <small>
                                Budget charge:{" "}
                                {(item.charge_resolution ?? "open").replaceAll(
                                  "_",
                                  " ",
                                )}
                              </small>
                            )}
                          </td>
                          <td>
                            <strong>{item.model}</strong>
                            <small>
                              {item.operation} ·{" "}
                              {item.provider || "provider unobserved"}
                            </small>
                            <small>Team: {item.team || "unassigned"}</small>
                            <small>
                              Reported tokens:{" "}
                              {item.input_tokens === null
                                ? "?"
                                : number(item.input_tokens)}{" "}
                              input /{" "}
                              {item.output_tokens === null
                                ? "?"
                                : number(item.output_tokens)}{" "}
                              output
                            </small>
                          </td>
                          <td>
                            {item.tags && (
                              <small>Tags: {JSON.stringify(item.tags)}</small>
                            )}
                            <small>Request ID</small>
                            <code>{item.request_id}</code>
                            <small>Trace ID</small>
                            <code>{item.trace_id}</code>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
              <footer>
                <span>
                  Page {Math.floor(offset / 50) + 1} · 50 rows maximum
                </span>
                <div>
                  <button
                    className="identity-button"
                    disabled={!offset || loading}
                    onClick={() => setOffset(Math.max(0, offset - 50))}
                  >
                    Previous receipts
                  </button>
                  <button
                    className="identity-button"
                    disabled={!report.has_more || loading}
                    onClick={() => setOffset(report.next_offset)}
                  >
                    Next receipts
                  </button>
                </div>
              </footer>
            </section>
          )}
          <details className="feature-group">
            <summary>Durable receipt coverage</summary>
            <InsightPanel
              title="Durable receipt coverage"
              description="Pending confirms acceptance; completed confirms a persisted observation, not a successful generation or invoice. Indeterminate means the outcome or delivery could not be established. Recovery never resends inference requests."
              action="Refresh receipts"
              loading={loading}
              onRefresh={() => {
                setAnchor(new Date());
                setRevision((n) => n + 1);
              }}
            >
              {report && (
                <>
                  <p className="insight-meta">
                    {date(report.from)} – {date(report.to)} · all counts cover
                    the filtered interval, not only this page.
                  </p>
                  <dl className="durability-counts">
                    {(
                      [
                        ["Accepted receipts", report.coverage.events],
                        ["Pending", report.coverage.pending],
                        ["Completed observations", report.coverage.completed],
                        ["Indeterminate", report.coverage.indeterminate],
                      ] as const
                    ).map(([label, value]) => (
                      <div key={label}>
                        <dt>{label}</dt>
                        <dd>{number(value)}</dd>
                      </div>
                    ))}
                  </dl>
                  <p className="insight-meta">
                    An expired five-minute lease is uncertainty, not proof that
                    a request stopped. A late final observation may resolve it.
                    No payload is stored in this view.
                  </p>
                </>
              )}
            </InsightPanel>
          </details>
          {report?.single_charge && (
            <details className="feature-group">
              <summary>Single charge</summary>
              <section
                className="panel durability-charges"
                aria-label="Single charge"
              >
                <header>
                  <h2 aria-label="Single charge">
                    Single charge
                    <Help>
                      The budget settlement commits with the receipt. A receipt
                      whose reservation stayed open is resumed by the recovery
                      worker: from its recorded measurement, or held at its
                      reserved amount until a reconciliation.
                    </Help>
                  </h2>
                  <span>
                    Recovery: {number(report.charge_accounting.recovery_batch)}{" "}
                    receipts per pass, after{" "}
                    {number(report.charge_accounting.recovery_grace_seconds)} s
                  </span>
                </header>

                <dl className="durability-counts">
                  {(
                    [
                      ["Linked to a reservation", report.single_charge.linked],
                      [
                        "Awaiting recovery",
                        report.single_charge.awaiting_recovery,
                      ],
                      [
                        "Recovered from measurement",
                        report.single_charge.recovered,
                      ],
                      ["Held as unknown", report.single_charge.held],
                    ] as const
                  ).map(([label, value]) => (
                    <div key={label}>
                      <dt>{label}</dt>
                      <dd>{number(value)}</dd>
                    </div>
                  ))}
                </dl>
              </section>
            </details>
          )}
          {report?.background_responses && (
            <details className="feature-group">
              <summary>Background responses</summary>
              <section
                className="panel durability-charges"
                aria-label="Background responses"
              >
                <header>
                  <h2 aria-label="Background responses">
                    Background responses
                    <Help>
                      A background response keeps its budget reservation until
                      the provider shows it ended: then it settles at the exact
                      usage, once, on whichever replica sees it first. One never
                      seen ending is held at its reserved amount until a
                      reconciliation. Counts cover the whole installation.
                    </Help>
                  </h2>
                  <span>
                    Polled every{" "}
                    {number(report.charge_accounting.background_poll_seconds)}{" "}
                    s, tracked for{" "}
                    {number(
                      report.charge_accounting.background_max_age_seconds,
                    )}{" "}
                    s
                  </span>
                </header>

                <dl className="durability-counts">
                  {(
                    [
                      ["Open", report.background_responses.pending],
                      ["Settled", report.background_responses.settled],
                      ["Released", report.background_responses.released],
                      ["Held as unknown", report.background_responses.unknown],
                      ["Expired, held", report.background_responses.expired],
                    ] as const
                  ).map(([label, value]) => (
                    <div key={label}>
                      <dt>{label}</dt>
                      <dd>{number(value)}</dd>
                    </div>
                  ))}
                </dl>
              </section>
            </details>
          )}
        </>
      )}
      <details className="feature-group">
        <summary>What delivery receipts are for</summary>
        <AboutPanel
          id="delivery-receipts"
          title="What delivery receipts are for"
        >
          <p>
            Before a request leaves for a provider, the gateway writes a
            receipt. When the response ends, it records the outcome on that
            receipt. A crash in between leaves the receipt behind instead of
            losing the request silently.
          </p>
          <ul>
            <li>
              <b>Reconcile usage and billing:</b> every accepted request has
              exactly one receipt.
            </li>
            <li>
              <b>Pending</b> means accepted, outcome not recorded yet.{" "}
              <b>Completed</b> means the outcome was recorded, which is not the
              same as a successful generation. <b>Indeterminate</b> means the
              gateway cannot prove what happened.
            </li>
            <li>The gateway never resends a request to resolve a receipt.</li>
          </ul>
        </AboutPanel>
      </details>
    </div>
  );
}
