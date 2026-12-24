import { Modal } from "./Modal";
import { useTeamNames } from "./teamNames";
import { RowMenu } from "./RowMenu";
import { PageTitle } from "./PageTitle";
import { Help, More } from "./Help";
import { useEffect, useRef, useState } from "react";
import { Gavel, Link2, RefreshCw, ShieldCheck } from "lucide-react";
import { api, can, time, type Config } from "./api";
import { Empty } from "./components";
import "./retention.css";
import "./governance.css";

// Legal holds, contractual audit retention and audit tamper evidence;
// Per-end-user deletion. Global administrators with retention:manage
// only; each section has its own operator flag.

export type AuditRetentionPolicy = {
  retain_days: number;
  minimum_days: number;
  maximum_days: number;
  batch_size: number;
  interval: string;
};
type AuditRetentionView = {
  base_fingerprint: string;
  audit_retention: { revision: number };
  base: AuditRetentionPolicy;
  effective: AuditRetentionPolicy;
  source: "yaml" | "console";
  version: number;
  next_run_at: string | null;
  last_run_at: string | null;
  last_skip: string;
  deleted_identity: number;
  deleted_control: number;
  total_deleted: number;
  purged_through: string | null;
  active_legal_holds: number;
};
type AuditRetentionPreview = {
  preserving: boolean;
  cutoff: string | null;
  eligible_identity_sample: number;
  eligible_control_sample: number;
  sample_limit: number;
  truncated: boolean;
  blocked: boolean;
  oldest: string | null;
};
type LegalHold = {
  id: string;
  reason: string;
  reference: string;
  placed_by: string;
  placed_at: string;
  released_at: string | null;
  released_by?: string;
  release_reason?: string;
  active: boolean;
};

// Mirrors config.AuditRetentionPolicy.Validate and Within; the server
// re-checks both, this only explains a refusal before sending.
export function auditPolicyProblem(
  p: AuditRetentionPolicy,
  base: AuditRetentionPolicy,
): string {
  const min = p.minimum_days || 365;
  if (!Number.isInteger(min) || min < 30 || min > 3650)
    return "Minimum days must be 30–3650.";
  if (min < (base.minimum_days || 365))
    return `Minimum days cannot go below the YAML contract (${base.minimum_days || 365}).`;
  if (p.maximum_days !== 0 && (p.maximum_days < min || p.maximum_days > 3650))
    return "Maximum days must be 0 (no ceiling) or between the minimum and 3650.";
  if (
    base.maximum_days > 0 &&
    (p.maximum_days === 0 || p.maximum_days > base.maximum_days)
  )
    return `Maximum days cannot exceed the YAML contract (${base.maximum_days}).`;
  if (p.retain_days === 0 && p.maximum_days > 0)
    return "With a maximum, audit rows cannot be preserved forever.";
  const upper = p.maximum_days || 3650;
  if (p.retain_days !== 0 && (p.retain_days < min || p.retain_days > upper))
    return `Retain days must be 0 or ${min}–${upper}.`;
  if (p.batch_size !== 0 && (p.batch_size < 1 || p.batch_size > 5000))
    return "Batch size must be 1–5000.";
  return "";
}

type AuditChainFailure = {
  kind: string;
  seq: number;
  source?: string;
  row_id?: number;
  detail: string;
};
type AuditChainStatus = {
  started: boolean;
  head_seq: number;
  head_hash: string;
  sealed_at: string | null;
  anchor_seq: number;
  anchor_hash: string;
  unsealed: number;
  last_verified_at: string | null;
  last_verify_status: "" | "ok" | "tampered";
  last_verify_rows: number;
  last_failure: AuditChainFailure | null;
  checkpoints: {
    kind: "genesis" | "purge";
    through_seq: number;
    chain_hash: string;
    purged: number;
    created_at: string;
  }[];
};

// The indicator shows the stored result of the last full verification; it
// never claims a verification that did not run.
export function auditChainIndicator(s: AuditChainStatus): {
  tone: "ok" | "tampered" | "pending";
  label: string;
} {
  if (!s.started) return { tone: "pending", label: "Not started" };
  if (s.last_verify_status === "tampered")
    return { tone: "tampered", label: "Tampering detected" };
  if (s.last_verify_status === "ok") return { tone: "ok", label: "Verified" };
  return { tone: "pending", label: "Not verified yet" };
}

