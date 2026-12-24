import { Modal } from "./Modal";
import { matchingParameterCatalog } from "./parameterCatalog.ts";
import { useEffect, useRef, useState, type ReactNode } from "react";
import {
  quotaCount,
  quotaSettingMaximum,
  quotaSettingsError,
} from "./QuotaHelpers";
import type { QuotaCatalog, QuotaSettings } from "./QuotaTypes";

const fields: {
  key: keyof QuotaSettings;
  label: string;
  hint: string;
}[] = [
  {
    key: "max_input_tokens",
    label: "Max input tokens per request",
    hint: "Text bound plus images; larger requests are refused.",
  },
  {
    key: "max_items",
    label: "Max messages per request",
    hint: "Messages, contents or input items.",
  },
  {
    key: "max_tools",
    label: "Max function tools per request",
    hint: "Gemini counts function declarations.",
  },
  {
    key: "max_content_parts",
    label: "Max parts per message",
    hint: "Parts or blocks in one message.",
  },
  {
    key: "max_output_tokens",
    label: "Max output tokens per reservation",
    hint: "The output limit one reservation may hold; a request reserves the limit it asks for. A rate's max_output_tokens declares a model's own maximum.",
  },
  {
    key: "overrun_alert_tolerance_percent",
    label: "Overrun alert tolerance (%)",
    hint: "Alert only above this share of the reservation; the ledger records every overrun.",
  },
  {
    key: "overrun_alert_dedupe_seconds",
    label: "Overrun alert dedupe window (seconds)",
    hint: "0 alerts once per reservation; a window folds overruns for the same model and billed policy subjects until queued by any channel.",
  },
];

// QuotaSettingsPanel shows the effective quota settings with their source
// and, for an administrator, edits or reverts them.
export function QuotaSettingsPanel({
  catalog,
  refresh,
  writeError,
  manage,
  busy,
  onSave,
  onRevert,
  schema,
}: {
  catalog: QuotaCatalog;
  refresh?: ReactNode;
  writeError?: string;
  manage: boolean;
  busy: boolean;
  onSave: (
    settings: QuotaSettings,
    version: number,
    fingerprint: string,
  ) => Promise<boolean>;
  schema?: unknown;
  onRevert: () => void;
}) {
  const settings = catalog.settings;
  const [draft, setDraft] = useState<{
    values: Record<string, string>;
    version: number;
    fingerprint: string;
  } | null>(null);
  const [error, setError] = useState("");
  const schemaValid = matchingParameterCatalog(schema);
  const draftRef = useRef(draft);
  draftRef.current = draft;
  useEffect(() => {
    if (!manage || !schemaValid) {
      setDraft(null);
      setError("");
    }
  }, [manage, schemaValid]);
  if (!schemaValid)
    return (
      <section className="panel quota-section" aria-label="Quota settings">
        <h2>Quota settings</h2>
        <p>Trusted quota constraints unavailable</p>
      </section>
    );

  if (!settings) return null;
  return (
    <section className="panel quota-section" aria-label="Quota settings">
      <div className="quota-section-head">
        <div>
          <h2>Quota settings</h2>
          <p>
            Limits on protected requests and the overrun alert. Source:{" "}
            <strong>
              {catalog.settings_source === "console" ? "console" : "YAML"}
            </strong>
          </p>
        </div>
      </div>
      {!draft ? (
        <>
          <dl className="quota-settings">
            {fields.map((field) => (
              <div key={field.key}>
                <dt>{field.label}</dt>
                <dd>{quotaCount(settings[field.key])}</dd>
              </div>
            ))}
          </dl>
          {manage && (
            <div className="quota-actions">
              <button
                className="identity-button"
                disabled={busy}
                onClick={() => {
                  setError("");
                  setDraft({
                    values: Object.fromEntries(
                      fields.map((field) => [
                        field.key,
                        String(settings[field.key] ?? 0),
                      ]),
                    ),
                    version: catalog.version,
                    fingerprint: catalog.base_fingerprint,
                  });
                }}
              >
                Edit quota settings
              </button>
              {catalog.settings_source === "console" && (
                <button
                  className="identity-button"
                  disabled={busy}
                  onClick={() => {
                    if (window.confirm("Revert quota settings to YAML?"))
                      onRevert();
                  }}
                >
                  Revert settings to YAML
                </button>
              )}
            </div>
          )}
        </>
      ) : (
        <Modal
          title="Quota settings editor"
          onClose={() => setDraft(null)}
          busy={busy}
        >
          {refresh}
          <form
            className="quota-editor"
            aria-label="Quota settings editor"
            onSubmit={async (event) => {
              event.preventDefault();
              if (!manage || !schemaValid) return;
              const next = Object.fromEntries(
                fields.map((field) => [
                  field.key,
                  Number(draft.values[field.key]),
                ]),
              ) as QuotaSettings;
              const problem = quotaSettingsError(next);
              setError(problem);
              if (!problem) {
                const reviewed = draft;
                const saved = await onSave(
                  next,
                  reviewed.version,
                  reviewed.fingerprint,
                );
                if (saved && draftRef.current === reviewed) setDraft(null);
              }
            }}
          >
            <div className="quota-editor-grid">
              {fields.map((field) => (
                <label key={field.key}>
                  {field.label}
                  <input
                    type="number"
                    min={0}
                    step={1}
                    value={draft.values[field.key]}
                    max={quotaSettingMaximum(field.key)}
                    disabled={busy}
                    onChange={(event) =>
                      setDraft({
                        ...draft,
                        values: {
                          ...draft.values,
                          [field.key]: event.target.value,
                        },
                      })
                    }
                  />
                  <small>{field.hint}</small>
                </label>
              ))}
            </div>
            {(error || writeError) && (
              <p className="error-banner" role="alert">
                {error || writeError}
              </p>
            )}
            <div className="quota-actions">
              <button
                type="submit"
                className="identity-button primary"
                disabled={busy}
              >
                Save quota settings
              </button>
              <button
                type="button"
                className="identity-button"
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
