import { Help } from "./Help";
import type { ProviderCredentialPoolDefinition } from "./parameterCatalog";
import {
  newProviderCredential,
  poolCooldownIsCustom,
  poolCooldownIsPositive,
  readProviderPoolView,
  type ProviderPoolDraft,
} from "./providerCredentials";
import "./ProviderCredentialsFields.css";

export function ProviderCredentialsFields({
  policy,
  draft,
  onChange,
  supportsStatic,
  weighted,
  cooldowns,
  busy,
  poolWrite,
  cooldownWrite,
}: {
  policy: ProviderCredentialPoolDefinition;
  draft: ProviderPoolDraft | null;
  onChange: (v: ProviderPoolDraft | null) => void;
  supportsStatic: boolean;
  weighted: boolean;
  cooldowns: boolean;
  busy: boolean;
  poolWrite: boolean;
  cooldownWrite: boolean;
}) {
  const update = (i: number, field: string, value: string | boolean) => {
    if (!draft) return;
    onChange({
      ...draft,
      entries: draft.entries.map((v, j) =>
        j === i ? { ...v, [field]: value } : v,
      ),
    });
  };
  return (
    <section
      className="provider-credentials identity-wide"
      aria-label="Provider credential pool"
    >
      <div className="provider-credentials__heading">
        <h4 aria-label="Credential pool">
          Credential pool
          <Help>
            Only bounded pure-text Chat can use weighted selection. Other
            requests, account resources, discovery and large bodies use the
            explicit primary.{" "}
            {weighted
              ? "Weighting enabled."
              : "Weighting disabled: all operations use primary."}{" "}
            {cooldowns
              ? "Cooldown signals enabled."
              : "Cooldown signals disabled."}
          </Help>
        </h4>
        <label>
          <input
            type="checkbox"
            checked={!!draft}
            disabled={
              busy ||
              !poolWrite ||
              (!supportsStatic && !draft) ||
              (!draft &&
                !cooldownWrite &&
                cooldowns &&
                policy.cooldown_statuses.default.length > 0)
            }
            onChange={(e) =>
              onChange(
                e.target.checked
                  ? {
                      entries: [newProviderCredential(policy)],
                      primary: "",
                      statuses: policy.cooldown_statuses.default.join(", "),
                      maxBody: String(policy.selection_max_body_bytes.default),
                    }
                  : null,
              )
            }
          />
          Use multiple credentials
        </label>
      </div>

      {!poolWrite && (
        <p role="status">
          Credential pool changes are unavailable for current access or license.
          Existing policy is read only.
        </p>
      )}
      {poolWrite && !cooldownWrite && (
        <p role="status">
          Cooldown policy is read only. Existing weights, primary and keys
          remain editable while preserving it.
        </p>
      )}
      {draft && (
        <>
          {draft.source && (
            <p>
              Loaded policy: {draft.source}; cooldown statuses:{" "}
              {draft.statusesSource}; selection limit: {draft.bodySource}.
              Defaults shown below come from the server contract.
            </p>
          )}
          <p role="note">
            Changing primary or replacing its key can change the provider
            account. Existing provider objects may become unavailable. Blank
            keys retain only the same credential ID; removing an entry removes
            its stored key.
          </p>
          {!supportsStatic && (
            <p role="alert">
              Remove the pool before saving a cloud-identity or keyless
              authentication mode.
            </p>
          )}
          <div className="provider-credentials__policy">
            <label>
              Primary credential ID
              <select
                aria-label="Primary credential ID"
                value={draft.primary}
                disabled={busy || !poolWrite}
                onChange={(e) =>
                  onChange({ ...draft, primary: e.target.value })
                }
              >
                <option value="">Select explicit primary</option>
                {draft.entries
                  .filter((v) => v.id)
                  .map((v) => (
                    <option key={v.id} value={v.id}>
                      {v.id}
                      {v.disabled ? " (disabled)" : ""}
                    </option>
                  ))}
              </select>
            </label>
            <div className="field-with-help">
              <label>
                Cooldown HTTP statuses
                <input
                  aria-label="Cooldown HTTP statuses"
                  value={draft.statuses}
                  disabled={busy || !cooldownWrite}
                  onChange={(e) =>
                    onChange({ ...draft, statuses: e.target.value })
                  }
                  placeholder={policy.cooldown_statuses.default.join(", ")}
                />
              </label>
              <Help>
                Comma-separated; empty disables signals. At most{" "}
                {policy.cooldown_statuses.max_items} unique{" "}
                {policy.cooldown_statuses.minimum}–
                {policy.cooldown_statuses.maximum} codes.
              </Help>
            </div>
            <div className="field-with-help">
              <label>
                Selection body limit (bytes)
                <input
                  type="number"
                  aria-label="Selection body limit (bytes)"
                  value={draft.maxBody}
                  min={
                    policy.selection_max_body_bytes.zero_selects_default
                      ? 0
                      : policy.selection_max_body_bytes.minimum
                  }
                  max={policy.selection_max_body_bytes.maximum}
                  step="1"
                  disabled={busy || !poolWrite}
                  onChange={(e) =>
                    onChange({ ...draft, maxBody: e.target.value })
                  }
                />
              </label>
              <Help>
                Default {policy.selection_max_body_bytes.default}. Larger
                requests use primary unchanged. Zero selects the default.
              </Help>
            </div>
          </div>
          <div className="provider-credentials__entries">
            {draft.entries.map((entry, i) => (
              <fieldset
                key={i}
                className="provider-credentials__entry"
                disabled={busy}
              >
                <legend>Credential {i + 1}</legend>
                {entry.existing && (
                  <p className="provider-credentials__loaded">
                    Loaded key source: {entry.credentialSource}; material{" "}
                    {entry.configured ? "present" : "unavailable"}. Weight
                    source: {entry.weightSource}; cooldown source:{" "}
                    {entry.cooldownSource}. Presence is not provider validity.
                  </p>
                )}
                <label>
                  Credential ID
                  <input
                    aria-label={`Credential ${i + 1} ID`}
                    value={entry.id}
                    readOnly={entry.existing}
                    disabled={!poolWrite}
                    pattern={policy.credential_id_pattern}
                    onChange={(e) => update(i, "id", e.target.value)}
                  />
                </label>
                <label>
                  Weight
                  <input
                    aria-label={`Credential ${i + 1} weight`}
                    type="number"
                    min={policy.weight.minimum}
                    max={policy.weight.maximum}
                    step="1"
                    value={entry.weight}
                    disabled={!poolWrite}
                    onChange={(e) => update(i, "weight", e.target.value)}
                  />
                  <small>
                    Default {policy.weight.default}; relative selection share.
                  </small>
                </label>
                <label>
                  Cooldown
                  <input
                    aria-label={`Credential ${i + 1} cooldown`}
                    value={entry.cooldown}
                    disabled={!cooldownWrite}
                    onChange={(e) => update(i, "cooldown", e.target.value)}
                  />
                  <small>
                    Default {policy.cooldown.default}; {policy.cooldown.minimum}
                    –{policy.cooldown.maximum}, whole milliseconds.
                  </small>
                </label>
                <label>
                  API key
                  <input
                    aria-label={`Credential ${i + 1} API key`}
                    type="password"
                    value={entry.secret}
                    disabled={!poolWrite}
                    autoComplete="new-password"
                    placeholder={
                      entry.existing
                        ? "Leave blank to retain same ID"
                        : "Fresh API key required"
                    }
                    onChange={(e) => update(i, "secret", e.target.value)}
                    required={!entry.existing}
                  />
                </label>
                <label className="provider-credentials__check">
                  <input
                    type="checkbox"
                    checked={entry.disabled}
                    disabled={
                      !poolWrite ||
                      (!cooldownWrite &&
                        cooldowns &&
                        !!draft.statuses.trim() &&
                        entry.disabled &&
                        poolCooldownIsPositive(entry.cooldown))
                    }
                    onChange={(e) => update(i, "disabled", e.target.checked)}
                  />
                  Disabled
                </label>
                <button
                  className="identity-button"
                  type="button"
                  disabled={
                    !poolWrite ||
                    (!cooldownWrite &&
                      entry.existing &&
                      poolCooldownIsCustom(entry.cooldown, policy))
                  }
                  onClick={() =>
                    onChange({
                      ...draft,
                      entries: draft.entries.filter((_, j) => i !== j),
                      primary: draft.primary === entry.id ? "" : draft.primary,
                    })
                  }
                >
                  Remove credential {i + 1}
                </button>
              </fieldset>
            ))}
          </div>
          <button
            type="button"
            className="identity-button"
            disabled={
              busy ||
              draft.entries.length >= policy.max_entries ||
              !supportsStatic ||
              !poolWrite ||
              (!cooldownWrite && cooldowns && !!draft.statuses.trim())
            }
            onClick={() =>
              onChange({
                ...draft,
                entries: [...draft.entries, newProviderCredential(policy)],
              })
            }
          >
            Add credential
          </button>
          <small>
            At most {policy.max_entries} credentials. Configured material is not
            proof of provider validity. Cooldown is local to this replica and
            affects only future weighted choices.
          </small>
        </>
      )}
    </section>
  );
}

