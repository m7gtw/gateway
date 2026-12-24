import { Help } from "./Help";
import { useEffect, useState } from "react";
import { X } from "lucide-react";
import { api } from "./api";
import {
  label,
  linkable,
  sharedWith,
  widgetTypes,
  type LibraryWidget,
  type Visibility,
} from "./dashboards.ts";

// The widget library: widgets kept by themselves that dashboards
// link instead of copying, so one change reaches every dashboard that
// links it. The dialog lists what the session sees of the library and adds
// a link to the dashboard being built; a shared dashboard links only what
// its whole audience reads.

function summary(entry: LibraryWidget): string {
  const d = entry.definition;
  const type = widgetTypes.find((t) => t.id === d.type)?.label ?? d.type;
  if (d.type === "markdown") return type;
  const what = d.metrics?.length
    ? d.metrics.map(label).join(", ")
    : label(d.metric ?? "");
  return `${type} · ${what}${d.group_by ? ` by ${label(d.group_by)}` : ""}`;
}

export function DashboardLibrary({
  place,
  csrf,
  onAdd,
  onClose,
}: {
  place: { visibility: Visibility; team?: string; organization?: string };
  csrf: string;
  onAdd: (entry: LibraryWidget) => void;
  onClose: () => void;
}) {
  const [items, setItems] = useState<LibraryWidget[] | null>(null);
  const [limits, setLimits] = useState("");
  const [error, setError] = useState("");
  const [confirm, setConfirm] = useState("");
  const [busy, setBusy] = useState(false);
  const load = () =>
    api<{
      items: LibraryWidget[];
      own_limit: number;
      total_limit: number;
    }>("/dashboard-widgets")
      .then((r) => {
        setItems(r.items);
        setLimits(
          `${r.items.filter((i) => i.own).length} of ${r.own_limit} library widgets of your own.`,
        );
        setError("");
      })
      .catch((e) => setError((e as Error).message));
  useEffect(() => {
    void load();
  }, []);
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);
  return (
    <div className="modal-backdrop" onClick={onClose}>
      <aside
        className="drawer dash-versions"
        role="dialog"
        aria-modal="true"
        aria-label="Widget library"
        onClick={(e) => e.stopPropagation()}
      >
        <button
          type="button"
          className="close-button"
          aria-label="Close"
          title="Close"
          onClick={onClose}
        >
          <X size={16} />
        </button>
        <h2 aria-label="Widget library">
          Widget library
          <Help>
            A library widget is kept once and linked by dashboards: change it
            and every dashboard that links it changes. To put a widget here,
            open it in the builder and choose Save to library. {limits}
          </Help>
        </h2>

        {error && (
          <p className="dash-inline-error" role="alert">
            {error}
          </p>
        )}
        {!items && !error && <p className="drawer-intro">Loading…</p>}
        {items && items.length === 0 && (
          <p className="drawer-intro">The library is empty.</p>
        )}
        <ol className="dash-version-list">
          {(items ?? []).map((entry) => (
            <li key={entry.id}>
              <div>
                <strong>{entry.name}</strong>
                <span>{summary(entry)}</span>
                <span>
                  {sharedWith(entry)} · by {entry.updated_by}
                </span>
              </div>
              <div className="dash-version-actions">
                {linkable(entry, place) ? (
                  <button
                    type="button"
                    className="text-button"
                    onClick={() => onAdd(entry)}
                  >
                    Add {entry.name} to this dashboard
                  </button>
                ) : (
                  <span className="dash-widget-note">
                    Not shared with this dashboard's whole audience.
                  </span>
                )}
                {entry.can_delete &&
                  (confirm === entry.id ? (
                    <>
                      <button
                        type="button"
                        className="identity-link danger"
                        disabled={busy}
                        onClick={async () => {
                          setBusy(true);
                          try {
                            await api(
                              `/dashboard-widgets/${entry.id}?version=${entry.version}`,
                              { method: "DELETE" },
                              csrf,
                            );
                            setConfirm("");
                            await load();
                          } catch (e) {
                            setError((e as Error).message);
                          } finally {
                            setBusy(false);
                          }
                        }}
                      >
                        Remove {entry.name} from the library and from every
                        dashboard that links it
                      </button>
                      <button
                        type="button"
                        className="text-button"
                        onClick={() => setConfirm("")}
                      >
                        Keep it
                      </button>
                    </>
                  ) : (
                    <button
                      type="button"
                      className="identity-link danger"
                      onClick={() => setConfirm(entry.id)}
                    >
                      Remove from the library
                    </button>
                  ))}
              </div>
            </li>
          ))}
        </ol>
      </aside>
    </div>
  );
}
