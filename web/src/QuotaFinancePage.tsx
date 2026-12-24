import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { formatSignedUSD, formatUSD } from "./format";
import { api, can, type Config } from "./api";
import { Empty } from "./components";
import {
  financeImportBody,
  validFinanceReport,
  type FinanceReport,
  type FinanceRetention,
} from "./QuotaFinanceTypes";
import "./QuotaFinancePage.css";

export function QuotaFinancePage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const scoped = ["user", "team_viewer", "team_admin"].includes(
    config.admin_role,
  );
  const enabled =
    !scoped && can(config, "quotas:read") && !!config.features.quota_finance;
  const manage =
    enabled &&
    config.admin_role === "admin" &&
    can(config, "quotas:manage") &&
    !!config.features.quota_management;
  const context = JSON.stringify([
    enabled,
    manage,
    config.admin_role,
    config.admin_user_id,
    config.permissions,
    config.viewer_team_ids,
    config.features.quota_finance,
    config.features.quota_management,
  ]);
  const latest = useRef(context);
  latest.current = context;
  const controllers = useRef(new Set<AbortController>());
  const sequence = useRef(0);
  const [report, setReport] = useState<FinanceReport | null>(null),
    [dataContext, setDataContext] = useState("");
  const [error, setError] = useState(""),
    [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false),
    [loading, setLoading] = useState(false);
  const [filter, setFilter] = useState(""),
    [applied, setApplied] = useState(""),
    [offset, setOffset] = useState(0);
  const [raw, setRaw] = useState(""),
    [draftVersion, setDraftVersion] = useState<number | null>(null);
  const [proofVersion, setProofVersion] = useState<number | null>(null),
    [chargeVersion, setChargeVersion] = useState<number | null>(null);
  const [evidence, setEvidence] = useState<Record<string, unknown> | null>(
    null,
  );
  const [proofID, setProofID] = useState(""),
    [reservation, setReservation] = useState(""),
    [proof, setProof] = useState("");
  const [chargeID, setChargeID] = useState(""),
    [importID, setImportID] = useState(""),
    [lineID, setLineID] = useState(""),
    [sourceHash, setSourceHash] = useState("");
  const [attest, setAttest] = useState(false);
  const [days, setDays] = useState("90"),
    [preview, setPreview] = useState<FinanceRetention | null>(null),
    [confirmArchive, setConfirmArchive] = useState(false);
  const [archive, setArchive] = useState<
    { id: string; fingerprint: string; ledger: unknown }[]
  >([]);
  function controller() {
    const c = new AbortController();
    controllers.current.add(c);
    return c;
  }
  async function load() {
    if (!enabled) return;
    const owner = context,
      token = ++sequence.current,
      c = controller();
    setLoading(true);
    setError("");
    try {
      const next = await api<FinanceReport>(
        `/quota-finance/report?limit=50&offset=${offset}&import_id=${encodeURIComponent(applied)}`,
        { signal: c.signal },
      );
      if (
        latest.current !== owner ||
        c.signal.aborted ||
        sequence.current !== token
      )
        return;
      if (!validFinanceReport(next)) throw new Error("Invalid finance report");
      setReport(next);
      setDataContext(owner);
    } catch (e) {
      if (
        latest.current === owner &&
        !c.signal.aborted &&
        sequence.current === token
      ) {
        setReport(null);
        setDataContext("");
        setError((e as Error).message);
      }
    } finally {
      controllers.current.delete(c);
      if (latest.current === owner && sequence.current === token)
        setLoading(false);
    }
  }
  useEffect(() => {
    setReport(null);
    setDataContext("");
    setRaw("");
    setDraftVersion(null);
    setProofVersion(null);
    setChargeVersion(null);
    setProofID("");
    setReservation("");
    setProof("");
    setChargeID("");
    setImportID("");
    setLineID("");
    setSourceHash("");
    setAttest(false);
    setEvidence(null);
    setPreview(null);
    setArchive([]);
    setMessage("");
    setError("");
    setBusy(false);
    void load();
    return () => {
      sequence.current++;
      for (const c of controllers.current) c.abort();
      controllers.current.clear();
    };
  }, [context, offset, applied]);
  const visible = dataContext === context ? report : null;
  async function mutate(path: string, body: string, success: string) {
    if (!manage || busy) return;
    const owner = context,
      c = controller();
    setBusy(true);
    setError("");
    setMessage("");
    try {
      await api(path, { method: "POST", body, signal: c.signal }, csrf);
      if (latest.current !== owner || c.signal.aborted) return;
      setMessage(success);
      setDraftVersion(null);
      setRaw("");
      setPreview(null);
      setAttest(false);
      setConfirmArchive(false);
      await load();
    } catch (e) {
      if (latest.current === owner && !c.signal.aborted)
        setError((e as Error).message);
    } finally {
      controllers.current.delete(c);
      if (latest.current === owner) setBusy(false);
    }
  }
  async function previewRetention() {
    if (!enabled || busy) return;
    const owner = context,
      c = controller();
    setError("");
    setPreview(null);
    setConfirmArchive(false);
    try {
      const p = await api<FinanceRetention>(
        `/quota-finance/retention?retain_days=${encodeURIComponent(days)}&limit=500`,
        { signal: c.signal },
      );
      if (latest.current === owner && !c.signal.aborted) setPreview(p);
    } catch (e) {
      if (latest.current === owner && !c.signal.aborted)
        setError((e as Error).message);
    } finally {
      controllers.current.delete(c);
    }
  }
  async function readArchive() {
    if (!enabled) return;
    const owner = context,
      c = controller();
    try {
      const v = await api<{ items: typeof archive }>(
        "/quota-finance/archive?limit=50&offset=0",
        { signal: c.signal },
      );
      if (latest.current === owner && !c.signal.aborted)
        setArchive(Array.isArray(v.items) ? v.items : []);
    } catch (e) {
      if (latest.current === owner && !c.signal.aborted)
        setError((e as Error).message);
    } finally {
      controllers.current.delete(c);
    }
  }
  async function lookupEvidence() {
    if (!enabled || reservation.length !== 32) return;
    const owner = context,
      c = controller();
    setError("");
    setEvidence(null);
    try {
      const v = await api<Record<string, unknown>>(
        `/quota-finance/evidence?reservation_id=${encodeURIComponent(reservation)}`,
        { signal: c.signal },
      );
      if (latest.current !== owner || c.signal.aborted) return;
      setEvidence(v);
      if (typeof v.measurement_fingerprint === "string")
        setProof(v.measurement_fingerprint);
      if (proofVersion === null) setProofVersion(visible?.version ?? null);
    } catch (e) {
      if (latest.current === owner && !c.signal.aborted)
        setError((e as Error).message);
    } finally {
      controllers.current.delete(c);
    }
  }
  if (!enabled)
    return (
      <Empty label="Finance reconciliation is disabled or unavailable for this role" />
    );
  return (
    <div className="quota-finance-page">
      <section className="quota-finance-intro page-heading">
        <div>
          <div className="heading-with-help">
            <h2>Provider billing &amp; reconciliation</h2>
            <Help>
              Keep provider charges, estimated admission accounting and evidence
              separate. Statements are operator-attested exports; their
              completeness and authenticity are not verified against a provider
              account.
            </Help>
          </div>
        </div>
        <button
          className="secondary"
          onClick={() => void load()}
          disabled={loading || busy}
        >
          Refresh report
        </button>
      </section>
      {error && (
        <div role="alert" className="error-banner">
          {error}
        </div>
      )}
      {message && (
        <div role="status" className="quota-finance-message">
          {message}
        </div>
      )}
      <form
        className="quota-finance-filter"
        data-records-filter
        onSubmit={(e) => {
          e.preventDefault();
          setOffset(0);
          setApplied(filter.trim());
        }}
      >
        <label>
          Import ID
          <input
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
            placeholder="All persisted imports"
            maxLength={64}
          />
        </label>
        <button className="secondary" disabled={loading}>
          Apply filter
        </button>
      </form>
      {visible && (
        <>
          <section className="panel quota-finance-section" data-records>
            <h2>Coverage & provenance</h2>
            <p>
              {visible.total_lines} persisted lines · {visible.matched_lines}{" "}
              matched by server native request ID · {visible.unmatched_lines}{" "}
              unmatched · {visible.aggregate_lines} aggregate. Totals cover
              every imported row; the table is paginated. A complete export is
              not proof of complete invoice coverage. Cache, tiers, media,
              credits and taxes are not inferred from text tokens.
            </p>
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>Import / account</th>
                    <th>Source</th>
                    <th>Declared coverage</th>
                    <th>Evidence</th>
                  </tr>
                </thead>
                <tbody>
                  {visible.imports.map((i) => (
                    <tr key={i.id}>
                      <td>
                        <code>{i.id}</code>
                        <small>{i.account_id}</small>
                      </td>
                      <td>{i.source}</td>
                      <td>{i.coverage}</td>
                      <td>
                        <code>{i.source_sha256}</code>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            {visible.imports.length === 0 && (
              <Empty label="No billing imports in this selection" />
            )}
          </section>
          <section className="panel quota-finance-section">
            <h2>Statement lines</h2>
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>Import / line</th>
                    <th>Provider / model</th>
                    <th>Kind</th>
                    <th>Provider amount</th>
                    <th>Attribution / estimate</th>
                  </tr>
                </thead>
                <tbody>
                  {visible.lines.map((l) => (
                    <tr key={`${l.import_id}/${l.id}`}>
                      <td>
                        <code>{l.import_id}</code>
                        <small>{l.id}</small>
                      </td>
                      <td>
                        {l.provider_id}
                        <code>{l.upstream_model}</code>
                      </td>
                      <td>{l.kind}</td>
                      <td>{formatUSD(l.amount_usd)}</td>
                      <td>
                        {l.match_state}
                        <code>
                          {l.inference_id || "No request attribution"}
                        </code>
                        <small>
                          {l.estimated_usd === undefined
                            ? "Estimate unknown"
                            : `Estimated ${formatUSD(l.estimated_usd)}`}
                        </small>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <div className="quota-pagination">
              <button
                className="secondary"
                disabled={offset === 0 || loading}
                onClick={() => setOffset(Math.max(0, offset - 50))}
              >
                Previous
              </button>
              <span>
                Page {Math.floor(offset / 50) + 1} · {visible.total_lines} total
                lines
              </span>
              <button
                className="secondary"
                disabled={!visible.has_more || loading}
                onClick={() => setOffset(offset + 50)}
              >
                Next
              </button>
            </div>
          </section>
          <details className="feature-group">
            <summary>Imported billing totals</summary>
            <section
              className="quota-finance-metrics"
              aria-label="Imported billing totals"
            >
              {[
                ["Provider net", visible.net_usd],
                ["Charges", visible.charges_usd],
                ["Credits", visible.credits_usd],
                ["Taxes", visible.taxes_usd],
                ["Adjustments", visible.adjustments_usd],
                ["Linked gateway estimates", visible.linked_estimated_usd],
              ].map(([label, value]) => (
                <article className="panel" key={label}>
                  <span>{label}</span>
                  <strong>{formatSignedUSD(value)}</strong>
                  <small>
                    {label === "Linked gateway estimates"
                      ? visible.linked_estimate_lines === undefined ||
                        visible.linked_unestimated_lines === undefined
                        ? "Estimate coverage unavailable"
                        : `${visible.linked_estimate_lines} estimated · ${visible.linked_unestimated_lines} unknown · linked lines only`
                      : "USD · imported dataset"}
                  </small>
                </article>
              ))}
            </section>
          </details>
        </>
      )}
      {manage && visible && (
        <section className="panel quota-finance-section">
          <h2 aria-label="Import provider statement">
            Import provider statement
            <Help>
              Paste a normalized export with exact connection/model IDs, UTC
              billing interval, source file SHA256, USD currency and line kinds.
              External line IDs must remain unique for this provider account
              across overlapping exports. This imports metadata only; it never
              calls the provider or automatically releases quota.
            </Help>
          </h2>

          <div className="field-with-help">
            <label>
              Statement JSON
              <textarea
                aria-label="Billing statement JSON"
                rows={12}
                maxLength={512 * 1024}
                value={raw}
                onChange={(e) => {
                  if (draftVersion === null) setDraftVersion(visible.version);
                  setRaw(e.target.value);
                }}
                spellCheck={false}
                placeholder='{"id":"statement_...","source":"openai_costs","source_url":"https://...","source_sha256":"...","account_id":"...","period_start":"...Z","period_end":"...Z","currency":"USD","coverage":"partial","lines":[...]}'
              />
            </label>
            <Help>
              Captured finance version: {draftVersion ?? visible.version}. A
              concurrent mutation requires a reload; the draft is never silently
              rebased.
            </Help>
          </div>

          <button
            className="primary"
            disabled={busy || !raw.trim()}
            onClick={() => {
              try {
                void mutate(
                  "/quota-finance/imports",
                  financeImportBody(draftVersion ?? visible.version, raw),
                  "Statement imported. Repeated identical import IDs are idempotent.",
                );
              } catch (e) {
                setError((e as Error).message);
              }
            }}
          >
            Import statement
          </button>
        </section>
      )}
      {manage && visible && (
        <section className="panel quota-finance-section">
          <h2 aria-label="Recover a reservation from server evidence">
            Recover a reservation from server evidence
            <Help>
              A server-validated immutable quota measurement must match the
              internal inference ID, exact connection/model and original
              reservation. A client Request ID, generic usage receipt, zero bill
              or expired window does not prove usage.
            </Help>
          </h2>
          <form
            onChangeCapture={() => {
              if (proofVersion === null) setProofVersion(visible.version);
            }}
            onSubmit={(e) => {
              e.preventDefault();
              void mutate(
                "/quota-finance/reconcile",
                JSON.stringify({
                  id: proofID,
                  reservation_id: reservation,
                  measurement_fingerprint: proof,
                  version: proofVersion ?? visible.version,
                }),
                "Reservation reconciled from validated server measurement.",
              );
            }}
          >
            <div className="quota-finance-grid">
              <label>
                Reconciliation ID
                <input
                  required
                  value={proofID}
                  onChange={(e) => setProofID(e.target.value)}
                  maxLength={64}
                />
              </label>
              <label>
                Internal reservation ID
                <input
                  required
                  value={reservation}
                  onChange={(e) => setReservation(e.target.value)}
                  minLength={32}
                  maxLength={32}
                />
              </label>
              <label>
                Measurement SHA256
                <input
                  required
                  value={proof}
                  onChange={(e) => setProof(e.target.value)}
                  minLength={64}
                  maxLength={64}
                />
              </label>
            </div>
            <div className="quota-actions">
              <button
                type="button"
                className="secondary"
                disabled={busy || reservation.length !== 32}
                onClick={() => void lookupEvidence()}
              >
                Look up server evidence
              </button>
              <button className="primary" disabled={busy || !proof}>
                Verify evidence & reconcile
              </button>
            </div>
            {evidence && (
              <pre aria-label="Server quota evidence">
                {JSON.stringify(evidence, null, 2)}
              </pre>
            )}
          </form>
        </section>
      )}
      {manage && visible && (
        <section className="panel quota-finance-section">
          <h2 aria-label="Attest a provider charge · USD only">
            Attest a provider charge · USD only
            <Help>
              For a single positive charge linked to a server-observed native
              provider request ID. Your administrative attestation trusts the
              imported source file; the gateway does not verify a provider
              signature. Only the original USD windows change. Unknown TPM stays
              reserved until validated token evidence exists. Aggregate,
              ambiguous, zero, credit and tax lines cannot release quota.
            </Help>
          </h2>

          <form
            onChangeCapture={() => {
              if (chargeVersion === null) setChargeVersion(visible.version);
            }}
            onSubmit={(e) => {
              e.preventDefault();
              if (!attest) return;
              void mutate(
                "/quota-finance/reconcile-charge",
                JSON.stringify({
                  id: chargeID,
                  import_id: importID,
                  line_id: lineID,
                  source_sha256: sourceHash,
                  version: chargeVersion ?? visible.version,
                  confirmation: "ATTEST_PROVIDER_CHARGE_USD_ONLY",
                }),
                "USD reconciled; unknown token reservation remains held.",
              );
            }}
          >
            <div className="quota-finance-grid">
              <label>
                Adjustment ID
                <input
                  required
                  value={chargeID}
                  onChange={(e) => setChargeID(e.target.value)}
                  maxLength={64}
                />
              </label>
              <label>
                Import ID
                <input
                  required
                  value={importID}
                  onChange={(e) => setImportID(e.target.value)}
                  maxLength={64}
                />
              </label>
              <label>
                External line ID
                <input
                  required
                  value={lineID}
                  onChange={(e) => setLineID(e.target.value)}
                  maxLength={128}
                />
              </label>
              <label>
                Source file SHA256
                <input
                  required
                  value={sourceHash}
                  onChange={(e) => setSourceHash(e.target.value)}
                  minLength={64}
                  maxLength={64}
                />
              </label>
            </div>
            <label className="quota-finance-check">
              <input
                type="checkbox"
                checked={attest}
                onChange={(e) => setAttest(e.target.checked)}
              />
              I verified this export and attest this exact provider charge. This
              does not prove token usage.
            </label>
            <button className="primary" disabled={busy || !attest}>
              Attest & reconcile USD only
            </button>
          </form>
        </section>
      )}
      <section className="panel quota-finance-section">
        <h2 aria-label="Ledger lifecycle">
          Ledger lifecycle
          <Help>
            Move settled/released entries out of the hot ledger after at least
            32 days. Financial history is preserved in an immutable archive.
            Unknown/reserved entries, counters, evidence, imported actuals and
            audit records are never deleted by this action. This is archival,
            not a backup or total storage retention guarantee.
          </Help>
        </h2>
        <div className="quota-finance-filter">
          <label>
            Hot ledger retention days
            <input
              type="number"
              min={32}
              max={3650}
              value={days}
              onChange={(e) => {
                setDays(e.target.value);
                setPreview(null);
                setConfirmArchive(false);
              }}
            />
          </label>
          <button
            className="secondary"
            disabled={busy}
            onClick={() => void previewRetention()}
          >
            Preview archival
          </button>
          <button className="secondary" onClick={() => void readArchive()}>
            Browse archive
          </button>
        </div>
        {preview && (
          <div className="quota-finance-preview">
            <p>
              {preview.eligible} eligible · {preview.unknown_preserved} unknown
              and {preview.reserved_preserved} reserved preserved ·{" "}
              {preview.archive_total} already archived. Cutoff: {preview.cutoff}{" "}
              · version {preview.version}.
            </p>
            {manage && (
              <>
                <label className="quota-finance-check">
                  <input
                    type="checkbox"
                    checked={confirmArchive}
                    onChange={(e) => setConfirmArchive(e.target.checked)}
                  />
                  Archive this exact preview; preserve all financial history and
                  unresolved reservations.
                </label>
                <button
                  className="primary"
                  disabled={busy || !confirmArchive || preview.eligible === 0}
                  onClick={() =>
                    void mutate(
                      "/quota-finance/retention",
                      JSON.stringify({
                        preview,
                        confirmation: "ARCHIVE_TERMINAL_LEDGER",
                      }),
                      "Terminal entries archived. Counters and evidence preserved.",
                    )
                  }
                >
                  Confirm archival
                </button>
              </>
            )}
          </div>
        )}
        {archive.map((a) => (
          <details key={a.id}>
            <summary>Archived reservation {a.id}</summary>
            <pre>{JSON.stringify(a.ledger, null, 2)}</pre>
            <code>{a.fingerprint}</code>
          </details>
        ))}
      </section>
    </div>
  );
}
