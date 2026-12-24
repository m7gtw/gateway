import { Help } from "./Help";
import { useEffect, useState } from "react";
import { api, type Model } from "./api";

type RoutingVersion = {
  version: number;
  source: "baseline" | "save" | "rollback" | "auto_rollback";
  rolled_back_from?: number;
  actor: string;
  created_at: string;
  model: Model;
};

const sourceLabel: Record<RoutingVersion["source"], string> = {
  baseline: "Before the first save",
  save: "Saved",
  rollback: "Rolled back",
  auto_rollback: "Automatic canary rollback",
};

function summary(m: Model) {
  const parts = [`${m.targets?.length ?? 0} targets`];
  if (m.canary)
    parts.push(`canary #${m.canary.target} at ${m.canary.percent}%`);
  if (m.disabled) parts.push("disabled");
  return parts.join(" · ");
}

/** Routing versions of one alias, newest first, with one-click rollback
 * (routing_versions). The rollback is a new audited save. */
export function RoutingVersionsPanel({
  model,
  writeAllowed,
  onRollback,
}: {
  model: Model;
  writeAllowed: boolean;
  onRollback: (version: number) => Promise<void>;
}) {
  const [items, setItems] = useState<RoutingVersion[] | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(0);
  useEffect(() => {
    const abort = new AbortController();
    api<{ items: RoutingVersion[] }>(
      "/models/" + encodeURIComponent(model.id) + "/routing-versions",
      { signal: abort.signal },
    )
      .then((data) => setItems(Array.isArray(data.items) ? data.items : []))
      .catch((cause) => {
        if (!abort.signal.aborted)
          setError(
            (cause as Error).message || "Routing versions are unavailable",
          );
      });
    return () => abort.abort();
  }, [model.id]);
  return (
    <section className="routing-versions" aria-label="Routing versions">
      <h3 aria-label="Routing versions">
        Routing versions
        <Help>
          Every save of this alias is kept (the last 50). Rolling back saves the
          chosen version again as a new, audited version.
        </Help>
      </h3>

      {error && <p role="alert">{error}</p>}
      {!error && items === null && <p>Loading versions…</p>}
      {items && items.length === 0 && (
        <p className="list-empty">No version recorded yet; the next save is.</p>
      )}
      {items && items.length > 0 && (
        <ol className="settings-list">
          {items.map((item, index) => (
            <li className="setting-row" key={item.version}>
              <div>
                <strong>
                  v{item.version} · {sourceLabel[item.source] || item.source}
                  {item.rolled_back_from
                    ? ` (from v${item.rolled_back_from})`
                    : ""}
                  {index === 0 ? " · current" : ""}
                </strong>
                <small>
                  {summary(item.model)} ·{" "}
                  {new Date(item.created_at).toLocaleString()}
                  {item.actor ? ` · ${item.actor}` : ""}
                </small>
              </div>
              {index > 0 && writeAllowed && (
                <button
                  type="button"
                  disabled={busy !== 0}
                  onClick={async () => {
                    setBusy(item.version);
                    setError("");
                    try {
                      await onRollback(item.version);
                    } catch (cause) {
                      setError((cause as Error).message || "Rollback failed");
                    } finally {
                      setBusy(0);
                    }
                  }}
                >
                  {busy === item.version
                    ? "Rolling back…"
                    : `Roll back to v${item.version}`}
                </button>
              )}
            </li>
          ))}
        </ol>
      )}
    </section>
  );
}
