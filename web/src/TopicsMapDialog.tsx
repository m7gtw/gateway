import { Help } from "./Help";
import { useEffect, useState } from "react";
import { api, type Config, type Team } from "./api";
import { localTime } from "./format";
import {
  estimateRows,
  type TopicEstimate,
  type TopicFacet,
  type TopicMap,
} from "./topicsModel.ts";

// The new map dialog: a live map, or a snapshot of a window.
// Nothing is created before the Estimate step answered: what the filter
// matches, the tokens of a unit and, for a reader who sees costs, what the
// summaries would cost. The estimate calls no model and reads no content.

type Form = {
  scope: "team" | "organization";
  team_id: string;
  organization_id: string;
  name: string;
  unit: string;
  filter: string;
  sample_rate: string;
  facets: string[];
  small_sample: boolean;
  window_from: string;
  window_to: string;
  summarise_new: string;
  budget_usd_per_day: string;
};

function localInput(d: Date) {
  return new Date(d.getTime() - d.getTimezoneOffset() * 60000)
    .toISOString()
    .slice(0, 16);
}

function body(kind: "live" | "snapshot", f: Form) {
  const iso = (v: string) => {
    const d = new Date(v);
    return Number.isNaN(d.getTime()) ? "" : d.toISOString();
  };
  return {
    kind,
    scope: f.scope,
    ...(f.scope === "team"
      ? { team_id: f.team_id }
      : { organization_id: f.organization_id.trim() }),
    name: f.name.trim(),
    unit: f.unit,
    filter: f.filter.trim(),
    sample_rate: Number(f.sample_rate),
    facets: f.facets,
    small_sample: f.small_sample,
    ...(kind === "snapshot"
      ? {
          window_from: iso(f.window_from),
          window_to: iso(f.window_to),
          ...(f.summarise_new.trim() !== ""
            ? { summarise_new: Number(f.summarise_new) }
            : {}),
        }
      : {}),
    ...(f.budget_usd_per_day.trim() !== ""
      ? { budget_usd_per_day: Number(f.budget_usd_per_day) }
      : {}),
  };
}

