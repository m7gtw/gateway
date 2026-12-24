import { Modal } from "./Modal";
import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { Plus } from "lucide-react";
import { api, type Config } from "./api";

export type OrganizationAlias = {
  organization_id: string;
  id: string;
  alias_of: string;
  disabled: boolean;
  source: "console" | "yaml";
  version: number;
  shadows?: string;
  serving: boolean;
  problem?: string;
};
type Draft = {
  id: string;
  alias_of: string;
  disabled: boolean;
  version?: number;
};

// The model aliases of one organization.
// Only keys of its teams resolve them, before the gateway-wide aliases; an
// alias of a gateway alias's name shadows it for those keys only. The same
// panel serves the organization admin (its own organization) and the global
// administrator (any organization).
export function OrganizationAliasesPanel({
  config,
  csrf,
  organization,
  canManage,
}: {
  config: Config;
  csrf: string;
  organization: string;
  canManage: boolean;
}) {
  const [items, setItems] = useState<OrganizationAlias[]>([]);
  const [draft, setDraft] = useState<Draft | null>(null);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const request = useRef(0);
  const base = `/organizations/${encodeURIComponent(organization)}/model-aliases`;
  async function load() {
    const id = ++request.current;
    try {
      const v = await api<{ items: OrganizationAlias[] }>(base);
      if (id === request.current) setItems(v.items);
    } catch (e) {
      if (id === request.current) {
        setItems([]);
        setMessage((e as Error).message);
      }
    }
  }
  useEffect(() => {
    setDraft(null);
    setMessage("");
    void load();
  }, [organization, config.version]);
  // Targets are exact canonical models; the server checks the ceiling.
  const targets = config.models
    .filter(
      (m) => !m.alias_of && !m.follows && !m.disabled && !m.id.endsWith("/*"),
    )
    .map((m) => m.id);
  async function run(action: () => Promise<unknown>, done: string) {
    setBusy(true);
    setMessage("");
    try {
      await action();
      setMessage(done);
      setDraft(null);
      await load();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  function save() {
    if (!draft) return;
    const name = draft.id.trim();
    void run(
      () =>
        api(
          `${base}/${encodeURIComponent(name)}`,
          {
            method: "PUT",
            body: JSON.stringify({
              alias_of: draft.alias_of,
              disabled: draft.disabled,
              ...(draft.version ? { version: draft.version } : {}),
            }),
          },
          csrf,
        ),
      `Alias ${name} saved`,
    );
  }
  function remove(a: OrganizationAlias) {
    if (!window.confirm(`Delete the alias ${a.id}?`)) return;
    void run(
      () =>
        api(
          `${base}/${encodeURIComponent(a.id)}`,
          { method: "DELETE", body: JSON.stringify({ version: a.version }) },
          csrf,
        ),
      `Alias ${a.id} deleted`,
    );
  }
  return (
    <div
      className="panel identity-list"
      aria-label="Organization model aliases"
    >
      <div className="panel-head">
        <h3 aria-label="Model aliases">
          Model aliases
          <Help>
            Only keys of this organization's teams resolve these names, before
            the gateway-wide aliases. An alias grants nothing: a key calls it
            only when it may call the target model.
          </Help>
        </h3>
        {canManage && !draft && (
          <button
            className="identity-button primary"
            disabled={busy}
            onClick={() =>
              setDraft({ id: "", alias_of: targets[0] || "", disabled: false })
            }
          >
            <Plus size={16} /> Add alias
          </button>
        )}
      </div>

      {message && <div className="identity-message">{message}</div>}
      {draft && (
        <Modal
          title={draft.version ? `Edit ${draft.id}` : "New alias"}
          onClose={() => setDraft(null)}
          busy={busy}
        >
          {message && (
            <p role="alert" className="identity-message">
              {message}
            </p>
          )}
          <div className="identity-form">
            <div className="identity-grid">
              <label>
                Alias name
                <input
                  aria-label="Alias name"
                  value={draft.id}
                  disabled={!!draft.version}
                  maxLength={128}
                  onChange={(e) => setDraft({ ...draft, id: e.target.value })}
                />
              </label>
              <label>
                Target model
                <select
                  aria-label="Target model"
                  value={draft.alias_of}
                  onChange={(e) =>
                    setDraft({ ...draft, alias_of: e.target.value })
                  }
                >
                  {targets.map((m) => (
                    <option key={m} value={m}>
                      {m}
                    </option>
                  ))}
                </select>
              </label>
              <label className="identity-check-inline">
                <input
                  type="checkbox"
                  checked={draft.disabled}
                  onChange={(e) =>
                    setDraft({ ...draft, disabled: e.target.checked })
                  }
                />
                Disabled
              </label>
            </div>
            <div className="identity-form-foot">
              <span>Applies on the next request of every key of its teams</span>
              <button
                className="identity-button primary"
                disabled={busy || !draft.id.trim() || !draft.alias_of}
                onClick={save}
              >
                Save alias
              </button>
            </div>
          </div>
        </Modal>
      )}
      {items.length ? (
        <>
          <div className="identity-list-head">
            <span>ALIAS</span>
            <span>TARGET</span>
            <span>STATE</span>
            <span></span>
          </div>
          {items.map((a) => (
            <div className="identity-row" key={a.id}>
              <div>
                <strong>{a.id}</strong>
                {a.shadows && (
                  <small>Shadows the gateway alias of {a.shadows}</small>
                )}
              </div>
              <span>{a.alias_of}</span>
              <span>
                {a.serving
                  ? "Serving"
                  : a.disabled
                    ? "Disabled"
                    : a.problem || "Not serving"}
                {a.source === "yaml" ? " · YAML" : ""}
              </span>
              <span>
                {canManage && a.source !== "yaml" && (
                  <>
                    <button
                      className="identity-link"
                      disabled={busy}
                      aria-label={`Edit alias ${a.id}`}
                      onClick={() =>
                        setDraft({
                          id: a.id,
                          alias_of: a.alias_of,
                          disabled: a.disabled,
                          version: a.version,
                        })
                      }
                    >
                      Edit
                    </button>
                    <button
                      className="identity-link danger"
                      disabled={busy}
                      aria-label={`Delete alias ${a.id}`}
                      onClick={() => remove(a)}
                    >
                      Delete
                    </button>
                  </>
                )}
              </span>
            </div>
          ))}
        </>
      ) : (
        <div className="identity-row">
          <span>No organization aliases</span>
        </div>
      )}
    </div>
  );
}
