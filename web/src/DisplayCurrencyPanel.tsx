import { useEffect, useState } from "react";
import { api, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";
import "./controlLifecycle.css";

// Fx_display: amounts stay in USD; this chooses the display currency
// and shows the reference rate it converts with.

export type FXDisplay = {
  currency: string;
  status: "usd" | "ok" | "stale" | "missing";
  per_usd?: string;
  rate_date?: string;
  source?: string;
  notice?: string;
  chosen: string;
  from: "user" | "organization" | "gateway";
};

type Status = {
  default_display_currency: string;
  refresh_interval: string;
  stale_after: string;
  price_rates?: Record<string, string>;
  user_currency: string;
  organization_currency: string;
  organization_id: string;
  display: FXDisplay;
  rates: { rate_date: string; source: string; fetched_at: string } | null;
  currencies: string[];
};

// displayLine labels a converted amount with its rate date, or says why
// the amount stays in USD.
export function displayLine(
  converted: string | null | undefined,
  display: FXDisplay | undefined,
) {
  if (!display || display.status === "usd") return "";
  if (display.status === "ok" && converted)
    return `≈ ${converted} ${display.currency} · ECB rate of ${display.rate_date}`;
  return display.notice ?? "";
}

export function DisplayCurrencyPanel({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [fx, setFx] = useState<Status | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [refresh, setRefresh] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    setBusy(true);
    setError("");
    void api<Status>("/fx", { signal: controller.signal })
      .then(setFx)
      .catch((e: Error) => {
        if (!controller.signal.aborted) setError(e.message);
      })
      .finally(() => {
        if (!controller.signal.aborted) setBusy(false);
      });
    return () => controller.abort();
  }, [refresh, config.version]);
  async function save(scope: "user" | "organization", currency: string) {
    setBusy(true);
    setError("");
    try {
      const body: Record<string, string> = { scope, currency };
      if (scope === "organization" && !config.admin_organization_id)
        body.organization_id = fx?.organization_id || "org_default";
      await api(
        "/fx/preference",
        { method: "PUT", body: JSON.stringify(body) },
        csrf,
      );
      setRefresh((n) => n + 1);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const named = !!config.admin_user_id;
  const orgWritable =
    !!config.admin_organization_id || config.admin_role === "admin";
  return (
    <InsightPanel
      title="Display currency"
      description="Budgets, the ledger and enforcement stay in USD. Converted amounts use the daily ECB reference rate and always show its date; a missing or stale rate shows USD with a notice."
      action="Reload"
      loading={busy}
      onRefresh={() => setRefresh((n) => n + 1)}
    >
      {error && (
        <p role="alert" className="insight-error">
          {error}
        </p>
      )}
      {fx && (
        <>
          <p className="insight-meta">
            Showing {fx.display.currency} (chosen {fx.display.chosen} by{" "}
            {fx.display.from}) · gateway default {fx.default_display_currency}
          </p>
          <p className="insight-meta" aria-label="Exchange rate settings">
            Rates refresh every {fx.refresh_interval} and go stale after{" "}
            {fx.stale_after} (fx.refresh_interval, fx.stale_after, YAML).
            {fx.price_rates && Object.keys(fx.price_rates).length > 0 && (
              <>
                {" "}
                Prices published in another currency convert at{" "}
                {Object.entries(fx.price_rates)
                  .map(([code, rate]) => `${rate} ${code} per USD`)
                  .join(", ")}{" "}
                (fx.price_rates, YAML).
              </>
            )}
            Restart required to change.
          </p>
          <p className="lifecycle-notice" role="status">
            {fx.rates
              ? `Latest rate: ${fx.rates.source.toUpperCase()} ${fx.rates.rate_date}`
              : "No exchange rate stored yet"}
            {fx.display.notice ? ` · ${fx.display.notice}` : ""}
          </p>
          <div className="lifecycle-actions">
            {named && (
              <label>
                My display currency
                <select
                  value={fx.user_currency}
                  disabled={busy}
                  onChange={(e) => void save("user", e.target.value)}
                >
                  <option value="">Organization or gateway default</option>
                  {fx.currencies.map((c) => (
                    <option key={c} value={c}>
                      {c}
                    </option>
                  ))}
                </select>
              </label>
            )}
            {orgWritable && fx.organization_id && (
              <label>
                Organization display currency
                <select
                  value={fx.organization_currency}
                  disabled={busy}
                  onChange={(e) => void save("organization", e.target.value)}
                >
                  <option value="">Gateway default</option>
                  {fx.currencies.map((c) => (
                    <option key={c} value={c}>
                      {c}
                    </option>
                  ))}
                </select>
              </label>
            )}
          </div>
        </>
      )}
    </InsightPanel>
  );
}
