import { FormerTeamOptions } from "./formerTeams";
import { originOptions } from "./requestOrigin";
import { UsageTagFields } from "./UsageTagFields";
import { useId, useState, type Dispatch, type SetStateAction } from "react";
import { ChevronDown, X } from "lucide-react";
import { Help } from "./Help";
import { useTeamNames } from "./teamNames";
import type { Config, Report } from "./api";
import { featureAvailable } from "./featureAccess";
import {
  analyticsOrigins,
  teamScoped,
  type AnalyticsFilters,
} from "./analyticsQuery";

const rangeOptions = [
  ["15m", "Last 15 minutes"],
  ["1h", "Last hour"],
  ["24h", "Last 24 hours"],
  ["7d", "Last 7 days"],
  ["30d", "Last 30 days"],
  ["90d", "Last 90 days"],
  ["custom", "Custom range"],
] as const;

export function AnalyticsFilterForm({
  config,
  report,
  draft,
  applied,
  setDraft,
  apply,
  validation,
  initial,
  wholeOrganization = false,
}: {
  config: Config;
  report: Report | null;
  draft: AnalyticsFilters;
  applied: AnalyticsFilters;
  setDraft: Dispatch<SetStateAction<AnalyticsFilters>>;
  apply: (next?: AnalyticsFilters) => void;
  validation: string;
  // The filters "Reset" goes back to: the ones the screen opened with.
  initial: AnalyticsFilters;
  // An organization administrator may read all the teams of its
  // organization at once: the team selector then opens with it.
  wholeOrganization?: boolean;
}) {
  const storageKey = "filters-open:Analytics filters";
  const [open, setOpen] = useState(() => {
    try {
      return localStorage.getItem(storageKey) === "1";
    } catch {
      return false;
    }
  });
  const bodyID = useId();
  const teamNames = useTeamNames();
  const scoped = teamScoped(config);
  // A team the selector does not list: one that the organization's by-team
  // ranking names and the session no longer holds (deleted, or moved away
  // with no departure on record). It is shown as chosen, never as another
  // option; the server answers with what it recorded in the organization.
  const unlisted =
    scoped &&
    !!draft.team &&
    !config.viewer_team_ids.includes(draft.team) &&
    !(config.former_teams || []).some((t) => t.id === draft.team);
  function set<K extends keyof AnalyticsFilters>(
    key: K,
    value: AnalyticsFilters[K],
  ) {
    setDraft((v) => ({ ...v, [key]: value }));
  }
  const pending = JSON.stringify(draft) !== JSON.stringify(applied);
  const filterCount = [
    "principal",
    "model",
    "team",
    "provider",
    "key_id",
    "operation",
    "end_user",
    "origin",
    "tags",
  ].filter((k) => applied[k as keyof AnalyticsFilters]).length;
  const choices = (
    field: "principal" | "model" | "provider" | "key_id" | "operation",
  ): string[] => {
    const group =
      field === "key_id" ? "by_key" : (("by_" + field) as keyof Report);
    const stored = (report?.[group] || []) as { name: string }[];
    const configured =
      field === "model"
        ? config.models.map((x) => x.id)
        : field === "provider"
          ? config.providers.map((x) => x.id)
          : field === "key_id"
            ? config.keys.map((x) => x.id)
            : [];
    return [
      ...new Set([...stored.map((x) => x.name), ...configured].filter(Boolean)),
    ].sort();
  };
  return (
    <form
      className="analysis-filters"
      data-records-filter
      aria-label="Analytics filters"
      onSubmit={(event) => {
        event.preventDefault();
        apply();
        if (window.matchMedia("(max-width: 767px)").matches) setOpen(false);
      }}
    >
      <div className="analysis-filter-bar">
        <select
          aria-label="Time range"
          value={draft.range}
          onChange={(e) => {
            set("range", e.target.value);
            if (e.target.value === "custom") setOpen(true);
          }}
        >
          {rangeOptions.map(([value, label]) => (
            <option key={value} value={value}>
              {label}
            </option>
          ))}
        </select>
        <button
          type="button"
          className="identity-button analysis-filter-toggle"
          aria-label={open ? "Hide filters" : "Show filters"}
          aria-expanded={open}
          aria-controls={bodyID}
          onClick={() => {
            setOpen(!open);
            try {
              localStorage.setItem(storageKey, open ? "0" : "1");
            } catch {
              // The controls remain usable without browser storage.
            }
          }}
        >
          Filters{" "}
          {filterCount > 0 && (
            <span className="filter-count">{filterCount}</span>
          )}
          <ChevronDown size={14} aria-hidden="true" />
        </button>
        <button type="submit" className="identity-button">
          Apply analytics filters
        </button>
        <button
          type="button"
          className="icon-button"
          aria-label="Reset analytics filters"
          title="Reset analytics filters"
          onClick={() => {
            const next = { ...initial };
            setDraft(next);
            apply(next);
          }}
        >
          <X size={14} aria-hidden="true" />
        </button>
        <Help label="About analytics filters">
          Exact filters, up to 90 days, in your local timezone.
        </Help>
        {pending && (
          <span className="muted" role="status">
            Unapplied changes
          </span>
        )}
      </div>
      <div id={bodyID} className="analysis-filter-grid" hidden={!open}>
        {draft.range === "custom" && (
          <>
            <label>
              From
              <input
                aria-label="From"
                type="datetime-local"
                value={draft.from}
                onChange={(e) => set("from", e.target.value)}
                required={open}
              />
            </label>
            <label>
              To
              <input
                aria-label="To"
                type="datetime-local"
                value={draft.to}
                onChange={(e) => set("to", e.target.value)}
                required={open}
              />
            </label>
          </>
        )}
        {(
          ["model", "provider", "principal", "key_id", "operation"] as const
        ).map((field) => {
          const label = {
            model: "Model",
            provider: "Provider",
            principal: "Principal",
            key_id: "API key ID",
            operation: "Operation",
          }[field];
          return (
            <label key={field}>
              {label}
              <input
                aria-label={label}
                list={"analytics-" + field}
                placeholder={"Any " + label.toLowerCase()}
                value={draft[field]}
                maxLength={255}
                onChange={(e) => set(field, e.target.value)}
              />
              <datalist id={"analytics-" + field}>
                {choices(field).map((x) => (
                  <option key={x} value={x} />
                ))}
              </datalist>
            </label>
          );
        })}
        {config.features.end_user_tracking && (
          <label>
            End user
            <input
              aria-label="End user"
              placeholder="Any end user"
              value={draft.end_user || ""}
              maxLength={128}
              onChange={(e) => set("end_user", e.target.value)}
            />
          </label>
        )}
        {featureAvailable(config, "evaluation_tracing") && (
          <label>
            Origin
            <select
              aria-label="Origin"
              value={draft.origin || ""}
              onChange={(e) => set("origin", e.target.value)}
            >
              <option value="">All origins</option>
              {originOptions(analyticsOrigins).map((o) => (
                <option key={o.value} value={o.value}>
                  {o.label}
                </option>
              ))}
            </select>
          </label>
        )}
        <label>
          Team
          {scoped ? (
            <select
              aria-label="Team"
              value={draft.team}
              onChange={(e) => set("team", e.target.value)}
            >
              {wholeOrganization && <option value="">All teams</option>}
              {config.viewer_team_ids.map((id) => (
                <option key={id} value={id} title={id}>
                  {teamNames[id] || id}
                </option>
              ))}
              <FormerTeamOptions config={config} />
              {unlisted && <option value={draft.team}>{draft.team}</option>}
            </select>
          ) : (
            <>
              <input
                aria-label="Team"
                list="analytics-team"
                value={draft.team}
                maxLength={255}
                placeholder="Any team"
                onChange={(e) => set("team", e.target.value)}
              />
              <datalist id="analytics-team">
                {[
                  ...new Set(
                    [
                      ...config.keys.map((k) => k.team),
                      ...(report?.by_team.map((x) => x.name) || []),
                    ].filter(Boolean),
                  ),
                ].map((id) => (
                  <option key={id} value={id} />
                ))}
              </datalist>
            </>
          )}
        </label>
        <UsageTagFields
          enabled={!!config.features.usage_tags}
          tags={draft.tags}
          onTags={(value) => set("tags", value)}
          dimension={draft.tag_dimension}
          onDimension={(value) => set("tag_dimension", value)}
        />
      </div>
      {validation && (
        <p className="analysis-error" role="alert">
          {validation}
        </p>
      )}
    </form>
  );
}
