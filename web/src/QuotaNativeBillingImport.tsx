import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { financeImportBody } from "./QuotaFinanceTypes";
import "./QuotaNativeBillingImport.css";

export function QuotaNativeBillingImport({
  config,
  csrf,
  onImported,
}: {
  config: Config;
  csrf: string;
  onImported: () => void;
}) {
  const [raw, setRaw] = useState("");
  const [version, setVersion] = useState<number | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const current = useRef<AbortController | null>(null);
  useEffect(() => () => current.current?.abort(), []);
  const manage =
    config.admin_role === "admin" &&
    can(config, "quotas:manage") &&
    config.features.quota_finance &&
    config.features.quota_management;
  if (!manage) return null;
  async function start() {
    current.current?.abort();
    const c = new AbortController();
    current.current = c;
    setBusy(true);
    setError("");
    try {
      const v = await api<{ version: number }>(
        "/quota-finance/report?limit=1",
        { signal: c.signal },
      );
      if (!Number.isSafeInteger(v.version) || v.version < 0)
        throw Error("Invalid finance version");
      if (!c.signal.aborted) setVersion(v.version);
    } catch (e) {
      if (!c.signal.aborted)
        setError(
          e instanceof Error ? e.message : "Unable to read finance version",
        );
    } finally {
      if (!c.signal.aborted) setBusy(false);
    }
  }
  async function submit() {
    if (version === null) return;
    current.current?.abort();
    const c = new AbortController();
    current.current = c;
    setBusy(true);
    setError("");
    try {
      await api(
        "/quota-finance/import-native",
        {
          method: "POST",
          body: financeImportBody(version, raw),
          signal: c.signal,
        },
        csrf,
      );
      if (!c.signal.aborted) {
        setVersion(null);
        setRaw("");
        onImported();
      }
    } catch (e) {
      if (!c.signal.aborted)
        setError(e instanceof Error ? e.message : "Native import failed");
    } finally {
      if (!c.signal.aborted) setBusy(false);
    }
  }
  return (
    <details className="feature-group">
      <summary>Provider cost exports</summary>
      <section
        className="quota-native-import"
        aria-labelledby="native-billing-title"
      >
        <div>
          <h2 id="native-billing-title" aria-label="Provider cost exports">
            Provider cost exports
            <Help>
              Import original OpenAI Costs pages, Anthropic Cost Report pages,
              or selected Google Billing rows. Amounts retain their published
              precision. These exports remain aggregate costs and do not prove
              individual request usage or invoice completeness.
            </Help>
          </h2>
        </div>
        <p>
          Supply a statement with id, source, account_id, provider_id,
          connection fingerprint, period_start/end in UTC, coverage and pages.
          OpenAI amounts are USD; Anthropic amounts are cents. Google exports
          must be prefiltered to the intended billing cohort and use USD. No
          provider credential belongs in this form.
        </p>
        {version === null ? (
          <button type="button" disabled={busy} onClick={() => void start()}>
            Start native import
          </button>
        ) : (
          <form
            onSubmit={(e) => {
              e.preventDefault();
              void submit();
            }}
          >
            <label htmlFor="native-billing-json">
              Native billing statement JSON
            </label>
            <textarea
              id="native-billing-json"
              rows={10}
              spellCheck={false}
              value={raw}
              onChange={(e) => setRaw(e.target.value)}
              disabled={busy}
              maxLength={512 * 1024}
            />
            <div className="quota-native-actions">
              <span>
                Draft finance version {version}. Conflicts require reviewing and
                starting a new draft.
              </span>
              <button type="submit" disabled={busy || !raw.trim()}>
                Import native export
              </button>
              <button
                type="button"
                disabled={busy}
                onClick={() => {
                  setVersion(null);
                  setRaw("");
                  setError("");
                }}
              >
                Discard draft
              </button>
            </div>
          </form>
        )}
        {error && <p role="alert">{error}</p>}
      </section>
    </details>
  );
}
