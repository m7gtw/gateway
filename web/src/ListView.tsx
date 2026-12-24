import {
  Fragment,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { Download, Search } from "lucide-react";
import { DataList, type ListColumn } from "./DataList";
import {
  pageLabel,
  pageSizes,
  prefsKey,
  readPrefs,
  saveView,
  toCSV,
  writePrefs,
} from "./listPrefs";
import "./listView.css";

// ListView is the list of the Evals screens with its toolbar: a
// column chooser, saved views, CSV export and row paging, on top of
// DataList (one column template for header and rows). What a viewer
// chooses (hidden columns, rows per page, named views) is kept per viewer
// and list in browser storage; the request log keeps its own chooser.
//
// A column renders its own cell element (so each list keeps its markup);
// `csv` is the text the export writes for it, and a column without one
// (actions) is left out of the file. The export writes the visible
// columns only, the same content the list shows.
export type ViewColumn<T> = ListColumn & {
  id: string;
  // Always shown (the row's name, its actions).
  required?: boolean;
  // Hidden until the viewer shows it.
  defaultHidden?: boolean;
  cell: (row: T) => ReactNode;
  csv?: (row: T) => string | number | null | undefined;
};

// A filter in the toolbar: a text field, or a select with options. In a
// local list `match` decides; in a server list the value goes to `load`.
export type ViewFilter<T> = {
  id: string;
  label: string;
  placeholder?: string;
  options?: [string, string][];
  match?: (row: T, value: string) => boolean;
};

type ServerSource<T> = {
  // One page of rows after the filters, and how many match in all.
  load: (q: {
    offset: number;
    limit: number;
    filters: Record<string, string>;
  }) => Promise<{ rows: T[]; total: number }>;
  // Changing it reloads the page (after a write elsewhere on the screen).
  version?: unknown;
  onTotal?: (total: number) => void;
};

// The export reads the server 500 rows at a time, at most this many.
const exportLimit = 10_000;

export function ListView<T>({
  label,
  list,
  viewer,
  columns,
  rows = [],
  rowKey,
  rowClass,
  onRowClick,
  filters = [],
  server,
  exportName,
  empty,
  className = "",
}: {
  label: string;
  // The list's name in the viewer's preferences ("evals.runs").
  list: string;
  viewer: string;
  columns: ViewColumn<T>[];
  rows?: T[];
  rowKey: (row: T) => string;
  rowClass?: (row: T) => string;
  // Opens a row from anywhere on it; a control inside the row (a button,
  // a link, a field) keeps its own click.
  onRowClick?: (row: T) => void;
  filters?: ViewFilter<T>[];
  server?: ServerSource<T>;
  exportName: string;
  // Shown when the list has no row at all (no filter set).
  empty: ReactNode;
  className?: string;
}) {
  const key = prefsKey(viewer, list);
  // "Experiment results" → "Experiment list tools": the toolbar's names
  // never contain the list's own name, so a lookup by the list's label
  // finds the list alone.
  const noun = label.replace(/ results$/i, "");
  const [prefs, setPrefs] = useState(() => readPrefs(key));
  useEffect(() => setPrefs(readPrefs(key)), [key]);
  const update = (next: typeof prefs) => {
    setPrefs(next);
    writePrefs(key, next);
  };
  const hidden = new Set(
    (
      prefs.hidden ?? columns.filter((c) => c.defaultHidden).map((c) => c.id)
    ).filter((id) => !columns.find((c) => c.id === id)?.required),
  );
  const visible = columns.filter((c) => !hidden.has(c.id));
  const pageSize = prefs.pageSize ?? pageSizes[0];
  const [values, setValues] = useState<Record<string, string>>({});
  const [offset, setOffset] = useState(0);
  const [viewName, setViewName] = useState("");
  const [naming, setNaming] = useState<string | null>(null);
  const [exporting, setExporting] = useState(false);
  const [error, setError] = useState("");
  const active = Object.entries(values).filter(([, v]) => v !== "");
  // A server list asks for a page per change of its filters, so typing in a
  // text filter waits 200 ms after the last key before it asks: "helpfulness"
  // sent 11 requests and now sends one (performance skill, 2026-11-28). A
  // select, a saved view or "Clear filters" applies at once; a local list
  // filters what it holds and applies every key.
  const [applied, setApplied] = useState(values);
  const typed = useRef(false);
  useEffect(() => {
    if (!server) return;
    if (!typed.current) return setApplied(values);
    typed.current = false;
    const timer = window.setTimeout(() => setApplied(values), 200);
    return () => window.clearTimeout(timer);
  }, [values]);
  const query = (server ? Object.entries(applied) : active).filter(
    ([, v]) => v !== "",
  );
  const filterKey = JSON.stringify(query);
  useEffect(() => setOffset(0), [filterKey, pageSize]);

  // A local list filters and pages what it was given.
  const matching = useMemo(
    () =>
      server
        ? rows
        : rows.filter((r) =>
            query.every(([id, v]) => {
              const f = filters.find((x) => x.id === id);
              return !f?.match || f.match(r, v);
            }),
          ),
    [rows, filterKey, server],
  );

  // A server list holds one page.
  const [page, setPage] = useState<{ rows: T[]; total: number } | null>(null);
  const request = useRef(0);
  useEffect(() => {
    if (!server) return;
    const id = ++request.current;
    setError("");
    server
      .load({ offset, limit: pageSize, filters: Object.fromEntries(query) })
      .then((p) => {
        if (id !== request.current) return;
        setPage(p);
        if (!query.length) server.onTotal?.(p.total);
      })
      .catch((e) => {
        if (id !== request.current) return;
        setPage({ rows: [], total: 0 });
        setError((e as Error).message);
      });
  }, [!!server, offset, pageSize, filterKey, server?.version]);

  const total = server ? (page?.total ?? 0) : matching.length;
  const shown = server
    ? page?.rows || []
    : matching.slice(offset, offset + pageSize);
  // A page past the end (rows removed, smaller filter) goes back one.
  useEffect(() => {
    if (offset && offset >= total && (!server || page))
      setOffset(Math.max(0, Math.floor((total - 1) / pageSize) * pageSize));
  }, [total, offset, pageSize]);

  const csvColumns = visible.filter((c) => c.csv);
  async function exportCSV() {
    setExporting(true);
    setError("");
    try {
      let all: T[] = matching;
      if (server) {
        all = [];
        for (let at = 0; ; at += 500) {
          const p = await server.load({
            offset: at,
            limit: 500,
            filters: Object.fromEntries(query),
          });
          if (p.total > exportLimit)
            throw new Error(
              `${p.total.toLocaleString("en")} rows match; narrow the filters to export at most ${exportLimit.toLocaleString("en")}.`,
            );
          all.push(...p.rows);
          if (!p.rows.length || at + 500 >= p.total) break;
        }
      }
      const text = toCSV(
        csvColumns.map((c) => c.label),
        all.map((r) => csvColumns.map((c) => c.csv!(r))),
      );
      const url = URL.createObjectURL(
          new Blob([text], { type: "text/csv;charset=utf-8" }),
        ),
        link = document.createElement("a");
      link.href = url;
      link.download = exportName;
      link.click();
      URL.revokeObjectURL(url);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setExporting(false);
    }
  }

  const views = prefs.views || [];
  const applyView = (name: string) => {
    setViewName(name);
    const v = views.find((x) => x.name === name);
    if (!v) return;
    setValues(v.filters);
    update({ ...prefs, hidden: v.hidden, pageSize: v.pageSize });
  };
  // A server list knows nothing until its first page arrives.
  const loaded = !server || !!page;
  const nothing = !active.length && !query.length && total === 0 && loaded;
  return (
    <div className={`list-view ${className}`} data-records>
      {/* An empty list shows its explanation alone: nothing to filter,
          choose or export yet. The tools wait for the first page, so they
          never appear and then vanish over a list that turns out empty; once
          it is here they show when the list has rows or a filter is set, so
          a filter that matches nothing can still be seen and cleared. */}
      {loaded && !nothing && (
        <div
          className="list-toolbar list-view-tools"
          aria-label={`${noun} list tools`}
        >
          {filters.map((f) =>
            f.options ? (
              <label key={f.id} className="list-view-filter">
                <span>{f.label}</span>
                <select
                  aria-label={f.label}
                  value={values[f.id] || ""}
                  onChange={(e) =>
                    setValues({ ...values, [f.id]: e.target.value })
                  }
                >
                  {f.options.map(([v, l]) => (
                    <option key={v} value={v}>
                      {l}
                    </option>
                  ))}
                </select>
              </label>
            ) : (
              <label key={f.id} className="list-search list-view-filter">
                <Search size={15} aria-hidden="true" />
                <input
                  type="search"
                  aria-label={f.label}
                  placeholder={f.placeholder || f.label}
                  maxLength={200}
                  value={values[f.id] || ""}
                  onChange={(e) => {
                    typed.current = true;
                    setValues({ ...values, [f.id]: e.target.value });
                  }}
                />
              </label>
            ),
          )}
          <details className="list-view-columns">
            <summary>
              Columns · {visible.length} of {columns.length}
            </summary>
            <div
              className="list-view-column-options"
              role="group"
              aria-label={`${noun} list columns`}
            >
              {columns.map((c) => (
                <label key={c.id}>
                  <input
                    type="checkbox"
                    aria-label={`Show ${c.label.toLowerCase()} column`}
                    checked={!hidden.has(c.id)}
                    disabled={c.required}
                    onChange={(e) => {
                      const next = new Set(hidden);
                      if (e.target.checked) next.delete(c.id);
                      else next.add(c.id);
                      update({ ...prefs, hidden: [...next] });
                    }}
                  />
                  {c.label[0] + c.label.slice(1).toLowerCase()}
                  {c.required ? " · always" : ""}
                </label>
              ))}
            </div>
          </details>
          <label className="list-view-filter">
            <span>View</span>
            <select
              aria-label="Saved view"
              value={viewName}
              onChange={(e) => applyView(e.target.value)}
            >
              <option value="">
                {views.length ? "Choose a view" : "No saved view"}
              </option>
              {views.map((v) => (
                <option key={v.name} value={v.name}>
                  {v.name}
                </option>
              ))}
            </select>
          </label>
          {naming === null ? (
            <button
              type="button"
              className="identity-button"
              onClick={() => setNaming(viewName)}
            >
              Save view
            </button>
          ) : (
            <span className="list-view-name">
              <input
                aria-label="View name"
                placeholder="View name"
                maxLength={40}
                value={naming}
                autoFocus
                onChange={(e) => setNaming(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Escape") setNaming(null);
                }}
              />
              <button
                type="button"
                className="identity-button primary"
                disabled={!naming.trim()}
                onClick={() => {
                  update({
                    ...prefs,
                    views: saveView(views, {
                      name: naming,
                      hidden: [...hidden],
                      filters: Object.fromEntries(active),
                      pageSize,
                    }),
                  });
                  setViewName(naming.trim().slice(0, 40));
                  setNaming(null);
                }}
              >
                Save
              </button>
              <button
                type="button"
                className="identity-link"
                onClick={() => setNaming(null)}
              >
                Cancel
              </button>
            </span>
          )}
          {viewName && naming === null && (
            <button
              type="button"
              className="identity-link"
              aria-label={`Delete view ${viewName}`}
              onClick={() => {
                update({
                  ...prefs,
                  views: views.filter((v) => v.name !== viewName),
                });
                setViewName("");
              }}
            >
              Delete view
            </button>
          )}
          <button
            type="button"
            className="identity-button"
            disabled={exporting || !total || !csvColumns.length}
            onClick={() => void exportCSV()}
          >
            <Download size={14} aria-hidden="true" />
            {exporting ? "Exporting…" : "Export CSV"}
          </button>
          <span className="list-count" role="status">
            {total.toLocaleString("en")} {total === 1 ? "row" : "rows"}
          </span>
        </div>
      )}
      {error && (
        <p className="identity-message" role="alert">
          {error}
        </p>
      )}
      {nothing ? (
        empty
      ) : !shown.length ? (
        server && !page ? (
          <p className="muted list-view-empty">Loading…</p>
        ) : (
          <div className="list-view-empty" role="status">
            <p>No row matches these filters.</p>
            <button
              type="button"
              className="identity-button"
              onClick={() => setValues({})}
            >
              Clear filters
            </button>
          </div>
        )
      ) : (
        <DataList label={label} columns={visible}>
          {shown.map((r) => (
            <div
              className={`identity-row ${rowClass?.(r) || ""}${onRowClick ? " is-clickable" : ""}`.trim()}
              key={rowKey(r)}
              onClick={
                onRowClick
                  ? (e) => {
                      if (
                        !(e.target as HTMLElement).closest(
                          "button, a, input, select, textarea, summary",
                        )
                      )
                        onRowClick(r);
                    }
                  : undefined
              }
            >
              {visible.map((c) => (
                <Fragment key={c.id}>{c.cell(r)}</Fragment>
              ))}
            </div>
          ))}
        </DataList>
      )}
      {total > 0 && (
        <nav className="list-view-pager" aria-label={`${noun} list pages`}>
          <label>
            Rows per page
            <select
              aria-label="Rows per page"
              value={pageSize}
              onChange={(e) =>
                update({ ...prefs, pageSize: Number(e.target.value) })
              }
            >
              {pageSizes.map((n) => (
                <option key={n} value={n}>
                  {n}
                </option>
              ))}
            </select>
          </label>
          <span role="status">{pageLabel(offset, shown.length, total)}</span>
          <button
            type="button"
            className="identity-button"
            disabled={!offset}
            onClick={() => setOffset(Math.max(0, offset - pageSize))}
          >
            Previous
          </button>
          <button
            type="button"
            className="identity-button"
            disabled={offset + pageSize >= total}
            onClick={() => setOffset(offset + pageSize)}
          >
            Next
          </button>
        </nav>
      )}
    </div>
  );
}
