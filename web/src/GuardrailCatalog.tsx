import { Help } from "./Help";
import { useEffect, useState } from "react";
import { api, can, type Config } from "./api";
import "./playground.css";

// Guardrail catalog, with figures
// measured by this gateway: built-in detectors against the labeled datasets
// on every read, and any configured guardrail through Evaluate.

export type EvalRun = {
  id: number;
  guardrail_id: string;
  frameworks: string[];
  cases: number;
  true_positives: number;
  false_positives: number;
  true_negatives: number;
  false_negatives: number;
  errors: number;
  precision: number;
  recall: number;
  f1: number;
  p50_ms: number;
  p95_ms: number;
  actor: string;
  created_at: string;
};
type Measured = {
  cases: number;
  true_positives: number;
  false_positives: number;
  false_negatives: number;
  precision: number;
  recall: number;
  f1: number;
  p50_ms: number;
};
type Entry = {
  id: string;
  kind: "detector" | "provider";
  name: string;
  description: string;
  latency: string;
  cost: string;
  needs?: string;
  measured?: Measured;
  evals: EvalRun[];
  in_use: string[];
};
type Catalog = {
  data: Entry[];
  frameworks: string[];
  cases: number;
  evals: EvalRun[];
};

function Figures({ m }: { m: Measured | EvalRun }) {
  return (
    <dl className="guardrail-figures">
      <div>
        <dt>Precision</dt>
        <dd>{m.precision}%</dd>
      </div>
      <div>
        <dt>Recall</dt>
        <dd>{m.recall}%</dd>
      </div>
      <div>
        <dt>F1</dt>
        <dd>{m.f1}%</dd>
      </div>
      <div>
        <dt>Cases</dt>
        <dd>{m.cases}</dd>
      </div>
      <div>
        <dt>False +/−</dt>
        <dd>
          {m.false_positives} / {m.false_negatives}
        </dd>
      </div>
      <div>
        <dt>p50</dt>
        <dd>{m.p50_ms < 0.01 ? "<0.01" : m.p50_ms} ms</dd>
      </div>
    </dl>
  );
}

export function GuardrailCatalog({
  config,
  csrf,
  guardrails,
}: {
  config: Config;
  csrf: string;
  guardrails: { id: string; name: string; disabled: boolean }[];
}) {
  const [catalog, setCatalog] = useState<Catalog | null>(null);
  const [error, setError] = useState("");
  const [revision, setRevision] = useState(0);
  const [picked, setPicked] = useState<string[]>([]);
  const [running, setRunning] = useState("");
  const manage = can(config, "guardrails:manage");
  useEffect(() => {
    api<Catalog>("/guardrails/catalog")
      .then((c) => {
        setCatalog(c);
        setPicked((p) => (p.length ? p : c.frameworks));
      })
      .catch((e: Error) => setError(e.message));
  }, [config.version, revision]);
  async function evaluate(id: string) {
    setRunning(id);
    setError("");
    try {
      await api<EvalRun>(
        `/guardrails/${encodeURIComponent(id)}/evaluate`,
        { method: "POST", body: JSON.stringify({ frameworks: picked }) },
        csrf,
      );
      setRevision((n) => n + 1);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setRunning("");
    }
  }
  if (!catalog)
    return error ? (
      <p className="identity-message error" role="alert">
        {error}
      </p>
    ) : (
      <p className="muted">Loading the catalog…</p>
    );
  const latest = new Map(catalog.evals.map((e) => [e.guardrail_id, e]));
  return (
    <div className="guardrail-catalog">
      <section className="panel" aria-label="Evaluate your guardrails">
        <div className="panel-head">
          <h2 aria-label="Evaluate your guardrails">
            Evaluate your guardrails
            <Help>
              A case that should fail counts as caught when it is blocked or
              masked.
            </Help>
          </h2>
          <small>
            {catalog.cases} labeled cases · one billed call per case for
            provider guardrails
          </small>
        </div>
        {error && (
          <p className="identity-message error" role="alert">
            {error}
          </p>
        )}
        <fieldset
          className="compliance-checks guardrail-eval-sets"
          aria-label="Evaluation datasets"
        >
          {catalog.frameworks.map((f) => (
            <label key={f}>
              <input
                type="checkbox"
                checked={picked.includes(f)}
                disabled={!!running}
                onChange={(e) =>
                  setPicked((p) =>
                    e.target.checked ? [...p, f] : p.filter((x) => x !== f),
                  )
                }
              />
              <span>{f}</span>
            </label>
          ))}
        </fieldset>
        <div className="identity-list" aria-label="Configured guardrails">
          {!guardrails.length && (
            <p className="muted">No guardrail configured yet.</p>
          )}
          {guardrails.map((g) => {
            const run = latest.get(g.id);
            return (
              <div className="identity-row" key={g.id}>
                <div>
                  <strong>{g.name || g.id}</strong>
                  <small>
                    {run
                      ? `Last run ${new Date(run.created_at).toLocaleString()} on ${run.frameworks.join(", ")}${run.errors ? ` · ${run.errors} provider errors` : ""}`
                      : "Not evaluated yet"}
                  </small>
                  {run && <Figures m={run} />}
                </div>
                <span>
                  {manage && (
                    <button
                      className="identity-button"
                      disabled={!!running || !picked.length}
                      aria-label={`Evaluate ${g.id}`}
                      onClick={() => void evaluate(g.id)}
                    >
                      {running === g.id ? "Evaluating…" : "Evaluate"}
                    </button>
                  )}
                </span>
              </div>
            );
          })}
        </div>
      </section>
      <div className="guardrail-cards" aria-label="Guardrail catalog">
        {catalog.data.map((e) => (
          <article className="panel guardrail-card" key={e.id}>
            <header>
              <h3>{e.name}</h3>
              <span className="count-pill">
                {e.kind === "detector" ? "Built-in" : "Provider"}
              </span>
            </header>
            <p>{e.description}</p>
            <small>
              {e.latency} · {e.cost}
              {e.needs ? ` · needs ${e.needs}` : ""}
            </small>
            {e.measured && (
              <>
                <small className="guardrail-measured">
                  Measured on this gateway, alone, against the labeled cases
                </small>
                <Figures m={e.measured} />
              </>
            )}
            {e.kind === "provider" &&
              (e.evals.length ? (
                e.evals.map((run) => (
                  <div key={run.id}>
                    <small className="guardrail-measured">
                      Your guardrail {run.guardrail_id}, last evaluation
                    </small>
                    <Figures m={run} />
                  </div>
                ))
              ) : (
                <small className="guardrail-measured">
                  {e.in_use.length
                    ? "Evaluate your guardrail above to measure it."
                    : "Configure one to measure it on your account."}
                </small>
              ))}
            {!!e.in_use.length && (
              <small>In use by {e.in_use.join(", ")}</small>
            )}
          </article>
        ))}
      </div>
    </div>
  );
}
