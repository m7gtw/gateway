import { Help, More } from "./Help";
import { setOriginQuery, spendRows } from "./requestOrigin";
import { analyticsOrigins } from "./analyticsQuery";
import { mediaUnitLabel } from "./catalogPricing";
import { appendUsageTagQuery, parseUsageTagFilter } from "./usageTags";
import { useEffect, useState } from "react";
import { api, type Report } from "./api";
import { ValuationInsights } from "./ValuationInsights";
import { formatUSD } from "./format";
import { Identifier } from "./Identifier";
import {
  CostPerRequest,
  CustomerSpend,
  PricingCoverage,
  type ValuationPerRequest,
  type ValuationTopRequest,
} from "./CostPerRequest";
import { displayLine, type FXDisplay } from "./DisplayCurrencyPanel";
import "./controlLifecycle.css";
import {
  BudgetChargeConsistency,
  budgetChargeLabel,
  type BudgetCharge,
  type BudgetChargeSummary,
} from "./BudgetChargeConsistency";

type Rate = {
  provider_id: string;
  model_id: string;
  source: string;
  source_url: string;
  input_per_million: string;
  output_per_million: string;
  unit?: string;
  unit_price?: string;
  // GPT Image token prices.
  image_input_per_million?: string;
  image_output_per_million?: string;
  // Per-token media prices of a text rate.
  audio_input_per_million?: string;
  audio_output_per_million?: string;
  video_input_per_million?: string;
  // The manual price book supplied the rate (it wins over the catalogs);
  // override: it replaced an available automatic price.
  manual_fallback: boolean;
  override?: boolean;
  service_tier?: string;
};
// textRateMedia lists the per-token media prices a text rate carries:
// the media tokens a Gemini answer reports apart from text.
function textRateMedia(rate: Rate): string {
  const parts = (
    [
      ["audio input", rate.audio_input_per_million],
      ["image input", rate.image_input_per_million],
      ["video input", rate.video_input_per_million],
      ["image output", rate.image_output_per_million],
      ["audio output", rate.audio_output_per_million],
    ] as const
  )
    .filter(([, price]) => price)
    .map(([name, price]) => `${price} ${name}`);
  return parts.length ? ` · ${parts.join(" / ")} per 1M media tokens` : "";
}
type Coverage = {
  events: number;
  known: number;
  estimated?: number;
  estimated_amount_usd?: string | null;
  estimated_share?: string | null;
  partial: number;
  unknown: number;
  unvalued: number;
};
type ValuationGroup = {
  name: string;
  coverage: Coverage;
  known_amount_usd: string | null;
};
export type ValuationReport = {
  // Fx_display: the known amount converted for display only.
  display_currency?: FXDisplay;
  known_amount_display?: string;
  timeline?: {
    time: string;
    coverage: Coverage;
    known_amount_usd: string | null;
  }[];
  tag_dimension?: string;
  by_tag?: ValuationGroup[];
  by_model?: ValuationGroup[];
  by_team?: ValuationGroup[];
  by_provider?: ValuationGroup[];
  // Spend by how requests entered (evaluation_tracing):
  // evaluation, experiment and playground beside the application's.
  by_origin?: ValuationGroup[];
  // The helper spend by sub-kind.
  by_helper_kind?: ValuationGroup[];
  bucket_seconds?: number;
  dimension_limit?: number;
  truncated_dimensions?: string[];
  coverage: Coverage;
  known_amount_usd: string | null;
  items: {
    event_id: string;
    request_id: string;
    model: string;
    team: string;
    state: string;
    reason: string;
    basis?: string[];
    amount_usd: string | null;
    rate?: Rate;
    revaluation?: { revalued_at: string; revalued_by: string; source: string };
    // The service tier the provider reported.
    service_tier?: string;
    // One line per provider send of a retried or fallen-back request
    // (attempt_charge_lines).
    charge_lines?: ChargeLine[];
    // The budget side of the request (budget_charge_reports).
    budget_charge?: BudgetCharge;
  }[];
  budget_charge?: BudgetChargeSummary;
  // The cost of one request and the costliest requests
  // (cost_request_insights).
  per_request?: ValuationPerRequest;
  per_request_unavailable?: boolean;
  most_expensive?: ValuationTopRequest[];
  has_more: boolean;
  next_offset: number;
};

type ChargeLine = {
  attempt: number;
  provider: string;
  model: string;
  outcome: string;
  status?: number;
  final: boolean;
  state: string;
  reason: string;
  basis?: string[];
  amount_usd: string | null;
};

