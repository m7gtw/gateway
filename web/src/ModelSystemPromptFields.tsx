import { useEffect, useRef, useState } from "react";
import { api, type SystemPromptPolicy } from "./api";
import type { SystemPromptDefinition } from "./parameterCatalog";
import { isPromptInventory } from "./promptReadGuards";
import type { PromptInventory } from "./promptRegistry";
import { Help } from "./Help";
export function ModelSystemPromptFields({
  value,
  definition,
  writable,
  inventoryAllowed,
  enabled,
  busy,
  authority,
  onChange,
}: {
  value?: SystemPromptPolicy;
  definition: SystemPromptDefinition | null;
  writable: boolean;
  inventoryAllowed: boolean;
  enabled: boolean;
  busy: boolean;
  authority: string;
  onChange: (v?: SystemPromptPolicy) => void;
}) {
  const [offset, setOffset] = useState(0),
    [revision, setRevision] = useState(0),
    [inventory, setInventory] = useState<PromptInventory | null>(null),
    [error, setError] = useState("");
  const latest = useRef(authority);
  latest.current = authority;
  const generation = useRef(0);
  const allowed =
    inventoryAllowed && writable && !!definition && value !== undefined;
  useEffect(() => {
    const turn = ++generation.current,
      owner = authority,
      abort = new AbortController();
    setInventory(null);
    setError("");
    if (!allowed) return () => abort.abort();
    api<unknown>(`/prompts?offset=${offset}`, { signal: abort.signal })
      .then((raw) => {
        if (
          abort.signal.aborted ||
          latest.current !== owner ||
          generation.current !== turn
        )
          return;
        if (!isPromptInventory(raw))
          throw new Error("Prompt inventory metadata is invalid.");
        setInventory(raw);
      })
      .catch((cause) => {
        if (
          !abort.signal.aborted &&
          latest.current === owner &&
          generation.current === turn
        )
          setError((cause as Error).message);
      });
    return () => {
      abort.abort();
      generation.current++;
    };
  }, [authority, allowed, offset, revision]);
  const blocked = busy || !writable || !definition;
  const entries =
    inventory?.items.filter(
      (p) =>
        p.owner_active &&
        !p.deleted &&
        !p.disabled &&
        !p.base_changed &&
        Number.isSafeInteger(p.published_revision) &&
        Number(p.published_revision) > 0,
    ) || [];
  return (
    <fieldset
      className="model-system-prompt-fields"
      aria-label="Mandatory system prompt"
      disabled={blocked}
    >
      <legend>
        Mandatory system prompt
        <Help>
          Only Chat aliases are supported. Semantic answer caching is bypassed.
          The authenticated caller must belong to the owner team.
        </Help>
      </legend>
      <label className="checkbox-label">
        <input
          type="checkbox"
          checked={value !== undefined}
          onChange={(e) =>
            onChange(
              e.target.checked
                ? {
                    prompt_id: "",
                    owner_team: "",
                    revision: definition?.revision.minimum ?? 0,
                  }
                : undefined,
            )
          }
        />
        Bind this alias to a registry publication
      </label>
      {!enabled && (
        <small>
          System prompt enforcement is disabled; a configured policy fails
          closed before provider and cache.
        </small>
      )}
      {!writable && value && <p role="status">This binding is read only.</p>}
      {value && (
        <>
          <div className="model-system-prompt-grid">
            <label>
              Prompt ID
              <input
                value={value.prompt_id}
                onChange={(e) =>
                  onChange({ ...value, prompt_id: e.target.value })
                }
              />
            </label>
            <label>
              Prompt owner team
              <input
                value={value.owner_team}
                onChange={(e) =>
                  onChange({ ...value, owner_team: e.target.value })
                }
              />
            </label>
            <label>
              Published prompt revision
              <input
                type="number"
                min={definition?.revision.minimum}
                max={definition?.revision.maximum}
                step="1"
                value={value.revision || ""}
                onChange={(e) =>
                  onChange({
                    ...value,
                    revision:
                      e.target.value === "" ? 0 : Number(e.target.value),
                  })
                }
              />
            </label>
            <label>
              <span className="model-label-text">
                Instruction position
                <Help>
                  Replace removes client system/developer instructions. Prepend
                  retains them after the mandatory messages and offers weaker
                  conflict handling. Neither mode guarantees model obedience or
                  secrecy. Publication, revision, owner activity and static
                  system-only content are checked on every inference; staging
                  this reference does not certify availability.
                </Help>
              </span>
              <select
                aria-label="Instruction position"
                value={value.position ?? definition?.position.default ?? ""}
                onChange={(e) =>
                  onChange({
                    ...value,
                    position: e.target.value as SystemPromptPolicy["position"],
                  })
                }
              >
                {definition?.position.values.map((p) => (
                  <option key={p} value={p}>
                    {p}
                  </option>
                ))}
              </select>
            </label>
          </div>
          {allowed && (
            <section>
              <label>
                Published registry prompt
                <select
                  value=""
                  onChange={(e) => {
                    const p = entries.find((p) => p.id === e.target.value);
                    if (p && p.published_revision)
                      onChange({
                        ...value,
                        prompt_id: p.id,
                        owner_team: p.team,
                        revision: p.published_revision,
                      });
                  }}
                >
                  <option value="">Choose from this inventory page</option>
                  {entries.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.name} · {p.team} · revision {p.published_revision}
                    </option>
                  ))}
                </select>
              </label>
              <Help>
                Publication metadata only. Content is not fetched here; a
                published prompt may still be unsuitable for the static
                system-only profile.
              </Help>
              <div className="model-system-prompt-actions">
                <button
                  type="button"
                  className="identity-button"
                  onClick={() => setRevision((v) => v + 1)}
                >
                  Reload prompt inventory
                </button>
                <button
                  type="button"
                  className="identity-button"
                  disabled={offset === 0}
                  onClick={() => setOffset(Math.max(0, offset - 50))}
                >
                  Previous prompts
                </button>
                <button
                  type="button"
                  className="identity-button"
                  disabled={!inventory?.has_more}
                  onClick={() => setOffset(inventory?.next_offset || 0)}
                >
                  Next prompts
                </button>
              </div>
            </section>
          )}
          {!inventoryAllowed && writable && (
            <p>
              Registry inventory is unavailable; enter the reference by hand.
            </p>
          )}
          {error && <p role="status">{error}</p>}
        </>
      )}
    </fieldset>
  );
}
