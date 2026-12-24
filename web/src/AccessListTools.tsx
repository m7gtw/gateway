import { useEffect, useRef, useState } from "react";
import { prefsKey, readPrefs, writePrefs } from "./listPrefs";
import { RowMenu } from "./RowMenu";

export function useAccessColumns(
  viewer: string,
  list: string,
  labels: string[],
) {
  const key = prefsKey(viewer, `access.${list}`);
  const [hidden, setHidden] = useState(() => readPrefs(key).hidden ?? []);
  useEffect(() => setHidden(readPrefs(key).hidden ?? []), [key]);
  return {
    hide: (index: number) => hidden.includes(labels[index]),
    menu: (
      <details className="access-tools">
        <summary className="identity-button">Columns</summary>
        <div className="panel access-tools-options">
          {labels.map((label) => (
            <label key={label}>
              <input
                type="checkbox"
                checked={!hidden.includes(label)}
                onChange={(event) => {
                  const next = event.target.checked
                    ? hidden.filter((column) => column !== label)
                    : [...hidden, label];
                  setHidden(next);
                  writePrefs(key, { hidden: next });
                }}
              />
              {label}
            </label>
          ))}
        </div>
      </details>
    ),
  };
}

export function useAccessSelection<T extends { id: string; name: string }>({
  rows,
  authority,
  disabling,
  eligible,
  isDisabled,
  busy,
  run,
  refresh,
}: {
  rows: T[];
  authority: string;
  disabling: string;
  eligible: (row: T) => boolean;
  isDisabled: (row: T) => boolean;
  busy: boolean;
  run: (row: T, disable: boolean, signal: AbortSignal) => Promise<unknown>;
  refresh: () => Promise<void>;
}) {
  const [selected, setSelected] = useState<string[] | null>(null);
  const [results, setResults] = useState<Record<string, string>>({});
  const [progress, setProgress] = useState("");
  const [running, setRunning] = useState(false);
  const active = useRef<AbortController | null>(null);
  useEffect(() => {
    setSelected(null);
    setResults({});
    return () => active.current?.abort();
  }, [authority]);
  const record = (row: T, result: string) =>
    setResults((previous) => ({ ...previous, [row.id]: result }));
  const chosen = rows.filter(
    (row) => selected?.includes(row.id) && eligible(row),
  );
  async function apply(disable: boolean) {
    const targets = chosen.filter((row) => isDisabled(row) !== disable);
    if (busy || running || !targets.length) return;
    const verb = disable ? "Disable" : "Enable";
    const confirmation = `${verb} ${targets.length} selected records?`;
    if (
      !window.confirm(disable ? `${confirmation} ${disabling}` : confirmation)
    )
      return;
    const controller = new AbortController();
    active.current = controller;
    setRunning(true);
    setResults({});
    try {
      for (const [index, row] of targets.entries()) {
        if (controller.signal.aborted) break;
        setProgress(`${verb} ${index + 1} of ${targets.length}`);
        let result = disable ? "Disabled" : "Enabled";
        try {
          await run(row, disable, controller.signal);
        } catch (error) {
          result = (error as Error).message;
        }
        if (!controller.signal.aborted) record(row, result);
      }
      setSelected(null);
      if (!controller.signal.aborted) await refresh();
      setProgress("");
    } catch (error) {
      setProgress((error as Error).message);
    } finally {
      setRunning(false);
    }
  }
  return {
    running,
    tools: (
      <>
        <button
          className="identity-button"
          type="button"
          disabled={busy || running || (!selected && !rows.some(eligible))}
          aria-pressed={!!selected}
          onClick={() => setSelected(selected ? null : [])}
        >
          Select
        </button>
        {selected && (
          <RowMenu label="Selected record actions" buttonText="Actions">
            <button
              type="button"
              disabled={busy || running || !chosen.some(isDisabled)}
              onClick={() => void apply(false)}
            >
              Enable selected
            </button>
            <button
              type="button"
              disabled={
                busy || running || !chosen.some((row) => !isDisabled(row))
              }
              onClick={() => void apply(true)}
            >
              Disable selected
            </button>
          </RowMenu>
        )}
      </>
    ),
    progress,
    record,
    result: (row: T) => results[row.id],
    checkbox: (row: T) =>
      selected &&
      eligible(row) && (
        <input
          type="checkbox"
          aria-label={`Select ${row.name}`}
          disabled={running}
          checked={selected.includes(row.id)}
          onChange={(event) =>
            setSelected(
              event.target.checked
                ? [...selected, row.id]
                : selected.filter((id) => id !== row.id),
            )
          }
        />
      ),
  };
}
