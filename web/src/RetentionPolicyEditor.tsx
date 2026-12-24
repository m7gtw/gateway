import { Modal } from "./Modal";
import { Help, More } from "./Help";
import type { ReactNode } from "react";
import {
  applicationIntegerPolicy,
  applicationDurationPolicy,
} from "./applicationPolicy.ts";
import type { RetentionDraft } from "./retentionTypes";

export function RetentionPolicyEditor({
  error,
  draft,
  busy,
  onChange,
  onSave,
  onCancel,
  refresh,
}: {
  error?: string;
  draft: RetentionDraft;
  busy: boolean;
  onChange: (draft: RetentionDraft) => void;
  onSave: () => void;
  onCancel: () => void;
  refresh: ReactNode;
}) {
  return (
    <Modal
      title={
        draft.revert ? "Revert retention override" : "Edit metadata retention"
      }
      onClose={onCancel}
      busy={busy}
    >
      {refresh}
      {error && (
        <p role="alert" className="identity-message">
          {error}
        </p>
      )}
      <form
        className="retention-editor"
        onSubmit={(event) => {
          event.preventDefault();
          onSave();
        }}
      >
        <div className="heading-with-help">
          <Help>
            Reviewed policy version {draft.version}. Refreshing the page data
            does not replace this draft. Deletion cannot be undone by switching
            retention off.
          </Help>
        </div>
        {!draft.revert && (
          <div className="retention-editor-grid">
            <div className="field-with-help">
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
              </label>
              <Help>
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
              </Help>
            </div>
          </div>
        )}
        {!draft.revert && (
          <More summary="Batch size and run interval">
            <div className="retention-editor-grid">
              <div className="field-with-help">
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
                </label>
                <Help>
                  Usage events per transaction, plus dependent metadata.
                </Help>
              </div>
              <div className="field-with-help">
                <label>
                  Run interval
                  <input
                    aria-label="Run interval"
                    placeholder={
                      applicationDurationPolicy("metadata_retention.interval")
                        .default
                    }
                    value={draft.policy.interval}
                    disabled={busy}
                    onChange={(event) =>
                      onChange({
                        ...draft,
                        policy: {
                          ...draft.policy,
                          interval: event.target.value,
                        },
                      })
                    }
                  />
                </label>
                <Help>
                  Go duration, 1m–24h; cadence is shared across replicas.
                </Help>
              </div>
            </div>
          </More>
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
    </Modal>
  );
}
