import { useId, useState } from "react";
import { api, type AutoRoute, type Model } from "./api";
import {
  compareDecimal,
  readRankingsSnapshot,
  type RankingRow,
  type RankingsSnapshot,
} from "./modelRankings";
import "./autoRouteTuning.css";

type Tier = "simple" | "medium" | "complex" | "reasoning";
// Lowest score first: two aliases split simple and complex, three add
// medium, four use every tier.
const tierPlans: Record<number, Tier[]> = {
  2: ["simple", "complex"],
  3: ["simple", "medium", "complex"],
  4: ["simple", "medium", "complex", "reasoning"],
};

/**
 * Builds the tiers of a complexity or trajectory router from the attributed
 * capability index the Model catalog already shows (model_rankings). The
 * operator names the published model each alias stands for; only an alias
 * whose upstream model ID is literally a published identity is prefilled.
 * It fills the draft's tiers and saves nothing.
 */
export function ModelTiersFromRankings({
  auto,
  aliases,
  update,
}: {
  auto: AutoRoute;
  aliases: Model[];
  update: (next: Partial<AutoRoute>) => void;
}) {
  const listID = useId();
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [snapshot, setSnapshot] = useState<RankingsSnapshot | null>(null);
  const [picks, setPicks] = useState<Record<string, string>>({});
  async function load() {
    setOpen(true);
    if (snapshot || busy) return;
    setBusy(true);
    setError("");
    try {
      const next = readRankingsSnapshot(
        await api<unknown>("/model-rankings?source=epoch_eci"),
      );
      const published = new Map(
        next.models.map((row) => [row.model.toLowerCase(), row.model]),
      );
      const exact: Record<string, string> = {};
      for (const alias of aliases) {
        const match = (alias.targets || [])
          .map((t) => published.get(t.model.toLowerCase()))
          .find(Boolean);
        if (match) exact[alias.id] = match;
      }
      setSnapshot(next);
      setPicks(exact);
    } catch (e) {
      const status = (e as { status?: number }).status;
      setError(
        status === 403
          ? "Your role cannot read the rankings (catalog:read)."
          : status === 503
            ? "The ranking source is unavailable. Nothing was substituted."
            : "The rankings could not be verified.",
      );
    } finally {
      setBusy(false);
    }
  }
  const rows = new Map<string, RankingRow>(
    (snapshot?.models || []).map((row) => [row.model, row]),
  );
  const chosen = aliases
    .map((alias) => ({ alias: alias.id, row: rows.get(picks[alias.id] || "") }))
    .filter((c): c is { alias: string; row: RankingRow } => Boolean(c.row))
    .sort(
      (a, b) =>
        compareDecimal(a.row.score, b.row.score) ||
        a.alias.localeCompare(b.alias),
    );
  const plan = tierPlans[chosen.length];
  // Two neighbours whose published intervals overlap are not ordered by
  // the source: say so instead of presenting the order as established.
  const overlaps = chosen.slice(1).flatMap((higher, i) => {
    const lower = chosen[i];
    return lower.row.ci_high !== undefined &&
      higher.row.ci_low !== undefined &&
      compareDecimal(lower.row.ci_high, higher.row.ci_low) >= 0
      ? [`${lower.alias} and ${higher.alias}`]
      : [];
  });
  return (
    <fieldset
      className="auto-route-rankings"
      aria-label="Build tiers from rankings"
    >
      <legend>Build tiers from rankings</legend>
      {!open ? (
        <>
          <p>
            Order your aliases by the capability index in the Model catalog and
            fill the tiers from it: the lowest score serves the simple tier.
          </p>
          <button type="button" className="secondary" onClick={load}>
            Build tiers from rankings
          </button>
        </>
      ) : (
        <>
          {busy && <p>Loading the attributed rankings…</p>}
          {error && (
            <>
              <p className="form-error">{error}</p>
              <button type="button" className="secondary" onClick={load}>
                Try again
              </button>
            </>
          )}
          {snapshot && (
            <>
              <p>
                For each alias to use, name the published model it stands for.
                Choose two to four aliases. An alias is prefilled only when its
                upstream model ID is exactly a published one. Filling replaces
                every tier of the draft.
              </p>
              <datalist id={listID}>
                {snapshot.models.map((row) => (
                  <option key={row.model} value={row.model}>
                    {row.name} · {row.score}
                  </option>
                ))}
              </datalist>
              {aliases.map((alias) => {
                const row = rows.get(picks[alias.id] || "");
                return (
                  <label key={alias.id}>
                    <span className="auto-route-rankings-alias">
                      {alias.id}{" "}
                      <small>
                        ({(alias.targets || []).map((t) => t.model).join(", ")})
                      </small>
                    </span>
                    <input
                      list={listID}
                      value={picks[alias.id] || ""}
                      placeholder="Published model ID; empty leaves the alias out"
                      onChange={(e) =>
                        setPicks({ ...picks, [alias.id]: e.target.value })
                      }
                    />
                    <small>
                      {row
                        ? `${row.name} · score ${row.score}${
                            row.ci_low !== undefined &&
                            row.ci_high !== undefined
                              ? ` (${row.ci_low} to ${row.ci_high})`
                              : ""
                          } · source date ${row.source_date}`
                        : picks[alias.id]
                          ? "Not a published model ID: this alias is left out."
                          : "Left out."}
                    </small>
                  </label>
                );
              })}
              {plan ? (
                <p className="auto-route-rankings-plan">
                  {chosen
                    .map((c, i) => `${plan[i]}: ${c.alias} (${c.row.score})`)
                    .join(" · ")}
                </p>
              ) : (
                <p className="list-empty">
                  {chosen.length} aliases matched to a published model: choose
                  two to four.
                </p>
              )}
              {overlaps.length > 0 && (
                <small>
                  The published intervals of {overlaps.join("; ")} overlap: the
                  source does not establish the order between them.
                </small>
              )}
              <button
                type="button"
                className="secondary"
                disabled={!plan}
                onClick={() =>
                  plan &&
                  update({
                    tiers: Object.fromEntries(
                      chosen.map((c, i) => [plan[i], c.alias]),
                    ),
                    // A new router gets the lowest-scoring alias as its
                    // default; a chosen default is left alone.
                    ...(auto.default ? {} : { default: chosen[0].alias }),
                  })
                }
              >
                Fill the tiers
              </button>
              <small>
                Scores: {snapshot.attribution}, {snapshot.license}
                {snapshot.stale ? " (stale snapshot)" : ""}. A general
                capability index, not a measure of your workload: test the tiers
                on your traffic. Nothing is saved until you save the model.
              </small>
            </>
          )}
        </>
      )}
    </fieldset>
  );
}
