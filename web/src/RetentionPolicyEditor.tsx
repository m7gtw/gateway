import {
  applicationIntegerPolicy,
  applicationDurationPolicy,
} from "./applicationPolicy.ts";
import type { RetentionDraft } from "./retentionTypes";

export function RetentionPolicyEditor({
  draft,
  busy,
  onChange,
  onSave,
  onCancel,
}: {
  draft: RetentionDraft;
  busy: boolean;
  onChange: (draft: RetentionDraft) => void;
  onSave: () => void;
  onCancel: () => void;
}) {
  return (
    <form
      className="panel retention-editor"
      aria-label="Retention policy editor"
      onSubmit={(event) => {
        event.preventDefault();
        onSave();
      }}
    >
      <h2>
        {draft.revert ? "Revert retention override" : "Edit metadata retention"}
      </h2>
      <p>
        Reviewed policy version {draft.version}. Refreshing the page data does
        not replace this draft. Deletion cannot be undone by switching retention
        off.
      </p>
      {!draft.revert && (
        <div className="retention-editor-grid">
          <label>
            Retain days
            <input
              aria-label="Retain days"
              type="number"
              min={0}
              max={Number(
                applicationIntegerPolicy("metadata_retention.retain_days")
                  .maximum,
              )}
              step={1}
              value={draft.policy.retain_days}
              disabled={busy}
              onChange={(event) =>
                onChange({
                  ...draft,
                  confirmed: false,
                  policy: {
                    ...draft.policy,
                    retain_days: Number(event.target.value),
                  },
                })
              }
            />
            <small>
              0 preserves; active retention requires{" "}
              {
                applicationIntegerPolicy("metadata_retention.retain_days")
                  .minimum
              }
              –
              {
                applicationIntegerPolicy("metadata_retention.retain_days")
                  .maximum
              }{" "}
              days.
            </small>
          </label>
          <label>
            Batch size
            <input
              aria-label="Batch size"
              type="number"
              min={0}
              max={Number(
                applicationIntegerPolicy("metadata_retention.batch_size")
                  .maximum,
              )}
              value={draft.policy.batch_size}
              disabled={busy}
              onChange={(event) =>
                onChange({
                  ...draft,
                  policy: {
                    ...draft.policy,
                    batch_size: Number(event.target.value),
                  },
                })
              }
            />
            <small>
              Usage events per transaction, plus dependent metadata.
            </small>
          </label>
          <label>
            Run interval
            <input
              aria-label="Run interval"
              placeholder={
                applicationDurationPolicy("metadata_retention.interval").default
              }
              value={draft.policy.interval}
              disabled={busy}
              onChange={(event) =>
                onChange({
                  ...draft,
                  policy: { ...draft.policy, interval: event.target.value },
                })
              }
            />
            <small>
              Go duration, 1m–24h; cadence is shared across replicas.
            </small>
          </label>
        </div>
      )}
      {draft.revert && (
        <p>
          The YAML base will be restored:{" "}
          {draft.policy.retain_days === 0
            ? "preserve all metadata"
            : `retain ${draft.policy.retain_days} days`}
          . No previously deleted records can be restored.
        </p>
      )}
      {draft.policy.retain_days > 0 && (
        <label className="retention-confirm">
          <input
            type="checkbox"
            required
            checked={draft.confirmed}
            disabled={busy}
            onChange={(event) =>
              onChange({ ...draft, confirmed: event.target.checked })
            }
          />
          I authorize irreversible deletion of expired usage, valuation and
          finalized receipt metadata.
        </label>
      )}
      <div className="retention-actions">
        <button
          className="identity-button primary"
          disabled={busy}
          type="submit"
        >
          {draft.revert ? "Confirm reversion" : "Save retention policy"}
        </button>
        <button
          className="identity-button"
          disabled={busy}
          type="button"
          onClick={onCancel}
        >
          Cancel retention edit
        </button>
      </div>
    </form>
  );
}
