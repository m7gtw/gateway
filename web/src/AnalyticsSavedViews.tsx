import { Modal } from "./Modal";
import { Help } from "./Help";
import { useCallback, useEffect, useState } from "react";
import { ArrowRight, Bookmark, Plus, RefreshCw, Trash2, X } from "lucide-react";
import {
  api,
  can,
  compact,
  number,
  time,
  type Config,
  type Report,
} from "./api";
import { AnalyticsChart } from "./AnalyticsChart";
import {
  usageFilters,
  teamScoped,
  type AnalyticsFilters,
} from "./analyticsQuery";
import {
  defaultWidgets,
  definitionFromFilters,
  groupFilter,
  groupLabels,
  groupTruncated,
  maxWidgets,
  measureLabels,
  validSavedView,
  validSavedViewPage,
  widgetRows,
  type SavedView,
  type SavedViewPage,
  type ViewChart,
  type ViewGroup,
  type ViewMeasure,
  type ViewWidget,
} from "./analyticsViews";
import "./analyticsViews.css";

type Draft = {
  name: string;
  description: string;
  team: string;
  widgets: ViewWidget[];
};
const chartKind: Record<
  ViewMeasure,
  "requests" | "tokens" | "errors" | "latency"
> = {
  requests: "requests",
  tokens: "tokens",
  error_rate: "errors",
  latency: "latency",
};
function formatMeasure(measure: ViewMeasure, value: number | null) {
  if (value === null) return "Not reported";
  if (measure === "error_rate") return value.toFixed(1) + "%";
  if (measure === "latency") return number(Math.round(value)) + " ms";
  return compact(value);
}

