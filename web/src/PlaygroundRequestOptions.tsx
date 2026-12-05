import { useEffect, useRef, useState } from "react";
import type { Config } from "./api";
import { PlaygroundError } from "./playgroundProtocol";
import {
  listVectorStores,
  requestOptionsView,
  type VectorStore,
} from "./playgroundOptionsWire";

// The request options chosen for the next sends.
export type RequestOptions = {
  guardrails: string[];
  tags: Record<string, string>;
  vectorStore: VectorStore | null;
  vectorResults: number;
};
export const emptyRequestOptions: RequestOptions = {
  guardrails: [],
  tags: {},
  vectorStore: null,
  vectorResults: 3,
};

export function requestOptionsAvailable(config: Config) {
  const f = config.features;
  const view = requestOptionsView(
    (config as unknown as Record<string, unknown>).playground_request_options,
  );
  return {
    enabled: Boolean(f.playground && f.playground_request_options && view),
    view,
    vectorStores: Boolean(f.vector_stores),
  };
}

export function PlaygroundRequestOptions({
  available,
  model,
  gatewayKey,
  disabled,
  value,
  onChange,
  session,
}: {
  available: ReturnType<typeof requestOptionsAvailable>;
  model: string;
  gatewayKey: string;
  disabled: boolean;
  value: RequestOptions;
  onChange: (v: RequestOptions) => void;
  session: number;
}) {
  const [stores, setStores] = useState<VectorStore[] | null>(null);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const abort = useRef<AbortController | null>(null);
  useEffect(() => {
    abort.current?.abort();
    setStores(null);
    setError("");
    setLoading(false);
  }, [session, gatewayKey]);
  useEffect(() => () => abort.current?.abort(), []);
  const view = available.view!;
  // Only guardrails that apply to the alias are offered.
  const guardrails = view.guardrails.filter(
    (g) => !g.models.length || g.models.includes(model.trim()),
  );
  useEffect(() => {
    const ids = new Set(guardrails.map((g) => g.id));
    if (value.guardrails.some((id) => !ids.has(id)))
      onChange({
        ...value,
        guardrails: value.guardrails.filter((id) => ids.has(id)),
      });
  }, [model]);
  const tagNames = Object.keys(view.tags).sort().slice(0, 8);
  async function loadStores() {
    abort.current?.abort();
    const a = new AbortController();
    abort.current = a;
    setLoading(true);
    setError("");
    try {
      const list = await listVectorStores(gatewayKey.trim(), a.signal);
      if (!a.signal.aborted) setStores(list);
    } catch (e) {
      if (!a.signal.aborted)
        setError(
          e instanceof PlaygroundError
            ? e.message
            : "Vector stores unavailable.",
        );
    } finally {
      if (!a.signal.aborted) setLoading(false);
    }
  }
  return (
    <fieldset
      className="playground-parameters playground-request-options"
      disabled={disabled}
    >
      <legend>Request options</legend>
      {guardrails.length > 0 && (
        <div className="playground-tool-mcp">
          <strong>Add guardrails</strong>
          {guardrails.map((g) => (
            <label key={g.id} className="playground-check">
              <input
                type="checkbox"
                checked={value.guardrails.includes(g.id)}
                onChange={(e) =>
                  onChange({
                    ...value,
                    guardrails: e.target.checked
                      ? [...value.guardrails, g.id].slice(0, 8)
                      : value.guardrails.filter((id) => id !== g.id),
                  })
                }
              />
              {g.name} ({g.mode}, {g.stages.join(" and ")})
            </label>
          ))}
          <p className="muted">
            Sent as X-Gateway-Add-Guardrails. They run in addition to the
            guardrails that already apply; the gateway checks the key's team.
          </p>
        </div>
      )}
      {tagNames.map((name) => (
        <div key={name} className="playground-prompt-variable">
          <label htmlFor={`playground-tag-${name}`}>Tag {name}</label>
          <select
            id={`playground-tag-${name}`}
            value={value.tags[name] ?? ""}
            onChange={(e) =>
              onChange({
                ...value,
                tags: { ...value.tags, [name]: e.target.value },
              })
            }
          >
            <option value="">Not set</option>
            {view.tags[name].map((v) => (
              <option key={v} value={v}>
                {v}
              </option>
            ))}
          </select>
        </div>
      ))}
      {available.vectorStores && (
        <div className="playground-tool-mcp">
          <strong>Vector store context</strong>
          {stores === null ? (
            <button
              type="button"
              className="identity-button"
              disabled={!gatewayKey.trim() || loading}
              onClick={() => void loadStores()}
            >
              Load vector stores
            </button>
          ) : stores.length === 0 ? (
            <p className="muted" role="status">
              This key may not search any vector store.
            </p>
          ) : (
            <>
              <label htmlFor="playground-vector-store">Vector store</label>
              <select
                id="playground-vector-store"
                value={value.vectorStore?.id ?? ""}
                onChange={(e) =>
                  onChange({
                    ...value,
                    vectorStore:
                      stores.find((s) => s.id === e.target.value) ?? null,
                  })
                }
              >
                <option value="">None</option>
                {stores.map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.name}
                  </option>
                ))}
              </select>
              <label htmlFor="playground-vector-results">Passages</label>
              <input
                id="playground-vector-results"
                type="number"
                min={1}
                max={20}
                value={value.vectorResults}
                onChange={(e) =>
                  onChange({
                    ...value,
                    vectorResults: Math.min(
                      20,
                      Math.max(1, Number(e.target.value) || 1),
                    ),
                  })
                }
              />
              <p className="muted">
                Each message is searched first; the passages found are added to
                the system prompt of that request.
              </p>
            </>
          )}
          {error && (
            <p className="form-error" role="status">
              {error}
            </p>
          )}
        </div>
      )}
      {!guardrails.length && !tagNames.length && !available.vectorStores && (
        <p className="muted">
          No guardrail, tag or vector store is available to this session.
        </p>
      )}
    </fieldset>
  );
}