export function TopicsMapDialog({
  kind,
  config,
  csrf,
  units,
  onClose,
}: {
  kind: "live" | "snapshot";
  config: Config;
  csrf: string;
  units: string[];
  onClose: (created?: TopicMap) => void;
}) {
  const [teams, setTeams] = useState<Team[]>([]);
  const [facets, setFacets] = useState<TopicFacet[]>([]);
  const [form, setForm] = useState<Form>(() => {
    const now = new Date();
    return {
      scope: "team",
      team_id: "",
      organization_id: config.admin_organization_id ?? "",
      name: "",
      unit: "trace",
      filter: "",
      sample_rate: "1",
      facets: ["intent"],
      small_sample: false,
      window_from: localInput(new Date(now.getTime() - 7 * 86400000)),
      window_to: localInput(now),
      summarise_new: "",
      budget_usd_per_day: "",
    };
  });
  const [estimate, setEstimate] = useState<TopicEstimate | null>(null);
  // The estimate could not be computed for a reason that is not the form's:
  // creating is still allowed, and says it has no estimate.
  const [unestimated, setUnestimated] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    api<{ data: Team[] }>("/teams")
      .then((r) => {
        const list = r.data ?? [];
        setTeams(list);
        setForm((f) => (f.team_id ? f : { ...f, team_id: list[0]?.id ?? "" }));
      })
      .catch(() => setTeams([]));
    api<{ facets: TopicFacet[] }>("/topics/facets")
      .then((r) => setFacets(r.facets ?? []))
      .catch((e: Error) => setError(e.message));
  }, []);

  // Any change to the form makes the estimate stale.
  const set = (patch: Partial<Form>) => {
    setForm((f) => ({ ...f, ...patch }));
    setEstimate(null);
    setUnestimated(false);
  };
  const unitAllowed = (u: string) =>
    u === "session"
      ? !!config.features.session_tracking
      : u === "run"
        ? !!config.features.agent_recognition
        : true;
  // A team's own facets belong to maps of that team.
  const offered = facets.filter(
    (f) => f.builtin || (form.scope === "team" && f.team_id === form.team_id),
  );
  const chosen = form.facets.filter((k) => offered.some((f) => f.key === k));
  const ready =
    form.name.trim() !== "" &&
    chosen.length > 0 &&
    (form.scope === "team"
      ? form.team_id !== ""
      : form.organization_id.trim() !== "");
  const title = kind === "live" ? "New live map" : "New snapshot";

  const send = async (path: string) => {
    setBusy(true);
    setError("");
    try {
      return await api<unknown>(
        path,
        {
          method: "POST",
          body: JSON.stringify(body(kind, { ...form, facets: chosen })),
        },
        csrf,
      );
    } catch (e) {
      const err = e as Error & { status?: number };
      setError(err.message);
      if (path.endsWith("/estimate") && (err.status ?? 0) >= 500)
        setUnestimated(true);
      return null;
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="modal-backdrop topics-backdrop" onClick={() => onClose()}>
      <form
        className="traces-dialog topics-dialog"
        role="dialog"
        aria-label={title}
        onClick={(e) => e.stopPropagation()}
        onSubmit={(e) => e.preventDefault()}
      >
        <div className="heading-with-help">
          <h3>{title}</h3>
          <Help>
            {kind === "live"
              ? "A live map keeps reading the traffic that matches its filter: it summarises each finished unit, assigns it to a topic and is fitted again on the refit schedule."
              : "A snapshot reads one window once: it is fitted a single time and then frozen, so its topics do not move."}
          </Help>
        </div>

        {error && (
          <p className="journey-error" role="alert">
            {error}
          </p>
        )}
        <div className="topics-form-grid">
          <label>
            <span>Name</span>
            <input
              name="name"
              type="text"
              maxLength={120}
              value={form.name}
              onChange={(e) => set({ name: e.target.value })}
            />
          </label>
          <label>
            <span>Scope</span>
            <select
              name="scope"
              value={form.scope}
              onChange={(e) => set({ scope: e.target.value as Form["scope"] })}
            >
              <option value="team">One team</option>
              {config.features.organizations && (
                <option value="organization">
                  A whole organization (every team of it)
                </option>
              )}
            </select>
          </label>
          {form.scope === "team" ? (
            <label>
              <span>Team</span>
              <select
                name="team_id"
                value={form.team_id}
                onChange={(e) => set({ team_id: e.target.value })}
              >
                {teams.length === 0 && <option value="">No team</option>}
                {teams.map((t) => (
                  <option key={t.id} value={t.id}>
                    {t.name || t.id}
                  </option>
                ))}
              </select>
            </label>
          ) : (
            <label>
              <span>Organization ID</span>
              <input
                name="organization_id"
                type="text"
                maxLength={128}
                value={form.organization_id}
                onChange={(e) => set({ organization_id: e.target.value })}
              />
            </label>
          )}
          <label>
            <span>Unit</span>
            <select
              name="unit"
              value={form.unit}
              onChange={(e) => set({ unit: e.target.value })}
            >
              {units.map((u) => (
                <option key={u} value={u} disabled={!unitAllowed(u)}>
                  {u === "trace"
                    ? "Trace"
                    : u === "session"
                      ? `Session${unitAllowed(u) ? "" : " (needs session_tracking)"}`
                      : u === "run"
                        ? `Agent run${unitAllowed(u) ? "" : " (needs agent_recognition)"}`
                        : u}
                </option>
              ))}
            </select>
          </label>
          <label className="topics-form-wide">
            <span>Filter (query; empty reads everything)</span>
            <input
              name="filter"
              type="text"
              maxLength={4000}
              placeholder="model:chat* -origin:evaluation"
              value={form.filter}
              onChange={(e) => set({ filter: e.target.value })}
            />
          </label>
          <label>
            <span>Sample rate (above 0, at most 1)</span>
            <input
              name="sample_rate"
              type="number"
              min="0.001"
              max="1"
              step="0.001"
              value={form.sample_rate}
              onChange={(e) => set({ sample_rate: e.target.value })}
            />
          </label>
          <label>
            <span>Daily budget of this map, USD (optional)</span>
            <input
              name="budget_usd_per_day"
              type="number"
              min="0"
              max="100000"
              step="0.01"
              placeholder="The gateway budget applies"
              value={form.budget_usd_per_day}
              onChange={(e) => set({ budget_usd_per_day: e.target.value })}
            />
          </label>
          {kind === "snapshot" && (
            <>
              <label>
                <span>Window from</span>
                <input
                  name="window_from"
                  type="datetime-local"
                  value={form.window_from}
                  onChange={(e) => set({ window_from: e.target.value })}
                />
              </label>
              <label>
                <span>Window to (at most 30 days later)</span>
                <input
                  name="window_to"
                  type="datetime-local"
                  value={form.window_to}
                  onChange={(e) => set({ window_to: e.target.value })}
                />
              </label>
              <label>
                <span>New summaries at most (optional)</span>
                <input
                  name="summarise_new"
                  type="number"
                  min="0"
                  step="1"
                  placeholder="snapshot_max_new_summaries"
                  value={form.summarise_new}
                  onChange={(e) => set({ summarise_new: e.target.value })}
                />
              </label>
            </>
          )}
        </div>
        <fieldset className="topics-facets-field">
          <legend>Facets (1 to 8)</legend>
          {offered.map((f) => (
            <label key={f.key} className="topics-check">
              <input
                type="checkbox"
                name="facets"
                value={f.key}
                checked={chosen.includes(f.key)}
                onChange={(e) =>
                  set({
                    facets: e.target.checked
                      ? [...chosen, f.key]
                      : chosen.filter((k) => k !== f.key),
                  })
                }
              />
              <span>
                {f.name}
                {f.model_free ? " (no model call)" : ""}
                {!f.builtin ? " (this team's own)" : ""}
              </span>
            </label>
          ))}
        </fieldset>
        <label className="topics-check">
          <input
            type="checkbox"
            name="small_sample"
            checked={form.small_sample}
            onChange={(e) => set({ small_sample: e.target.checked })}
          />
          <span>
            Small sample: fit from ten summaries instead of waiting for
            refit.min_summaries (coarser topics)
          </span>
        </label>

        {estimate && (
          <section className="topics-estimate" aria-label="Estimate">
            <h4>Estimate</h4>
            <dl>
              {estimateRows(estimate).map(([k, v]) => (
                <div key={k}>
                  <dt>{k}</dt>
                  <dd>{v}</dd>
                </div>
              ))}
              <div>
                <dt>Window read</dt>
                <dd>
                  {localTime(estimate.window_from)} to{" "}
                  {localTime(estimate.window_to)}
                </dd>
              </div>
            </dl>
            <p className="drawer-intro">{estimate.note}</p>
          </section>
        )}
        {unestimated && (
          <p className="drawer-intro" role="status">
            The estimate is unavailable right now. You can still create the map;
            its spend is bounded by the daily budget.
          </p>
        )}

        <div className="traces-dialog-foot">
          <button
            type="button"
            className="identity-button"
            onClick={() => onClose()}
          >
            Cancel
          </button>
          <button
            type="button"
            className="identity-button"
            disabled={busy || !ready}
            onClick={async () => {
              const r = await send("/topics/maps/estimate");
              if (r) setEstimate(r as TopicEstimate);
            }}
          >
            Estimate
          </button>
          <button
            type="button"
            className="identity-button primary"
            disabled={busy || !ready || (!estimate && !unestimated)}
            title={
              estimate || unestimated
                ? undefined
                : "Estimate first: it shows what the map would read and cost"
            }
            onClick={async () => {
              const r = await send("/topics/maps");
              if (r) onClose(r as TopicMap);
            }}
          >
            Create
          </button>
        </div>
      </form>
    </div>
  );
}
