import { useEffect, useState, type ReactNode } from "react";
import { DataList, type ListColumn } from "./DataList";
import { RowMenu } from "./RowMenu";
import { ListToolbar } from "./ListToolbar";
import { matchesSearch } from "./listFilters";
import { prefsKey, readPrefs, writePrefs } from "./listPrefs";
import "./dataResourceList.css";

export function useRecordColumns(
  viewer: string,
  list: string,
  labels: string[],
) {
  const storageKey = prefsKey(viewer, list);
  const [prefs, setPrefs] = useState(() => readPrefs(storageKey));
  useEffect(() => setPrefs(readPrefs(storageKey)), [storageKey]);
  const visible = (label: string) => !prefs.hidden?.includes(label);
  const menu = (
    <details className="list-view-columns resource-columns">
      <summary className="identity-button">Columns</summary>
      <div className="list-view-column-options">
        {labels.map((label) => (
          <label key={label}>
            <input
              type="checkbox"
              checked={visible(label)}
              onChange={(event) => {
                const hidden = (prefs.hidden || []).filter(
                  (name) => name !== label,
                );
                const next = {
                  ...prefs,
                  hidden: event.target.checked ? hidden : [...hidden, label],
                };
                setPrefs(next);
                writePrefs(storageKey, next);
              }}
            />
            {label}
          </label>
        ))}
      </div>
    </details>
  );
  return { visible, menu };
}

type Action<T> = {
  label: string;
  confirm?: (targets: T[]) => string;
  describe: (row: T) => string;
  eligible: (row: T) => boolean;
  run: (row: T) => Promise<unknown>;
  reload: () => Promise<void>;
};

export function DataResourceList<T extends { id: string }>({
  label,
  viewer,
  items,
  columns,
  cells,
  search,
  detail,
  onOpen,
  menuItems,
  disabled = false,
  name = (row) => row.id,
  empty,
  action,
}: {
  label: string;
  viewer: string;
  items: T[];
  columns: ListColumn[];
  cells: (row: T) => ReactNode[];
  search: (row: T) => (string | undefined)[];
  detail?: (row: T) => ReactNode;
  onOpen?: (row: T) => void;
  menuItems?: (row: T, disabled: boolean) => ReactNode;
  disabled?: boolean;
  name?: (row: T) => string;
  empty: string;
  action?: Action<T>;
}) {
  const { visible, menu } = useRecordColumns(
    viewer,
    label,
    columns.slice(1).map((column) => column.label),
  );
  const [query, setQuery] = useState("");
  const [selection, setSelection] = useState<string[] | null>(null);
  const [results, setResults] = useState<
    Record<string, { message: string; failed: boolean }>
  >({});
  const [progress, setProgress] = useState("");
  const [busy, setBusy] = useState(false);
  const rows = items.filter((row) =>
    matchesSearch(query, row.id, ...search(row)),
  );
  const shown = columns.filter((column, i) => !i || visible(column.label));
  const selected = rows.filter(
    (row) => selection?.includes(row.id) && action?.eligible(row),
  );
  const canSelect = !!action && items.some(action.eligible);

  async function run(targets: T[]) {
    if (!action || busy || disabled || !targets.length) return;
    const prompt =
      action.confirm?.(targets) ||
      (targets.length > 1
        ? `${action.label} ${targets.length} selected records?`
        : "");
    if (prompt && !window.confirm(prompt)) return;
    setBusy(true);
    setResults({});
    setProgress(`0 of ${targets.length} processed`);
    try {
      for (const [index, row] of targets.entries()) {
        let result = { message: `${action.label} requested.`, failed: false };
        try {
          await action.run(row);
        } catch (error) {
          result = { message: (error as Error).message, failed: true };
        }
        setResults((current) => ({ ...current, [row.id]: result }));
        setProgress(`${index + 1} of ${targets.length} processed`);
      }
      await action.reload();
      setSelection(null);
    } finally {
      setBusy(false);
    }
  }

  if (!items.length && !Object.keys(results).length)
    return (
      <div className="panel list-empty data-resource-empty" data-records>
        {empty}
      </div>
    );

  return (
    <section className="data-resource-list" data-records aria-label={label}>
      <ListToolbar
        label={label}
        query={query}
        onQuery={setQuery}
        count={rows.length}
        total={items.length}
        onReset={() => setQuery("")}
        active={!!query}
      >
        {menu}
        {canSelect && (
          <button
            className="identity-button"
            type="button"
            aria-pressed={selection !== null}
            disabled={busy || disabled}
            onClick={() => setSelection(selection ? null : [])}
          >
            Select
          </button>
        )}
        {action && selection && (
          <RowMenu label="Actions" buttonText="Actions">
            <button
              type="button"
              disabled={busy || disabled || !selected.length}
              onClick={() => void run(selected)}
            >
              {action.label} selected ({selected.length})
            </button>
          </RowMenu>
        )}
      </ListToolbar>
      {progress && (
        <div role="status" className="table-note">
          {progress}
        </div>
      )}
      {Object.entries(results)
        .filter(
          ([id, result]) =>
            result.failed && !items.some((row) => row.id === id),
        )
        .map(([id, result]) => (
          <div key={id} className="table-note">
            <span>{id} · </span>
            <span>{result.message}</span>
          </div>
        ))}
      {rows.length ? (
        <DataList
          label={`${label} list`}
          columns={[
            ...shown,
            ...(canSelect || menuItems ? [{ label: "", width: "6rem" }] : []),
          ]}
        >
          {rows.map((row) => {
            const values = cells(row);
            return (
              <div className="identity-row" key={row.id}>
                <div>
                  {selection && action?.eligible(row) && (
                    <input
                      type="checkbox"
                      aria-label={`Select ${row.id}`}
                      checked={selection.includes(row.id)}
                      disabled={busy || disabled}
                      onChange={(event) =>
                        setSelection(
                          event.target.checked
                            ? [...selection, row.id]
                            : selection.filter((id) => id !== row.id),
                        )
                      }
                    />
                  )}
                  {onOpen ? (
                    <button
                      className="identity-link"
                      title={row.id}
                      onClick={() => onOpen(row)}
                    >
                      {name(row)}
                    </button>
                  ) : detail ? (
                    <details className="data-resource-detail">
                      <summary title={row.id}>{name(row)}</summary>
                      {detail(row)}
                    </details>
                  ) : (
                    <strong title={row.id}>{name(row)}</strong>
                  )}
                  {values[0]}
                  {results[row.id] && (
                    <small role={results[row.id].failed ? "alert" : "status"}>
                      {results[row.id].message}
                    </small>
                  )}
                </div>
                {columns
                  .slice(1)
                  .map((column, i) =>
                    shown.includes(column) ? (
                      <div key={column.label}>{values[i + 1]}</div>
                    ) : null,
                  )}
                {(canSelect || menuItems) && (
                  <div>
                    <RowMenu label={`Manage ${name(row)}`}>
                      {menuItems?.(row, busy || disabled)}
                      {action?.eligible(row) && (
                        <button
                          type="button"
                          className="identity-link"
                          disabled={busy || disabled}
                          aria-label={action.describe(row)}
                          onClick={() => void run([row])}
                        >
                          {action.label}
                        </button>
                      )}
                    </RowMenu>
                  </div>
                )}
              </div>
            );
          })}
        </DataList>
      ) : (
        <div className="panel list-empty data-resource-empty">
          {query ? "No matching records." : empty}
        </div>
      )}
    </section>
  );
}
