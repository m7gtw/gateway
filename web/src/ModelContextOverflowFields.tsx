import "./latencyRouting.css";
import type { Model } from "./api";
import { Help } from "./Help";

export type ContextOverflowPolicy = {
  escalate?: boolean;
  truncate?: boolean;
  summarize_model?: string;
  summary_max_tokens?: number;
  target_percent?: number;
};

const textAlias = (m: Model) =>
  (m.capabilities?.length ? m.capabilities : ["chat"]).some((c) =>
    ["chat", "messages", "responses"].includes(c),
  );

/** Mirrors the server's context_overflow validation. */
export function contextOverflowError(model: Model, models: Model[]): string {
  const p = model.context_overflow;
  if (!p) return "";
  if (!textAlias(model) || model.auto_route)
    return "Context overflow needs a chat, messages or responses alias that is not auto-routed.";
  if (!model.targets.some((t) => (t.max_input_tokens ?? 0) > 0))
    return "Context overflow needs max_input_tokens on the targets.";
  const int = (v: number | undefined, lo: number, hi: number) =>
    v === undefined || (Number.isInteger(v) && v >= lo && v <= hi);
  if (!int(p.target_percent, 10, 100))
    return "Window share must be from 10 to 100 percent.";
  if (!p.summarize_model) {
    if (p.summary_max_tokens !== undefined)
      return "A summary size needs a summarize model.";
    return "";
  }
  if (!int(p.summary_max_tokens, 64, 4096))
    return "Summary size must be from 64 to 4096 tokens.";
  const s = models.find((m) => m.id === p.summarize_model);
  if (
    !s ||
    s.id === model.id ||
    s.disabled ||
    !(s.capabilities?.length ? s.capabilities : ["chat"]).includes("chat")
  )
    return "The summarize model must be another chat alias.";
  if (s.context_overflow?.summarize_model)
    return "The summarize model must not summarize itself.";
  return "";
}

export function ModelContextOverflowFields({
  model,
  models,
  enabled,
  onChange,
}: {
  model: Model;
  models: Model[];
  enabled: boolean;
  onChange: (model: Model) => void;
}) {
  const eligible = textAlias(model) && !model.auto_route;
  if (!eligible && !model.context_overflow) return null;
  const p = model.context_overflow;
  const error = contextOverflowError(model, models);
  const set = (patch: Partial<ContextOverflowPolicy>) => {
    const next: ContextOverflowPolicy = { ...p, ...patch };
    for (const key of Object.keys(next) as (keyof ContextOverflowPolicy)[])
      if (next[key] === undefined || next[key] === "") delete next[key];
    onChange({ ...model, context_overflow: next });
  };
  const summarizers = models.filter(
    (m) =>
      m.id !== model.id &&
      !m.disabled &&
      (m.capabilities?.length ? m.capabilities : ["chat"]).includes("chat"),
  );
  const number = (v: string) => (v === "" ? undefined : Number(v));
  return (
    <fieldset
      className="target-routing latency-policy"
      aria-label="Context overflow policy"
    >
      <legend>
        Context overflow
        <Help>
          When a request is clearly larger than the targets&apos; declared
          maximum input tokens: move it to a target that fits, drop the oldest
          turns (system prompt and tool calls with their results kept), or
          replace them with a summary from another alias, billed to the caller.
          Otherwise it is refused. X-Gateway-Context-Overflow says what was
          done.
        </Help>
      </legend>
      {!enabled && (
        <small>
          {
            "Context overflow disabled (context_overflow); stored policy is inactive"
          }
        </small>
      )}
      <label>
        <input
          type="checkbox"
          checked={Boolean(p)}
          disabled={!eligible && !p}
          onChange={(e) =>
            onChange({
              ...model,
              context_overflow: e.target.checked ? {} : undefined,
            })
          }
        />
        Decide oversized requests for this alias
      </label>
      {p && (
        <>
          <label>
            <input
              type="checkbox"
              checked={p.escalate !== false}
              onChange={(e) =>
                set({ escalate: e.target.checked ? undefined : false })
              }
            />
            Move to a larger target that fits
          </label>
          <label>
            <input
              type="checkbox"
              checked={Boolean(p.truncate)}
              onChange={(e) =>
                set({ truncate: e.target.checked ? true : undefined })
              }
            />
            Drop the oldest turns
          </label>
          <label>
            Summarize the oldest turns with
            <select
              aria-label="Summarize model"
              value={p.summarize_model ?? ""}
              onChange={(e) =>
                set({
                  summarize_model: e.target.value || undefined,
                  ...(e.target.value ? {} : { summary_max_tokens: undefined }),
                })
              }
            >
              <option value="">Do not summarize</option>
              {summarizers.map((m) => (
                <option key={m.id} value={m.id}>
                  {m.id}
                </option>
              ))}
            </select>
          </label>
          {p.summarize_model && (
            <label>
              Summary size (tokens)
              <input
                type="number"
                min={64}
                max={4096}
                placeholder="512"
                value={p.summary_max_tokens ?? ""}
                onChange={(e) =>
                  set({ summary_max_tokens: number(e.target.value) })
                }
              />
            </label>
          )}
          <label>
            Window share after compression (%)
            <input
              type="number"
              min={10}
              max={100}
              placeholder="80"
              value={p.target_percent ?? ""}
              onChange={(e) => set({ target_percent: number(e.target.value) })}
            />
          </label>
          <Help>
            Order: move, then drop, then summarize (with both chosen, dropping
            wins). The estimate is below the real token count, so the share
            leaves room. A summary is a request of the caller&apos;s key to that
            alias: its budget, rate limits and logs see it.
          </Help>
          {error && <p role="alert">{error}</p>}
        </>
      )}
    </fieldset>
  );
}