function amountLabel(value: string | null) {
  return value === null
    ? "Unknown"
    : value.includes(".")
      ? value.replace(/0+$/, "").replace(/\.$/, "")
      : value;
}

// Currency values remain decimal strings. Unknown values are never coerced to
// zero, and complete coverage refers only to events that reached storage.
export function UsageValuationPanel({
  report,
  principal,
  model,
  team,
  organization = "",
  provider = "",
  keyID = "",
  operation = "",
  tags = "",
  tagDimension = "",
  origin = "",
  traces = false,
  customers = false,
  pricingCoverage = false,
  revalue = false,
  csrf = "",
}: {
  report: Report | null;
  principal: string;
  model: string;
  team: string;
  // An organization administrator's own organization, valued whole when no
  // team is chosen. The breakdowns read through the usage query take
  // no organization: without a team they already cover the reader's scope.
  organization?: string;
  provider?: string;
  keyID?: string;
  operation?: string;
  tags?: string;
  tagDimension?: string;
  origin?: string;
  // traces links the most expensive requests to the Traces screen
  // (trace_explorer); customers adds the spend by customer organization
  // (customer_portal).
  traces?: boolean;
  customers?: boolean;
  // pricingCoverage adds the calls by pricing status (pricing_coverage).
  pricingCoverage?: boolean;
  revalue?: boolean;
  csrf?: string;
}) {
  const [data, setData] = useState<ValuationReport | null>(null);
  const [offset, setOffset] = useState(0);
  const [reload, setReload] = useState(0);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [consistencyQuery, setConsistencyQuery] = useState("");
  const filterKey = [
    report?.from,
    report?.to,
    principal,
    model,
    team,
    organization,
    provider,
    keyID,
    operation,
    tags,
    tagDimension,
    origin,
  ].join("\u0000");
  useEffect(() => {
    setOffset(0);
  }, [filterKey]);
  useEffect(() => {
    if (!report) {
      setData(null);
      return;
    }
    const abort = new AbortController();
    setBusy(true);
    setError("");
    setData(null);
    const query = new URLSearchParams({
      from: report.from,
      to: report.to,
      offset: String(offset),
    });
    for (const [key, value] of Object.entries({
      principal,
      model,
      team,
      provider,
      key_id: keyID,
      operation,
    }))
      if (value) query.set(key, value);
    if (!team && organization) query.set("organization", organization);
    try {
      // A helper sub-kind is "helper:<kind>".
      if (origin) setOriginQuery(query, origin, analyticsOrigins);
      appendUsageTagQuery(query, tags, tagDimension);
      const compare = new URLSearchParams(query);
      compare.delete("offset");
      compare.delete("tag_dimension");
      setConsistencyQuery(compare.toString());
    } catch (cause) {
      setError((cause as Error).message);
      setBusy(false);
      return;
    }
    void api<ValuationReport>(`/valuation?${query}`, { signal: abort.signal })
      .then((value) => {
        if (!abort.signal.aborted) setData(value);
      })
      .catch((err: Error) => {
        if (!abort.signal.aborted) setError(err.message);
      })
      .finally(() => {
        if (!abort.signal.aborted) setBusy(false);
      });
    return () => abort.abort();
  }, [report, filterKey, offset, reload]);
  const coverage = data?.coverage;
  return (
    <section
      className="panel valuation-panel"
      aria-label="Estimated usage valuation"
    >
      <div className="panel-head">
        <div>
          <div className="eyebrow">PERSISTED USAGE / PRICE SNAPSHOTS</div>
          <h3 aria-label="Estimated cost">
            Estimated cost
            <Help>
              Spend includes exact and estimated valuations. Estimates show the
              available price and usage evidence for each request. Older events
              without a valuation remain visible in coverage.
            </Help>
          </h3>
        </div>
        <span className="count-badge">USD</span>
      </div>

      {revalue && report && (
        <RecalculateCosts
          key={`${filterKey}\u0000${csrf}`}
          report={report}
          team={team}
          initialProvider={provider}
          initialModel={model}
          csrf={csrf}
          onApplied={() => {
            setOffset(0);
            setReload((value) => value + 1);
          }}
        />
      )}

      {error ? (
        <p role="alert">{error}</p>
      ) : busy ? (
        <p role="status">Loading valuation…</p>
      ) : data ? (
        <>
          <div className="valuation-summary">
            <div>
              <span className="eyebrow">TOTAL · USD</span>
              <strong>{amountLabel(data.known_amount_usd)}</strong>
              {coverage?.estimated_share != null &&
                (coverage.estimated ?? 0) > 0 && (
                  <span className="muted">
                    {(Number(coverage.estimated_share) * 100).toFixed(1)}% of
                    spend estimated
                  </span>
                )}
              {displayLine(
                data.known_amount_display,
                data.display_currency,
              ) && (
                <span className="valuation-display-currency">
                  {displayLine(
                    data.known_amount_display,
                    data.display_currency,
                  )}
                </span>
              )}
              {data.budget_charge && (
                <span className="valuation-budget-charge">
                  Charged against budget: {data.budget_charge.charged_usd} USD (
                  {data.budget_charge.charged} requests
                  {data.budget_charge.held
                    ? `, ${data.budget_charge.held} held`
                    : ""}
                  )
                </span>
              )}
            </div>
            <dl>
              <div>
                <dt>Known</dt>
                <dd>{coverage?.known}</dd>
              </div>
              <div>
                <dt>Partial</dt>
                <dd>{coverage?.partial}</dd>
              </div>
              <div>
                <dt>Unknown</dt>
                <dd>{coverage?.unknown}</dd>
              </div>
              <div>
                <dt>Unvalued</dt>
                <dd>{coverage?.unvalued}</dd>
              </div>
              <div>
                <dt>Persisted events</dt>
                <dd>{coverage?.events}</dd>
              </div>
            </dl>
          </div>
          <ValuationInsights data={data} from={report!.from} to={report!.to} />
          {data.per_request_unavailable && (
            <p className="muted" role="status">
              The cost per request took too long on this selection and was left
              out; narrow the range or the filters.
            </p>
          )}
          {data.per_request && (
            <CostPerRequest
              perRequest={data.per_request}
              mostExpensive={data.most_expensive ?? []}
              traces={traces}
            />
          )}
          {pricingCoverage && report && (
            <PricingCoverage
              query={customerQuery(
                report,
                {
                  principal,
                  model,
                  team,
                  provider,
                  key_id: keyID,
                  operation,
                },
                origin,
                tags,
              )}
            />
          )}
          {customers && report && (
            <CustomerSpend
              query={customerQuery(
                report,
                {
                  principal,
                  model,
                  team,
                  provider,
                  key_id: keyID,
                  operation,
                },
                origin,
                tags,
              )}
              perRequest={!!data.per_request}
            />
          )}
          {!!data.by_origin?.length && (
            <section className="valuation-origin" aria-label="Spend by origin">
              <div className="analysis-section-head">
                <h3 aria-label="Spend by origin">
                  Spend by origin
                  <Help>
                    Evaluation, experiment, playground and helper spend are not
                    the application's; each helper feature is billed to the team
                    that caused it
                  </Help>
                </h3>
              </div>
              <div className="analysis-status-grid">
                {spendRows(data).map((item) => (
                  <div
                    key={item.key}
                    className={item.sub ? "origin-sub" : undefined}
                  >
                    <strong>{item.label}</strong>
                    <b>
                      {item.known_amount_usd === null
                        ? "Unknown"
                        : formatUSD(item.known_amount_usd)}
                    </b>
                    <span>
                      {item.coverage.events}{" "}
                      {item.coverage.events === 1 ? "call" : "calls"}
                      {item.coverage.known < item.coverage.events
                        ? ` · ${item.coverage.events - item.coverage.known} without a known cost`
                        : ""}
                    </span>
                  </div>
                ))}
              </div>
            </section>
          )}
          {data.budget_charge && consistencyQuery && (
            <BudgetChargeConsistency query={consistencyQuery} />
          )}
          <h3 className="valuation-events-title">
            Captured estimates by request
          </h3>
          {data.items.length ? (
            <div className="table-scroll">
              <table className="data-table">
                <thead>
                  <tr>
                    <th>Request / model</th>
                    <th>Coverage</th>
                    <th>Estimated USD</th>
                    <th>Captured rate</th>
                  </tr>
                </thead>
                <tbody>
                  {data.items.map((item, index) => (
                    <tr key={item.event_id || `${item.request_id}-${index}`}>
                      <td>
                        {/* Shortened in the middle with a copy button: judge
                            and experiment request IDs are longer
                            than the column and spilled into the next one. */}
                        <Identifier value={item.request_id} max={28} />
                        <div>{item.model}</div>
                        {item.service_tier && (
                          <div className="muted">
                            {item.service_tier} service tier
                          </div>
                        )}
                      </td>
                      <td>
                        <span className="tag" title={item.basis?.join("\n")}>
                          {item.state}
                        </span>
                        {item.revaluation && (
                          <div className="muted">
                            Recalculated{" "}
                            {new Date(
                              item.revaluation.revalued_at,
                            ).toLocaleString()}
                            <Help>
                              {item.revaluation.source.replaceAll("_", " ")} ·{" "}
                              {item.revaluation.revalued_by}
                            </Help>
                          </div>
                        )}
                        <div className="muted">
                          {item.reason === "provisioned_estimated"
                            ? "estimate: provisioned throughput at the standard price"
                            : item.reason.replaceAll("_", " ")}
                        </div>
                      </td>
                      <td>
                        {amountLabel(item.amount_usd)}
                        {item.budget_charge && (
                          <div className="muted">
                            Budget: {budgetChargeLabel(item.budget_charge)}
                          </div>
                        )}
                        {item.charge_lines?.length ? (
                          <ol
                            className="valuation-charge-lines"
                            aria-label={`Charge lines of ${item.request_id}`}
                          >
                            {item.charge_lines.map((line) => (
                              <li key={line.attempt}>
                                <span>
                                  {line.final
                                    ? "Answer"
                                    : `Send ${line.attempt}`}
                                  : {line.provider} / {line.model}
                                </span>
                                <span
                                  className="muted"
                                  title={line.basis?.join("\n")}
                                >
                                  {line.outcome.replaceAll("_", " ")}
                                  {line.status ? ` ${line.status}` : ""} ·{" "}
                                  {line.amount_usd !== null
                                    ? `${amountLabel(line.amount_usd)}${line.state === "estimated" ? " estimated" : ""}`
                                    : `unknown (${line.reason.replaceAll("_", " ")})`}
                                </span>
                              </li>
                            ))}
                          </ol>
                        ) : null}
                      </td>
                      <td>
                        {item.rate ? (
                          <>
                            <div>
                              {item.rate.manual_fallback
                                ? item.rate.override
                                  ? "Manual price (overrides the catalog)"
                                  : "Manual price"
                                : item.rate.source}
                              {item.rate.service_tier
                                ? ` · ${item.rate.service_tier} tier price`
                                : ""}
                            </div>
                            <div className="muted">
                              {item.rate.unit === "per_million_image_tokens" ? (
                                <>
                                  {item.rate.input_per_million} text input /{" "}
                                  {item.rate.image_input_per_million} image
                                  input / {item.rate.image_output_per_million}{" "}
                                  image output
                                  {item.rate.output_per_million
                                    ? ` / ${item.rate.output_per_million} text output`
                                    : ""}{" "}
                                  per 1M tokens
                                </>
                              ) : item.rate.unit_price &&
                                item.rate.unit &&
                                mediaUnitLabel[item.rate.unit] ? (
                                <>
                                  ${item.rate.unit_price} per{" "}
                                  {mediaUnitLabel[item.rate.unit]}
                                </>
                              ) : (
                                <>
                                  {item.rate.input_per_million} input /{" "}
                                  {item.rate.output_per_million} output per 1M
                                  text tokens
                                  {textRateMedia(item.rate)}
                                </>
                              )}
                            </div>
                          </>
                        ) : (
                          "Unavailable"
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <p>No persisted events in this selection.</p>
          )}
          <div className="valuation-pagination">
            <button
              className="identity-button"
              disabled={offset === 0 || busy}
              onClick={() => setOffset(Math.max(0, offset - 50))}
            >
              Previous estimates
            </button>
            <span>Page {Math.floor(offset / 50) + 1}</span>
            <button
              className="identity-button"
              disabled={!data.has_more || busy || data.next_offset > 100000}
              onClick={() => setOffset(data.next_offset)}
            >
              Next estimates
            </button>
          </div>
        </>
      ) : (
        <p>Select an analytics range to inspect estimates.</p>
      )}
    </section>
  );
}

type RevalueResult = {
  count: number;
  total_usd: string | null;
  added: number;
  changed: number;
  skipped: number;
  fingerprint: string;
};

function utcDateTime(value: string) {
  return new Date(value).toISOString().slice(0, -1);
}

function RecalculateCosts({
  report,
  team,
  initialProvider,
  initialModel,
  csrf,
  onApplied,
}: {
  report: Report;
  team: string;
  initialProvider: string;
  initialModel: string;
  csrf: string;
  onApplied: () => void;
}) {
  const [from, setFrom] = useState(() => utcDateTime(report.from));
  const [to, setTo] = useState(() => utcDateTime(report.to));
  const [provider, setProvider] = useState(initialProvider);
  const [model, setModel] = useState(initialModel);
  const [preview, setPreview] = useState<RevalueResult | null>(null);
  const [applied, setApplied] = useState<RevalueResult | null>(null);
  const [error, setError] = useState("");
  const [pending, setPending] = useState(false);

  async function recalculate(apply: boolean) {
    if (
      apply &&
      (!preview?.count ||
        !window.confirm(`Apply the preview to ${preview.count} usage events?`))
    ) {
      return;
    }
    setError("");
    setApplied(null);
    setPending(true);
    try {
      const result = await api<RevalueResult>(
        apply ? "/valuation/revalue" : "/valuation/revalue/preview",
        {
          method: "POST",
          body: JSON.stringify({
            from: new Date(from + "Z").toISOString(),
            to: new Date(to + "Z").toISOString(),
            team,
            provider,
            model,
            ...(apply ? { fingerprint: preview?.fingerprint } : {}),
          }),
        },
        csrf,
      );
      if (apply) {
        setApplied(result);
        setPreview(null);
        onApplied();
      } else {
        setPreview(result);
      }
    } catch (cause) {
      setError((cause as Error).message);
      setPreview(null);
    } finally {
      setPending(false);
    }
  }

  return (
    <More summary="Recalculate costs">
      <form
        onChange={() => {
          setPreview(null);
          setApplied(null);
          setError("");
        }}
        onSubmit={(event) => {
          event.preventDefault();
          void recalculate(false);
        }}
      >
        <fieldset disabled={pending} className="valuation-recalculate">
          <div className="analysis-filter-grid">
            <label>
              From (UTC)
              <input
                type="datetime-local"
                step="0.001"
                required
                value={from}
                onChange={(event) => setFrom(event.target.value)}
              />
            </label>
            <label>
              To (UTC)
              <input
                type="datetime-local"
                step="0.001"
                required
                value={to}
                onChange={(event) => setTo(event.target.value)}
              />
            </label>
            <label>
              Provider
              <input
                value={provider}
                maxLength={256}
                onChange={(event) => setProvider(event.target.value)}
                placeholder="Any provider"
              />
            </label>
            <label>
              Model
              <input
                value={model}
                maxLength={256}
                onChange={(event) => setModel(event.target.value)}
                placeholder="Any model"
              />
            </label>
          </div>
          <div className="analysis-filter-actions">
            <Help>
              Uses the team selection, these dates and the exact provider and
              model filters here. Only requests with recorded usage proof and an
              applicable rate can be priced. Budgets and quotas keep their
              request-time settlement.
            </Help>
            <button type="submit">Preview</button>
            {preview !== null && preview.count > 0 && (
              <button type="button" onClick={() => void recalculate(true)}>
                Apply
              </button>
            )}
          </div>
        </fieldset>
      </form>
      {pending && <p role="status">Checking usage…</p>}
      {error && <p role="alert">{error}</p>}
      {preview && (
        <p role="status">
          {preview.count} events can be valued
          {preview.total_usd !== null &&
            ` · USD ${amountLabel(preview.total_usd)}`}
          {` · ${preview.skipped} skipped`}
        </p>
      )}
      {applied && (
        <p role="status">
          {applied.added} added · {applied.changed} changed · {applied.skipped}{" "}
          skipped
        </p>
      )}
    </More>
  );
}

// customerQuery is the usage query of the Cost view's selection: its
// range, filters, origin and tags, so the customer totals add up to the
// report above them.
function customerQuery(
  report: Report,
  filters: Record<string, string>,
  origin: string,
  tags: string,
): URLSearchParams {
  const q = new URLSearchParams({ from: report.from, to: report.to });
  for (const [key, value] of Object.entries(filters))
    if (value) q.set(key, value);
  // The origin was validated by the request above; a value it refused
  // leaves the customer totals unfiltered by it rather than crash.
  if (origin)
    try {
      setOriginQuery(q, origin, analyticsOrigins);
    } catch {
      q.delete("origin");
    }
  if (tags)
    for (const [name, value] of Object.entries(parseUsageTagFilter(tags)))
      q.append(`tag.${name}`, value);
  return q;
}
