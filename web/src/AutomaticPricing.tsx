import { useEffect, useState } from "react";
import { api, can, type Config, type PricingSnapshot } from "./api";
import { priceDisagreementLabel, resolvedPriceLabel } from "./catalogPricing";
import { matchesSearch } from "./listFilters";
import { InsightPanel } from "./InsightPanel";
import { ListToolbar } from "./ListToolbar";
import type { CalculatorSelection } from "./costCalculator";

const confidenceLabel: Record<string, string> = {
  provider_published: "Published by the provider",
  corroborated: "Confirmed by two catalogs",
  single_source: "One catalog only",
  approved: "Approved catalog price",
  manual: "Manual",
};

export function AutomaticPricing({
  config,
  onEstimate,
}: {
  config: Config;
  onEstimate?: (selection: CalculatorSelection) => void;
}) {
  const [snapshot, setSnapshot] = useState<PricingSnapshot | null>(null);
  const [error, setError] = useState("");
  const [query, setQuery] = useState("");
  const [status, setStatus] = useState("");
  const [loading, setLoading] = useState(false);
  const [revision, setRevision] = useState(0);
  useEffect(() => {
    let active = true;
    const controller = new AbortController();
    setLoading(true);
    setError("");
    void api<PricingSnapshot>("/pricing", { signal: controller.signal })
      .then((data) => {
        if (active) setSnapshot(data);
      })
      .catch((e: Error) => {
        if (active) {
          setError(e.message);
          setSnapshot(null);
        }
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
      controller.abort();
    };
  }, [config.version, revision]);
  const items = (snapshot?.items || []).filter(
    (p) =>
      (!status ||
        (status === "disagreement"
          ? p.sources_disagree
          : p.status === status)) &&
      matchesSearch(query, p.alias, p.provider_id, p.model_id, p.source),
  );
  return (
    <InsightPanel
      title="Automatic model pricing"
      description="Published rates are fetched automatically and cached for 15 minutes. Exact provider connection and upstream model only. Advisory USD per 1M text tokens, or per image, character, second of audio or second of video for media aliases; tiers and caching may differ."
      action="Reload"
      loading={loading}
      onRefresh={() => setRevision((n) => n + 1)}
    >
      {error && (
        <p className="insight-error" role="alert">
          Pricing unavailable: {error}
        </p>
      )}
      {snapshot?.adjustments && (
        <p className="insight-meta" aria-label="Cost adjustments">
          Valued usage applies{" "}
          {adjustmentText(snapshot.adjustments) || "no adjustment"}: the
          discount first, then the margin.
        </p>
      )}
      <ListToolbar
        label="Resolved prices"
        query={query}
        onQuery={setQuery}
        count={items.length}
        total={snapshot?.items.length || 0}
        onReset={() => {
          setQuery("");
          setStatus("");
        }}
      >
        <select
          aria-label="Price availability"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
        >
          <option value="">All rates</option>
          <option value="available">Available</option>
          <option value="unknown">Unknown</option>
          <option value="disagreement">Sources disagree</option>
        </select>
      </ListToolbar>
      {!loading && !error && !items.length && (
        <p className="list-empty">No configured targets match these filters.</p>
      )}
      <div className="insight-list">
        {items.map((p, i) => (
          <div
            className="insight-row"
            key={`${p.alias}/${p.provider_id}/${p.model_id}/${i}`}
          >
            <div>
              <h3>{p.alias}</h3>
              <small>
                {p.provider_id} / {p.model_id}
              </small>
              {onEstimate &&
                config.features.advisory_cost_calculator &&
                can(config, "catalog:read") && (
                  <button
                    className="identity-link"
                    onClick={() =>
                      onEstimate({
                        source: "configured",
                        alias: p.alias,
                        provider_id: p.provider_id,
                        model_id: p.model_id,
                        unit: p.unit,
                      })
                    }
                  >
                    Estimate cost
                  </button>
                )}
              <p className="resolved-price">{resolvedPriceLabel(p)}</p>
              <small>
                {p.source === "provider_docs"
                  ? "Free API, per the provider's own page"
                  : p.source || "No price source"}
                {p.confidence && confidenceLabel[p.confidence]
                  ? ` · ${confidenceLabel[p.confidence]}`
                  : ""}
                {p.sources_disagree
                  ? ` · ${priceDisagreementLabel(p.confidence)}`
                  : ""}
                {p.manual_fallback
                  ? p.override
                    ? " · Manual price, overriding the catalog price"
                    : " · Manual price"
                  : ""}
                {p.stale ? " · Stale snapshot" : ""}
                {p.fetched_at
                  ? ` · Updated ${new Date(p.fetched_at).toLocaleString()}`
                  : ""}
                {p.effective_from ? ` · Effective ${p.effective_from}` : ""}
              </small>
              {p.service_tiers && Object.keys(p.service_tiers).length > 0 && (
                <small aria-label={`Service tier prices for ${p.alias}`}>
                  {Object.entries(p.service_tiers)
                    .sort(([a], [b]) => a.localeCompare(b))
                    .map(([tier, t]) => (
                      <span key={tier} className="price-vote">
                        {tier}: {t.input_per_million} / {t.output_per_million}
                        {t.cache_read_per_million
                          ? ` · cache read ${t.cache_read_per_million}`
                          : ""}
                        {` · ${t.manual_fallback ? (t.override ? "manual override" : "manual") : t.source}`}
                        {t.stale ? " · stale" : ""}
                      </span>
                    ))}
                </small>
              )}
              {(p.votes?.length || 0) > 1 && (
                <small aria-label={`Price votes for ${p.alias}`}>
                  {p.votes!.map((v) => (
                    <span key={v.source} className="price-vote">
                      {v.source}: {v.input_per_million} / {v.output_per_million}
                    </span>
                  ))}
                </small>
              )}
              {p.source_url && (
                <small>
                  <a href={p.source_url} target="_blank" rel="noreferrer">
                    Published source
                  </a>
                </small>
              )}
              {(p.parameters?.length ||
                p.context_length ||
                p.metadata ||
                p.published_pricing) && (
                <details className="insight-details">
                  <summary>Published parameters & rates</summary>
                  {p.metadata_source && (
                    <small>
                      Metadata source: {p.metadata_source}
                      {p.metadata_stale ? " · Stale snapshot" : ""}
                      {p.metadata_fetched_at
                        ? ` · Updated ${new Date(p.metadata_fetched_at).toLocaleString()}`
                        : ""}
                    </small>
                  )}
                  {p.metadata_source_url && (
                    <small>
                      <a
                        href={p.metadata_source_url}
                        target="_blank"
                        rel="noreferrer"
                      >
                        Metadata source link
                      </a>
                    </small>
                  )}
                  {p.context_length && (
                    <small>Context: {p.context_length.toLocaleString()}</small>
                  )}
                  {p.parameters?.length && (
                    <small>{p.parameters.join(", ")}</small>
                  )}
                  {p.metadata && (
                    <small>
                      <code>{JSON.stringify(p.metadata, null, 2)}</code>
                    </small>
                  )}
                  {p.published_pricing && (
                    <small>
                      <code>
                        {JSON.stringify(p.published_pricing, null, 2)}
                      </code>
                    </small>
                  )}
                </details>
              )}
            </div>
          </div>
        ))}
      </div>
    </InsightPanel>
  );
}

// Provider discounts and margins, as the pricing endpoint returns them.
function adjustmentText(a: NonNullable<PricingSnapshot["adjustments"]>) {
  const pct = (v: number) => `${Math.round(v * 10000) / 100}%`;
  const parts: string[] = [];
  for (const [p, d] of Object.entries(a.discounts ?? {}))
    parts.push(`${pct(d)} off ${p === "global" ? "every provider" : p}`);
  for (const [p, m] of Object.entries(a.margins ?? {})) {
    const fee = [
      m.percent ? `${pct(m.percent)} margin` : "",
      m.fixed_usd ? `US$ ${m.fixed_usd} per request` : "",
    ]
      .filter(Boolean)
      .join(" + ");
    if (fee) parts.push(`${fee} on ${p === "global" ? "every provider" : p}`);
  }
  return parts.join(" · ");
}
