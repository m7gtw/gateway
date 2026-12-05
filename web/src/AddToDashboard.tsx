import { useEffect, useRef, useState } from "react";
import { LayoutDashboard } from "lucide-react";
import { api } from "./api";
import {
  clean,
  emptyDefinition,
  newWidgetID,
  routeHash,
  type Dashboard,
  type DashboardPage,
  type Widget,
} from "./dashboards.ts";
import "./dashboards.css";

// "Add to dashboard": keeps the chart a screen is showing as a
// widget of a dashboard the reader may edit, or of a new private one. The
// widget carries the chart's own query, so the dashboard shows the same
// rows; the dashboard is saved at once, as a new version.
export function AddToDashboard({
  csrf,
  widget,
}: {
  csrf: string;
  // The widget of what the screen shows now, without an id.
  widget: () => Omit<Widget, "id">;
}) {
  const [open, setOpen] = useState(false);
  const [page, setPage] = useState<DashboardPage | null>(null);
  const [target, setTarget] = useState("");
  const [title, setTitle] = useState("");
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [done, setDone] = useState<Dashboard | null>(null);
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    setDone(null);
    setError("");
    setTitle(widget().title);
    api<DashboardPage>("/dashboards")
      .then((p) => {
        setPage(p);
        setTarget(p.items.find((d) => d.can_edit)?.id ?? "");
      })
      .catch((e) => setError((e as Error).message));
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    const onDown = (e: MouseEvent) => {
      if (box.current && !box.current.contains(e.target as Node))
        setOpen(false);
    };
    window.addEventListener("keydown", onKey);
    window.addEventListener("mousedown", onDown);
    return () => {
      window.removeEventListener("keydown", onKey);
      window.removeEventListener("mousedown", onDown);
    };
    // The chart as it is when the form opens.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);
  const editable = (page?.items ?? []).filter((d) => d.can_edit);
  const add = async () => {
    setBusy(true);
    setError("");
    try {
      const made = clean({
        ...widget(),
        id: newWidgetID(),
        title: title.trim(),
      } as Widget);
      let saved: Dashboard;
      if (target) {
        const d = await api<Dashboard>(`/dashboards/${target}`);
        const definition = d.definition ?? emptyDefinition();
        saved = await api<Dashboard>(
          `/dashboards/${d.id}`,
          {
            method: "PUT",
            body: JSON.stringify({
              name: d.name,
              description: d.description,
              visibility: d.visibility,
              ...(d.visibility === "team" ? { team: d.team } : {}),
              ...(d.visibility === "organization"
                ? { organization: d.organization }
                : {}),
              definition: {
                ...definition,
                widgets: [...definition.widgets, made],
              },
              version: d.version,
            }),
          },
          csrf,
        );
      } else {
        saved = await api<Dashboard>(
          "/dashboards",
          {
            method: "POST",
            body: JSON.stringify({
              name: name.trim(),
              definition: { ...emptyDefinition(), widgets: [made] },
            }),
          },
          csrf,
        );
      }
      setDone(saved);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="dash-add" ref={box}>
      <button
        type="button"
        className="secondary dash-add-button"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
      >
        <LayoutDashboard size={16} /> Add to dashboard
      </button>
      {open && (
        <form
          className="dash-add-form"
          aria-label="Add this chart to a dashboard"
          onSubmit={(e) => {
            e.preventDefault();
            if (title.trim() && (target || name.trim())) void add();
          }}
        >
          {done ? (
            <p role="status">
              Added to {done.name} as version {done.version}.{" "}
              <a href={routeHash({ id: done.id })}>Open the dashboard</a>
            </p>
          ) : (
            <>
              <label>
                <span>Dashboard</span>
                <select
                  aria-label="Dashboard"
                  value={target}
                  onChange={(e) => setTarget(e.target.value)}
                >
                  {editable.map((d) => (
                    <option key={d.id} value={d.id}>
                      {d.name}
                    </option>
                  ))}
                  <option value="">A new dashboard…</option>
                </select>
              </label>
              {!target && (
                <label>
                  <span>Name of the new dashboard</span>
                  <input
                    type="text"
                    aria-label="Name of the new dashboard"
                    maxLength={120}
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                  />
                </label>
              )}
              <label>
                <span>Widget title</span>
                <input
                  type="text"
                  aria-label="Widget title"
                  maxLength={80}
                  value={title}
                  onChange={(e) => setTitle(e.target.value)}
                />
              </label>
              <p className="dash-widget-note">
                The widget keeps this screen's query. A shared dashboard narrows
                it to its team or organization.
              </p>
              {error && (
                <p className="dash-inline-error" role="alert">
                  {error}
                </p>
              )}
              <button
                type="submit"
                className="primary"
                disabled={busy || !title.trim() || !(target || name.trim())}
              >
                Add widget
              </button>
            </>
          )}
        </form>
      )}
    </div>
  );
}
