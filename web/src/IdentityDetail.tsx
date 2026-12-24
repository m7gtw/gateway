import { Help } from "./Help";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { ArrowLeft, Clock3, RefreshCw, ShieldCheck } from "lucide-react";
import { api, number, time, type Config } from "./api";
import { inventoryAccessKey } from "./identityInventory";
import {
  validIdentityDetail,
  type DetailSection,
  type IdentityDetail,
  type IdentityResource,
} from "./identityDetailContract";
import { KeyAutoRouteUsage, KeySavings } from "./KeySavings";
import "./identityDetail.css";

const names = { keys: "Virtual keys", teams: "Teams", users: "Console users" };
function Section({
  title,
  section,
  children,
}: {
  title: string;
  section: DetailSection;
  children?: ReactNode;
}) {
  return (
    <section className="panel entity-detail-section">
      <div className="entity-section-heading">
        <h2>{title}</h2>
        <span className="count-pill">{section.state.replaceAll("_", " ")}</span>
      </div>
      <p className="muted">{section.note}</p>
      {children}
    </section>
  );
}
function Field({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div>
      <dt>{label}</dt>
      <dd>{children || "Not reported"}</dd>
    </div>
  );
}
export function IdentityDetailView({
  resource,
  id,
  config,
  onBack,
  onInvalidated,
}: {
  resource: IdentityResource;
  id: string;
  config: Config;
  onBack: () => void;
  onInvalidated: () => void;
}) {
  const [range, setRange] = useState("24");
  const [tab, setTab] = useState<"overview" | "savings" | "auto">("overview");
  // Savings and auto-router usage carry spend, so they need analytics too.
  const reports =
    resource === "keys" &&
    !!config.features.usage_analytics &&
    config.permissions.includes("analytics:read");
  const [revision, setRevision] = useState(0);
  const [result, setResult] = useState<{
    signature: string;
    data?: IdentityDetail;
    error?: string;
  } | null>(null);
  const generation = useRef(0);
  const enabled =
    !!config.features.identity_details &&
    !!config.features.identity_inventory &&
    !!config.features[
      resource === "keys"
        ? "identity_management"
        : resource === "teams"
          ? "team_management"
          : "console_users"
    ] &&
    config.permissions.includes(
      resource === "keys"
        ? "keys:read"
        : resource === "teams"
          ? "teams:read"
          : "users:manage",
    );
  const signature = JSON.stringify([
    resource,
    id,
    enabled,
    inventoryAccessKey(config),
    range,
    revision,
  ]);
  useEffect(() => {
    const current = ++generation.current;
    if (!enabled) return;
    const abort = new AbortController();
    const to = new Date(),
      from = new Date(to.getTime() - Number(range) * 3600000);
    const params = new URLSearchParams({
      from: from.toISOString(),
      to: to.toISOString(),
    });
    void api<IdentityDetail>(
      `/${resource}/${encodeURIComponent(id)}/detail?${params}`,
      { signal: abort.signal },
    )
      .then((data) => {
        if (!validIdentityDetail(data, resource, id))
          throw new Error(
            "Invalid entity detail response. Refresh the console or return to the inventory.",
          );
        if (!abort.signal.aborted && generation.current === current)
          setResult({ signature, data });
      })
      .catch((error: Error) => {
        if (!abort.signal.aborted && generation.current === current) {
          setResult({ signature, error: error.message });
          onInvalidated();
        }
      });
    return () => {
      abort.abort();
      ++generation.current;
    };
  }, [signature]);
  const visible = enabled && result?.signature === signature ? result : null;
  const data = visible?.data;
  const entity = data?.key || data?.team || data?.user;
  const label = data?.key?.alias || data?.team?.name || data?.user?.name || id;
  const status =
    data?.key?.deleted_at || data?.team?.deleted_at
      ? "Deleted · historical record"
      : data?.key?.revoked_at
        ? "Revoked"
        : data?.user?.disabled_at
          ? "Disabled"
          : data?.key?.status || data?.team?.status || "Active";
  const summary =
    data?.usage.state === "available" ? data.usage.summary : undefined;
  return (
    <div className="entity-detail" aria-label={`${names[resource]} detail`}>
      <button className="identity-button entity-back" onClick={onBack}>
        <ArrowLeft size={16} />
        Back to {names[resource]}
      </button>
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">IDENTITY / DETAIL</div>
          <h1>{data ? label : `${names[resource]} detail`}</h1>
          <p className="entity-detail-id">{id}</p>
        </div>
        {data && <span className="count-pill">{status}</span>}
      </div>
      <div className="panel entity-detail-toolbar">
        <label>
          Activity window
          <select
            aria-label="Entity activity window"
            value={range}
            onChange={(event) => setRange(event.target.value)}
          >
            <option value="1">Last hour</option>
            <option value="24">Last 24 hours</option>
            <option value="168">Last 7 days</option>
            <option value="720">Last 30 days</option>
          </select>
        </label>
        <span>
          <Clock3 size={15} />
          {data
            ? `${time(data.from)} – ${time(data.to)}`
            : "Usage and history share this window"}
        </span>
        <button
          className="identity-button"
          disabled={!enabled}
          onClick={() => setRevision((value) => value + 1)}
        >
          <RefreshCw size={15} />
          Refresh detail
        </button>
      </div>
      {reports && enabled && (
        <div className="page-tabs" role="tablist" aria-label="Key detail">
          {(
            [
              ["overview", "Overview"],
              ["savings", "Savings"],
              ["auto", "Auto-router usage"],
            ] as const
          ).map(([value, label]) => (
            <button
              key={value}
              role="tab"
              aria-selected={tab === value}
              className={tab === value ? "active" : ""}
              onClick={() => setTab(value)}
            >
              {label}
            </button>
          ))}
        </div>
      )}
      {reports && enabled && tab !== "overview" && data ? (
        (() => {
          const query = new URLSearchParams({ from: data.from, to: data.to });
          const base = `/keys/${encodeURIComponent(id)}`;
          return tab === "savings" ? (
            <KeySavings path={`${base}/savings?${query}`} />
          ) : (
            <KeyAutoRouteUsage path={`${base}/auto-route-usage?${query}`} />
          );
        })()
      ) : !enabled ? (
        <div className="identity-message" role="alert">
          Entity details are unavailable for this session or configuration.
        </div>
      ) : visible?.error ? (
        <div className="identity-message" role="alert">
          {visible.error} No previous entity snapshot is displayed.
        </div>
      ) : !data ? (
        <div className="panel entity-detail-section" role="status">
          Loading entity details…
        </div>
      ) : (
        <>
          <section className="panel entity-detail-section">
            <div className="entity-section-heading">
              <h2 aria-label="Identity">
                Identity
                <Help>
                  {data.user
                    ? "Console identity and inference credentials are distinct. A name or membership does not establish ownership of inference traffic."
                    : "Identifiers remain stable when a display name changes. Secrets are never returned by this view."}
                </Help>
              </h2>
              <ShieldCheck size={19} />
            </div>
            <dl className="entity-fields">
              <Field label="ID">{id}</Field>
              <Field label="Type">
                {data.key?.kind?.replaceAll("_", " ") ||
                  (data.team ? "Team" : "Console user")}
              </Field>
              <Field label="Created">
                {entity?.created_at ? time(entity.created_at) : "Not reported"}
              </Field>
              {data.key && (
                <>
                  <Field label="Principal label">{data.key.principal}</Field>
                  <Field label="Team ID">{data.key.team}</Field>
                  <Field label="Source">{data.key.source}</Field>
                  <Field label="Expires">
                    {data.key.expires_at
                      ? time(data.key.expires_at)
                      : "No expiration reported"}
                  </Field>
                </>
              )}
              {data.team && (
                <>
                  <Field label="Source">{data.team.source}</Field>
                  <Field label="Version">{String(data.team.version)}</Field>
                </>
              )}
              {data.user && (
                <>
                  <Field label="Console role">{data.user.role}</Field>
                  <Field label="Membership IDs">
                    {data.user.team_ids.join(", ") || "No team memberships"}
                  </Field>
                  <Field label="Version">{String(data.user.version)}</Field>
                </>
              )}
            </dl>
          </section>
          <Section title="Configured access" section={data.policy}>
            <dl className="entity-fields">
              <Field label="Team policy enforcement">
                {data.policy.enforced ? "Enabled" : "Disabled"}
              </Field>
              {data.policy.console_permissions && data.user && (
                <Field label="Configured console actions">
                  {data.policy.console_permissions.join(", ") || "None"}
                </Field>
              )}
              <Field label="Policy source">
                {data.policy.source || "Not available"}
              </Field>
              {data.key && (
                <>
                  <Field label="Key model allowlist">
                    {data.key.allowed_models.join(", ") || "None"}
                  </Field>
                  <Field label="Key route scopes">
                    {data.key.scopes.join(", ") || "None"}
                  </Field>
                </>
              )}
              {!data.user && data.policy.allowed_models && (
                <Field label="Configured model boundary">
                  {data.policy.allowed_models.join(", ") ||
                    "None · denies access"}
                </Field>
              )}
              {!data.user && data.policy.scopes && (
                <Field label="Configured scope boundary">
                  {data.policy.scopes.join(", ") || "None · denies access"}
                </Field>
              )}
            </dl>
            <p className="muted">
              Configured declarations do not grant access by themselves. Request
              authorization also evaluates route flags, the current identity,
              policies and plan entitlements.
            </p>
            {Object.keys(data.operational_gates).length > 0 && (
              <div className="entity-gates">
                {Object.entries(data.operational_gates).map(([name, on]) => (
                  <span key={name} className={on ? "status-on" : "status-off"}>
                    {name.replaceAll("_", " ")} · {on ? "Enabled" : "Disabled"}
                  </span>
                ))}
              </div>
            )}
          </Section>
          <Section title="Usage in this window" section={data.usage}>
            {summary && (
              <div className="entity-metrics">
                <div>
                  <small>Persisted requests</small>
                  <strong>{number(summary.requests)}</strong>
                </div>
                <div>
                  <small>Errors</small>
                  <strong>{number(summary.errors)}</strong>
                </div>
                <div>
                  <small>Input / output tokens</small>
                  <strong>
                    {number(summary.input_tokens)} /{" "}
                    {number(summary.output_tokens)}
                  </strong>
                </div>
                <div>
                  <small>Calls reporting tokens</small>
                  <strong>
                    {number(summary.token_reports)}
                    {summary.calls === undefined
                      ? ""
                      : " of " + number(summary.calls)}
                  </strong>
                </div>
                <div>
                  <small>Average / p95 latency</small>
                  <strong>
                    {number(summary.average_latency_ms)} /{" "}
                    {number(summary.p95_latency_ms)} ms
                  </strong>
                </div>
              </div>
            )}
            <p className="muted">
              Recent request metadata:{" "}
              {data.usage.recent_state.replaceAll("_", " ")}
            </p>
            {data.usage.recent_state === "available" && data.usage.recent && (
              <>
                <div className="entity-table-scroll">
                  <table>
                    <caption>Recent persisted request metadata</caption>
                    <thead>
                      <tr>
                        <th>Time</th>
                        <th>Request / trace ID</th>
                        <th>Route / model</th>
                        <th>Provider</th>
                        <th>HTTP</th>
                        <th>Latency</th>
                      </tr>
                    </thead>
                    <tbody>
                      {data.usage.recent.map((event, index) => (
                        <tr key={`${event.request_id}-${index}`}>
                          <td>{time(event.at)}</td>
                          <td>
                            <code>{event.request_id || "Not reported"}</code>
                            <small>
                              {event.trace_id || "Trace not reported"}
                            </small>
                          </td>
                          <td>
                            {event.operation}
                            <small>{event.model}</small>
                          </td>
                          <td>{event.provider}</td>
                          <td>{event.status}</td>
                          <td>{number(event.duration_ms)} ms</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
                {!data.usage.recent.length && (
                  <p className="muted">
                    No persisted requests in this window. This is not proof of
                    zero traffic.
                  </p>
                )}
                {data.usage.has_more && (
                  <p className="muted">
                    Showing the 50 most recent requests; earlier events are
                    omitted from this list.
                  </p>
                )}
              </>
            )}
          </Section>
          <Section title="Limits & admission" section={data.limits}>
            <p className="muted">
              RPM: {data.limits.rpm_state.replaceAll("_", " ")} · Budgets / TPM:{" "}
              {data.limits.quotas_state.replaceAll("_", " ")}
            </p>
            {data.limits.rpm_state === "available" && data.limits.rpm && (
              <>
                <p className="muted">
                  Shared RPM window: {time(data.limits.rpm.window_start)} ·
                  resets {time(data.limits.rpm.resets_at)}
                </p>
                <div className="entity-table-scroll">
                  <table>
                    <caption>Applicable request rate policies</caption>
                    <thead>
                      <tr>
                        <th>Policy</th>
                        <th>RPM ceiling</th>
                        <th>Admitted</th>
                        <th>Remaining</th>
                      </tr>
                    </thead>
                    <tbody>
                      {data.limits.rpm.items.map((item) => (
                        <tr key={item.id}>
                          <td>{item.id}</td>
                          <td>{number(item.rpm)}</td>
                          <td>{number(item.used)}</td>
                          <td>{number(item.remaining)}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </>
            )}
            {data.limits.quotas_state === "available" && data.limits.quotas && (
              <>
                <p className="muted">
                  Quota observation: {time(data.limits.quotas.observed_at)} ·
                  budget{" "}
                  {data.limits.quotas.budget_enabled ? "enabled" : "disabled"} ·
                  TPM {data.limits.quotas.tpm_enabled ? "enabled" : "disabled"}
                </p>
                <div className="entity-table-scroll">
                  <table>
                    <caption>
                      Direct identity quota commitments · not provider invoices
                    </caption>
                    <thead>
                      <tr>
                        <th>Policy / subject</th>
                        <th>TPM / used</th>
                        <th>Budget USD</th>
                        <th>Committed / remaining USD</th>
                      </tr>
                    </thead>
                    <tbody>
                      {data.limits.quotas.items.map((item) => (
                        <tr key={item.id}>
                          <td>
                            {item.id}
                            <small>
                              {item.subject}: {item.subject_id}
                            </small>
                          </td>
                          <td>
                            {item.tpm ?? "Not configured"} /{" "}
                            {item.tokens_used ?? "Not reported"}
                          </td>
                          <td>
                            {item.budget_usd ?? "Not configured"}
                            {item.soft_budget && <small>Soft budget</small>}
                          </td>
                          <td>
                            {item.committed_usd ?? "Not reported"} /{" "}
                            {item.remaining_usd ?? "Not reported"}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </>
            )}
          </Section>
          <Section title="Administrative history" section={data.audit}>
            {data.audit.state === "available" && data.audit.items && (
              <>
                <div className="entity-table-scroll">
                  <table>
                    <caption>Committed changes affecting this identity</caption>
                    <thead>
                      <tr>
                        <th>Time</th>
                        <th>Action</th>
                        <th>Actor</th>
                        <th>Request ID</th>
                        <th>Version</th>
                      </tr>
                    </thead>
                    <tbody>
                      {data.audit.items.map((event, index) => (
                        <tr key={`${event.request_id}-${index}`}>
                          <td>{time(event.at)}</td>
                          <td>{event.action}</td>
                          <td>{event.actor}</td>
                          <td>
                            <code>{event.request_id}</code>
                          </td>
                          <td>{event.version ?? "Not reported"}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
                {!data.audit.items.length && (
                  <p className="muted">
                    No committed changes were found in this window.
                  </p>
                )}
                {data.audit.has_more && (
                  <p className="muted">
                    Showing the 50 most recent committed changes.
                  </p>
                )}
              </>
            )}
          </Section>
        </>
      )}
    </div>
  );
}
