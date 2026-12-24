import { Modal } from "./Modal";
import { PageTitle } from "./PageTitle";
import { useTeamNames } from "./teamNames";
import { Help } from "./Help";
import type { BudgetChargeSummary } from "./BudgetChargeConsistency";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import "./usageTags.css";

// Governed attribution groups: the versioned rule set, its
// history and the spend report with explicit coverage.

export type AttributionPolicy = {
  groups: { id: string; kind: string; team_id: string; name?: string }[];
  rules: {
    id: string;
    group: string;
    precedence: number;
    key_ids?: string[];
    models?: string[];
  }[];
  teams: { team_id: string; unmatched: string; default_group?: string }[];
};

export type AttributionSnapshot = {
  version: number;
  source: "yaml" | "console";
  fingerprint: string;
  policy: AttributionPolicy;
  created_at: string;
  base_fingerprint: string;
  base_differs: boolean;
  group_kinds: string[];
  orphaned_group_policies?: string[];
};

export type AttributionVersion = {
  version: number;
  source: string;
  groups: number;
  rules: number;
  teams: number;
  actor: string;
  created_at: string;
};

export type AttributionReport = {
  coverage: {
    events: number;
    by_rule: number;
    team_default: number;
    unmatched: number;
    not_evaluated: number;
    versions: number[];
  };
  groups: {
    team: string;
    group: string;
    source: string;
    requests: number;
    input_tokens: number;
    output_tokens: number;
    estimated_usd: string;
    // What the group's budgets took (budget_charge_reports).
    budget_charge?: BudgetChargeSummary;
    valued_known: number;
    valued_partial: number;
    valued_unknown: number;
    not_valued: number;
  }[];
  truncated: boolean;
};

export function validAttributionSnapshot(v: unknown): v is AttributionSnapshot {
  const s = v as AttributionSnapshot;
  return (
    !!s &&
    typeof s.version === "number" &&
    (s.source === "yaml" || s.source === "console") &&
    !!s.policy &&
    Array.isArray(s.policy.groups) &&
    Array.isArray(s.policy.rules) &&
    Array.isArray(s.policy.teams)
  );
}

export function coverageShare(part: number, total: number): string {
  if (!total) return "—";
  return `${Math.round((part / total) * 1000) / 10}%`;
}

