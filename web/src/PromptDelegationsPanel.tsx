import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import {
  promptAuthority,
  promptPublisherTeams,
  readPromptDelegationCatalog,
  readPromptDelegations,
  type PromptDelegation,
  type PromptDelegationCatalog,
  type PromptDelegationAction,
} from "./promptDelegations";
import "./promptDelegations.css";
const denied = new WeakSet<Config>();
export function PromptDelegationsPanel({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [catalog, setCatalog] = useState<PromptDelegationCatalog | null>(null),
    [draft, setDraft] = useState<PromptDelegation[]>([]),
    [busy, setBusy] = useState(false),
    [message, setMessage] = useState("");
  const signature = promptAuthority(config, csrf),
    current = useRef(signature),
    loaded = useRef(""),
    turn = useRef(0),
    abort = useRef<AbortController | null>(null);
  if (current.current !== signature) {
    current.current = signature;
    turn.current++;
    abort.current?.abort();
  }
  const writable =
    config.admin_role === "admin" &&
    can(config, "prompts:manage") &&
    !!config.features.prompt_delegation_management &&
    loaded.current === signature &&
    !!catalog?.access.write &&
    !denied.has(config);
  useEffect(() => {
    setCatalog(null);
    setDraft([]);
    if (config.admin_role === "admin") void load();
    return () => {
      turn.current++;
      abort.current?.abort();
    };
  }, [signature]);
  function fail(e: unknown) {
    const v = e as Error & { status?: number };
    if ([401, 403, 404].includes(v.status || 0)) {
      denied.add(config);
      setDraft([]);
      setCatalog(null);
    }
    setMessage(v.message || "Prompt policy unavailable.");
  }
  async function load() {
    const n = ++turn.current,
      c = new AbortController();
    abort.current?.abort();
    abort.current = c;
    setBusy(true);
    setMessage("");
    setDraft([]);
    try {
      const raw = await api<unknown>("/prompt-delegations", {
        signal: c.signal,
      });
      if (n !== turn.current || signature !== current.current) return;
      const value = readPromptDelegationCatalog(raw);
      if (!value)
        throw Error(
          "Prompt delegation catalog is unavailable or incompatible.",
        );
      loaded.current = signature;
      setCatalog(value);
      setDraft(
        value.effective.map((r) => ({ team: r.team, actions: [...r.actions] })),
      );
    } catch (e) {
      if (n === turn.current && !c.signal.aborted) fail(e);
    } finally {
      if (n === turn.current) setBusy(false);
    }
  }
  async function write(method: string, adopt = false) {
    if (!catalog || !writable || busy) return;
    if (adopt && !catalog.access.adopt) return;
    if (
      !catalog.access.publish &&
      method === "PUT" &&
      JSON.stringify(promptPublisherTeams(draft)) !==
        JSON.stringify(promptPublisherTeams(catalog.effective))
    ) {
      setMessage("Publication grant changes are read only.");
      return;
    }
    if (
      !catalog.access.publish &&
      method === "DELETE" &&
      JSON.stringify(promptPublisherTeams(catalog.effective)) !==
        JSON.stringify(promptPublisherTeams(catalog.declared))
    )
      return;
    const n = ++turn.current,
      c = new AbortController();
    abort.current?.abort();
    abort.current = c;
    setBusy(true);
    setMessage("");
    try {
      await api(
        "/prompt-delegations" + (adopt ? "/adopt-base" : ""),
        {
          method,
          signal: c.signal,
          body: JSON.stringify({
            version: catalog.version,
            expected_base_fingerprint: catalog.base_fingerprint,
            ...(method === "PUT" ? { prompt_delegations: draft } : {}),
          }),
        },
        csrf,
      );
      if (n !== turn.current || signature !== current.current) return;
      await load();
    } catch (e) {
      if (n === turn.current && !c.signal.aborted) fail(e);
    } finally {
      if (n === turn.current) setBusy(false);
    }
  }
  if (config.admin_role !== "admin") return null;
  const valid =
    !!catalog &&
    readPromptDelegations(
      draft,
      catalog.limits.max_teams,
      catalog.limits.max_actions,
    ) !== null;
  return (
    <section
      className="panel prompt-delegations-panel"
      aria-label="Prompt authoring delegations"
    >
      <div className="panel-head">
        <div>
          <h2 aria-label="Prompt authoring delegations">
            Prompt authoring delegations
            <Help>
              Explicit owner-team actions. Membership and a feature flag never
              grant a writer; plans, user role and custom ceilings still apply.
            </Help>
          </h2>
        </div>
        <button
          className="identity-button"
          disabled={busy}
          onClick={() => void load()}
        >
          Reload delegation policy
        </button>
      </div>
      {denied.has(config) && (
        <p role="alert">
          Access changed. Recheck permissions and reload the console to restore
          editing.
        </p>
      )}
      {message && <p role="alert">{message}</p>}
      {catalog && (
        <>
          <p>
            Source: {catalog.source} · configuration v{catalog.version}. Scoped
            writing{" "}
            {catalog.enabled.write ? "enabled" : "disabled (policy is staged)"},
            publication {catalog.enabled.publish ? "enabled" : "disabled"},
            management {catalog.enabled.management ? "enabled" : "read only"}.
          </p>
          {catalog.base_mismatch && (
            <p role="alert">
              Declared YAML changed. Review the declared and effective policies
              before adopting; scoped mutations remain denied while the base
              differs.
            </p>
          )}
          {!catalog.access.publish && (
            <p role="note">
              Publication grant changes are read only. Author and delete grants
              may be edited while preserving the existing publisher teams.
            </p>
          )}
          <details>
            <summary>Declared YAML and effective policy</summary>
            <pre>
              {JSON.stringify(
                { declared: catalog.declared, effective: catalog.effective },
                null,
                2,
              )}
            </pre>
          </details>
          <fieldset disabled={!writable || busy}>
            <div className="prompt-delegation-rows">
              {draft.map((row, index) => (
                <div className="prompt-delegation-row" key={index}>
                  <label>
                    Owner team ID
                    <input
                      disabled={
                        !catalog.access.publish &&
                        row.actions.includes("prompts:publish")
                      }
                      value={row.team}
                      onChange={(e) =>
                        setDraft(
                          draft.map((r, i) =>
                            i === index ? { ...r, team: e.target.value } : r,
                          ),
                        )
                      }
                      autoComplete="off"
                    />
                  </label>
                  <div className="prompt-delegation-rights">
                    {catalog.actions.map((action) => (
                      <label key={action}>
                        <input
                          type="checkbox"
                          disabled={
                            action === "prompts:publish" &&
                            !catalog.access.publish
                          }
                          checked={row.actions.includes(action)}
                          onChange={(e) =>
                            setDraft(
                              draft.map((r, i) =>
                                i === index
                                  ? {
                                      ...r,
                                      actions: e.target.checked
                                        ? [
                                            ...r.actions,
                                            action as PromptDelegationAction,
                                          ]
                                        : r.actions.filter((a) => a !== action),
                                    }
                                  : r,
                              ),
                            )
                          }
                        />
                        {action}
                      </label>
                    ))}
                  </div>
                  <button
                    type="button"
                    className="identity-button"
                    disabled={
                      !catalog.access.publish &&
                      row.actions.includes("prompts:publish")
                    }
                    onClick={() =>
                      setDraft(draft.filter((_, i) => i !== index))
                    }
                  >
                    Remove delegation row {index + 1}
                  </button>
                </div>
              ))}
            </div>
            <button
              type="button"
              className="identity-button"
              disabled={draft.length >= catalog.limits.max_teams}
              onClick={() => setDraft([...draft, { team: "", actions: [] }])}
            >
              Add prompt team delegation
            </button>
          </fieldset>
          {!valid && (
            <p role="status">
              Use unique admitted team IDs and only the published actions. Empty
              action lists grant nothing.
            </p>
          )}
          <div className="prompt-delegation-buttons">
            <button
              className="identity-button primary"
              disabled={!writable || busy || !valid || catalog.base_mismatch}
              onClick={() => void write("PUT")}
            >
              Save prompt delegations
            </button>
            <button
              className="identity-button"
              disabled={
                !writable ||
                busy ||
                catalog.override === null ||
                catalog.base_mismatch ||
                (!catalog.access.publish &&
                  JSON.stringify(promptPublisherTeams(catalog.effective)) !==
                    JSON.stringify(promptPublisherTeams(catalog.declared)))
              }
              onClick={() => {
                if (
                  window.confirm(
                    "Revert prompt delegations to the adopted YAML base? This can withdraw authoring or publication rights.",
                  )
                )
                  void write("DELETE");
              }}
            >
              Revert prompt delegations
            </button>
            {catalog.base_mismatch && (
              <button
                className="identity-button"
                disabled={!writable || busy || !catalog.access.adopt}
                onClick={() => {
                  if (
                    window.confirm(
                      "Adopt the reviewed declared YAML prompt delegations?",
                    )
                  )
                    void write("POST", true);
                }}
              >
                Adopt reviewed prompt YAML
              </button>
            )}
          </div>
        </>
      )}
    </section>
  );
}
