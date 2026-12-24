import { priceDisagreementLabel } from "./catalogPricing";
import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import {
  calculatorSources,
  calculatorUnits,
  calculatorTiers,
  calculatorRequest,
  readCalculatorQuote,
  selectionKey,
  quoteSourceLink,
  type CalculatorQuote,
  type CalculatorSelection,
  type CalculatorSource,
  type CalculatorUnit,
  type CalculatorTier,
} from "./costCalculator";
import "./costCalculator.css";

export function CostCalculator({
  config,
  selection,
  onSelection,
}: {
  config: Config;
  selection: CalculatorSelection;
  onSelection: (value: CalculatorSelection) => void;
}) {
  const [profile, setProfile] = useState<"text" | "media">("text");
  const [input, setInput] = useState("1000"),
    [output, setOutput] = useState("500");
  const [quantity, setQuantity] = useState("1"),
    [unit, setUnit] = useState<CalculatorUnit>("per_image");
  const [requestsPerDay, setRequestsPerDay] = useState("1");
  const [serviceTier, setServiceTier] = useState<CalculatorTier>("default");
  const [result, setResult] = useState<{
    context: string;
    draft: string;
    quote: CalculatorQuote;
  } | null>(null);
  const [basis, setBasis] = useState<{ context: string; id: string } | null>(
    null,
  );
  const [error, setError] = useState(""),
    [busy, setBusy] = useState(false);
  const abort = useRef<AbortController | null>(null);
  const allowed = Boolean(
    config.features.advisory_cost_calculator &&
    config.features.external_model_catalog &&
    can(config, "catalog:read"),
  );
  const selectionAllowed =
    allowed &&
    (selection.source !== "configured" ||
      config.features.automatic_price_catalog);
  const context = JSON.stringify([
    config.admin_user_id,
    config.admin_role,
    config.permissions,
    config.version,
    allowed,
    config.features.automatic_price_catalog,
    selectionKey(selection),
    profile,
    profile === "media" ? unit : "",
    profile === "text" ? serviceTier : "",
  ]);
  const draft = JSON.stringify([input, output, quantity, requestsPerDay]);
  const authority = useRef({ context, draft });
  authority.current = { context, draft };
  const quote =
    selectionAllowed && result?.context === context && result.draft === draft
      ? result.quote
      : null;
  useEffect(() => {
    abort.current?.abort();
    setResult(null);
    setBasis(null);
    setError("");
    setBusy(false);
    return () => abort.current?.abort();
  }, [context, selection.unit]);
  useEffect(() => {
    if (selection.unit && Object.hasOwn(calculatorUnits, selection.unit)) {
      setProfile("media");
      setUnit(selection.unit as CalculatorUnit);
    }
  }, [selection.unit, selectionKey(selection)]);
  useEffect(() => {
    abort.current?.abort();
    setBusy(false);
    setError("");
  }, [draft]);
  if (!allowed) return null;
  async function estimate(event: React.FormEvent) {
    event.preventDefault();
    if (!selectionAllowed) return;
    abort.current?.abort();
    const controller = new AbortController();
    abort.current = controller;
    setError("");
    setResult(null);
    const captured = { context, draft };
    try {
      const request = calculatorRequest(
        selection,
        profile,
        input,
        output,
        quantity,
        unit,
        basis?.context === context ? basis.id : undefined,
        requestsPerDay,
        serviceTier,
      );
      setBusy(true);
      const raw = await api<unknown>("/pricing/estimate", {
        method: "POST",
        signal: controller.signal,
        body: JSON.stringify(request),
      });
      if (
        controller.signal.aborted ||
        authority.current.context !== captured.context ||
        authority.current.draft !== captured.draft
      )
        return;
      const parsed = readCalculatorQuote(raw, request);
      setBasis({ context, id: parsed.basis_id });
      setResult({ context, draft, quote: parsed });
    } catch (e) {
      if (
        controller.signal.aborted ||
        authority.current.context !== captured.context ||
        authority.current.draft !== captured.draft
      )
        return;
      const status = (e as { status?: number }).status;
      if (status === 409) {
        setBasis(null);
        setError(
          "The reference rate changed. Review the selected source and calculate again to accept a fresh basis.",
        );
      } else
        setError(
          status === 503
            ? "The price source is unavailable. No estimate was substituted."
            : status === 404
              ? "This model or calculator source is unavailable. Review the exact published ID."
              : status === 422
                ? "This quantity profile or media unit does not match the published rate."
                : "Cannot calculate this quote. Check the model, quantities and published coverage.",
        );
    } finally {
      if (
        !controller.signal.aborted &&
        authority.current.context === captured.context &&
        authority.current.draft === captured.draft
      )
        setBusy(false);
    }
  }
  const targets = config.models.flatMap((model) =>
    model.targets.map((target) => ({
      source: "configured" as const,
      alias: model.id,
      provider_id: target.provider,
      model_id: target.model,
    })),
  );
  const targetValue = targets.findIndex(
    (target) => selectionKey(target) === selectionKey(selection),
  );
  return (
    <section
      id="model-cost-calculator"
      className="panel cost-calculator"
      aria-label="Advisory cost calculator"
    >
      <div className="panel-head">
        <div>
          <h2 aria-label="Cost calculator">
            Cost calculator
            <Help>
              Exact arithmetic on an identified reference rate. No model call or
              budget reservation.
            </Help>
          </h2>
        </div>
        <span className="cost-calculator-badge">Advisory · USD</span>
      </div>
      <form onSubmit={(event) => void estimate(event)}>
        <div className="cost-calculator-fields">
          <div className="cost-calculator-field">
            <label htmlFor="cost-calculator-source">Price source</label>
            <select
              id="cost-calculator-source"
              value={selection.source}
              onChange={(e) =>
                onSelection({
                  source: e.target.value as CalculatorSource,
                  model_id: "",
                })
              }
            >
              {Object.entries(calculatorSources).map(([id, label]) => (
                <option
                  key={id}
                  value={id}
                  disabled={
                    id === "configured" &&
                    !config.features.automatic_price_catalog
                  }
                >
                  {label}
                </option>
              ))}
            </select>
          </div>
          {selection.source === "configured" ? (
            <div className="cost-calculator-field">
              <label htmlFor="cost-calculator-target">
                Configured price target
              </label>
              <select
                id="cost-calculator-target"
                value={targetValue < 0 ? "" : String(targetValue)}
                onChange={(e) => {
                  if (e.target.value === "") {
                    onSelection({ source: "configured", model_id: "" });
                    return;
                  }
                  const chosen = targets[Number(e.target.value)];
                  if (chosen) onSelection(chosen);
                }}
              >
                <option value="">Choose an exact alias and target</option>
                {targets.map((target, index) => (
                  <option key={JSON.stringify(target)} value={index}>
                    {target.alias} · {target.provider_id} · {target.model_id}
                  </option>
                ))}
              </select>
            </div>
          ) : (
            <div className="cost-calculator-field">
              <label htmlFor="cost-calculator-model">Published model ID</label>
              <input
                id="cost-calculator-model"
                value={selection.model_id}
                onChange={(e) =>
                  onSelection({
                    source: selection.source,
                    model_id: e.target.value,
                  })
                }
                placeholder="Exact ID from the selected catalog"
                maxLength={4096}
                required
              />
            </div>
          )}
          <div className="cost-calculator-field">
            <label htmlFor="cost-calculator-profile">Quantity profile</label>
            <select
              id="cost-calculator-profile"
              value={profile}
              onChange={(e) => setProfile(e.target.value as "text" | "media")}
            >
              <option value="text">Text tokens</option>
              <option value="media">Published media unit</option>
            </select>
          </div>
          <div className="cost-calculator-field">
            <label htmlFor="cost-calculator-requests">Requests per day</label>
            <input
              id="cost-calculator-requests"
              inputMode="numeric"
              value={requestsPerDay}
              onChange={(e) => setRequestsPerDay(e.target.value)}
              required
            />
          </div>
          {profile === "text" ? (
            <>
              <div className="cost-calculator-field">
                <label htmlFor="cost-calculator-input">Input tokens</label>
                <input
                  id="cost-calculator-input"
                  inputMode="numeric"
                  value={input}
                  onChange={(e) => setInput(e.target.value)}
                  required
                />
              </div>
              <div className="cost-calculator-field">
                <label htmlFor="cost-calculator-output">Output tokens</label>
                <input
                  id="cost-calculator-output"
                  inputMode="numeric"
                  value={output}
                  onChange={(e) => setOutput(e.target.value)}
                  required
                />
              </div>
              <div className="cost-calculator-field">
                <label htmlFor="cost-calculator-tier">Service tier</label>
                <select
                  id="cost-calculator-tier"
                  value={serviceTier}
                  onChange={(e) =>
                    setServiceTier(e.target.value as CalculatorTier)
                  }
                >
                  {Object.entries(calculatorTiers).map(([value, label]) => (
                    <option key={value} value={value}>
                      {label}
                    </option>
                  ))}
                </select>
              </div>
            </>
          ) : (
            <>
              <div className="cost-calculator-field">
                <label htmlFor="cost-calculator-unit">Media unit</label>
                <select
                  id="cost-calculator-unit"
                  value={unit}
                  onChange={(e) => setUnit(e.target.value as CalculatorUnit)}
                >
                  {Object.entries(calculatorUnits).map(([id, label]) => (
                    <option value={id} key={id}>
                      {label}
                    </option>
                  ))}
                </select>
              </div>
              <div className="cost-calculator-field">
                <label htmlFor="cost-calculator-quantity">Quantity</label>
                <input
                  id="cost-calculator-quantity"
                  inputMode="decimal"
                  value={quantity}
                  onChange={(e) => setQuantity(e.target.value)}
                  required
                />
              </div>
            </>
          )}
        </div>
        <div className="cost-calculator-actions">
          <p>
            Enter the full input token count to account for published
            long-context rates. Estimates exclude separate cache prices,
            image-token pricing, tools, discounts, minimums, rounding and tax.
          </p>
          <button
            className="identity-button primary"
            disabled={busy || !selectionAllowed}
          >
            {busy ? "Calculating…" : "Calculate estimate"}
          </button>
        </div>
      </form>
      {error && (
        <p role="alert" className="cost-calculator-error">
          {error}
        </p>
      )}
      {quote && (
        <div className="cost-calculator-result" aria-label="Advisory quote">
          <div className="cost-calculator-amount">
            <span>
              {quote.status === "available" || quote.status === "estimated"
                ? "Covered estimate"
                : quote.status === "partial"
                  ? "Known subtotal · incomplete"
                  : "Estimate unknown"}
            </span>
            <strong>
              {quote.status === "available" || quote.status === "estimated"
                ? `$${quote.total_usd}`
                : quote.status === "partial"
                  ? `$${quote.known_subtotal_usd}`
                  : "No complete total"}
            </strong>
            <small>
              {quote.stale
                ? "Stale reference rate · last successful source snapshot"
                : "Reference snapshot"}
            </small>
          </div>
          <div className="cost-calculator-projections">
            <div className="heading-with-help">
              <h3>At {quote.requests_per_day} requests per day</h3>
              <Help>Fixed 30-day projection, not a calendar bill.</Help>
            </div>
            <dl>
              <div>
                <dt>Per request</dt>
                <dd>
                  {quote.status === "available" || quote.status === "estimated"
                    ? `$${quote.total_usd}`
                    : quote.status === "partial"
                      ? `$${quote.known_subtotal_usd} known only`
                      : "Unknown"}
                </dd>
              </div>
              <div>
                <dt>Per day</dt>
                <dd>
                  {quote.status === "available" || quote.status === "estimated"
                    ? `$${quote.daily_usd}`
                    : quote.status === "partial"
                      ? `$${quote.known_daily_subtotal_usd} known only`
                      : "Unknown"}
                </dd>
              </div>
              <div>
                <dt>30 days</dt>
                <dd>
                  {quote.status === "available" || quote.status === "estimated"
                    ? `$${quote.thirty_day_usd}`
                    : quote.status === "partial"
                      ? `$${quote.known_thirty_day_subtotal_usd} known only`
                      : "Unknown"}
                </dd>
              </div>
            </dl>
          </div>
          <div className="cost-calculator-basis">
            <h3>Rate and provenance</h3>
            <p>
              {quote.rate_source || calculatorSources[quote.source]}
              {quote.confidence && quote.confidence !== "higher_of_disagreeing"
                ? ` · ${quote.confidence.replaceAll("_", " ")}`
                : ""}
              {quote.service_tier ? ` · ${quote.service_tier} tier` : ""}
            </p>
            <p>
              {quote.unit === "per_million_text_tokens"
                ? `${quote.input_per_million === undefined ? "Input unknown" : `$${quote.input_per_million} input`} · ${quote.output_per_million === undefined ? "Output unknown" : `$${quote.output_per_million} output`} / 1M text tokens`
                : quote.unit_price === undefined
                  ? "Unit price unknown"
                  : `$${quote.unit_price} / ${quote.unit.replaceAll("_", " ")}`}
            </p>
            {quote.manual_fallback && (
              <p>
                {quote.override
                  ? "Manual price, overriding the catalog price"
                  : "Manual price"}
              </p>
            )}
            {quote.effective_from && (
              <p>Effective {new Date(quote.effective_from).toLocaleString()}</p>
            )}
            {quote.fetched_at && (
              <p>Fetched {new Date(quote.fetched_at).toLocaleString()}</p>
            )}
            {quoteSourceLink(quote.source_url) && (
              <a
                href={quoteSourceLink(quote.source_url)!}
                target="_blank"
                rel="noopener noreferrer"
              >
                Published rate source
              </a>
            )}
            <small className="cost-calculator-basis-id">
              Basis {quote.basis_id}
            </small>
          </div>
          <div className="cost-calculator-coverage">
            <h3>Coverage</h3>
            {quote.status === "estimated" && (
              <span className="tag" title={quote.basis?.join("\n")}>
                estimated
              </span>
            )}
            {quote.reason && <p>{quote.reason.replaceAll("_", " ")}</p>}
            <ul>
              {quote.coverage.map((entry, index) => (
                <li key={`${entry}/${index}`}>{entry.replaceAll("_", " ")}</li>
              ))}
            </ul>
            {quote.warnings.length > 0 && (
              <>
                <h3>Warnings and exclusions</h3>
                <ul>
                  {quote.warnings.map((entry, index) => (
                    <li key={`${entry}/${index}`}>
                      {entry === "sources_disagree"
                        ? priceDisagreementLabel(
                            quote.status === "available" ||
                              quote.status === "estimated"
                              ? quote.confidence
                              : undefined,
                          )
                        : entry.replaceAll("_", " ")}
                    </li>
                  ))}
                </ul>
              </>
            )}
          </div>
        </div>
      )}
    </section>
  );
}