export function AttributionGroupsPage({
  config,
  csrf,
}: {
  config: Config | null;
  csrf: string;
}) {
  const [snapshot, setSnapshot] = useState<AttributionSnapshot | null>(null);
  const [history, setHistory] = useState<AttributionVersion[]>([]);
  const [report, setReport] = useState<AttributionReport | null>(null);
  const [editing, setEditing] = useState(false);
  const teamNames = useTeamNames();
  const [draft, setDraft] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [reload, setReload] = useState(0);
  const active = useRef<AbortController | null>(null);
  const enabled =
    !!config?.features.attribution_groups && can(config, "quotas:read");
  const writable =
    enabled && config?.admin_role === "admin" && can(config, "quotas:manage");
  useEffect(() => {
    active.current?.abort();
    const controller = new AbortController();
    active.current = controller;
    setError("");
    if (!enabled) return () => controller.abort();
    setBusy(true);
    const signal = controller.signal;
    void Promise.all([
      api<AttributionSnapshot>("/attribution-groups", { signal }),
      api<{ items: AttributionVersion[] }>(
        "/attribution-groups/versions?limit=20",
        { signal },
      ),
      api<AttributionReport>("/attribution-groups/report", { signal }),
    ])
      .then(([value, versions, spend]) => {
        if (!validAttributionSnapshot(value))
          throw new Error("Invalid attribution rules response");
        if (signal.aborted) return;
        setSnapshot(value);
        setDraft(JSON.stringify(value.policy, null, 2));
        setHistory(versions.items ?? []);
        setReport(spend);
      })
      .catch((cause) => {
        if (!signal.aborted) setError((cause as Error).message);
      })
      .finally(() => {
        if (!signal.aborted) setBusy(false);
      });
    return () => controller.abort();
  }, [enabled, reload, config?.version]);

  async function save(revert = false) {
    if (!snapshot) return;
    setError("");
    if (!revert)
      try {
        const parsed = JSON.parse(draft);
        if (!parsed || typeof parsed !== "object" || Array.isArray(parsed))
          throw new Error();
      } catch {
        setError("Rules require a JSON object with groups, rules and teams.");
        return;
      }
    const controller = active.current!;
    setBusy(true);
    // On success the reload below clears busy once the saved version is in
    // the editor; clearing it here first enabled the editor for a frame, and
    // what was typed then was overwritten by the reload.
    let reloading = false;
    try {
      const body = revert
        ? JSON.stringify({ version: snapshot.version })
        : `{"version":${snapshot.version},"policy":${draft}}`;
      const value = await api<AttributionSnapshot>(
        "/attribution-groups",
        { method: revert ? "DELETE" : "PUT", signal: controller.signal, body },
        csrf,
      );
      if (!validAttributionSnapshot(value))
        throw new Error("Invalid attribution rules response");
      if (!controller.signal.aborted) {
        setEditing(false);
        reloading = true;
        setReload((v) => v + 1);
      }
    } catch (cause) {
      if (!controller.signal.aborted) setError((cause as Error).message);
    } finally {
      if (!controller.signal.aborted && !reloading) setBusy(false);
    }
  }

  const c = report?.coverage;
  const groups = new Map(
    snapshot?.policy.groups.map((group) => [group.id, group]),
  );
  const budgetCharges = report?.groups.some((group) => group.budget_charge);
  return (
    <div className="usage-tags-page usage-tag-admin">
      <div className="page-heading">
        <PageTitle title="Attribution groups">
          Attribute requests to a team’s application, harness, repository or
          custom group based on the authenticated key and model. Groups track
          financial ownership. Usage tags remain a separate, declared dimension.
        </PageTitle>
        {writable && (
          <button
            className="primary"
            disabled={!snapshot || busy}
            onClick={() => {
              if (!snapshot) return;
              setDraft(JSON.stringify(snapshot.policy, null, 2));
              setEditing(true);
            }}
          >
            Edit rules
          </button>
        )}
      </div>
      {!enabled ? (
        <section className="panel">
          <h2>
            {config?.features.attribution_groups
              ? "Global quota read access required"
              : "Attribution groups are disabled"}
          </h2>
        </section>
      ) : (
        <>
          {editing && writable && snapshot && (
            <Modal
              title="Edit attribution rules"
              onClose={() => setEditing(false)}
              busy={busy}
            >
              {error && (
                <p role="alert" className="identity-message">
                  {error}
                </p>
              )}
              <section className="usage-tag-policy">
                <form
                  onSubmit={(e) => {
                    e.preventDefault();
                    void save();
                  }}
                >
                  <div className="field-with-help">
                    <label>
                      Attribution rules JSON
                      <textarea
                        aria-label="Attribution rules JSON"
                        rows={8}
                        autoFocus
                        value={draft}
                        onChange={(e) => setDraft(e.target.value)}
                        disabled={!writable || busy}
                        spellCheck={false}
                      />
                    </label>
                    <Help>
                      A rule matches its group's team only, by key_ids and/or
                      models; the lowest precedence wins. A team's unmatched
                      setting is unattributed, default_group or deny (refused
                      before any provider call). A group targeted by an enabled
                      budget cannot be removed.
                    </Help>
                  </div>
                  <div className="usage-tag-actions">
                    <button
                      className="identity-button"
                      type="button"
                      disabled={busy}
                      onClick={() => setEditing(false)}
                    >
                      Cancel
                    </button>
                    <button className="primary" disabled={busy} type="submit">
                      Publish new version
                    </button>
                    <button
                      className="identity-button"
                      disabled={busy || !snapshot.base_differs}
                      type="button"
                      onClick={() => {
                        if (
                          window.confirm(
                            "Publish the YAML rules again as a new version? Recorded requests keep their version.",
                          )
                        )
                          void save(true);
                      }}
                    >
                      Revert rules to YAML
                    </button>
                  </div>
                </form>
              </section>
            </Modal>
          )}
          {snapshot && (
            <section
              className="panel usage-tag-policy"
              aria-label="Configured attribution groups"
              data-records
            >
              <h2>Configured groups</h2>
              {snapshot.policy.groups.length ? (
                <div className="usage-tag-table">
                  <table>
                    <thead>
                      <tr>
                        <th scope="col">Group</th>
                        <th scope="col">Team</th>
                        <th scope="col">Kind</th>
                      </tr>
                    </thead>
                    <tbody>
                      {snapshot.policy.groups.map((group) => (
                        <tr key={group.id}>
                          <td title={group.id}>
                            <strong>{group.name || group.id}</strong>
                          </td>
                          <td title={group.team_id}>
                            {teamNames[group.team_id] || group.team_id}
                          </td>
                          <td>{group.kind}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              ) : (
                <p>No attribution groups are configured.</p>
              )}
            </section>
          )}
          <section className="panel usage-tag-policy">
            <header>
              <h2 aria-label="Spend by group (last 30 days)">
                Spend by group (last 30 days)
                <Help>
                  Estimated USD sums known price book valuations, including
                  discounts and margins. Partial, unknown and not valued
                  requests are counted separately, never as zero. Charged
                  against budget, when shown, is what the budgets took at the
                  approved rates (or the reconciled invoice).
                </Help>
              </h2>

              <button
                className="identity-button"
                disabled={busy}
                onClick={() => setReload((v) => v + 1)}
              >
                Refresh attribution
              </button>
            </header>
            {c && (
              <div
                className="usage-tag-facts"
                aria-label="Attribution coverage"
              >
                <span>{c.events} events</span>
                <span>
                  By rule: {c.by_rule} ({coverageShare(c.by_rule, c.events)})
                </span>
                <span>
                  Team default: {c.team_default} (
                  {coverageShare(c.team_default, c.events)})
                </span>
                <span>
                  Unmatched: {c.unmatched} (
                  {coverageShare(c.unmatched, c.events)})
                </span>
                <span>
                  Not evaluated: {c.not_evaluated} (
                  {coverageShare(c.not_evaluated, c.events)})
                </span>
                <span>Rule versions: {c.versions.join(", ") || "none"}</span>
              </div>
            )}

            {report && report.groups.length === 0 && (
              <p>No attributed requests in this window.</p>
            )}
            {report && report.groups.length > 0 && (
              <div className="table-scroll">
                <table aria-label="Spend by attribution group">
                  <thead>
                    <tr>
                      <th>Team</th>
                      <th>Group</th>
                      <th>Source</th>
                      <th>Requests</th>
                      <th>Tokens in/out</th>
                      <th>Estimated USD</th>
                      {budgetCharges && <th>Charged against budget</th>}
                      <th>Not priced</th>
                    </tr>
                  </thead>
                  <tbody>
                    {report.groups.map((g) => (
                      <tr key={`${g.team}/${g.group}/${g.source}`}>
                        <td title={g.team}>{teamNames[g.team] || g.team}</td>
                        <td title={g.group}>
                          {groups.get(g.group)?.name ||
                            g.group ||
                            "(unattributed)"}
                        </td>
                        <td>{g.source}</td>
                        <td>{g.requests}</td>
                        <td>
                          {g.input_tokens} / {g.output_tokens}
                        </td>
                        <td>{g.estimated_usd}</td>
                        {budgetCharges && (
                          <td>
                            {g.budget_charge
                              ? `${g.budget_charge.charged_usd}${g.budget_charge.held ? ` (+${g.budget_charge.held} held)` : ""}`
                              : "—"}
                          </td>
                        )}
                        <td>
                          {g.valued_partial + g.valued_unknown + g.not_valued}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
            {report?.truncated && <p>Only the 500 largest rows are shown.</p>}
            <a
              className="identity-button"
              href="/api/v1/admin/attribution-groups/report?format=csv"
              download
            >
              Download CSV
            </a>
          </section>
          <details className="feature-group panel usage-tag-policy">
            <summary>Rules and team defaults</summary>
            {snapshot && (
              <>
                {(snapshot.orphaned_group_policies ?? []).length > 0 && (
                  <p role="alert" className="insight-error">
                    These group budgets name a group this version does not
                    define and limit nothing:{" "}
                    {snapshot.orphaned_group_policies!.join(", ")}
                  </p>
                )}
                <div className="usage-tag-facts">
                  <span>Version {snapshot.version}</span>
                  <span>Source: {snapshot.source}</span>
                  <span>
                    {snapshot.base_differs
                      ? "Differs from the YAML base"
                      : "Matches the YAML base"}
                  </span>
                  <span>{snapshot.policy.groups.length} / 256 groups</span>
                  <span>{snapshot.policy.rules.length} / 512 rules</span>
                </div>
                <div className="table-scroll">
                  <table aria-label="Attribution rules in force">
                    <thead>
                      <tr>
                        <th>Team</th>
                        <th>Precedence</th>
                        <th>Rule</th>
                        <th>Group</th>
                        <th>Keys</th>
                        <th>Models</th>
                      </tr>
                    </thead>
                    <tbody>
                      {/* A precedence is unique within its group's team only,
                      so rules are listed per team, the lowest (winning)
                      precedence first; without the team two teams' rules
                      would read as a tie. */}
                      {snapshot.policy.rules
                        .map((rule) => ({
                          rule,
                          team:
                            snapshot.policy.groups.find(
                              (g) => g.id === rule.group,
                            )?.team_id ?? "",
                        }))
                        .sort(
                          (a, b) =>
                            a.team.localeCompare(b.team) ||
                            a.rule.precedence - b.rule.precedence,
                        )
                        .map(({ rule, team }) => (
                          <tr key={rule.id}>
                            <td title={team}>
                              {teamNames[team] || team || "—"}
                            </td>
                            <td>{rule.precedence}</td>
                            <td>{rule.id}</td>
                            <td>{rule.group}</td>
                            <td>
                              {rule.key_ids?.length
                                ? rule.key_ids.join(", ")
                                : "any key"}
                            </td>
                            <td>
                              {rule.models?.length
                                ? rule.models.join(", ")
                                : "any model"}
                            </td>
                          </tr>
                        ))}
                    </tbody>
                  </table>
                </div>
                <div className="table-scroll">
                  <table aria-label="Attribution team defaults">
                    <thead>
                      <tr>
                        <th>Team</th>
                        <th>When no rule matches</th>
                        <th>Default group</th>
                      </tr>
                    </thead>
                    <tbody>
                      {snapshot.policy.teams.map((team) => (
                        <tr key={team.team_id}>
                          <td title={team.team_id}>
                            {teamNames[team.team_id] || team.team_id}
                          </td>
                          <td>{team.unmatched}</td>
                          <td>{team.default_group || "—"}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
                <details className="feature-group">
                  <summary>Effective rules JSON</summary>
                  <pre aria-label="Effective attribution rules JSON">
                    {JSON.stringify(snapshot.policy, null, 2)}
                  </pre>
                </details>
                {!writable && (
                  <p>Publishing requires a global administrator.</p>
                )}
              </>
            )}
          </details>
          <details className="feature-group panel usage-tag-policy">
            <summary>Version history</summary>
            {history.length === 0 ? (
              <p>No versions yet.</p>
            ) : (
              <div className="table-scroll">
                <table aria-label="Attribution rule versions">
                  <thead>
                    <tr>
                      <th>Version</th>
                      <th>Source</th>
                      <th>Groups / rules / teams</th>
                      <th>Actor</th>
                      <th>Created</th>
                    </tr>
                  </thead>
                  <tbody>
                    {history.map((v) => (
                      <tr key={v.version}>
                        <td>{v.version}</td>
                        <td>{v.source}</td>
                        <td>
                          {v.groups} / {v.rules} / {v.teams}
                        </td>
                        <td>{v.actor}</td>
                        <td>{new Date(v.created_at).toLocaleString()}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </details>
        </>
      )}
      {!(enabled && snapshot && writable && editing) && error && (
        <p role="alert" className="insight-error">
          Attribution unavailable: {error}
        </p>
      )}
      {busy && !snapshot && enabled && <p>Loading attribution rules…</p>}
    </div>
  );
}