function AuditChainSection({ csrf }: { csrf: string }) {
  const [state, setState] = useState<AuditChainStatus | null>(null);
  const [message, setMessage] = useState(""),
    [failed, setFailed] = useState(""),
    [busy, setBusy] = useState(false);
  const alive = useRef(true);
  async function load() {
    try {
      const data = await api<AuditChainStatus>("/audit-chain");
      if (alive.current) setState(data);
    } catch (e) {
      if (alive.current) setFailed((e as Error).message);
    }
  }
  useEffect(() => {
    alive.current = true;
    void load();
    return () => {
      alive.current = false;
    };
  }, []);
  async function verify() {
    setBusy(true);
    setMessage("");
    setFailed("");
    try {
      const r = await api<{
        status: string;
        verified_rows: number;
        failure: AuditChainFailure | null;
        mcp_executions?: {
          status: string;
          verified_rows: number;
          open: number;
          failure: AuditChainFailure | null;
        };
      }>("/audit-chain/verify", { method: "POST" }, csrf);
      if (!alive.current) return;
      const m = r.mcp_executions;
      setMessage(
        (r.status === "ok"
          ? `Verified ${r.verified_rows} sealed rows.`
          : r.status === "not_started"
            ? "Nothing sealed yet."
            : `Tampering detected at position ${r.failure?.seq}: ${r.failure?.detail}.`) +
          // The MCP execution chain is verified in the same request.
          (!m
            ? ""
            : m.status === "ok"
              ? ` MCP execution trail: verified ${m.verified_rows} sealed records (${m.open} still open).`
              : m.status === "not_started"
                ? " MCP execution trail: nothing sealed yet."
                : ` MCP execution trail: tampering detected at position ${m.failure?.seq}: ${m.failure?.detail}.`),
      );
      await load();
    } catch (e) {
      if (alive.current) setFailed((e as Error).message);
    } finally {
      if (alive.current) setBusy(false);
    }
  }
  const indicator = state ? auditChainIndicator(state) : null;
  return (
    <section
      className="panel retention-panel"
      aria-label="Audit tamper evidence"
    >
      <div className="retention-section-head">
        <div>
          <div className="heading-with-help">
            <h2 className="governance-section-title">
              <Link2 size={16} /> Audit tamper evidence
            </h2>
            <Help>
              Every committed audit row is sealed into a SHA-256 hash chain
              about a minute after it is written. Verification recomputes the
              chain from its anchor and reports the first altered, missing or
              reordered row.
            </Help>
          </div>
        </div>
        <button
          className="identity-button"
          type="button"
          disabled={busy || !state?.started}
          onClick={() => void verify()}
        >
          <RefreshCw size={14} /> Verify now
        </button>
      </div>
      {failed && (
        <p className="error-banner" role="alert">
          {failed}
        </p>
      )}
      {message && (
        <p className="retention-preview" role="status">
          {message}
        </p>
      )}
      {state === null || indicator === null ? (
        <p role="status">Loading audit chain…</p>
      ) : (
        <>
          <p
            className={`governance-chain-state ${indicator.tone}`}
            aria-label="Audit chain state"
          >
            {indicator.label}
            {state.last_verified_at && (
              <small>
                {" "}
                · {time(state.last_verified_at)} · {state.last_verify_rows} rows
              </small>
            )}
          </p>
          {state.last_verify_status === "tampered" && state.last_failure && (
            <p className="retention-preview" role="alert">
              Position {state.last_failure.seq} ({state.last_failure.kind}
              {state.last_failure.source
                ? `, ${state.last_failure.source} row ${state.last_failure.row_id}`
                : ""}
              ): {state.last_failure.detail}. Audit purges skip a chain that
              does not verify, so the evidence is kept.
            </p>
          )}
          <dl className="governance-counts">
            <div>
              <dt>Sealed through</dt>
              <dd>{state.head_seq}</dd>
            </div>
            <div>
              <dt>Unsealed (pending)</dt>
              <dd>{state.unsealed}</dd>
            </div>
            <div>
              <dt>Anchor</dt>
              <dd>
                {state.anchor_seq === 0
                  ? "Genesis"
                  : `Purge checkpoint at ${state.anchor_seq}`}
              </dd>
            </div>
          </dl>
          {state.started && (
            <p className="governance-chain-hash">
              Head hash <code>{state.head_hash}</code>
              <small>
                Keep a copy outside the database: a full rewrite of the chain is
                detectable only against it. Every seal also logs it as
                audit_chain_sealed; check a kept pair with gateway audit-verify
                --expect.
              </small>
            </p>
          )}
        </>
      )}
    </section>
  );
}

