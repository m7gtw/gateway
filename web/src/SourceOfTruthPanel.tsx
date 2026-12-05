import { useState } from "react";
import { api, can, getConfig, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";
import "./controlLifecycle.css";

// GitOps source of truth: the mode, what the YAML owns, and the dry
// run of what an apply would delete.

type Removal = { kind: string; id: string; reason: string };
type Plan = {
  source_of_truth: "db" | "file";
  prune: boolean;
  version: number;
  shadowed: Removal[];
  database_only: Removal[];
  digest: string;
};

// fileOwned says the YAML owns kind/id, so the console must not edit it.
export function fileOwned(config: Config | null, kind: string, id: string) {
  const sot = config?.source_of_truth;
  return sot?.mode === "file" && (sot.declared[kind] ?? []).includes(id);
}

export function SourceOfTruthBanner({ config }: { config: Config | null }) {
  if (config?.source_of_truth?.mode !== "file") return null;
  return (
    <div className="lifecycle-notice" role="status">
      GitOps: the YAML file is the source of truth. Objects it declares are
      read-only here; change the file and roll it out.
    </div>
  );
}

export function SourceOfTruthPanel({
  config,
  csrf,
  onChanged,
}: {
  config: Config;
  csrf: string;
  onChanged: (c: Config) => void;
}) {
  const [plan, setPlan] = useState<Plan | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [done, setDone] = useState("");
  const sot = config.source_of_truth;
  async function dryRun() {
    setBusy(true);
    setError("");
    setDone("");
    try {
      setPlan(await api<Plan>("/source-of-truth"));
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function apply() {
    if (!plan) return;
    setBusy(true);
    setError("");
    try {
      const r = await api<{ plan: Plan; version: number }>(
        "/source-of-truth/apply",
        { method: "POST", body: JSON.stringify({ digest: plan.digest }) },
        csrf,
      );
      setPlan(r.plan);
      setDone(`Applied at configuration revision ${r.version}.`);
      onChanged(await getConfig());
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const owned = Object.entries(sot?.declared ?? {}).filter(
    ([, ids]) => ids.length > 0,
  );
  const removals = plan
    ? [...plan.shadowed, ...(plan.prune ? plan.database_only : [])]
    : [];
  return (
    <InsightPanel
      title="Source of truth"
      description="Which side wins for declared objects. With the file, YAML objects are read-only and their console overrides are ignored; the dry run shows what an apply would delete."
      action="Dry run"
      loading={busy}
      onRefresh={() => void dryRun()}
    >
      {error && (
        <p role="alert" className="insight-error">
          {error}
        </p>
      )}
      <p className="insight-meta">
        Mode: {sot?.mode === "file" ? "file (YAML wins)" : "database"} · Prune:{" "}
        {sot?.prune ? "on" : "off"}
      </p>
      {owned.length > 0 && sot?.mode === "file" && (
        <p className="lifecycle-notice">
          Owned by the file:{" "}
          {owned.map(([kind, ids]) => `${kind} (${ids.length})`).join(", ")}
        </p>
      )}
      {plan && (
        <section aria-label="Dry run" className="lifecycle-section">
          <div className="lifecycle-scroll">
            <table className="lifecycle-table">
              <caption className="lifecycle-hidden">Dry run</caption>
              <thead>
                <tr>
                  <th>Kind</th>
                  <th>ID</th>
                  <th>Row</th>
                  <th>On apply</th>
                </tr>
              </thead>
              <tbody>
                {[...plan.shadowed, ...plan.database_only].map((r) => (
                  <tr key={`${r.kind}:${r.id}`}>
                    <td>{r.kind}</td>
                    <td>{r.id}</td>
                    <td>
                      {r.reason === "shadowed"
                        ? "console override ignored"
                        : "database only"}
                    </td>
                    <td>
                      {r.reason === "shadowed" || plan.prune
                        ? "deleted"
                        : "kept (prune off)"}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          {plan.shadowed.length + plan.database_only.length === 0 && (
            <p className="insight-meta">Nothing differs from the file.</p>
          )}
          {done && <p className="insight-meta">{done}</p>}
          {can(config, "features:manage") &&
            plan.source_of_truth === "file" &&
            removals.length > 0 && (
              <div className="lifecycle-actions">
                <button
                  className="identity-button"
                  disabled={busy}
                  onClick={() => void apply()}
                >
                  Apply this plan ({removals.length} rows)
                </button>
              </div>
            )}
        </section>
      )}
    </InsightPanel>
  );
}