// SavedViews lists, opens, saves and shares analytics views. Opening a view
// applies its filters; the report itself is always requested again with the
// reader's own session, so a share never shows data the reader cannot see.
export function SavedViews({
  config,
  csrf,
  applied,
  active,
  onOpen,
  onClose,
}: {
  config: Config;
  csrf: string;
  applied: AnalyticsFilters;
  active: SavedView | null;
  onOpen: (view: SavedView) => void;
  onClose: () => void;
}) {
  const [page, setPage] = useState<SavedViewPage | null>(null);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [selected, setSelected] = useState("");
  const [editing, setEditing] = useState<"new" | "edit" | null>(null);
  const [draft, setDraft] = useState<Draft | null>(null);
  const [busy, setBusy] = useState(false);
  const [conflict, setConflict] = useState(false);
  // The shared viewer token reads views but cannot save them: it names no
  // person (the server refuses its writes).
  const manage =
    can(config, "analytics_views:save") &&
    !(config.admin_role === "viewer" && !config.admin_user_id);
  const scoped = teamScoped(config);

  const load = useCallback(
    (signal?: AbortSignal) =>
      api<unknown>("/analytics/views", { signal })
        .then((value) => {
          if (!validSavedViewPage(value))
            throw new Error("The saved view list has an unexpected shape");
          setPage(value);
          setError("");
          return value;
        })
        .catch((e: Error) => {
          if (e.name !== "AbortError") setError(e.message);
          return null;
        }),
    [],
  );
  useEffect(() => {
    const abort = new AbortController();
    void load(abort.signal);
    return () => abort.abort();
  }, [load, config.version]);

  function startNew() {
    setEditing("new");
    setConflict(false);
    setNotice("");
    setDraft({
      name: "",
      description: "",
      team: "",
      widgets: active ? active.definition.widgets : defaultWidgets(),
    });
  }
  function startEdit(view: SavedView) {
    setEditing("edit");
    setConflict(false);
    // A team role cannot keep a share with a team it left: start from
    // private and say so, instead of a select that shows no matching team.
    const left =
      scoped && !!view.team && !config.viewer_team_ids.includes(view.team);
    setNotice(
      left
        ? `You are no longer in team ${view.team}: saving makes the view private unless you pick one of your teams.`
        : "",
    );
    setDraft({
      name: view.name,
      description: view.description,
      team: left ? "" : view.team || "",
      widgets: view.definition.widgets,
    });
  }
  async function submit() {
    if (!draft || busy || conflict) return;
    setBusy(true);
    setError("");
    try {
      const definition = definitionFromFilters(
        applied,
        draft.widgets,
        // An organization administrator has no implicit team: with none
        // chosen it reads its whole organization, so a team is always kept.
        usageFilters(config).team,
      );
      const body: Record<string, unknown> = {
        name: draft.name,
        description: draft.description,
        definition,
      };
      if (draft.team) body.team = draft.team;
      const update = editing === "edit" && active;
      if (update) body.version = active.version;
      const saved = await api<unknown>(
        update ? `/analytics/views/${active.id}` : "/analytics/views",
        { method: update ? "PUT" : "POST", body: JSON.stringify(body) },
        csrf,
      );
      if (!validSavedView(saved))
        throw new Error("The saved view has an unexpected shape");
      setEditing(null);
      setDraft(null);
      setNotice(update ? "View updated." : "View saved.");
      await load();
      onOpen(saved);
      setSelected(saved.id);
    } catch (cause) {
      const e = cause as Error & { status?: number };
      setConflict(e.status === 409 && editing === "edit");
      setError(e.message);
      if (e.status === 404 && editing === "edit") {
        setEditing(null);
        setDraft(null);
        onClose();
        await load();
      }
    } finally {
      setBusy(false);
    }
  }
  async function reloadActive() {
    if (!active || busy) return;
    setBusy(true);
    try {
      const fresh = await api<unknown>(`/analytics/views/${active.id}`);
      if (!validSavedView(fresh)) throw new Error("Unexpected view shape");
      onOpen(fresh);
      setConflict(false);
      setError("");
      setEditing(null);
      setDraft(null);
      await load();
    } catch (cause) {
      setError((cause as Error).message);
      if ((cause as { status?: number }).status === 404) onClose();
    } finally {
      setBusy(false);
    }
  }
  async function remove(view: SavedView) {
    if (
      !window.confirm(
        `Delete the saved view "${view.name}"? ${view.team && view.share_effective ? "Team " + view.team + " will lose it too. " : ""}This cannot be undone.`,
      )
    )
      return;
    setBusy(true);
    try {
      await api<void>(
        `/analytics/views/${view.id}?version=${view.version}`,
        { method: "DELETE" },
        csrf,
      );
      setNotice("View deleted.");
      onClose();
      setSelected("");
      await load();
    } catch (cause) {
      const e = cause as Error & { status?: number };
      setConflict(e.status === 409);
      setError(e.message);
      if (e.status === 404) {
        onClose();
        await load();
      }
    } finally {
      setBusy(false);
    }
  }
  function open() {
    const view = page?.items.find((v) => v.id === selected);
    if (view) {
      setNotice("");
      setError("");
      setEditing(null);
      onOpen(view);
    }
  }
  const own = page?.items.filter((v) => v.own) || [];
  const shared = page?.items.filter((v) => !v.own) || [];
  const atLimit = !!page && page.own_count >= page.own_limit;
  return (
    <section className="panel saved-views" aria-label="Saved views">
      <div className="analysis-section-head">
        <div>
          <div className="eyebrow">SAVED VIEWS</div>
          <h2>Dashboards</h2>
        </div>
        {page && (
          <span className="muted">
            {page.own_count} of {page.own_limit} saved by you
            {page.truncated ? " · list shortened to 200" : ""}
          </span>
        )}
      </div>
      <div className="saved-views-toolbar">
        <label className="analysis-inline-label">
          Open a saved view
          <select
            aria-label="Saved view"
            value={selected}
            onChange={(e) => setSelected(e.target.value)}
          >
            <option value="">
              {page && !page.items.length ? "No saved views yet" : "Choose…"}
            </option>
            {own.length > 0 && (
              <optgroup label="Yours">
                {own.map((v) => (
                  <option key={v.id} value={v.id}>
                    {v.name}
                    {v.team ? " · shared with " + v.team : ""}
                  </option>
                ))}
              </optgroup>
            )}
            {shared.length > 0 && (
              <optgroup label="Shared with you">
                {shared.map((v) => (
                  <option key={v.id} value={v.id}>
                    {v.name} · {v.team}
                  </option>
                ))}
              </optgroup>
            )}
          </select>
        </label>
        <button
          className="identity-button"
          disabled={!selected || busy}
          onClick={open}
        >
          Open view
        </button>
        {manage && (
          <button
            className="identity-button"
            disabled={busy || atLimit}
            title={atLimit ? "You reached the saved view limit" : undefined}
            onClick={startNew}
          >
            <Plus size={14} /> Save as new view
          </button>
        )}
      </div>
      {active && (
        <div className="saved-view-active" role="status">
          <Bookmark size={15} />
          <div>
            <strong>{active.name}</strong>
            <small>
              {active.own
                ? active.team
                  ? active.share_effective
                    ? `Yours · shared read-only with team ${active.team}`
                    : `Yours · not visible to team ${active.team}: you can no longer act for it`
                  : "Yours · private"
                : `Shared by ${active.owner} with team ${active.team}`}{" "}
              · version {active.version} · updated {time(active.updated_at)}
            </small>
            {active.description && <p>{active.description}</p>}
          </div>
          <div className="saved-view-actions">
            {manage && active.can_edit && (
              <button
                className="identity-button"
                disabled={busy}
                onClick={() => startEdit(active)}
              >
                Edit view
              </button>
            )}
            {manage && active.can_delete && (
              <button
                className="identity-button danger"
                disabled={busy}
                onClick={() => void remove(active)}
              >
                <Trash2 size={14} /> Delete
              </button>
            )}
            <button
              className="identity-button"
              aria-label="Close saved view"
              onClick={onClose}
            >
              <X size={14} /> Close
            </button>
          </div>
        </div>
      )}
      {notice && (
        <p className="saved-views-notice" role="status">
          {notice}
        </p>
      )}
      {error && !(editing && draft) && (
        <div className="identity-message saved-views-error" role="alert">
          {conflict
            ? "This view changed or was removed elsewhere. Reload it before saving again."
            : error}
          {conflict && active && (
            <button
              className="identity-button"
              onClick={() => void reloadActive()}
            >
              <RefreshCw size={14} /> Reload view
            </button>
          )}
        </div>
      )}
      {editing && draft && (
        <ViewEditor
          error={
            conflict
              ? "This view changed or was removed elsewhere. Reload it before saving again."
              : error
          }
          onReload={conflict && active ? reloadActive : undefined}
          submitBlocked={conflict}
          config={config}
          scoped={scoped}
          draft={draft}
          setDraft={setDraft}
          busy={busy}
          title={
            editing === "new"
              ? "Save the current filters as a view"
              : "Edit view"
          }
          submitLabel={editing === "new" ? "Save view" : "Save changes"}
          onSubmit={() => void submit()}
          onCancel={() => {
            setEditing(null);
            setDraft(null);
            setConflict(false);
            setError("");
          }}
        />
      )}
    </section>
  );
}

