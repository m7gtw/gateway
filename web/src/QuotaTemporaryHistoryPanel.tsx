import { Help } from "./Help";
import { configParameterCatalog } from "./parameterCatalog.ts";
import { formatUSD } from "./format";
import { moneySubjectDefinition } from "./QuotaScopes";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { quotaAuthority } from "./QuotaCalendar";
import { temporaryDefinition } from "./QuotaTemporary";
import {
  readTemporaryHistory,
  type TemporaryHistoryContext,
  type TemporaryHistoryPage,
} from "./QuotaTemporaryHistory";
function Context({ value }: { value: TemporaryHistoryContext | null }) {
  return value ? (
    <div>
      <strong>
        {value.budget_usd
          ? `${formatUSD(value.budget_usd)} base / ${value.budget_period}`
          : "No USD ceiling recorded"}
      </strong>
      <p>
        {value.temporary_budget_increase
          ? `+${formatUSD(value.temporary_budget_increase.amount_usd)} until ${value.temporary_budget_increase.expires_at} (UTC)`
          : "No temporary increase in this context"}
      </p>
      <small>
        {value.subject}: {value.subject_id}
        {value.disabled ? " · Disabled" : ""}
      </small>
    </div>
  ) : (
    <span>No temporary context recorded</span>
  );
}
export function QuotaTemporaryHistoryPanel({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const authority = quotaAuthority(config, csrf),
    definition = temporaryDefinition(configParameterCatalog(config)),
    allowed =
      !["user", "team_admin", "team_viewer"].includes(config.admin_role) &&
      can(config, "quotas:read") &&
      !!definition;
  const latest = useRef(authority);
  latest.current = authority;
  const [filter, setFilter] = useState(""),
    [query, setQuery] = useState(""),
    [offset, setOffset] = useState(0),
    [revision, setRevision] = useState(0),
    [data, setData] = useState<TemporaryHistoryPage | null>(null),
    [error, setError] = useState(""),
    [loading, setLoading] = useState(false);
  const sequence = useRef(0),
    [owner, setOwner] = useState("");
  useEffect(() => {
    const turn = ++sequence.current,
      abort = new AbortController(),
      captured = authority;
    setData(null);
    setError("");
    setLoading(allowed);
    if (!allowed) return () => abort.abort();
    const publish = () =>
      !abort.signal.aborted &&
      latest.current === captured &&
      sequence.current === turn;
    api<unknown>(
      `/quota-policies/temporary-increases/history?limit=25&offset=${offset}${query ? `&policy_id=${encodeURIComponent(query)}` : ""}`,
      { signal: abort.signal },
    )
      .then((raw) => {
        if (!publish()) return;
        const page = readTemporaryHistory(
          raw,
          25,
          offset,
          query,
          definition,
          moneySubjectDefinition(configParameterCatalog(config)),
        );
        if (!page)
          throw new Error(
            "History response is invalid; reload before reviewing changes.",
          );
        setOwner(captured);
        setData(page);
      })
      .catch((cause) => {
        if (publish()) setError((cause as Error).message);
      })
      .finally(() => {
        if (publish()) setLoading(false);
      });
    return () => {
      abort.abort();
      sequence.current++;
    };
  }, [authority, allowed, offset, query, revision]);
  if (!allowed) return null;
  const page = owner === authority ? data : null;
  return (
    <section
      className="panel quota-section quota-temporary-history"
      aria-label="Budget history"
    >
      <div className="quota-section-head">
        <div>
          <h2 aria-label="Budget history">
            Budget history
            <Help>
              Temporary ceiling changes, including recovery while the feature is
              disabled. Declared YAML base changes may be masked by console
              overrides.
            </Help>
          </h2>
        </div>
        <button
          className="btn secondary"
          disabled={loading}
          onClick={() => setRevision((v) => v + 1)}
        >
          Reload history
        </button>
      </div>
      <form
        className="quota-history-filter"
        onSubmit={(e) => {
          e.preventDefault();
          if (filter !== "" && !/^[a-z][a-z0-9_-]{1,63}$/.test(filter)) {
            setError("Enter an exact canonical policy ID.");
            return;
          }
          setOffset(0);
          setQuery(filter);
          setRevision((v) => v + 1);
        }}
      >
        <label>
          Policy ID
          <input
            value={filter}
            maxLength={64}
            onChange={(e) => setFilter(e.target.value)}
            placeholder="All policies"
          />
        </label>
        <button className="btn secondary" disabled={loading}>
          Apply history filter
        </button>
      </form>
      {error && (
        <p role="alert" className="error">
          {error}
        </p>
      )}
      {loading && <p role="status">Loading budget history…</p>}
      {page && !page.items.length && (
        <p>No temporary budget changes recorded.</p>
      )}
      <div className="quota-history-list">
        {page?.items.map((row) => (
          <article className="quota-window" key={row.id}>
            <h3>
              {row.policy_id} ·{" "}
              {row.source === "yaml"
                ? "Declared YAML base"
                : "Effective policy"}
            </h3>
            <code>
              {row.occurred_at} · {row.action} · quota version{" "}
              {row.quota_version}
            </code>
            <div className="quota-history-contexts">
              <section>
                <h4>Before</h4>
                <Context value={row.before_policy} />
              </section>
              <section>
                <h4>After</h4>
                <Context value={row.after_policy} />
              </section>
            </div>
            <small>
              Actor {row.actor} · Request {row.request_id || "Unavailable"}
              {row.trace_id && ` · Trace ${row.trace_id}`}
            </small>
          </article>
        ))}
      </div>
      {page && (
        <div className="quota-section-head">
          <small>
            {page.total} changes · offset {page.offset}
          </small>
          <div className="actions">
            <button
              className="btn secondary"
              disabled={loading || offset === 0}
              onClick={() => setOffset(Math.max(0, offset - 25))}
            >
              Previous history
            </button>
            <button
              className="btn secondary"
              disabled={loading || !page.truncated || offset + 25 > 10000}
              onClick={() => setOffset(offset + 25)}
            >
              Next history
            </button>
          </div>
        </div>
      )}
    </section>
  );
}
