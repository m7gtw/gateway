import type { Config } from "./api";
import { can } from "./api";
import {
  formatUSD,
  type ChargeLine,
  type PlaygroundCost,
} from "./playgroundCost";
import { smallUSD } from "./format";

// costLookupContext is what the cost resolver may use from the console
// session: the flags and whether this role may read valuation records.
export function costLookupContext(config: Config) {
  return {
    enabled: Boolean(
      config.features.playground && config.features.playground_message_cost,
    ),
    features: config.features,
    canReadValuation: can(config, "analytics:read"),
    // The direct lookup reads the request record (logs:read).
    canReadRequests: can(config, "logs:read"),
    // Show each send's charge line.
    details: Boolean(
      config.features.playground && config.features.playground_cost_details,
    ),
  };
}

// valuationModel is the model name the usage record carries for an alias:
// a client alias of a canonical model (model_aliases) records the canonical.
export function valuationModel(config: Config, alias: string) {
  const entry = config.models.find((m) => m.id === alias);
  return entry?.alias_of || alias;
}

export function PlaygroundCostLabel({
  cost,
  bare = false,
}: {
  cost?: PlaygroundCost | null;
  // bare drops the "Cost:" prefix where a label already names the value.
  bare?: boolean;
}) {
  if (!cost) return null;
  const prefix = bare ? "" : "Cost: ";
  if (cost.state === "pending")
    return <span className="playground-cost muted">{prefix}looking up…</span>;
  if (cost.state === "known")
    return (
      <span
        className="playground-cost"
        title={
          cost.source === "header"
            ? "Valued by the gateway (X-Gateway-Cost-USD)"
            : cost.source === "stream"
              ? "Valued by the gateway (in-band on the stream)"
              : "Valued by the gateway (valuation record)"
        }
      >
        {prefix}
        {smallUSD(Number(cost.amountUSD))}
        {cost.estimated && (
          <>
            {" "}
            <EstimatedCost basis={cost.basis} />
          </>
        )}
        <ChargeLines lines={cost.lines} />
      </span>
    );
  return (
    <span className="playground-cost muted">
      {prefix}unknown, {cost.reason}
      <ChargeLines lines={cost.lines} />
    </span>
  );
}

export function EstimatedCost({ basis }: { basis?: string }) {
  return (
    <span className="tag" title={basis || "Estimated by the gateway"}>
      estimated
    </span>
  );
}

// ChargeLines lists each provider send of a retried or fallen-back request
// (shown with playground_cost_details).
function ChargeLines({ lines }: { lines?: ChargeLine[] }) {
  if (!lines?.length) return null;
  return (
    <span className="playground-charge-lines" aria-label="Charge lines">
      {lines.map((l) => (
        <span key={l.attempt}>
          Send {l.attempt}
          {l.final ? " (final)" : ""}: {l.provider}/{l.model}, {l.outcome}
          {l.status !== undefined ? ` ${l.status}` : ""},{" "}
          {l.amountUSD !== undefined
            ? formatUSD(l.amountUSD)
            : `unknown (${l.reason ?? l.state})`}
        </span>
      ))}
    </span>
  );
}