function ViewEditor({
  error,
  config,
  scoped,
  draft,
  setDraft,
  busy,
  title,
  submitLabel,
  onSubmit,
  onCancel,
  onReload,
  submitBlocked,
}: {
  error?: string;
  config: Config;
  scoped: boolean;
  draft: Draft;
  setDraft: (next: Draft) => void;
  busy: boolean;
  title: string;
  submitLabel: string;
  onSubmit: () => void;
  onCancel: () => void;
  onReload?: () => Promise<void>;
  submitBlocked: boolean;
}) {
  const setWidget = (i: number, patch: Partial<ViewWidget>) =>
    setDraft({
      ...draft,
      widgets: draft.widgets.map((w, j) => {
        if (j !== i) return w;
        const next = { ...w, ...patch };
        // A time series is a line; a dimension is bars or a table.
        if (next.group_by === "time") {
          next.chart = "line";
          delete next.limit;
        } else if (next.chart === "line") {
          next.chart = "bar";
          next.limit = next.limit || 10;
        }
        return next;
      }),
    });
  const valid =
    draft.name.trim().length > 0 &&
    draft.widgets.length > 0 &&
    draft.widgets.every((w) => w.title.trim().length > 0);
  return (
    <Modal
      title={title}
      onClose={onCancel}
      busy={busy}
      help={
        <Help>
          The view stores the applied filters and time range below, not the
          data. Anyone who opens it sees only the usage their own role allows.
        </Help>
      }
    >
      {error && (
        <p role="alert" className="identity-message">
          {error}
        </p>
      )}
      {onReload && (
        <button
          className="identity-button"
          disabled={busy}
          onClick={() => void onReload()}
        >
          <RefreshCw size={14} /> Reload view
        </button>
      )}
      <form
        className="saved-view-editor"
        aria-label={title}
        onSubmit={(e) => {
          e.preventDefault();
          if (valid && !busy && !submitBlocked) onSubmit();
        }}
      >
        <div className="saved-view-fields">
          <label className="analysis-inline-label">
            Name
            <input
              required
              maxLength={120}
              value={draft.name}
              onChange={(e) => setDraft({ ...draft, name: e.target.value })}
            />
          </label>
          <label className="analysis-inline-label">
            Description
            <input
              maxLength={500}
              value={draft.description}
              onChange={(e) =>
                setDraft({ ...draft, description: e.target.value })
              }
            />
          </label>
          <label className="analysis-inline-label">
            Sharing
            {scoped ? (
              <select
                aria-label="Share with team"
                value={draft.team}
                onChange={(e) => setDraft({ ...draft, team: e.target.value })}
              >
                <option value="">Private (only you)</option>
                {config.viewer_team_ids.map((id) => (
                  <option key={id} value={id}>
                    Read-only for team {id}
                  </option>
                ))}
              </select>
            ) : (
              <input
                aria-label="Share with team"
                placeholder="Team ID, empty for private"
                maxLength={256}
                value={draft.team}
                onChange={(e) =>
                  setDraft({ ...draft, team: e.target.value.trim() })
                }
              />
            )}
          </label>
        </div>
        <fieldset className="saved-view-widgets">
          <legend>
            Widgets ({draft.widgets.length} of {maxWidgets})
          </legend>
          {draft.widgets.map((w, i) => (
            <div className="saved-view-widget" key={i}>
              <label className="analysis-inline-label">
                Title
                <input
                  aria-label={`Widget ${i + 1} title`}
                  maxLength={80}
                  value={w.title}
                  onChange={(e) => setWidget(i, { title: e.target.value })}
                />
              </label>
              <label className="analysis-inline-label">
                Measure
                <select
                  aria-label={`Widget ${i + 1} measure`}
                  value={w.measure}
                  onChange={(e) =>
                    setWidget(i, { measure: e.target.value as ViewMeasure })
                  }
                >
                  {Object.entries(measureLabels).map(([value, label]) => (
                    <option key={value} value={value}>
                      {label}
                    </option>
                  ))}
                </select>
              </label>
              <label className="analysis-inline-label">
                Group by
                <select
                  aria-label={`Widget ${i + 1} group by`}
                  value={w.group_by}
                  onChange={(e) =>
                    setWidget(i, { group_by: e.target.value as ViewGroup })
                  }
                >
                  {Object.entries(groupLabels).map(([value, label]) => (
                    <option key={value} value={value}>
                      {label}
                    </option>
                  ))}
                </select>
              </label>
              <label className="analysis-inline-label">
                Chart
                <select
                  aria-label={`Widget ${i + 1} chart`}
                  value={w.chart}
                  disabled={w.group_by === "time"}
                  onChange={(e) =>
                    setWidget(i, { chart: e.target.value as ViewChart })
                  }
                >
                  {w.group_by === "time" ? (
                    <option value="line">Line</option>
                  ) : (
                    <>
                      <option value="bar">Bars</option>
                      <option value="table">Table</option>
                    </>
                  )}
                </select>
              </label>
              {w.group_by === "time" && (
                <span className="saved-view-widget-spacer" aria-hidden="true" />
              )}
              {w.group_by !== "time" && (
                <label className="analysis-inline-label">
                  Groups
                  <input
                    aria-label={`Widget ${i + 1} groups`}
                    type="number"
                    min={1}
                    max={20}
                    value={w.limit || 10}
                    onChange={(e) =>
                      setWidget(i, {
                        limit: Math.max(
                          1,
                          Math.min(20, Number(e.target.value) || 1),
                        ),
                      })
                    }
                  />
                </label>
              )}
              <button
                type="button"
                className="identity-button"
                aria-label={`Remove widget ${i + 1}`}
                disabled={draft.widgets.length <= 1}
                onClick={() =>
                  setDraft({
                    ...draft,
                    widgets: draft.widgets.filter((_, j) => j !== i),
                  })
                }
              >
                <X size={14} />
              </button>
            </div>
          ))}
          <button
            type="button"
            className="identity-button"
            disabled={draft.widgets.length >= maxWidgets}
            onClick={() =>
              setDraft({
                ...draft,
                widgets: [
                  ...draft.widgets,
                  {
                    title: "Top providers by requests",
                    measure: "requests",
                    group_by: "provider",
                    chart: "table",
                    limit: 10,
                  },
                ],
              })
            }
          >
            <Plus size={14} /> Add widget
          </button>
        </fieldset>
        <div className="analysis-filter-actions">
          <button type="button" className="identity-button" onClick={onCancel}>
            Cancel
          </button>
          <button
            type="submit"
            className="identity-button primary"
            disabled={busy || !valid || submitBlocked}
          >
            {submitLabel}
          </button>
        </div>
      </form>
    </Modal>
  );
}

