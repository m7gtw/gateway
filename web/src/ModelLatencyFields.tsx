import { managedPolicy, managedPreset, managedRange } from "./managedPolicy.ts";
import "./latencyRouting.css";
import type { Model } from "./api";
import { Help } from "./Help";

export function ModelLatencyFields({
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
    model.capabilities?.some((c) =>
      ["chat", "embeddings", "moderations", "rerank"].includes(c),
    ) &&
    model.targets.every((t) => t.weight === undefined);
  if (!eligible && !model.latency_routing) return null;
  return (
    <fieldset
      className="target-routing latency-policy"
      aria-label="Latency routing policy"
    >
      <legend>
        Passive latency routing
        <Help>
          Prefer recent response-header latency for text Chat, embeddings,
          moderations and rerank. This is process-local; tools, streams, media
          and state keep their existing routing. No extra provider calls.
        </Help>
      </legend>
      {!enabled && (
        <small>
          {"Global latency routing disabled; stored policy is inactive"}
        </small>
      )}
      <label>
        <input
          type="checkbox"
          checked={Boolean(model.latency_routing)}
          disabled={!eligible && !model.latency_routing}
          onChange={(e) =>
            onChange({
              ...model,
              latency_routing: e.target.checked
                ? {
                    max_age: managedPreset("models[].latency_routing.max_age"),
                    probe_every: Number(
                      managedPreset("models[].latency_routing.probe_every"),
                    ),
                  }
                : undefined,
            })
          }
        />
        Configure latency routing policy
      </label>
      {!eligible && (
        <p role="alert">
          Use at least two targets, an eligible capability and no target
          weights, or remove this policy before saving.
        </p>
      )}
      {model.latency_routing && (
        <>
          <label>
            Maximum sample age
            <input
              required
              value={model.latency_routing.max_age}
              onChange={(e) =>
                onChange({
                  ...model,
                  latency_routing: {
                    ...model.latency_routing!,
                    max_age: e.target.value,
                  },
                })
              }
            />
          </label>
          <label>
            Probe every N selections
            <input
              required
              type="number"
              min={Number(
                managedPolicy("models[].latency_routing.probe_every").minimum,
              )}
              max={Number(
                managedPolicy("models[].latency_routing.probe_every").maximum,
              )}
              value={model.latency_routing.probe_every}
              onChange={(e) =>
                onChange({
                  ...model,
                  latency_routing: {
                    ...model.latency_routing!,
                    probe_every: Number(e.target.value),
                  },
                })
              }
            />
          </label>
          <Help>
            Age {managedRange("models[].latency_routing.max_age")}; interval{" "}
            {managedRange("models[].latency_routing.probe_every")} selections.
            Probes are ordinary authorized requests, not additional health
            checks. Unknown samples are never zero latency.
          </Help>
        </>
      )}
    </fieldset>
  );
}
