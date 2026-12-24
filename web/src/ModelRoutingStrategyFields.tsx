import { policyEnum } from "./policyConstraints.ts";
import type { Model } from "./api";
import { Help } from "./Help";

const strategies: Record<string, string> = {
  ordered: "Declared order (first target, then fallbacks)",
  cost: "Cheapest resolved price first",
  least_busy: "Fewest in-flight requests first",
};

// Strategy that orders targets for each request; fallbacks still follow.
export function ModelRoutingStrategyFields({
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
    !model.latency_routing &&
    !model.adaptive_routing &&
    !model.auto_route &&
    model.targets.every((t) => t.weight === undefined);
  const value =
    model.routing_strategy || policyEnum("models[].routing_strategy").default!;
  if (!eligible && value === "ordered") return null;
  return (
    <fieldset className="target-routing" aria-label="Routing strategy">
      <legend>
        Routing strategy
        <Help>
          Cost uses the price book and published catalogs; targets without a
          price go last. Least busy counts requests in flight in this process.
          Responses always keep the declared order.
        </Help>
      </legend>
      {!enabled && (
        <small>
          {"Routing strategies disabled; the stored strategy is inactive"}
        </small>
      )}
      <label>
        Strategy
        <select
          value={value}
          onChange={(e) =>
            onChange({
              ...model,
              routing_strategy:
                e.target.value === "ordered"
                  ? undefined
                  : (e.target.value as Model["routing_strategy"]),
            })
          }
        >
          {policyEnum("models[].routing_strategy").values.map((id) => (
            <option key={id} value={id}>
              {strategies[id]}
            </option>
          ))}
        </select>
      </label>
      {!eligible && (
        <p role="alert">
          Use at least two targets without weights, latency routing or auto
          routing, or go back to the declared order before saving.
        </p>
      )}
    </fieldset>
  );
}
