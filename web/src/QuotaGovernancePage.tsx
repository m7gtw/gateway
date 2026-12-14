import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { quotaTime, quotaAmount } from "./QuotaHelpers";
import "./QuotaGovernancePage.css";

type Account = {
  id: string;
  kind: "project" | "organization";
  name: string;
  parent_id: string;
  version: number;
  disabled: boolean;
  created_at: string;
};
type Attribution = {
  key_id: string;
  user_id: string;
  project_id: string;
  organization_id: string;
  version: number;
  disabled: boolean;
};
type Alert = {
  dimension?: string;
  id: string;
  policy_id: string;
  subject: string;
  subject_id: string;
  threshold: number;
  committed_usd: string;
  budget_usd: string;
  basis: string;
  request_id: string;
  trace_id: string;
  created_at: string;
  acknowledged_at?: string;
};
type DraftAccount = Omit<Account, "id" | "created_at"> & { id?: string };
const blankAccount = (): DraftAccount => ({
  kind: "organization",
  name: "",
  parent_id: "",
  version: 0,
  disabled: false,
});
const blankAttribution = (): Attribution => ({
  key_id: "",
  user_id: "",
  project_id: "",
  organization_id: "",
  version: 0,
  disabled: false,
});
export function QuotaGovernancePage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const scoped = ["user", "team_viewer", "team_admin"].includes(
    config.admin_role,
  );
  const enabled =
    !scoped &&
    can(config, "quotas:read") &&
    !!(
      config.features.quota_management ||
      config.features.budget_limits ||
      config.features.tpm_limits
    );
  const manage =
    enabled &&
    config.admin_role === "admin" &&
    can(config, "quotas:manage") &&
    !!config.features.quota_management;
  const context = JSON.stringify([
    enabled,
    manage,
    config.admin_role,
    config.admin_user_id,
    config.viewer_team_ids,
    config.permissions,
  ]);
  const [accounts, setAccounts] = useState<Account[]>([]),
    [attributions, setAttributions] = useState<Attribution[]>([]),
    [alerts, setAlerts] = useState<Alert[]>([]);
  const [account, setAccount] = useState<DraftAccount | null>(null),
    [attribution, setAttribution] = useState<Attribution | null>(null);
  const [error, setError] = useState(""),
    [busy, setBusy] = useState(false),
    [loading, setLoading] = useState(false),
    [offset, setOffset] = useState(0);
  const generation = useRef(0),
    active = useRef(false),
    controller = useRef<AbortController | null>(null);
  async function load() {
    if (!active.current) return;
    controller.current?.abort();
    const abort = new AbortController();
    controller.current = abort;
    const epoch = ++generation.current;
    setLoading(true);
    setError("");
    try {
      const [a, b, c] = await Promise.all([
        api<{ items: Account[] }>("/quota-accounts", { signal: abort.signal }),
        api<{ items: Attribution[] }>("/quota-attributions", {
          signal: abort.signal,
        }),
        api<{ items: Alert[] }>(`/quota-alerts?limit=50&offset=${offset}`, {
          signal: abort.signal,
        }),
      ]);
      if (
        !active.current ||
        epoch !== generation.current ||
        abort.signal.aborted
      )
        return;
      if (
        !Array.isArray(a.items) ||
        !Array.isArray(b.items) ||
        !Array.isArray(c.items)
      )
        throw new Error("Invalid governance response");
      setAccounts(a.items);
      setAttributions(b.items);
      setAlerts(c.items);
    } catch (e) {
      if (
        active.current &&
        epoch === generation.current &&
        !abort.signal.aborted
      ) {
        setAccounts([]);
        setAttributions([]);
        setAlerts([]);
        setError((e as Error).message);
      }
    } finally {
      if (active.current && epoch === generation.current) setLoading(false);
    }
  }
  useEffect(() => {
    active.current = enabled;
    setAccounts([]);
    setAttributions([]);
    setAlerts([]);
    setAccount(null);
    setAttribution(null);
    setBusy(false);
    if (enabled) void load();
    return () => {
      active.current = false;
      generation.current++;
      controller.current?.abort();
    };
  }, [context, offset]);
  async function mutate(
    path: string,
    method: string,
    body: unknown,
    done: () => void,
  ) {
    if (!manage || busy) return;
    const epoch = generation.current;
    setBusy(true);
    setError("");
    try {
      await api(path, {
        method,
        headers: { "X-CSRF-Token": csrf },
        body: JSON.stringify(body),
      });
      if (!active.current || epoch !== generation.current) return;
      done();
      await load();
    } catch (e) {
      if (active.current && epoch === generation.current)
        setError((e as Error).message);
    } finally {
      if (active.current) setBusy(false);
    }
  }
  if (!enabled)
    return (
      <section className="panel quota-governance">
        <h2>Budget governance unavailable</h2>
        <p>
          A global quota read permission and an enabled quota feature are
          required.
        </p>
      </section>
    );
  return (
    <div className="quota-governance">
      <header className="quota-section-head">
        <div>
          <h2>Financial attribution & alerts</h2>
          <p>
            Budget accounts classify usage. They do not grant API access,
            membership or organization isolation.
          </p>
        </div>
        <button
          className="identity-button"
          disabled={loading || busy}
          onClick={() => void load()}
        >
          Refresh governance
        </button>
      </header>
      {error && (
        <p role="alert" className="error-banner">
          {error}
        </p>
      )}
      <section className="panel quota-section">
        <div className="quota-section-head">
          <div>
            <h3>Budget accounts</h3>
            <p>
              Up to 500 accounts. IDs are generated by the database; kind and
              parent are immutable.
            </p>
          </div>
          {manage && (
            <button
              className="identity-button"
              onClick={() => setAccount(blankAccount())}
            >
              Create budget account
            </button>
          )}
        </div>
        {account && (
          <form
            className="quota-editor"
            aria-label="Budget account editor"
            onSubmit={(e) => {
              e.preventDefault();
              const { id, ...body } = account;
              void mutate(
                id
                  ? `/quota-accounts/${encodeURIComponent(id)}`
                  : "/quota-accounts",
                id ? "PUT" : "POST",
                body,
                () => setAccount(null),
              );
            }}
          >
            <div className="quota-editor-grid">
              <label>
                Account kind
                <select
                  aria-label="Account kind"
                  value={account.kind}
                  disabled={busy || !!account.id}
                  onChange={(e) =>
                    setAccount({
                      ...account,
                      kind: e.target.value as Account["kind"],
                      parent_id: "",
                    })
                  }
                >
                  <option value="organization">Organization</option>
                  <option value="project">Project</option>
                </select>
              </label>
              <label>
                Account name
                <input
                  aria-label="Account name"
                  value={account.name}
                  maxLength={100}
                  required
                  disabled={busy}
                  onChange={(e) =>
                    setAccount({ ...account, name: e.target.value })
                  }
                />
              </label>
              <label>
                Parent organization
                <select
                  aria-label="Parent organization"
                  value={account.parent_id}
                  disabled={
                    busy || !!account.id || account.kind === "organization"
                  }
                  onChange={(e) =>
                    setAccount({ ...account, parent_id: e.target.value })
                  }
                >
                  <option value="">No parent</option>
                  {accounts
                    .filter((a) => a.kind === "organization" && !a.disabled)
                    .map((a) => (
                      <option key={a.id} value={a.id}>
                        {a.name} · {a.id}
                      </option>
                    ))}
                </select>
              </label>
            </div>
            <label className="quota-checkbox">
              <input
                type="checkbox"
                checked={account.disabled}
                onChange={(e) =>
                  setAccount({ ...account, disabled: e.target.checked })
                }
              />
              Disable account (existing attributions then fail closed)
            </label>
            <p>
              Reviewed account version {account.version}; refresh does not
              replace this draft.
            </p>
            <div className="identity-actions">
              <button className="identity-button primary" disabled={busy}>
                Save budget account
              </button>
              <button
                type="button"
                className="identity-button"
                onClick={() => setAccount(null)}
                disabled={busy}
              >
                Cancel account
              </button>
            </div>
          </form>
        )}
        <div className="quota-table-wrap">
          <table>
            <thead>
              <tr>
                <th>Name / ID</th>
                <th>Kind / parent</th>
                <th>State</th>
                {manage && <th>Actions</th>}
              </tr>
            </thead>
            <tbody>
              {accounts.map((a) => (
                <tr key={a.id}>
                  <td>
                    {a.name}
                    <code>{a.id}</code>
                  </td>
                  <td>
                    {a.kind}
                    <code>{a.parent_id || "No parent"}</code>
                  </td>
                  <td>
                    {a.disabled ? "Disabled" : "Active"} · v{a.version}
                  </td>
                  {manage && (
                    <td>
                      <button
                        className="identity-button"
                        onClick={() => {
                          const {
                            id,
                            kind,
                            name,
                            parent_id,
                            version,
                            disabled,
                          } = a;
                          setAccount({
                            id,
                            kind,
                            name,
                            parent_id,
                            version,
                            disabled,
                          });
                        }}
                      >
                        Edit {a.name}
                      </button>
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        {!accounts.length && <p>No budget accounts configured.</p>}
      </section>
      <section className="panel quota-section">
        <div className="quota-section-head">
          <div>
            <h3>Key financial attribution</h3>
            <p>
              Only managed API keys. Users require an active membership in the
              key’s team. Projects must belong to the selected organization.
              These bindings never authorize inference.
            </p>
          </div>
          {manage && (
            <button
              className="identity-button"
              onClick={() => setAttribution(blankAttribution())}
            >
              Attribute API key
            </button>
          )}
        </div>
        {attribution && (
          <form
            className="quota-editor"
            aria-label="Key attribution editor"
            onSubmit={(e) => {
              e.preventDefault();
              void mutate(
                `/quota-attributions/${encodeURIComponent(attribution.key_id)}`,
                "PUT",
                attribution,
                () => setAttribution(null),
              );
            }}
          >
            <div className="quota-editor-grid">
              <label>
                Managed key ID
                <input
                  aria-label="Attribution key ID"
                  value={attribution.key_id}
                  required
                  disabled={busy || attribution.version > 0}
                  onChange={(e) =>
                    setAttribution({ ...attribution, key_id: e.target.value })
                  }
                />
              </label>
              <label>
                User ID
                <input
                  aria-label="Attribution user ID"
                  value={attribution.user_id}
                  disabled={busy}
                  onChange={(e) =>
                    setAttribution({ ...attribution, user_id: e.target.value })
                  }
                />
              </label>
              <label>
                Organization
                <select
                  aria-label="Attribution organization"
                  value={attribution.organization_id}
                  disabled={busy}
                  onChange={(e) =>
                    setAttribution({
                      ...attribution,
                      organization_id: e.target.value,
                      project_id: "",
                    })
                  }
                >
                  <option value="">No organization</option>
                  {accounts
                    .filter((a) => a.kind === "organization" && !a.disabled)
                    .map((a) => (
                      <option key={a.id} value={a.id}>
                        {a.name} · {a.id}
                      </option>
                    ))}
                </select>
              </label>
              <label>
                Project
                <select
                  aria-label="Attribution project"
                  value={attribution.project_id}
                  disabled={busy}
                  onChange={(e) =>
                    setAttribution({
                      ...attribution,
                      project_id: e.target.value,
                    })
                  }
                >
                  <option value="">No project</option>
                  {accounts
                    .filter(
                      (a) =>
                        a.kind === "project" &&
                        !a.disabled &&
                        a.parent_id === attribution.organization_id,
                    )
                    .map((a) => (
                      <option key={a.id} value={a.id}>
                        {a.name} · {a.id}
                      </option>
                    ))}
                </select>
              </label>
            </div>
            <label className="quota-checkbox">
              <input
                type="checkbox"
                checked={attribution.disabled}
                onChange={(e) =>
                  setAttribution({ ...attribution, disabled: e.target.checked })
                }
              />
              Disable this financial attribution
            </label>
            <p>
              Reviewed binding version {attribution.version}. Disabling a
              binding removes it from future reservations; historical charges
              retain their captured identities.
            </p>
            <div className="identity-actions">
              <button className="identity-button primary" disabled={busy}>
                Save attribution
              </button>
              <button
                className="identity-button"
                type="button"
                disabled={busy}
                onClick={() => setAttribution(null)}
              >
                Cancel attribution
              </button>
            </div>
          </form>
        )}
        <div className="quota-table-wrap">
          <table>
            <thead>
              <tr>
                <th>API key</th>
                <th>User / project / organization</th>
                <th>State</th>
                {manage && <th>Actions</th>}
              </tr>
            </thead>
            <tbody>
              {attributions.map((a) => (
                <tr key={a.key_id}>
                  <td>
                    <code>{a.key_id}</code>
                  </td>
                  <td>
                    <code>{a.user_id || "No user"}</code>
                    <code>{a.project_id || "No project"}</code>
                    <code>{a.organization_id || "No organization"}</code>
                  </td>
                  <td>
                    {a.disabled ? "Disabled" : "Active"} · v{a.version}
                  </td>
                  {manage && (
                    <td>
                      <button
                        className="identity-button"
                        onClick={() => setAttribution({ ...a })}
                      >
                        Edit attribution {a.key_id}
                      </button>
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        {!attributions.length && <p>No financial attributions configured.</p>}
      </section>
      <section className="panel quota-section">
        <h3>Budget alerts</h3>
        <p>
          Durable in-app notifications from explicitly configured thresholds.
          Committed amounts include reservations, not invoices. Acknowledging
          does not alter consumption or limits. No email or messaging
          integration is implied.
        </p>
        <div className="quota-table-wrap">
          <table>
            <thead>
              <tr>
                <th>Policy / subject</th>
                <th>Threshold / committed</th>
                <th>Evidence</th>
                <th>State</th>
              </tr>
            </thead>
            <tbody>
              {alerts.map((a) => (
                <tr key={a.id}>
                  <td>
                    {a.policy_id}
                    <code>
                      {a.subject}: {a.subject_id}
                    </code>
                  </td>
                  <td>
                    {a.threshold}% · {quotaAmount(a.committed_usd)} /{" "}
                    {quotaAmount(a.budget_usd)}
                    {a.dimension === "lifetime" && (
                      <code>Lifetime budget · never resets</code>
                    )}
                    <code>{a.basis}</code>
                  </td>
                  <td>
                    {quotaTime(a.created_at)}
                    <code>Request: {a.request_id}</code>
                    <code>Trace: {a.trace_id || "Unavailable"}</code>
                  </td>
                  <td>
                    {a.acknowledged_at ? (
                      `Acknowledged ${quotaTime(a.acknowledged_at)}`
                    ) : manage ? (
                      <button
                        className="identity-button"
                        disabled={busy}
                        onClick={() =>
                          void mutate(
                            `/quota-alerts/${encodeURIComponent(a.id)}/ack`,
                            "POST",
                            {},
                            () => {},
                          )
                        }
                      >
                        Acknowledge alert {a.policy_id}
                      </button>
                    ) : (
                      "Unacknowledged"
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        {!alerts.length && <p>No threshold alerts on this page.</p>}
        <div className="quota-pagination">
          <button
            className="identity-button"
            disabled={offset === 0 || busy || loading}
            onClick={() => setOffset(Math.max(0, offset - 50))}
          >
            Previous alerts
          </button>
          <span>Page {offset / 50 + 1}</span>
          <button
            className="identity-button"
            disabled={alerts.length < 50 || busy || loading || offset >= 10000}
            onClick={() => setOffset(offset + 50)}
          >
            Next alerts
          </button>
        </div>
      </section>
    </div>
  );
}
