import { Help } from "./Help";
import { RowMenu } from "./RowMenu";
import { PageTitle } from "./PageTitle";
import { configParameterCatalog } from "./parameterCatalog.ts";
import { validRetentionPolicy } from "./applicationPolicy.ts";
import { matchingParameterCatalog } from "./parameterCatalog.ts";
import { useEffect, useRef, useState } from "react";
import { RefreshCw } from "lucide-react";
import { api, can, time, type Config } from "./api";
import { Empty } from "./components";
import { RetentionPolicyEditor } from "./RetentionPolicyEditor";
import type {
  RetentionView,
  RetentionDraft,
  RetentionPreview,
} from "./retentionTypes";
import "./retention.css";

export function RetentionPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const catalogValid = matchingParameterCatalog(configParameterCatalog(config));
  const authority = `${config.admin_user_id}:${config.admin_role}:${config.permissions.join(",")}:${catalogValid}`;
  const latestAuthority = useRef(authority);
  latestAuthority.current = authority;
  const enabled =
    catalogValid &&
    config.admin_role === "admin" &&
    can(config, "retention:manage") &&
    config.features.metadata_retention;
  const [view, setView] = useState<RetentionView | null>(null),
    [preview, setPreview] = useState<RetentionPreview | null>(null),
    [draft, setDraft] = useState<RetentionDraft | null>(null);
  const [message, setMessage] = useState(""),
    [loading, setLoading] = useState(false),
    [busy, setBusy] = useState(false);
  const active = useRef(false),
    epoch = useRef(0),
    generation = useRef(0),
    previewGeneration = useRef(0);
  const controller = useRef<AbortController | null>(null),
    previewController = useRef<AbortController | null>(null);
  async function load(preserveMessage = false) {
    if (!active.current) return;
    const current = ++generation.current;
    controller.current?.abort();
    const abort = new AbortController();
    controller.current = abort;
    setLoading(true);
    if (!preserveMessage) setMessage("");
    const valid = () =>
      active.current &&
      latestAuthority.current === authority &&
      !abort.signal.aborted &&
      generation.current === current;
    try {
      const data = await api<RetentionView>("/retention", {
        signal: abort.signal,
      });
      if (!valid()) return;
      if (
        !data.base ||
        !data.effective ||
        !validRetentionPolicy(data.effective) ||
        !validRetentionPolicy(data.base) ||
        !Number.isInteger(data.version) ||
        !data.base_fingerprint
      )
        throw new Error("Invalid retention response");
      setView(data);
      setPreview(null);
      previewGeneration.current++;
      previewController.current?.abort();
    } catch (error) {
      if (valid() && !preserveMessage) setMessage((error as Error).message);
    } finally {
      if (valid()) setLoading(false);
    }
  }
  useEffect(() => {
    active.current = enabled;
    epoch.current++;
    if (enabled) void load();
    else {
      setView(null);
      setPreview(null);
      setDraft(null);
      setLoading(false);
    }
    return () => {
      active.current = false;
      epoch.current++;
      generation.current++;
      previewGeneration.current++;
      controller.current?.abort();
      previewController.current?.abort();
    };
  }, [enabled, authority]);
  async function inspect() {
    if (!view) return;
    const current = ++previewGeneration.current;
    previewController.current?.abort();
    const abort = new AbortController();
    previewController.current = abort;
    const version = view.version;
    const fingerprint = view.base_fingerprint;
    setMessage("");
    try {
      const data = await api<RetentionPreview>("/retention/preview", {
        signal: abort.signal,
      });
      if (
        !active.current ||
        latestAuthority.current !== authority ||
        abort.signal.aborted ||
        previewGeneration.current !== current
      )
        return;
      if (
        data.policy_version !== version ||
        data.base_fingerprint !== fingerprint
      )
        throw new Error(
          "Policy changed while previewing; refresh and review again",
        );
      setPreview(data);
    } catch (error) {
      if (
        active.current &&
        latestAuthority.current === authority &&
        !abort.signal.aborted &&
        previewGeneration.current === current
      )
        setMessage((error as Error).message);
    }
  }
  async function save() {
    if (!draft) return;
    if (!validRetentionPolicy(draft.policy, true)) {
      setMessage(
        "Choose valid retention days, batch size or interval; zero days preserves and zero batch/empty interval use defaults",
      );
      return;
    }
    if (draft.policy.retain_days > 0 && !draft.confirmed) {
      setMessage("Explicit irreversible deletion confirmation required");
      return;
    }
    const currentEpoch = epoch.current;
    const valid = () =>
      active.current &&
      latestAuthority.current === authority &&
      epoch.current === currentEpoch;
    generation.current++;
    previewGeneration.current++;
    controller.current?.abort();
    previewController.current?.abort();
    setLoading(false);
    setBusy(true);
    setMessage("");
    try {
      await api(
        "/retention",
        {
          method: draft.revert ? "DELETE" : "PUT",
          body: JSON.stringify({
            base_fingerprint: draft.fingerprint,
            version: draft.version,
            confirm_delete_expired_metadata: draft.confirmed,
            ...(!draft.revert ? { policy: draft.policy } : {}),
          }),
        },
        csrf,
      );
      if (!valid()) return;
      setDraft(null);
      await load();
    } catch (error) {
      if (valid()) {
        setMessage((error as Error).message);
        await load(true);
      }
    } finally {
      if (valid()) setBusy(false);
    }
  }
  if (!enabled)
    return (
      <Empty label="Metadata retention is disabled or unavailable for this role" />
    );
  return (
    <div className="retention-page">
      <div className="page-heading compact">
        <div>
          <PageTitle title="Metadata retention">
            Opt-in, bounded deletion of expired persisted usage metadata. Zero
            days or a disabled flag preserves data. Usage events, their
            valuations and finalized receipts can expire. Pending and unfinished
            receipts, rate snapshots, audit, identities and configuration are
            preserved.
          </PageTitle>
        </div>
        {view ? (
          <button
            className="identity-button primary"
            disabled={busy}
            onClick={() =>
              setDraft({
                policy: { ...view.effective },
                version: view.version,
                fingerprint: view.base_fingerprint,
                confirmed: false,
                revert: false,
              })
            }
          >
            Edit retention policy
          </button>
        ) : (
          <button
            className="identity-button"
            aria-label="Refresh retention policy"
            disabled={busy}
            onClick={() => void load()}
          >
            <RefreshCw size={14} />
            {loading ? "Refreshing…" : "Refresh"}
          </button>
        )}
      </div>
      {!(view && draft) && message && (
        <p className="error-banner" role="alert">
          {message}
        </p>
      )}
      {!view ? (
        message ? (
          <p>No retention policy data available.</p>
        ) : (
          <p role="status">Loading retention policy…</p>
        )
      ) : (
        <>
          {draft && (
            <RetentionPolicyEditor
              error={message}
              draft={draft}
              busy={busy}
              onChange={setDraft}
              onSave={() => void save()}
              onCancel={() => setDraft(null)}
              refresh={
                <button
                  type="button"
                  className="identity-button"
                  aria-label="Refresh retention policy"
                  disabled={busy || loading}
                  onClick={() => void load()}
                >
                  <RefreshCw size={14} /> {loading ? "Refreshing…" : "Refresh"}
                </button>
              }
            />
          )}
          <section
            className="panel retention-panel"
            aria-label="Effective retention policy"
            data-records
          >
            <div className="retention-section-head">
              <div>
                <h2>
                  {view.effective.retain_days === 0
                    ? "Preserving all metadata"
                    : `Retaining ${view.effective.retain_days} days`}
                </h2>
                <p>
                  {view.source} · policy v{view.version} · YAML revision{" "}
                  {view.metadata_retention.revision}
                </p>
              </div>
              <RowMenu label="Manage retention policy">
                <button
                  className="identity-button"
                  aria-label="Refresh retention policy"
                  disabled={busy}
                  onClick={() => void load()}
                >
                  <RefreshCw size={14} />
                  {loading ? "Refreshing…" : "Refresh"}
                </button>
                {view.source === "console" && (
                  <button
                    className="identity-button"
                    disabled={busy}
                    onClick={() =>
                      setDraft({
                        policy: { ...view.base },
                        version: view.version,
                        fingerprint: view.base_fingerprint,
                        confirmed: false,
                        revert: true,
                      })
                    }
                  >
                    Revert retention override
                  </button>
                )}
              </RowMenu>
            </div>
          </section>
          <details className="feature-group">
            <summary>Worker status and batch limits</summary>
            <div className="panel retention-panel">
              <dl className="retention-metrics">
                <div>
                  <dt>Batch limit</dt>
                  <dd>{view.effective.batch_size} usage events</dd>
                </div>
                <div>
                  <dt>Run interval</dt>
                  <dd>{view.effective.interval}</dd>
                </div>
                <div>
                  <dt>Next opportunity</dt>
                  <dd>
                    {view.effective.retain_days === 0
                      ? "Preserving"
                      : view.next_run_at
                        ? time(view.next_run_at)
                        : "Awaiting worker"}
                  </dd>
                </div>
                <div>
                  <dt>Last committed batch</dt>
                  <dd>
                    {view.last_run_at
                      ? time(view.last_run_at)
                      : "None reported"}
                  </dd>
                </div>
                <div>
                  <dt>Usage removed in last batch</dt>
                  <dd>{view.last_run_at ? view.deleted_usage : "—"}</dd>
                </div>
                <div>
                  <dt>Finalized receipts removed</dt>
                  <dd>{view.last_run_at ? view.deleted_receipts : "—"}</dd>
                </div>
              </dl>
              <p>
                Deletion begins only after an explicit active policy and a
                shared scheduling interval. The worker removes at most one
                bounded batch per interval; this is not a guarantee that an
                existing backlog is cleared immediately.
              </p>
            </div>
          </details>
          <details className="feature-group">
            <summary>Eligibility preview</summary>
            <section
              className="panel retention-panel"
              aria-label="Retention eligibility preview"
            >
              <div className="retention-section-head">
                <div>
                  <div className="heading-with-help">
                    <h2>Preview eligible metadata</h2>
                    <Help>
                      Read-only, bounded sample under the current policy. No
                      payloads or request IDs are returned. Previewing never
                      runs the purge worker.
                    </Help>
                  </div>
                </div>
                <button
                  className="identity-button"
                  disabled={busy || loading}
                  onClick={() => void inspect()}
                >
                  Preview retention eligibility
                </button>
              </div>
              {preview ? (
                <div className="retention-preview">
                  <strong>
                    {preview.preserving
                      ? "Preserve policy: nothing is eligible for deletion"
                      : `${preview.eligible_usage_sample} usage events and ${preview.eligible_receipts_sample} finalized receipts in this sample`}
                  </strong>
                  <p>
                    {preview.cutoff
                      ? `Cutoff: ${time(preview.cutoff)}.`
                      : "No deletion cutoff."}{" "}
                    Limit {preview.sample_limit}.{" "}
                    {preview.truncated
                      ? "Additional eligible records are omitted; this is a lower bound."
                      : "The sample does not authorize deletion."}
                  </p>
                </div>
              ) : (
                <p>No preview requested.</p>
              )}
            </section>
          </details>
        </>
      )}
    </div>
  );
}