// ViewDashboard draws a view's widgets from the reader's current report.
export function ViewDashboard({
  view,
  report,
  onFocus,
  onInspect,
}: {
  view: SavedView;
  report: Report;
  onFocus: (field: keyof AnalyticsFilters, value: string) => void;
  onInspect?: (field: keyof AnalyticsFilters, value: string) => void;
}) {
  return (
    <div className="saved-view-dashboard" aria-label={view.name + " dashboard"}>
      {view.definition.widgets.map((w, i) =>
        w.group_by === "time" ? (
          <AnalyticsChart
            key={i}
            report={report}
            kind={chartKind[w.measure]}
            title={w.title}
          />
        ) : (
          <GroupWidget
            key={i}
            widget={w}
            report={report}
            onFocus={onFocus}
            onInspect={onInspect}
          />
        ),
      )}
    </div>
  );
}

function GroupWidget({
  widget,
  report,
  onFocus,
  onInspect,
}: {
  widget: ViewWidget;
  report: Report;
  onFocus: (field: keyof AnalyticsFilters, value: string) => void;
  onInspect?: (field: keyof AnalyticsFilters, value: string) => void;
}) {
  const rows = widgetRows(report, widget);
  const field = groupFilter[widget.group_by as Exclude<ViewGroup, "time">];
  const max = Math.max(0, ...rows.map((r) => r.value ?? 0));
  return (
    <section className="panel saved-view-widget-card" aria-label={widget.title}>
      <div className="analysis-section-head">
        <h2>{widget.title}</h2>
        <span className="muted">
          {measureLabels[widget.measure]} by{" "}
          {groupLabels[widget.group_by].toLowerCase()}
        </span>
      </div>
      {!rows.length ? (
        <div className="analysis-chart-empty">No groups in this selection.</div>
      ) : widget.chart === "bar" ? (
        <ol className="saved-view-bars">
          {rows.map((r) => (
            <li key={r.name}>
              <div className="saved-view-bar-label">
                <button
                  className="analysis-filter-link"
                  disabled={!r.name}
                  onClick={() => onFocus(field, r.name)}
                  aria-label={`Focus ${widget.group_by} ${r.name || "unattributed"}`}
                >
                  {r.name || "Unattributed"}
                </button>
                <strong>{formatMeasure(widget.measure, r.value)}</strong>
              </div>
              <span className="saved-view-bar-track" aria-hidden="true">
                <i
                  style={{
                    width:
                      r.value === null || max <= 0
                        ? "0%"
                        : `${Math.max(2, (r.value / max) * 100)}%`,
                  }}
                />
              </span>
            </li>
          ))}
        </ol>
      ) : (
        <div className="table-scroll">
          <table className="data-table">
            <thead>
              <tr>
                <th>{groupLabels[widget.group_by]}</th>
                <th>{measureLabels[widget.measure]}</th>
                <th>Investigate</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((r) => (
                <tr key={r.name}>
                  <td>
                    <strong>{r.name || "Unattributed"}</strong>
                  </td>
                  <td>{formatMeasure(widget.measure, r.value)}</td>
                  <td>
                    {onInspect && r.name && (
                      <button
                        className="identity-button"
                        onClick={() => onInspect(field, r.name)}
                        aria-label={`Inspect requests for ${r.name}`}
                      >
                        Inspect requests <ArrowRight size={13} />
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <p className="analysis-table-note">
        Ranks the top groups returned for this selection.
        {groupTruncated(report, widget)
          ? " Additional groups are omitted."
          : ""}
      </p>
    </section>
  );
}