function HoldsSection({
  placing,
  close,
  csrf,
  onChange,
}: {
  placing: boolean;
  close: () => void;
  csrf: string;
  onChange: () => void;
}) {
  const [holds, setHolds] = useState<LegalHold[] | null>(null);
  const [reason, setReason] = useState(""),
    [reference, setReference] = useState(""),
    [releasing, setReleasing] = useState(""),
    [releaseReason, setReleaseReason] = useState(""),
    [message, setMessage] = useState(""),
    [busy, setBusy] = useState(false),
    [failed, setFailed] = useState("");
  const alive = useRef(true);
  async function load() {
    try {
      const data = await api<{ holds: LegalHold[] }>("/legal-holds");
      if (alive.current) setHolds(data.holds);
    } catch (e) {
      if (alive.current) setFailed((e as Error).message);
    }
  }
  useEffect(() => {
    alive.current = true;
    void load();
    return () => {
      alive.current = false;
    };
  }, []);
  async function place() {
    setBusy(true);
    setMessage("");
    setFailed("");
    try {
      await api(
        "/legal-holds",
        { method: "POST", body: JSON.stringify({ reason, reference }) },
        csrf,
      );
      setReason("");
      setReference("");
      close();
      setMessage(
        "Legal hold placed. Purges and end-user deletions are suspended.",
      );
      await load();
      onChange();
    } catch (e) {
      setFailed((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function release(id: string) {
    setBusy(true);
    setMessage("");
    setFailed("");
    try {
      await api(
        `/legal-holds/${id}/release`,
        { method: "POST", body: JSON.stringify({ reason: releaseReason }) },
        csrf,
      );
      setReleasing("");
      setReleaseReason("");
      setMessage("Legal hold released.");
      await load();
      onChange();
    } catch (e) {
      setFailed((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const active = holds?.filter((h) => h.active) ?? [];
  const releaseHold = active.find((h) => h.id === releasing);
  return (
    <section
      className="panel retention-panel"
      aria-label="Legal holds"
      data-records
    >
      <div className="retention-section-head">
        <div>
          <h2 className="governance-section-title">
            <Gavel size={16} /> Legal holds
          </h2>
          {!!holds?.length && (
            <p>
              {active.length === 0
                ? "No hold is in force."
                : `${active.length} active hold${active.length === 1 ? "" : "s"}: audit retention, metadata retention and end-user deletion are suspended.`}
            </p>
          )}
        </div>
      </div>
      {failed && (
        <p className="error-banner" role="alert">
          {failed}
        </p>
      )}
      {message && (
        <p className="retention-preview" role="status">
          {message}
        </p>
      )}
      {placing && (
        <Modal
          title="Place legal hold"
          onClose={() => {
            setReason("");
            setReference("");
            close();
          }}
          busy={busy}
        >
          {failed && (
            <p role="alert" className="identity-message">
              {failed}
            </p>
          )}
          <form
            className="retention-editor-grid governance-form"
            onSubmit={(e) => {
              e.preventDefault();
              void place();
            }}
          >
            <div className="field-with-help">
              <label>
                Reason
                <input
                  aria-label="Hold reason"
                  required
                  maxLength={500}
                  value={reason}
                  disabled={busy}
                  onChange={(e) => setReason(e.target.value)}
                />
              </label>
              <Help>Required, up to 500 characters. Stored and audited.</Help>
            </div>
            <label>
              Reference
              <input
                aria-label="Hold reference"
                maxLength={128}
                value={reference}
                disabled={busy}
                onChange={(e) => setReference(e.target.value)}
              />
              <small>Optional case or ticket ID.</small>
            </label>
            <div className="retention-actions">
              <button
                className="identity-button primary"
                type="submit"
                disabled={busy || reason.trim() === ""}
              >
                Save legal hold
              </button>
              <button
                type="button"
                className="identity-button"
                disabled={busy}
                onClick={() => {
                  setReason("");
                  setReference("");
                  close();
                }}
              >
                Cancel
              </button>
            </div>
          </form>
        </Modal>
      )}
      {!placing && releaseHold && (
        <Modal
          title={`Release hold ${releaseHold.reference || releaseHold.reason}`}
          onClose={() => setReleasing("")}
          busy={busy}
        >
          {failed && (
            <p role="alert" className="identity-message">
              {failed}
            </p>
          )}
          <form
            className="retention-editor-grid governance-form"
            onSubmit={(e) => {
              e.preventDefault();
              void release(releaseHold.id);
            }}
          >
            <label>
              Release reason
              <input
                aria-label="Release reason"
                required
                maxLength={500}
                value={releaseReason}
                disabled={busy}
                onChange={(e) => setReleaseReason(e.target.value)}
              />
            </label>
            <div className="retention-actions">
              <button
                className="identity-button primary"
                type="submit"
                disabled={busy || releaseReason.trim() === ""}
              >
                Confirm release
              </button>
              <button
                className="identity-button"
                type="button"
                disabled={busy}
                onClick={() => setReleasing("")}
              >
                Cancel
              </button>
            </div>
          </form>
        </Modal>
      )}
      {holds === null ? (
        <p role="status">Loading legal holds…</p>
      ) : holds.length === 0 ? (
        <p>No hold is in force.</p>
      ) : (
        <div className="governance-table-wrap">
          <table className="governance-table">
            <thead>
              <tr>
                <th>Reason</th>
                <th>Placed</th>
                <th>Status</th>
                <th>Action</th>
              </tr>
            </thead>
            <tbody>
              {holds.map((h) => (
                <tr key={h.id}>
                  <td>
                    <strong title={h.id}>{h.reason}</strong>
                    {h.reference && <small> · {h.reference}</small>}
                    {h.release_reason && (
                      <small> · released: {h.release_reason}</small>
                    )}
                  </td>
                  <td>
                    {time(h.placed_at)}
                    <small> by {h.placed_by}</small>
                  </td>
                  <td>
                    <span className={h.active ? "status-on" : "status-off"}>
                      {h.active ? "Active" : "Released"}
                    </span>
                  </td>
                  <td>
                    {h.active && (
                      <RowMenu label={`Manage hold ${h.reference || h.reason}`}>
                        <button
                          type="button"
                          disabled={busy || placing}
                          onClick={() => {
                            setReleasing(h.id);
                            setReleaseReason("");
                          }}
                        >
                          Release
                        </button>
                      </RowMenu>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

function AuditRetentionSection({ csrf, tick }: { csrf: string; tick: number }) {
  const [view, setView] = useState<AuditRetentionView | null>(null),
    [preview, setPreview] = useState<AuditRetentionPreview | null>(null),
    [draft, setDraft] = useState<AuditRetentionPolicy | null>(null),
    [revert, setRevert] = useState(false),
    [confirmed, setConfirmed] = useState(false),
    [message, setMessage] = useState(""),
    [failed, setFailed] = useState(""),
    [busy, setBusy] = useState(false);
  const alive = useRef(true);
  async function load() {
    try {
      const data = await api<AuditRetentionView>("/audit-retention");
      if (!alive.current) return;
      setView(data);
      setPreview(null);
    } catch (e) {
      if (alive.current) setFailed((e as Error).message);
    }
  }
  useEffect(() => {
    alive.current = true;
    void load();
    return () => {
      alive.current = false;
    };
  }, [tick]);
  async function inspect() {
    setMessage("");
    setFailed("");
    try {
      const data = await api<AuditRetentionPreview>("/audit-retention/preview");
      if (alive.current) setPreview(data);
    } catch (e) {
      if (alive.current) setFailed((e as Error).message);
    }
  }
  async function save() {
    if (!view || !draft) return;
    setBusy(true);
    setMessage("");
    setFailed("");
    try {
      await api(
        "/audit-retention",
        {
          method: revert ? "DELETE" : "PUT",
          body: JSON.stringify({
            base_fingerprint: view.base_fingerprint,
            version: view.version,
            ...(revert ? {} : { policy: draft }),
            confirm_delete_expired_audit: confirmed,
          }),
        },
        csrf,
      );
      setDraft(null);
      setMessage(
        revert ? "YAML audit retention restored." : "Audit retention saved.",
      );
      await load();
    } catch (e) {
      setFailed((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  if (!view)
    return (
      <section className="panel retention-panel" aria-label="Audit retention">
        <h2>Audit retention</h2>
        {failed ? (
          <p className="error-banner" role="alert">
            {failed}
          </p>
        ) : (
          <p role="status">Loading audit retention…</p>
        )}
      </section>
    );
  const e = view.effective;
  const problem = draft && !revert ? auditPolicyProblem(draft, view.base) : "";
  const positive =
    (revert ? view.base.retain_days : (draft?.retain_days ?? 0)) > 0;
  const num = (key: keyof AuditRetentionPolicy, label: string, hint: string) =>
    draft && (
      <label>
        {label}
        <input
          aria-label={label}
          type="number"
          min={0}
          max={key === "batch_size" ? 5000 : 3650}
          value={draft[key] as number}
          disabled={busy}
          onChange={(ev) => {
            setConfirmed(false);
            setDraft({ ...draft, [key]: Number(ev.target.value) });
          }}
        />
        <small>{hint}</small>
      </label>
    );
  return (
    <section className="panel retention-panel" aria-label="Audit retention">
      <div className="retention-section-head">
        <div>
          <h2>
            {e.retain_days === 0
              ? "Audit log: preserving all rows"
              : `Audit log: retaining ${e.retain_days} days`}
          </h2>
          <p>
            {view.source} · policy v{view.version} · YAML revision{" "}
            {view.audit_retention.revision} · contract {e.minimum_days}
            {e.maximum_days ? `–${e.maximum_days}` : "+"} days
          </p>
        </div>
        <div className="retention-actions">
          <button
            className="identity-button primary"
            disabled={busy}
            onClick={() => {
              setDraft({ ...e });
              setRevert(false);
              setConfirmed(false);
            }}
          >
            Edit audit retention
          </button>
          {view.source === "console" && (
            <button
              className="identity-button"
              disabled={busy}
              onClick={() => {
                setDraft({ ...view.base });
                setRevert(true);
                setConfirmed(false);
              }}
            >
              Revert to YAML
            </button>
          )}
          <button
            className="identity-button"
            aria-label="Refresh audit retention"
            disabled={busy}
            onClick={() => void load()}
          >
            <RefreshCw size={14} /> Refresh
          </button>
        </div>
      </div>
      {failed && (
        <p className="error-banner" role="alert">
          {failed}
        </p>
      )}
      {message && (
        <p className="retention-preview" role="status">
          {message}
        </p>
      )}
      {view.active_legal_holds > 0 && (
        <div className="retention-notice">
          <ShieldCheck size={18} />
          <p>
            {view.active_legal_holds} active legal hold
            {view.active_legal_holds === 1 ? "" : "s"}: the audit purge is
            suspended until every hold is released.
          </p>
        </div>
      )}
      {view.last_skip === "chain_broken" && (
        <div className="retention-notice" role="alert">
          <ShieldCheck size={18} />
          <p>
            Run a verification under Audit tamper evidence before resuming the
            audit purge.
          </p>
          <Help label="Why audit retention stopped">
            The oldest sealed audit rows do not verify, so the purge keeps them
            as evidence and stops. Investigate and restore the reported row from
            a backup. The purge resumes on the next tick once the chain
            verifies.
          </Help>
        </div>
      )}
      <dl className="retention-metrics">
        <div>
          <dt>Minimum (floor)</dt>
          <dd>{e.minimum_days} days</dd>
        </div>
        <div>
          <dt>Maximum (ceiling)</dt>
          <dd>{e.maximum_days ? `${e.maximum_days} days` : "None"}</dd>
        </div>
        <div>
          <dt>Batch / interval</dt>
          <dd>
            {e.batch_size} rows per table / {e.interval}
          </dd>
        </div>
        <div>
          <dt>Last batch</dt>
          <dd>
            {view.last_skip === "legal_hold"
              ? "Skipped: legal hold"
              : view.last_skip === "chain_broken"
                ? "Skipped: audit chain does not verify"
                : view.last_run_at
                  ? `${time(view.last_run_at)} · ${view.deleted_identity + view.deleted_control} rows`
                  : "None reported"}
          </dd>
        </div>
        <div>
          <dt>Total purged</dt>
          <dd>{view.total_deleted} rows</dd>
        </div>
        <div>
          <dt>Purged through</dt>
          <dd>{view.purged_through ? time(view.purged_through) : "—"}</dd>
        </div>
      </dl>
      <div className="retention-actions">
        <button
          className="identity-button"
          disabled={busy}
          onClick={() => void inspect()}
        >
          Preview audit purge
        </button>
      </div>
      {preview && (
        <div className="retention-preview" role="status">
          <strong>
            {preview.preserving
              ? "Preserve policy: no audit row is eligible"
              : `${preview.eligible_identity_sample} identity and ${preview.eligible_control_sample} control audit rows older than the cutoff`}
          </strong>
          <p>
            {preview.cutoff ? `Cutoff ${time(preview.cutoff)}. ` : ""}
            {preview.truncated
              ? `More than ${preview.sample_limit} per table; this is a lower bound. `
              : ""}
            {preview.blocked
              ? "Blocked by an active legal hold."
              : "Export what you must keep before the next batch."}
          </p>
        </div>
      )}
      {draft && (
        <Modal
          title={revert ? "Revert to the YAML policy" : "Edit audit retention"}
          onClose={() => setDraft(null)}
          busy={busy}
        >
          {failed && (
            <p role="alert" className="identity-message">
              {failed}
            </p>
          )}
          <form
            className="retention-editor"
            onSubmit={(ev) => {
              ev.preventDefault();
              void save();
            }}
          >
            {!revert && (
              <div className="retention-editor-grid">
                {num(
                  "retain_days",
                  "Audit retain days",
                  "0 preserves (only without a maximum).",
                )}
                {num(
                  "minimum_days",
                  "Minimum days",
                  `Floor; cannot go below the YAML ${view.base.minimum_days}.`,
                )}
                {num(
                  "maximum_days",
                  "Maximum days",
                  view.base.maximum_days
                    ? `Ceiling; at most the YAML ${view.base.maximum_days}.`
                    : "0 = no ceiling.",
                )}
              </div>
            )}
            {!revert && (
              <More summary="Batch size and run interval">
                <div className="retention-editor-grid">
                  {num(
                    "batch_size",
                    "Audit batch size",
                    "Rows per table per batch, 1–5000.",
                  )}
                  <label>
                    Audit interval
                    <input
                      aria-label="Audit interval"
                      value={draft.interval}
                      disabled={busy}
                      onChange={(ev) =>
                        setDraft({ ...draft, interval: ev.target.value })
                      }
                    />
                    <small>Go duration, 1m–24h.</small>
                  </label>
                </div>
              </More>
            )}
            {problem && (
              <p className="error-banner" role="alert">
                {problem}
              </p>
            )}
            {positive && (
              <label className="retention-confirm">
                <input
                  type="checkbox"
                  required
                  checked={confirmed}
                  disabled={busy}
                  onChange={(ev) => setConfirmed(ev.target.checked)}
                />
                I authorize irreversible deletion of administrative audit rows
                older than the retention period.
              </label>
            )}
            <div className="retention-actions">
              <button
                className="identity-button primary"
                type="submit"
                disabled={busy || problem !== ""}
              >
                {revert ? "Confirm reversion" : "Save audit retention"}
              </button>
              <button
                className="identity-button"
                type="button"
                disabled={busy}
                onClick={() => setDraft(null)}
              >
                Cancel
              </button>
            </div>
          </form>
        </Modal>
      )}
    </section>
  );
}

type EndUserCounts = {
  usage_events: number;
  durable_receipts: number;
  content_captures: number;
  eval_captures: number;
  eval_annotations: number;
  client_sources: number;
  retained_quota_counters: number;
  retained_budget_alerts?: number;
};
type EndUserJob = {
  id: string;
  team: string;
  state: "pending" | "held" | "waiting_receipts" | "settling" | "completed";
  requested_by: string;
  created_at: string;
  completed_at: string | null;
  counts: EndUserCounts;
  deferred_receipts: number;
  last_error?: string;
};
type EndUserDryRun = { counts: EndUserCounts; blocked_by_legal_hold: boolean };
const jobStates: Record<EndUserJob["state"], string> = {
  pending: "In progress",
  held: "Paused by legal hold",
  waiting_receipts: "Waiting for in-flight receipts",
  settling: "Erased; final sweep pending",
  completed: "Completed",
};

function EndUserDeletionSection({
  csrf,
  tick,
}: {
  csrf: string;
  tick: number;
}) {
  const teamNames = useTeamNames();
  const [requestOpen, setRequestOpen] = useState(false);
  const [team, setTeam] = useState(""),
    [endUser, setEndUser] = useState(""),
    [dry, setDry] = useState<EndUserDryRun | null>(null),
    [confirmed, setConfirmed] = useState(false),
    [jobs, setJobs] = useState<EndUserJob[] | null>(null),
    [message, setMessage] = useState(""),
    [failed, setFailed] = useState(""),
    [busy, setBusy] = useState(false);
  const alive = useRef(true);
  async function load() {
    try {
      const data = await api<{ jobs: EndUserJob[] }>("/end-user-deletions");
      if (alive.current) setJobs(data.jobs);
    } catch (e) {
      if (alive.current) setFailed((e as Error).message);
    }
  }
  useEffect(() => {
    alive.current = true;
    void load();
    return () => {
      alive.current = false;
    };
  }, [tick]);
  // Any edit invalidates the reviewed counts and the confirmation.
  const edit = (apply: () => void) => {
    apply();
    setDry(null);
    setConfirmed(false);
  };
  function closeRequest() {
    setRequestOpen(false);
    setTeam("");
    setEndUser("");
    setDry(null);
    setConfirmed(false);
    setFailed("");
  }
  async function submit(dryRun: boolean) {
    setBusy(true);
    setMessage("");
    setFailed("");
    try {
      const out = await api<EndUserDryRun | EndUserJob>(
        "/end-user-deletions",
        {
          method: "POST",
          body: JSON.stringify({
            team,
            end_user: endUser,
            ...(dryRun ? { dry_run: true } : { confirm: true }),
          }),
        },
        csrf,
      );
      if (dryRun) {
        setDry(out as EndUserDryRun);
      } else {
        const job = out as EndUserJob;
        setMessage(
          `Deletion ${job.id}: ${jobStates[job.state] ?? job.state}. The end-user value is not kept once it completes.`,
        );
        closeRequest();
        await load();
      }
    } catch (e) {
      setFailed((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const ready = team.trim() !== "" && endUser !== "";
  const c = dry?.counts;
  return (
    <section className="panel retention-panel" aria-label="End-user deletion">
      <div className="retention-section-head">
        <div>
          <h2 aria-label="End-user deletion">
            End-user deletion
            <Help>
              Erases what the gateway stored for one declared end user
              (X-Gateway-End-User or the OpenAI user field) of one team. Request
              logs and receipts keep their tokens and costs with the end user
              cleared; captured content, evaluation captures and client
              addresses are deleted.
            </Help>
          </h2>
        </div>
        <button
          className="identity-button"
          type="button"
          onClick={() => {
            setFailed("");
            setRequestOpen(true);
          }}
        >
          New deletion request
        </button>
      </div>
      {failed && !requestOpen && (
        <p className="error-banner" role="alert">
          {failed}
        </p>
      )}
      {message && (
        <p className="retention-preview" role="status">
          {message}
        </p>
      )}
      {requestOpen && (
        <Modal title="New deletion request" onClose={closeRequest} busy={busy}>
          {failed && (
            <p className="error-banner" role="alert">
              {failed}
            </p>
          )}
          <form
            className="retention-editor-grid governance-form"
            aria-label="End-user deletion request"
            onSubmit={(e) => {
              e.preventDefault();
              void submit(true);
            }}
          >
            <div className="field-with-help">
              <label>
                Team ID
                <input
                  aria-label="Team ID"
                  required
                  maxLength={128}
                  value={team}
                  disabled={busy}
                  onChange={(e) => edit(() => setTeam(e.target.value))}
                />
              </label>
              <Help>Exact team ID; other teams are never touched.</Help>
            </div>
            <div className="field-with-help">
              <label>
                End user
                <input
                  aria-label="End user"
                  required
                  maxLength={128}
                  value={endUser}
                  disabled={busy}
                  autoComplete="off"
                  onChange={(e) => edit(() => setEndUser(e.target.value))}
                />
              </label>
              <Help>Exact recorded value, case-sensitive.</Help>
            </div>
            <div className="retention-actions">
              <button
                className="identity-button"
                type="submit"
                disabled={busy || !ready}
              >
                Dry run
              </button>
            </div>
          </form>
          {c && (
            <div className="retention-preview" role="status">
              <strong>
                {c.usage_events} request-log rows match in team {team}.
              </strong>
              <dl className="governance-counts">
                <div>
                  <dt>Request logs (attribution cleared)</dt>
                  <dd>{c.usage_events}</dd>
                </div>
                <div>
                  <dt>Durable receipts (attribution cleared)</dt>
                  <dd>{c.durable_receipts}</dd>
                </div>
                <div>
                  <dt>Captured content (deleted)</dt>
                  <dd>{c.content_captures}</dd>
                </div>
                <div>
                  <dt>Evaluation captures (deleted)</dt>
                  <dd>{c.eval_captures}</dd>
                </div>
                <div>
                  <dt>Evaluation scores and comments (deleted)</dt>
                  <dd>{c.eval_annotations}</dd>
                </div>
                <div>
                  <dt>Client addresses (deleted)</dt>
                  <dd>{c.client_sources}</dd>
                </div>
                <div>
                  <dt>Budget counters (kept, financial)</dt>
                  <dd>{c.retained_quota_counters}</dd>
                </div>
                <div>
                  <dt>Budget alerts (kept, financial)</dt>
                  <dd>{c.retained_budget_alerts ?? 0}</dd>
                </div>
              </dl>
              {dry?.blocked_by_legal_hold ? (
                <p className="error-banner" role="alert">
                  An active legal hold blocks deletion.
                </p>
              ) : (
                <form
                  className="governance-form"
                  aria-label="Confirm end-user deletion"
                  onSubmit={(e) => {
                    e.preventDefault();
                    void submit(false);
                  }}
                >
                  <label className="retention-confirm">
                    <input
                      type="checkbox"
                      required
                      checked={confirmed}
                      disabled={busy}
                      onChange={(e) => setConfirmed(e.target.checked)}
                    />
                    I authorize irreversible erasure of this end user&apos;s
                    stored data in team {team}. Financial records are kept.
                  </label>
                  <button
                    className="identity-button primary"
                    type="submit"
                    disabled={busy || !confirmed}
                  >
                    Delete end-user data
                  </button>
                </form>
              )}
            </div>
          )}
        </Modal>
      )}
      {jobs === null ? (
        <p role="status">Loading deletions…</p>
      ) : jobs.length === 0 ? (
        <p>No end-user deletions yet.</p>
      ) : (
        <div className="governance-table-wrap">
          <table className="governance-table">
            <thead>
              <tr>
                <th>Job</th>
                <th>Team</th>
                <th>State</th>
                <th>Affected</th>
                <th>Requested</th>
              </tr>
            </thead>
            <tbody>
              {jobs.map((j) => (
                <tr key={j.id}>
                  <td>{j.id}</td>
                  <td title={j.team}>{teamNames[j.team] ?? j.team}</td>
                  <td>
                    {jobStates[j.state] ?? j.state}
                    {j.deferred_receipts > 0 && (
                      <small>{j.deferred_receipts} receipts deferred</small>
                    )}
                    {j.last_error && <small>Last batch failed; retrying</small>}
                  </td>
                  <td>
                    {j.counts.usage_events} logs · {j.counts.content_captures}{" "}
                    captures · {j.counts.client_sources} addresses
                  </td>
                  <td>
                    {time(j.created_at)}
                    <small>by {j.requested_by}</small>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

// Read-only boot settings of the stored client addresses: the
// address is personal data, so how long it stays and who reads it belong
// next to the other retention controls. Erasing one request's address is in
// its journey.
function ClientAddressSection({ config }: { config: Config }) {
  const client_source_metadata = config.client_source_metadata;
  if (!client_source_metadata) return null;
  return (
    <section
      className="panel retention-panel"
      aria-label="Client address retention"
    >
      <h2 className="governance-section-title" aria-label="Client addresses">
        Client addresses
        <Help>
          Each address is kept {client_source_metadata.retention_days} days
          (client_source_metadata.retention_days) apart from usage and financial
          records.{" "}
          {client_source_metadata.read === "team"
            ? "Team roles with logs:read also see the addresses of their own teams' requests"
            : "Only global administrator and viewer roles see them"}{" "}
          (client_source_metadata.read). Restart required to change.
        </Help>
      </h2>
    </section>
  );
}

// Read-only boot setting of the provider-error scrubber: which JSON
// key names have their string values redacted before a provider error
// reaches a client. It sits with the other controls of what data leaves the
// gateway.
function ProviderErrorRedactionSection({ config }: { config: Config }) {
  const provider_errors = config.provider_errors;
  if (!provider_errors) return null;
  const names = provider_errors.credential_field_names;
  return (
    <section
      className="panel retention-panel provider-error-section"
      aria-label="Provider error redaction"
    >
      <h2
        className="governance-section-title"
        aria-label="Provider error redaction"
      >
        Provider error redaction
        <Help>
          A provider error is cleaned before it reaches a client: the credential
          the gateway sent, masked key shapes and signed URL signatures are
          always redacted.{" "}
          {names.length === 0
            ? "Redaction by field name is off"
            : `A JSON string under a key that contains one of these ${names.length} names is redacted too`}{" "}
          (security.provider_errors.credential_field_names,{" "}
          {provider_errors.source === "yaml" ? "set in the YAML" : "default"}).
          Names compare in lowercase letters and digits. Restart required to
          change.
        </Help>
      </h2>

      {names.length > 0 && (
        <ul className="provider-error-names">
          {names.map((name) => (
            <li key={name}>
              <code>{name}</code>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

export function DataGovernancePage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [tick, setTick] = useState(0);
  const [placing, setPlacing] = useState(false);
  const allowed =
    config.admin_role === "admin" && can(config, "retention:manage");
  if (!allowed)
    return (
      <Empty label="Global administrator with retention:manage required" />
    );
  return (
    <div className="retention-page">
      <div className="page-heading compact">
        <div>
          <PageTitle title="Data governance">
            Legal holds, contractual audit retention, audit tamper evidence and
            end-user deletion. An active hold suspends destructive purges and
            end-user deletion even if the legal_holds flag is turned off. Audit
            retention enforces the contractual minimum and maximum.
          </PageTitle>
        </div>
        {config.features.legal_holds && (
          <button
            className="identity-button primary"
            type="button"
            disabled={placing}
            onClick={() => setPlacing(true)}
          >
            Place legal hold
          </button>
        )}
      </div>
      {config.features.legal_holds && (
        <HoldsSection
          placing={placing}
          close={() => setPlacing(false)}
          csrf={csrf}
          onChange={() => setTick((t) => t + 1)}
        />
      )}
      {config.features.audit_retention && (
        <details className="feature-group">
          <summary>Audit retention</summary>
          <AuditRetentionSection csrf={csrf} tick={tick} />
        </details>
      )}
      {config.features.audit_tamper_evidence && (
        <details className="feature-group">
          <summary>Audit tamper evidence</summary>
          <AuditChainSection csrf={csrf} />
        </details>
      )}
      {config.features.client_source_metadata &&
        config.client_source_metadata && (
          <details className="feature-group">
            <summary>Client addresses</summary>
            <ClientAddressSection config={config} />
          </details>
        )}
      {config.provider_errors && (
        <details className="feature-group">
          <summary>Provider error redaction</summary>
          <ProviderErrorRedactionSection config={config} />
        </details>
      )}
      {config.features.end_user_deletion && (
        <details className="feature-group">
          <summary>End-user deletion</summary>
          <EndUserDeletionSection csrf={csrf} tick={tick} />
        </details>
      )}
    </div>
  );
}
