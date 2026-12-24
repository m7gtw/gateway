import { Help } from "./Help";
import { useEffect, useState } from "react";
import { api, number, type Config } from "./api";

type Stage = {
  stage:
    | "received"
    | "authenticated"
    | "admitted"
    | "responded"
    | "persisted"
    | "valued"
    | "reconciled";
  count: number;
  coverage: number | null;
};
type Report = {
  from: string;
  to: string;
  stages: Stage[];
  flush_seconds: number;
};

const labels: Record<Stage["stage"], [string, string]> = {
  received: ["Received", "Inference requests that reached the gateway"],
  authenticated: ["Authenticated", "A key was identified"],
  admitted: [
    "Admitted",
    "Every check passed; a provider send started or the cache answered",
  ],
  responded: ["Responded", "Admitted and answered 2xx"],
  persisted: ["Persisted", "The usage event was written"],
  valued: ["Valued", "The usage event carries a priced valuation"],
  reconciled: [
    "Reconciled",
    "The budget reservation settled from a proven measurement",
  ],
};

// StageCoverage shows how many inference requests of the last 24 hours
// reached each stage (stage_denominators): the denominators the
// persisted analytics leave out, refusals before persistence included.
export function StageCoverage({ config }: { config: Config }) {
  const [report, setReport] = useState<Report | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    let live = true;
    api<Report>("/analytics/stages")
      .then((r) => live && setReport(r))
      .catch((e) => live && setError((e as Error).message));
    return () => {
      live = false;
    };
  }, [config.version]);
  if (error)
    return (
      <div className="identity-message" role="alert">
        Stage coverage unavailable: {error}
      </div>
    );
  if (!report) return null;
  const received = report.stages.find((s) => s.stage === "received");
  return (
    <section className="panel stage-coverage" aria-label="Stage coverage">
      <div className="panel-head">
        <h3 aria-label="Coverage per stage · last 24 hours">
          Coverage per stage · last 24 hours
          <Help>
            Every gateway replica, counted in memory and flushed every{" "}
            {report.flush_seconds} s; the latest minute is still filling.
          </Help>
        </h3>
      </div>
      {!received?.count ? (
        <p className="identity-hint">
          No inference request counted in this window.
        </p>
      ) : (
        <ol className="stage-coverage-list">
          {report.stages.map((s) => (
            <li key={s.stage} aria-label={labels[s.stage][0]}>
              <span className="stage-coverage-name">
                <strong>{labels[s.stage][0]}</strong>
                <small>{labels[s.stage][1]}</small>
              </span>
              <span className="stage-coverage-count">{number(s.count)}</span>
              <span className="stage-coverage-share">
                {s.coverage === null
                  ? "—"
                  : `${(s.coverage * 100).toFixed(1)}%`}
              </span>
            </li>
          ))}
        </ol>
      )}
    </section>
  );
}
