import "./latencyRouting.css";
import type { Model } from "./api";
import { Help } from "./Help";

const durationUnits: Record<string, number> = {
  ns: 1e-9,
  us: 1e-6,
  µs: 1e-6,
  ms: 1e-3,
  s: 1,
  m: 60,
  h: 3600,
};

/** Seconds in a Go duration such as 30s, 1m30s or 1500ms; NaN if invalid. */
export function goDurationSeconds(value: string): number {
  if (!/^(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+$/.test(value)) return NaN;
  let total = 0;
  for (const [, n, , unit] of value.matchAll(
    /(\d+(\.\d+)?)(ns|us|µs|ms|s|m|h)/g,
  ))
    total += Number(n) * durationUnits[unit];
  return total;
}

/** Capabilities an adaptive policy can order; the native Messages,
 * Responses and generateContent routes apply it with adaptive_routing_native.
 **/
const adaptiveCapabilities = [
  "chat",
  "embeddings",
  "moderations",
  "rerank",
  "messages",
  "responses",
  "generate_content",
];

/** Bounds mirror the server's adaptive routing validation. */
export function adaptiveRoutingError(model: Model): string {
  const p = model.adaptive_routing;
  if (!p) return "";
  const seconds = goDurationSeconds(p.cooldown);
  if (
    model.targets.length < 2 ||
    model.targets.some((t) => t.weight !== undefined) ||
    !model.capabilities?.some((c) => adaptiveCapabilities.includes(c))
  )
    return "Adaptive routing needs two or more targets without weights and a chat, embeddings, moderations, rerank, messages, responses or generate_content capability.";
  if (
    !Number.isInteger(p.history) ||
    p.history < 10 ||
    p.history > 1000 ||
    !Number.isInteger(p.failure_threshold) ||
    p.failure_threshold < 1 ||
    p.failure_threshold > 100 ||
    !(seconds >= 1 && seconds <= 600)
  )
    return "Adaptive routing needs history 10–1000, failure threshold 1–100 and a cooldown from 1s to 10m (for example 30s).";
  if (model.latency_routing || model.auto_route)
    return "Adaptive routing cannot combine with latency routing or automatic routing.";
  if (model.routing_strategy && model.routing_strategy !== "ordered")
    return "Adaptive routing cannot combine with another routing strategy.";
  return "";
}

export function ModelAdaptiveFields({
  model,
  enabled,
  onChange,
}: {
  model: Model;
  enabled: boolean;
  onChange: (model: Model) => void;
}) {
  const eligible =
    model.targets.length >= 2 &&
    model.capabilities?.some((c) => adaptiveCapabilities.includes(c)) &&
    model.targets.every((t) => t.weight === undefined);
  if (!eligible && !model.adaptive_routing) return null;
  const p = model.adaptive_routing;
  const error = adaptiveRoutingError(model);
  const set = (patch: Partial<NonNullable<Model["adaptive_routing"]>>) =>
    onChange({ ...model, adaptive_routing: { ...p!, ...patch } });
  return (
    <fieldset
      className="target-routing latency-policy"
      aria-label="Adaptive routing policy"
    >
      <legend>
        Adaptive routing
        <Help>
          Order targets by passive provider and key health: recent failures, a
          cooldown after consecutive failures, credential pools with every key
          cooling, requests in flight and header latency. It learns only from
          real traffic on this replica; no extra provider calls.
        </Help>
      </legend>
      {!enabled && (
        <small>
          {"Global adaptive routing disabled; stored policy is inactive"}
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
              adaptive_routing: e.target.checked
                ? { history: 50, failure_threshold: 3, cooldown: "30s" }
                : undefined,
            })
          }
        />
        Configure adaptive routing policy
      </label>
      {!eligible && (
        <p role="alert">
          Use at least two targets, an eligible capability and no target
          weights, or remove this policy before saving.
        </p>
      )}
      {p && (
        <>
          <label>
            Outcomes kept per target
            <input
              required
              type="number"
              min={10}
              max={1000}
              value={p.history}
              onChange={(e) => set({ history: Number(e.target.value) })}
            />
          </label>
          <label>
            Consecutive failures before cooldown
            <input
              required
              type="number"
              min={1}
              max={100}
              value={p.failure_threshold}
              onChange={(e) =>
                set({ failure_threshold: Number(e.target.value) })
              }
            />
          </label>
          <label>
            Cooldown duration
            <input
              required
              value={p.cooldown}
              onChange={(e) => set({ cooldown: e.target.value })}
            />
          </label>
          <Help>
            History 10–1000 outcomes; threshold 1–100; cooldown 1s–10m. After
            the cooldown one real request may try the target again.
          </Help>
          {error && <p role="alert">{error}</p>}
        </>
      )}
    </fieldset>
  );
}
