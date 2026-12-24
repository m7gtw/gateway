import { useRecordColumns } from "./DataResourceList";
import type { ReactNode } from "react";
import { ListToolbar } from "./ListToolbar";
import { RowMenu } from "./RowMenu";
import { Help } from "./Help";
import { moneyScope } from "./QuotaScopes";
import {
  budgetPeriodLabel,
  quotaUTCTime,
  extendedBudgetPeriod,
  lifetimeBudgetPeriod,
} from "./QuotaCalendar.ts";
import type {
  QuotaCatalog,
  QuotaLedger,
  QuotaPolicy,
  QuotaStatus,
} from "./QuotaTypes";
import { quotaSubjectText } from "./QuotaTypes";
import {
  quotaAmount,
  quotaCount,
  quotaTime,
  quotaLedgerAmount,
  quotaPhysicalCount,
  quotaImageCeilingWarning,
} from "./QuotaHelpers";

export function QuotaStatusTable({ status }: { status: QuotaStatus | null }) {
  return (
    <section className="panel quota-section" aria-label="Current quota usage">
      <div className="quota-section-head">
        <div>
          <h2 aria-label="Current quota usage">
            Current quota usage
            <Help>
              Reserved and settled consumption in current UTC windows or a
              nonresetting lifetime balance. Unknown outcomes keep their
              reservation. This is not provider spend or an invoice.
            </Help>
          </h2>
        </div>
        <span className="quota-timestamp">
          Observed {quotaTime(status?.observed_at)}
        </span>
      </div>
      {!status ? (
        <p>Current usage unavailable.</p>
      ) : !status.items.length ? (
        <p>No active quota windows to display.</p>
      ) : (
        <div className="quota-window-grid">
          {status.items.map((item) => (
            <article
              className="quota-window"
              key={`${item.id}/${item.subject}/${item.subject_id}/${item.client || ""}`}
            >
              <h3>{item.id}</h3>
              {item.budget_usd !== undefined &&
                (!status.budget_enabled ? (
                  <p className="quota-timestamp">
                    Historical observation · USD budget enforcement is disabled.
                    Remaining balance is not an active allowance.
                  </p>
                ) : (item.subject === "global" &&
                    status.global_budget_limits_enabled === false) ||
                  (item.subject === "provider" &&
                    status.provider_budget_limits_enabled === false) ? (
                  <p className="quota-timestamp">
                    Admission blocked · this monetary scope is disabled while
                    USD budgets are enabled. Observed balance does not permit
                    admission.
                  </p>
                ) : extendedBudgetPeriod(item.budget_period) &&
                  status.calendar_budget_periods_enabled === false ? (
                  <p className="quota-timestamp">
                    Admission blocked · calendar budget enforcement is disabled
                    while USD budgets are enabled. Observed balance does not
                    permit admission.
                  </p>
                ) : lifetimeBudgetPeriod(item.budget_period) &&
                  status.lifetime_budget_limits_enabled === false ? (
                  <p className="quota-timestamp">
                    Admission blocked · lifetime budget enforcement is disabled
                    while USD budgets are enabled. Observed balance does not
                    permit admission.
                  </p>
                ) : null)}
              {item.soft_budget && (
                <span className="quota-timestamp">
                  Soft budget · alerts only for USD
                </span>
              )}
              <code>
                {item.subject}: {item.subject_id}
                {item.client ? ` · client ${item.client}` : ""}
              </code>
              <dl className="quota-window-metrics">
                {!moneyScope(item.subject) && (
                  <>
                    <div>
                      <dt>Token allowance</dt>
                      <dd>
                        {item.tpm === undefined
                          ? "Not configured"
                          : `${quotaCount(item.tpm)} / min`}
                      </dd>
                    </div>
                    <div>
                      <dt>Tokens consumed / remaining</dt>
                      <dd>
                        {item.tpm === undefined
                          ? "Not applicable"
                          : `${quotaCount(item.tokens_used)} / ${quotaCount(item.tokens_remaining)}`}
                      </dd>
                    </div>
                    <div>
                      <dt>Minute resets</dt>
                      <dd>
                        {item.tpm === undefined
                          ? "Not applicable"
                          : quotaTime(item.minute_resets_at)}
                      </dd>
                    </div>
                  </>
                )}
                {item.tpd !== undefined && (
                  <div>
                    <dt>Tokens today / remaining</dt>
                    <dd>
                      {`${quotaCount(item.tokens_day_used)} / ${quotaCount(item.tokens_day_remaining)} of ${quotaCount(item.tpd)} · resets ${quotaTime(item.day_resets_at)}`}
                    </dd>
                  </div>
                )}
                <div>
                  <dt>
                    {item.temporary_budget_increase
                      ? "Base budget allowance"
                      : "Budget allowance"}
                  </dt>
                  <dd>
                    {item.budget_usd === undefined
                      ? "Not configured"
                      : `${quotaAmount(item.budget_usd)} / ${budgetPeriodLabel(item.budget_period)}`}
                  </dd>
                </div>
                <div>
                  <dt>
                    {!status.budget_enabled
                      ? "Historical USD committed / remaining"
                      : "USD committed / remaining"}
                  </dt>
                  <dd>
                    {item.budget_usd === undefined
                      ? "Not applicable"
                      : `${quotaAmount(item.committed_usd)} / ${quotaAmount(item.remaining_usd)}`}
                  </dd>
                </div>
                {item.temporary_budget_increase && (
                  <>
                    <div>
                      <dt>Configured temporary increase</dt>
                      <dd>
                        {quotaAmount(item.temporary_budget_increase.amount_usd)}
                      </dd>
                    </div>
                    <div>
                      <dt>Effective ceiling at observation</dt>
                      <dd>
                        {quotaAmount(item.effective_budget_usd ?? undefined)}
                      </dd>
                    </div>
                    <div>
                      <dt>Temporary increase state</dt>
                      <dd>
                        {item.temporary_increase_state === "active"
                          ? "Active at observation"
                          : item.temporary_increase_state === "expired"
                            ? "Expired at observation"
                            : item.temporary_increase_state === "staged"
                              ? "Staged · increase flag off"
                              : item.temporary_increase_state ===
                                  "budget_disabled"
                                ? "Historical · USD enforcement off"
                                : "Unavailable"}
                      </dd>
                    </div>
                    <div>
                      <dt>Increase expires (absolute UTC)</dt>
                      <dd>
                        <code>{item.temporary_budget_increase.expires_at}</code>
                      </dd>
                    </div>
                  </>
                )}
                {item.budget_window_start && (
                  <div>
                    <dt>Budget window starts</dt>
                    <dd>{quotaUTCTime(item.budget_window_start)}</dd>
                  </div>
                )}
                <div>
                  <dt>Budget resets</dt>
                  <dd>
                    {item.budget_usd === undefined
                      ? "Not applicable"
                      : lifetimeBudgetPeriod(item.budget_period)
                        ? "Never resets"
                        : quotaUTCTime(item.budget_resets_at)}
                  </dd>
                </div>
              </dl>
            </article>
          ))}
        </div>
      )}
    </section>
  );
}
export function QuotaPoliciesTable({
  catalog,
  canManage,
  busy,
  query,
  onQuery,
  tools,
  keyNames,
  viewer,
  onEdit,
  onRemove,
  writable,
}: {
  catalog: QuotaCatalog;
  canManage: boolean;
  writable?: (policy: QuotaPolicy) => boolean;
  busy: boolean;
  query: string;
  onQuery: (value: string) => void;
  tools?: ReactNode;
  keyNames: Record<string, string>;
  viewer: string;
  onEdit: (policy: QuotaPolicy) => void;
  onRemove: (policy: QuotaPolicy) => void;
}) {
  const labels = ["Subject", "TPM", "Budget", "Status"];
  const { visible, menu } = useRecordColumns(viewer, "quota-policies", labels);
  const subjectName = (policy: QuotaPolicy) =>
    policy.subject === "key" ? keyNames[policy.subject_id] : undefined;
  const policies = catalog.policies.filter((p) =>
    [p.id, p.subject, quotaSubjectText(p), subjectName(p), ...(p.clients || [])]
      .join(" ")
      .toLowerCase()
      .includes(query.trim().toLowerCase()),
  );
  return (
    <section
      className="panel quota-section"
      aria-label="Quota policies"
      data-records
    >
      <div className="quota-section-head">
        <div className="heading-with-help">
          <h2>Policies</h2>
          <Help>
            Every applicable hard ceiling must admit the request. Soft USD
            budgets report thresholds without denying admission.
          </Help>
        </div>
      </div>
      <ListToolbar
        label="Policies"
        query={query}
        onQuery={onQuery}
        count={policies.length}
        total={catalog.policies.length}
        onReset={() => onQuery("")}
        active={!!query}
      >
        {menu}
        {tools}
      </ListToolbar>
      {!policies.length ? (
        <div className="list-empty">
          {query ? "No matching quota policies." : "No quota policies yet."}
        </div>
      ) : (
        <div className="table-scroll">
          <table className="data-table quota-table">
            <thead>
              <tr>
                <th>Policy</th>
                {labels.filter(visible).map((label) => (
                  <th key={label}>{label}</th>
                ))}
                {canManage && <th>Actions</th>}
              </tr>
            </thead>
            <tbody>
              {policies.map((policy) => (
                <tr key={policy.id}>
                  <td>
                    <strong>{policy.id}</strong>
                    <small>{policy.source || "yaml"}</small>
                  </td>
                  {visible("Subject") && (
                    <td>
                      {policy.subject}
                      <code title={policy.subject_id}>
                        {subjectName(policy) || quotaSubjectText(policy)}
                      </code>
                      {!!policy.clients?.length && (
                        <small>Clients: {policy.clients.join(", ")}</small>
                      )}
                      {policy.child && (
                        <small>
                          Each {policy.child.selector}:{" "}
                          {[
                            policy.child.tpm !== undefined &&
                              `${quotaCount(policy.child.tpm)} TPM`,
                            policy.child.tpd !== undefined &&
                              `${quotaCount(policy.child.tpd)} / UTC day`,
                            policy.child.budget_usd !== undefined &&
                              `${quotaAmount(policy.child.budget_usd)} / ${budgetPeriodLabel(policy.child.budget_period || policy.budget_period)}`,
                          ]
                            .filter(Boolean)
                            .join(" · ")}
                        </small>
                      )}
                    </td>
                  )}
                  {visible("TPM") && (
                    <td>
                      {policy.tpm === undefined
                        ? "Not configured"
                        : quotaCount(policy.tpm)}
                      {policy.tpd !== undefined && (
                        <small>{quotaCount(policy.tpd)} / UTC day</small>
                      )}
                    </td>
                  )}
                  {visible("Budget") && (
                    <td>
                      {policy.budget_usd === undefined
                        ? "Not configured"
                        : `${quotaAmount(policy.budget_usd)} / ${budgetPeriodLabel(policy.budget_period)}`}
                      {policy.temporary_budget_increase && (
                        <small>
                          Configured +
                          {quotaAmount(
                            policy.temporary_budget_increase.amount_usd,
                          )}{" "}
                          until {policy.temporary_budget_increase.expires_at}
                        </small>
                      )}
                      {!!policy.budget_fallbacks?.length && (
                        <small>
                          Budget fallbacks ·{" "}
                          {policy.budget_fallbacks
                            .map((t) => `${t.at_percent}% → ${t.model}`)
                            .join(", ")}
                        </small>
                      )}
                    </td>
                  )}
                  {visible("Status") && (
                    <td>
                      <span
                        className={policy.disabled ? "status-off" : "status-on"}
                      >
                        {policy.disabled ? "Disabled" : "Active"}
                      </span>
                    </td>
                  )}
                  {canManage && (
                    <td>
                      <RowMenu label={`Manage ${policy.id}`}>
                        <button
                          className="identity-button"
                          disabled={busy}
                          aria-label={`Edit quota ${policy.id}`}
                          onClick={() => onEdit(policy)}
                        >
                          Edit
                        </button>
                        {policy.source === "console" && (
                          <button
                            className="identity-button"
                            disabled={busy || writable?.(policy) === false}
                            aria-label={`Revert quota ${policy.id}`}
                            onClick={() => onRemove(policy)}
                          >
                            Revert / delete
                          </button>
                        )}
                      </RowMenu>
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}
export function QuotaRatesTable({ catalog }: { catalog: QuotaCatalog }) {
  return (
    <section className="panel quota-section" aria-label="Approved quota rates">
      <div className="quota-section-head">
        <div>
          <h2 aria-label="Approved rates">
            Approved rates
            <Help>
              Declared billing units, pinned to the exact provider connection
              and upstream model. Advisory automatic prices do not grant budget
              coverage. Source:{" "}
              <strong>
                {catalog.rates_source === "console" ? "console" : "YAML"}
              </strong>
            </Help>
          </h2>
        </div>
      </div>
      {!catalog.rates.length ? (
        <p>
          No approved rates. Budgeted requests without an eligible exact rate
          fail closed.
        </p>
      ) : (
        <div className="table-scroll">
          <table className="data-table quota-table">
            <thead>
              <tr>
                <th>Connection / model</th>
                <th>Input USD / 1M or physical unit</th>
                <th>Output USD / 1M</th>
                <th>Rate revision</th>
              </tr>
            </thead>
            <tbody>
              {catalog.rates.map((rate) => (
                <tr
                  key={JSON.stringify([
                    rate.provider_id,
                    rate.model,
                    rate.unit,
                    rate.variant,
                  ])}
                >
                  <td>
                    <strong>{rate.provider_id}</strong>
                    <code>{rate.model}</code>
                    <code>Connection: {rate.connection}</code>
                    {!!rate.response_models?.length && (
                      <code>
                        Approved responses: {rate.response_models.join(", ")}
                      </code>
                    )}
                  </td>
                  <td>
                    {rate.unit ? (
                      <>
                        {quotaAmount(rate.unit_usd)} / {rate.unit}
                        <code>{rate.variant}</code>
                      </>
                    ) : (
                      <>
                        {quotaAmount(rate.input_usd_per_million)}
                        {rate.cache_read_usd_per_million !== undefined && (
                          <code>
                            Cache read:{" "}
                            {quotaAmount(rate.cache_read_usd_per_million)}
                          </code>
                        )}
                        {rate.cache_write_usd_per_million !== undefined && (
                          <code>
                            Cache write:{" "}
                            {quotaAmount(rate.cache_write_usd_per_million)}
                          </code>
                        )}
                        {rate.cache_write_1h_usd_per_million !== undefined && (
                          <code>
                            Cache write 1h:{" "}
                            {quotaAmount(rate.cache_write_1h_usd_per_million)}
                          </code>
                        )}
                        {rate.audio_input_usd_per_million !== undefined && (
                          <code>
                            Audio input:{" "}
                            {quotaAmount(rate.audio_input_usd_per_million)}
                          </code>
                        )}
                        {rate.long_context && (
                          <code>
                            Above {rate.long_context.threshold_tokens} input
                            tokens:{" "}
                            {quotaAmount(
                              rate.long_context.input_usd_per_million,
                            )}
                          </code>
                        )}
                        {rate.long_context?.cache_read_usd_per_million !==
                          undefined && (
                          <code>
                            Above {rate.long_context.threshold_tokens}, cache
                            read:{" "}
                            {quotaAmount(
                              rate.long_context.cache_read_usd_per_million,
                            )}
                          </code>
                        )}
                        {rate.long_context?.cache_write_usd_per_million !==
                          undefined && (
                          <code>
                            Above {rate.long_context.threshold_tokens}, cache
                            write:{" "}
                            {quotaAmount(
                              rate.long_context.cache_write_usd_per_million,
                            )}
                          </code>
                        )}
                        {rate.long_context?.cache_write_1h_usd_per_million !==
                          undefined && (
                          <code>
                            Above {rate.long_context.threshold_tokens}, cache
                            write 1h:{" "}
                            {quotaAmount(
                              rate.long_context.cache_write_1h_usd_per_million,
                            )}
                          </code>
                        )}
                        {Object.entries(rate.service_tiers ?? {}).map(
                          ([tier, prices]) => (
                            <code key={tier}>
                              {tier[0].toUpperCase() + tier.slice(1)} tier:{" "}
                              {quotaAmount(prices.input_usd_per_million)}
                              {prices.cache_read_usd_per_million !==
                                undefined &&
                                `, cache read ${quotaAmount(prices.cache_read_usd_per_million)}`}
                            </code>
                          ),
                        )}
                        {rate.reasoning && (
                          <code>Reasoning model: max_completion_tokens</code>
                        )}
                        {rate.max_output_tokens !== undefined && (
                          <code>
                            Max output: {rate.max_output_tokens} tokens
                          </code>
                        )}
                        {rate.image_input_tokens !== undefined && (
                          <code>
                            Image ceiling: {rate.image_input_tokens} tokens
                            {rate.max_images !== undefined &&
                              `, up to ${rate.max_images} images`}
                            {rate.image_urls && ", URLs accepted"}
                            {rate.image_floor === "ceiling" &&
                              ", provider rule off"}
                          </code>
                        )}
                        {rate.image_output_usd_per_million !== undefined && (
                          <code>
                            Image tokens: input{" "}
                            {quotaAmount(rate.image_input_usd_per_million)},
                            output{" "}
                            {quotaAmount(rate.image_output_usd_per_million)}
                            {rate.image_output_tokens !== undefined &&
                              `, up to ${rate.image_output_tokens} output tokens per image`}
                          </code>
                        )}
                        {quotaImageCeilingWarning(rate) && (
                          <code className="quota-rate-warning" role="note">
                            {quotaImageCeilingWarning(rate)}
                          </code>
                        )}
                      </>
                    )}
                  </td>
                  <td>
                    {rate.unit ? (
                      "Not applicable"
                    ) : (
                      <>
                        {quotaAmount(rate.output_usd_per_million)}
                        {rate.audio_output_usd_per_million !== undefined && (
                          <code>
                            Audio output:{" "}
                            {quotaAmount(rate.audio_output_usd_per_million)}
                          </code>
                        )}
                        {rate.long_context && (
                          <code>
                            Above {rate.long_context.threshold_tokens} input
                            tokens:{" "}
                            {quotaAmount(
                              rate.long_context.output_usd_per_million,
                            )}
                          </code>
                        )}
                        {Object.entries(rate.service_tiers ?? {}).map(
                          ([tier, prices]) => (
                            <code key={tier}>
                              {tier[0].toUpperCase() + tier.slice(1)} tier:{" "}
                              {quotaAmount(prices.output_usd_per_million)}
                            </code>
                          ),
                        )}
                      </>
                    )}
                  </td>
                  <td>{rate.revision}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {!!catalog.connections?.length && (
        <details className="quota-connections">
          <summary>Connection fingerprints for explicit rate approval</summary>
          {catalog.connections.map((connection) => (
            <p key={`${connection.unit ?? ""}/${connection.provider_id}`}>
              <strong>{connection.provider_id}</strong> · {connection.protocol}
              {connection.unit && ` · ${connection.unit}`}
              <code>{connection.base_url}</code>
              <code>{connection.connection}</code>
            </p>
          ))}
        </details>
      )}
    </section>
  );
}
export function QuotaLedgerTable({
  ledger,
  offset,
  loading,
  onPage,
}: {
  ledger: QuotaLedger | null;
  offset: number;
  loading: boolean;
  onPage: (offset: number) => void;
}) {
  return (
    <section
      className="panel quota-section"
      aria-label="Quota reservations ledger"
    >
      <div className="quota-section-head">
        <div>
          <h2 aria-label="Reservations ledger">
            Reservations ledger
            <Help>
              Internal reservation IDs are independent of client request IDs.
              Unknown reservations remain held; this bounded view does not
              establish complete invoice reconciliation.
            </Help>
          </h2>
        </div>
      </div>
      {!ledger ? (
        <p>Reservation history unavailable.</p>
      ) : !ledger.items.length ? (
        <p>No reservations on this page.</p>
      ) : (
        <div className="table-scroll">
          <table className="data-table quota-table">
            <thead>
              <tr>
                <th>Reservation / created</th>
                <th>Identity</th>
                <th>Route</th>
                <th>State</th>
                <th>Reserved tokens or physical units / USD</th>
                <th>Reported input / output</th>
                <th>Actual USD / settled</th>
              </tr>
            </thead>
            <tbody>
              {ledger.items.map((item) => (
                <tr key={item.id}>
                  <td>
                    <code>{item.id}</code>
                    <code>Request: {item.request_id || "Unavailable"}</code>
                    <code>Trace: {item.trace_id || "Unavailable"}</code>
                    {quotaTime(item.created_at)}
                  </td>
                  <td>
                    <code>Key: {item.key_id}</code>
                    <code>Team: {item.team_id || "Unassigned"}</code>
                    {item.attribution?.user_id && (
                      <code>User: {item.attribution.user_id}</code>
                    )}
                    {item.attribution?.project_id && (
                      <code>Project: {item.attribution.project_id}</code>
                    )}
                    {item.attribution?.organization_id && (
                      <code>
                        Organization: {item.attribution.organization_id}
                      </code>
                    )}
                  </td>
                  <td>
                    {item.model}
                    <code>
                      {item.provider_id} / {item.upstream_model}
                    </code>
                  </td>
                  <td>{item.state}</td>
                  <td>
                    {item.unit
                      ? `${quotaPhysicalCount(item.reserved_measurement)} ${item.unit}`
                      : quotaCount(item.reserved_tokens)}{" "}
                    /{" "}
                    {quotaLedgerAmount(item.budget_applied, item.reserved_usd)}
                  </td>
                  <td>
                    {item.unit ? (
                      <>
                        {quotaPhysicalCount(item.actual_measurement)}{" "}
                        {item.unit}
                        <code>{item.variant}</code>
                      </>
                    ) : (
                      <>
                        {quotaCount(item.input_tokens)} /{" "}
                        {quotaCount(item.output_tokens)}
                        {!!item.overrun_tokens && (
                          <code>
                            Over the reservation by{" "}
                            {quotaCount(item.overrun_tokens)} tokens
                          </code>
                        )}
                      </>
                    )}
                  </td>
                  <td>
                    {quotaLedgerAmount(item.budget_applied, item.actual_usd)}
                    {item.overrun_usd && (
                      <code>
                        Over the reservation by {quotaAmount(item.overrun_usd)}
                      </code>
                    )}
                    <code>{quotaTime(item.settled_at)}</code>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <div className="quota-pagination">
        <span>
          Rows {offset + (ledger?.items.length ? 1 : 0)}–
          {offset + (ledger?.items.length || 0)} · up to 100 per page
        </span>
        <button
          className="identity-button"
          disabled={loading || offset === 0}
          onClick={() => onPage(Math.max(0, offset - 100))}
        >
          Previous reservations
        </button>
        <button
          className="identity-button"
          disabled={
            loading || !ledger || ledger.items.length < 100 || offset >= 10000
          }
          onClick={() => onPage(offset + 100)}
        >
          Next reservations
        </button>
      </div>
    </section>
  );
}
