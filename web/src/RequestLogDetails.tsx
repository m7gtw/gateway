import type { RequestIdentity, RequestLogValuation } from "./api";
import { formatUSD, smallUSD } from "./format";

export function IdentityValue({ id, name }: { id?: string; name?: string }) {
  return id ? (
    <span title={id}>{name || id}</span>
  ) : (
    <span className="muted">Not recorded</span>
  );
}

export function RequestIdentityFields({
  identity,
  label = "Request identity",
}: {
  identity: RequestIdentity;
  label?: string;
}) {
  const fields = [
    ["Organization", identity.organization_id, identity.organization_name],
    ["Team", identity.team, identity.team_name],
    ["Project", identity.project_id, identity.project_name],
    ["Key", identity.key_id],
    [
      "Owner",
      identity.owner_kind && identity.owner_id
        ? `${identity.owner_kind}:${identity.owner_id}`
        : identity.owner_id,
      identity.owner_name,
    ],
    ["Created by", identity.created_by, identity.created_by_name],
    ["Principal", identity.principal],
  ];
  return (
    <section className="request-identity" aria-label={label}>
      {fields.map(([field, id, name]) => (
        <div className="detail" key={field}>
          <span>{field}</span>
          <div>
            <IdentityValue id={id} name={name} />
          </div>
        </div>
      ))}
    </section>
  );
}

export function CostStateChip({
  state,
  title,
}: {
  state: string;
  title?: string;
}) {
  return (
    <span className="trace-chip" title={title}>
      {state[0]?.toUpperCase()}
      {state.slice(1)}
    </span>
  );
}

const basisLabels: Record<string, string> = {
  nearest_field_estimate:
    "Nearest published price field (nearest_field_estimate)",
  token_count_estimate: "Estimated token count (token_count_estimate)",
  higher_of_disagreeing: "Highest of compared sources",
};

export function RequestCost({
  valuation,
}: {
  valuation?: RequestLogValuation;
}) {
  const basis = [
    ...new Set(
      [valuation?.reason, ...(valuation?.basis ?? []), valuation?.price_rule]
        .filter((value): value is string => !!value)
        .map((value) => basisLabels[value] ?? value),
    ),
  ].join(" · ");
  const amount = valuation?.amount_usd;
  return (
    <section aria-label="Cost">
      <div className="detail">
        <span>Cost</span>
        <div>
          <strong title={amount !== undefined ? formatUSD(amount) : undefined}>
            {amount !== undefined ? smallUSD(Number(amount)) : "Unavailable"}
          </strong>
          {valuation?.state && (
            <CostStateChip state={valuation.state} title={basis || undefined} />
          )}
        </div>
      </div>
      {basis && (
        <div className="detail">
          <span>Valuation basis</span>
          <div>{basis}</div>
        </div>
      )}
      {valuation?.rate_snapshot_id && (
        <div className="detail">
          <span>
            {valuation.revalued ? "Revalued price version" : "Price version"}
          </span>
          <div>
            <IdentityValue id={valuation.rate_snapshot_id} />
          </div>
        </div>
      )}
      {valuation?.original_rate_snapshot_id && (
        <div className="detail">
          <span>Original price version</span>
          <div>
            <IdentityValue id={valuation.original_rate_snapshot_id} />
          </div>
        </div>
      )}
    </section>
  );
}