export function ProviderPoolSummary({
  provider,
  policy,
}: {
  provider: unknown;
  policy: ProviderCredentialPoolDefinition | null;
}) {
  const view = policy ? readProviderPoolView(provider, policy) : null;
  if (!view)
    return (
      <p>Credential pool policy is unavailable in this console version.</p>
    );
  return (
    <details className="provider-credentials-summary">
      <summary>
        {view.entries.length} credentials · primary {view.primary}
      </summary>
      <p>
        {view.source} policy. Selection body limit {view.maxBody} bytes (
        {view.bodySource}); cooldown signals{" "}
        {view.statuses.length ? view.statuses.join(", ") : "disabled"} (
        {view.statusesSource}).
      </p>
      <ul>
        {view.entries.map((v) => (
          <li key={v.id}>
            <strong>{v.id}</strong>: weight {v.weight} ({v.weight_source}),
            cooldown {v.cooldown} ({v.cooldown_source});{" "}
            {v.disabled ? "disabled" : "enabled"}; material{" "}
            {v.credential_configured ? "present" : "unavailable"} (
            {v.credential_source}).
          </li>
        ))}
      </ul>
      <p>
        Configured policy and material presence are not provider health or
        credential validity. Account-bound operations use primary.
      </p>
    </details>
  );
}
