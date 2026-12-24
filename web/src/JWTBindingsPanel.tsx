import { Modal } from "./Modal";
import { Help } from "./Help";
import { useEffect, useState } from "react";
import { api, can, type Config, type ManagedKey } from "./api";
import "./jwt-bindings.css";

type Binding = {
  subject: string;
  key_id: string;
  disabled: boolean;
  version: number;
  source: "yaml" | "console" | "none";
};
type BindingList = {
  trust_fingerprint: string;
  issuer: string;
  audience: string;
  bindings: Binding[];
};

export function JWTBindingsPanel({
  config,
  csrf,
  keys,
}: {
  config: Config | null;
  csrf: string;
  keys: ManagedKey[];
}) {
  const [data, setData] = useState<BindingList | null>(null),
    [error, setError] = useState(""),
    [busy, setBusy] = useState(false),
    [draft, setDraft] = useState<Binding | null>(null),
    [revision, setRevision] = useState(0);
  const [draftTrust, setDraftTrust] = useState("");
  const enabled = Boolean(
    config?.features.jwt_inference &&
    config.admin_role === "admin" &&
    can(config, "jwt:manage"),
  );
  useEffect(() => {
    if (!enabled) {
      setData(null);
      setDraft(null);
      return;
    }
    const abort = new AbortController();
    setError("");
    void api<BindingList>("/jwt-bindings", { signal: abort.signal })
      .then((value) => {
        if (!abort.signal.aborted) setData(value);
      })
      .catch((e: Error) => {
        if (!abort.signal.aborted) setError(e.message);
      });
    return () => abort.abort();
  }, [enabled, revision, config?.version]);
  if (!enabled) return null;
  const active = keys.filter(
    (key) =>
      key.source === "console" &&
      !key.revoked_at &&
      (!key.expires_at || new Date(key.expires_at).getTime() > Date.now()),
  );
  async function change(binding: Binding, revert: boolean) {
    setBusy(true);
    setError("");
    try {
      await api<void>(
        "/jwt-bindings",
        {
          method: revert ? "DELETE" : "PUT",
          body: JSON.stringify(
            revert
              ? {
                  subject: binding.subject,
                  version: binding.version,
                  trust_fingerprint: draftTrust,
                }
              : {
                  subject: binding.subject,
                  trust_fingerprint: draftTrust,
                  key_id: binding.key_id,
                  disabled: binding.disabled,
                  version: binding.version,
                },
          ),
        },
        csrf,
      );
      setDraft(null);
      setRevision((value) => value + 1);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <section
      className="panel jwt-bindings-panel"
      aria-label="Inference JWT bindings"
    >
      <header>
        <div>
          <div className="eyebrow">CLIENT AUTHENTICATION</div>
          <h3 aria-label="Inference JWT bindings">
            Inference JWT bindings
            <Help>
              Bind an access-token subject to an existing managed identity.
              Routes, models, team policy, expiry and revocation remain
              controlled by that identity; token claims cannot grant access.
            </Help>
          </h3>
        </div>
        <button
          className="identity-button"
          disabled={busy || !data}
          onClick={() => {
            setDraftTrust(data?.trust_fingerprint ?? "");
            setDraft({
              subject: "",
              key_id: active[0]?.id ?? "",
              version: 0,
              disabled: false,
              source: "none",
            });
          }}
        >
          Add subject binding
        </button>
      </header>

      {data && (
        <div className="jwt-binding-trust">
          <div>
            <span>Trusted issuer</span>
            <code>{data.issuer}</code>
          </div>
          <div>
            <span>Resource audience</span>
            <code>{data.audience}</code>
          </div>
          <div>
            <span>Boot trust revision</span>
            <code>{data.trust_fingerprint.slice(0, 16)}</code>
          </div>
        </div>
      )}
      {!draft && error && <p role="alert">{error}</p>}
      {!data && !error ? (
        <p role="status">Loading subject bindings…</p>
      ) : data && !data.bindings.length ? (
        <p>No subject bindings. JWTs cannot authorize an unbound subject.</p>
      ) : (
        data && (
          <div className="table-scroll">
            <table className="data-table">
              <thead>
                <tr>
                  <th>Subject</th>
                  <th>Managed identity</th>
                  <th>State / source</th>
                  <th>Version</th>
                  <th>Actions</th>
                </tr>
              </thead>
              <tbody>
                {data.bindings.map((binding) => (
                  <tr key={binding.subject}>
                    <td data-label="Subject">
                      <code>{binding.subject}</code>
                    </td>
                    <td data-label="Managed identity">
                      <code>{binding.key_id || "Unbound"}</code>
                    </td>
                    <td data-label="State / source">
                      {binding.disabled ? "Disabled" : "Enabled"}
                      <div className="muted">{binding.source}</div>
                    </td>
                    <td data-label="Version">{binding.version}</td>
                    <td data-label="Actions">
                      <button
                        className="identity-button"
                        disabled={busy}
                        onClick={() => {
                          setDraftTrust(data.trust_fingerprint);
                          setDraft({ ...binding });
                        }}
                      >
                        Edit binding
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )
      )}
      {draft && (
        <Modal
          title={
            draft.source === "none" && draft.version === 0
              ? "New subject binding"
              : "Edit subject binding"
          }
          onClose={() => setDraft(null)}
          busy={busy}
          help={
            <Help>
              Binding version {draft.version}. Saving uses this version;
              concurrent changes return a conflict. Reverting restores YAML when
              declared, otherwise the subject becomes unbound.
            </Help>
          }
        >
          {error && (
            <p role="alert" className="identity-message">
              {error}
            </p>
          )}
          <form
            className="jwt-binding-form"
            onSubmit={(event) => {
              event.preventDefault();
              void change(draft, false);
            }}
          >
            <label>
              Token subject
              <input
                required
                maxLength={255}
                value={draft.subject}
                readOnly={draft.version > 0 || draft.source !== "none"}
                onChange={(event) => {
                  const subject = event.target.value,
                    existing = data?.bindings.find(
                      (binding) => binding.subject === subject,
                    );
                  setDraft(existing ? { ...existing } : { ...draft, subject });
                }}
              />
            </label>
            <label>
              Managed key or service account
              <select
                aria-label="Managed key or service account"
                required
                value={draft.key_id}
                onChange={(event) =>
                  setDraft({ ...draft, key_id: event.target.value })
                }
              >
                <option value="">Select managed identity</option>
                {draft.key_id &&
                  !active.some((key) => key.id === draft.key_id) && (
                    <option value={draft.key_id}>
                      {draft.key_id} (inactive or unavailable)
                    </option>
                  )}
                {active.map((key) => (
                  <option key={key.id} value={key.id}>
                    {key.alias} · {key.kind} · {key.team}
                  </option>
                ))}
              </select>
            </label>
            <label className="jwt-binding-checkbox">
              <input
                type="checkbox"
                checked={draft.disabled}
                onChange={(event) =>
                  setDraft({ ...draft, disabled: event.target.checked })
                }
              />
              Disable subject authentication
            </label>

            <div className="jwt-binding-actions">
              <button
                className="primary-button"
                type="submit"
                disabled={busy || !draft.subject || !draft.key_id}
              >
                Save binding
              </button>
              {draft.source === "console" && (
                <button
                  className="identity-button"
                  type="button"
                  disabled={busy}
                  onClick={() => {
                    if (
                      window.confirm(
                        "Revert this override? YAML may restore a different managed identity; without YAML the subject becomes unbound.",
                      )
                    )
                      void change(draft, true);
                  }}
                >
                  Revert override
                </button>
              )}
              <button
                className="identity-button"
                type="button"
                disabled={busy}
                onClick={() => setDraft(null)}
              >
                Cancel binding edit
              </button>
            </div>
          </form>
        </Modal>
      )}
    </section>
  );
}
