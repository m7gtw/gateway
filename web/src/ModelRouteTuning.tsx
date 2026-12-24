import { useState } from "react";
import { api, type AutoRoute, type Model } from "./api";
import "./autoRouteTuning.css";
import { Help } from "./Help";

type Sample = {
  from: string;
  to: string;
  limit: number;
  records: number;
  read: number;
  unreadable: number;
  truncated: boolean;
};
type Suggestion = {
  kind: "utterance" | "keyword_rule";
  reason: "weak_match" | "different_tier";
  route?: string;
  text?: string;
  tier?: string;
  keyword?: string;
  requests: number;
  score?: number;
  threshold?: number;
  precision?: number;
};
type Suggested = {
  strategy: "semantic" | "complexity";
  sample: Sample;
  summary: Record<string, number>;
  suggestions: Suggestion[];
};
type Move = {
  from_route: string;
  from_target: string;
  to_route: string;
  to_target: string;
  requests: number;
  priced_requests: number;
  cost_before_usd: number;
  cost_after_usd: number;
  request_ids: string[];
};
type Replayed = {
  sample: Sample;
  replayed: number;
  moved: number;
  agrees_with_log: number;
  moves: Move[];
  cost: {
    before_usd: number;
    after_usd: number;
    delta_usd: number;
    priced_requests: number;
    unpriced_requests: number;
  };
  notes: {
    classifier_not_called: number;
    prompts_not_embedded: number;
    utterances_not_embedded: string[];
    prices_unavailable: boolean;
  };
};

const usd = (value: number) =>
  `${value < 0 ? "−" : ""}$${Math.abs(value).toFixed(Math.abs(value) < 1 ? 4 : 2)}`;
const sampleLine = (s: Sample) =>
  `${s.read} of ${s.records} captured requests read${
    s.unreadable ? ` (${s.unreadable} this session may not read)` : ""
  }${s.truncated ? `; the window holds more than ${s.limit}` : ""}.`;
const suggestionKey = (s: Suggestion) =>
  s.kind === "utterance"
    ? `u\n${s.route}\n${s.text}`
    : `k\n${s.tier}\n${s.keyword}`;

/**
 * Tuning from logged prompts (auto_route_tuning): suggestions for the saved
 * policy, added to the draft one by one, and a replay of the same sample
 * under the draft. Nothing here saves: the model's Save does.
 */
export function ModelRouteTuning({
  model,
  saved,
  csrf,
  onApply,
}: {
  model: Model;
  saved: AutoRoute;
  csrf: string;
  onApply: (next: Partial<AutoRoute>) => void;
}) {
  const [days, setDays] = useState(7);
  const [limit, setLimit] = useState(200);
  const [team, setTeam] = useState("");
  // The replay reads the window the suggestions came from.
  const [range, setRange] = useState<{ from: string; to: string } | null>(null);
  const [suggested, setSuggested] = useState<Suggested | null>(null);
  const [replayed, setReplayed] = useState<Replayed | null>(null);
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const draft = model.auto_route;
  const semantic = (saved.strategy || "semantic") === "semantic";
  // Suggest reads a fresh window each time; the replay reuses the window of
  // the suggestions on screen, so both describe the same requests.
  const freshRange = () => {
    const to = new Date();
    return {
      from: new Date(to.getTime() - days * 86_400_000).toISOString(),
      to: to.toISOString(),
    };
  };
  const reset = () => {
    setRange(null);
    setSuggested(null);
    setReplayed(null);
  };
  async function run(action: "suggest" | "replay") {
    setError("");
    setBusy(action);
    const window = action === "suggest" || !range ? freshRange() : range;
    try {
      const body = {
        model: model.id,
        ...window,
        limit,
        ...(action === "suggest" && semantic && team ? { team } : {}),
        ...(action === "replay" ? { draft } : {}),
      };
      const out = await api<Suggested & Replayed>(
        `/auto-routes/tuning/${action}`,
        { method: "POST", body: JSON.stringify(body) },
        csrf,
      );
      setRange(window);
      if (action === "suggest") {
        setSuggested(out);
        setReplayed(null);
      } else setReplayed(out);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy("");
    }
  }
  // A suggestion is in the draft when the draft holds it, whoever put it
  // there: added before, typed by hand, or offered again by a new run.
  const inDraft = (s: Suggestion) =>
    s.kind === "utterance"
      ? Boolean(
          draft?.routes?.some(
            (r) => r.name === s.route && r.utterances.includes(s.text || ""),
          ),
        )
      : Boolean(
          draft?.keyword_rules?.some(
            (r) => r.tier === s.tier && r.keywords.includes(s.keyword || ""),
          ),
        );
  // An example needs its route: a draft that renamed or removed it cannot
  // take the suggestion.
  const applicable = (s: Suggestion) =>
    s.kind !== "utterance" ||
    Boolean(draft?.routes?.some((r) => r.name === s.route));
  const apply = (s: Suggestion) => {
    if (!draft || inDraft(s) || !applicable(s)) return;
    if (s.kind === "utterance")
      onApply({
        routes: (draft.routes || []).map((r) =>
          r.name === s.route
            ? { ...r, utterances: [...r.utterances, s.text || ""] }
            : r,
        ),
      });
    else
      onApply({
        keyword_rules: [
          ...(draft.keyword_rules || []),
          { keywords: [s.keyword || ""], tier: s.tier || "" },
        ],
      });
    setReplayed(null);
  };
  return (
    <fieldset
      className="auto-route-tuning"
      aria-label="Tune from logged prompts"
    >
      <legend>
        Tune from logged prompts
        <Help>
          Reads the captured requests this alias routed, within what your
          content permissions cover, and proposes changes to the saved policy.
          The replay decides the same requests again under your draft and calls
          no provider. Nothing changes until you save the model.
        </Help>
      </legend>
      <div className="auto-route-tuning-inputs">
        <label>
          Window
          <select
            value={days}
            disabled={Boolean(busy)}
            onChange={(e) => {
              setDays(Number(e.target.value));
              reset();
            }}
          >
            <option value={1}>Last day</option>
            <option value={7}>Last 7 days</option>
            <option value={31}>Last 31 days</option>
          </select>
        </label>
        <label>
          Requests to read <small>(newest first, 1 to 500)</small>
          <input
            type="number"
            min={1}
            max={500}
            value={limit}
            disabled={Boolean(busy)}
            onChange={(e) => {
              setLimit(Number(e.target.value));
              reset();
            }}
          />
        </label>
        {semantic && (
          <label>
            Team billed for the embeddings <small>(optional)</small>
            <input
              value={team}
              maxLength={128}
              disabled={Boolean(busy)}
              onChange={(e) => setTeam(e.target.value)}
            />
          </label>
        )}
      </div>
      {semantic && (
        <small>
          Suggesting embeds the sampled prompts with the route&apos;s embedding
          alias, metered like Test routing. The replay reuses those vectors.
        </small>
      )}
      <div className="auto-route-tuning-actions">
        <button
          type="button"
          className="secondary"
          disabled={Boolean(busy) || limit < 1 || limit > 500}
          onClick={() => run("suggest")}
        >
          {busy === "suggest" ? "Reading…" : "Suggest changes"}
        </button>
        <button
          type="button"
          className="secondary"
          disabled={Boolean(busy) || !draft || limit < 1 || limit > 500}
          onClick={() => run("replay")}
        >
          {busy === "replay" ? "Replaying…" : "Replay with this draft"}
        </button>
      </div>
      {error && <p className="form-error">{error}</p>}
      {suggested && (
        <section aria-label="Tuning suggestions">
          <p>{sampleLine(suggested.sample)}</p>
          <p className="auto-route-tuning-summary">
            {Object.entries(suggested.summary)
              .map(([name, n]) => `${name.replaceAll("_", " ")}: ${n}`)
              .join(" · ")}
          </p>
          {!suggested.suggestions.length && (
            <p className="list-empty">
              {semantic
                ? "No group of prompts fell just under a route's threshold."
                : "No word marks the requests where the classifier's recorded answer differed from the local score. Suggestions for a complexity route need a classifier in the saved policy."}
            </p>
          )}
          {suggested.suggestions.map((s) => {
            const key = suggestionKey(s);
            return (
              <div className="auto-route-tuning-item" key={key}>
                <div>
                  <strong>
                    {s.kind === "utterance"
                      ? `Example for route ${s.route}`
                      : `Keyword for the ${s.tier} tier`}
                  </strong>
                  <span className="auto-route-tuning-text">
                    {s.kind === "utterance" ? s.text : s.keyword}
                  </span>
                  <small>
                    {s.kind === "utterance"
                      ? `${s.requests} requests fell to the default just under this route (best ${s.score}, threshold ${s.threshold})`
                      : `${s.requests} requests where the classifier chose ${s.tier} and the local score did not; ${Math.round((s.precision || 0) * 100)}% of the sample's requests with this word agree`}
                  </small>
                </div>
                <button
                  type="button"
                  className="secondary"
                  disabled={inDraft(s) || !applicable(s)}
                  onClick={() => apply(s)}
                >
                  {inDraft(s)
                    ? "Added to draft"
                    : applicable(s)
                      ? "Add to draft"
                      : "Route not in the draft"}
                </button>
              </div>
            );
          })}
        </section>
      )}
      {replayed && (
        <section aria-label="Impact replay">
          <p>{sampleLine(replayed.sample)}</p>
          <p>
            <strong>
              {replayed.moved} of {replayed.replayed} replayed requests would be
              served by another alias.
            </strong>{" "}
            The saved policy replays {replayed.agrees_with_log} of them as the
            log recorded.
          </p>
          <p>
            Cost at the current route prices and the logged tokens:{" "}
            {usd(replayed.cost.before_usd)} now, {usd(replayed.cost.after_usd)}{" "}
            with the draft ({usd(replayed.cost.delta_usd)}).{" "}
            {replayed.cost.unpriced_requests > 0 &&
              `${replayed.cost.unpriced_requests} requests have no tokens or no price and are left out.`}
          </p>
          {replayed.moves.map((m) => (
            <div
              className="auto-route-tuning-item"
              key={`${m.from_route}\n${m.to_route}\n${m.to_target}`}
            >
              <div>
                <strong>
                  {m.from_route} ({m.from_target}) → {m.to_route} ({m.to_target}
                  )
                </strong>
                <small title={m.request_ids.join("\n")}>
                  {m.requests} requests · {usd(m.cost_before_usd)} now,{" "}
                  {usd(m.cost_after_usd)} with the draft
                  {m.priced_requests < m.requests
                    ? ` (${m.priced_requests} of them priced)`
                    : ""}
                </small>
              </div>
            </div>
          ))}
          {replayed.notes.prices_unavailable && (
            <small>
              The gateway has no route prices yet, so nothing is priced. Replay
              again in a few minutes.
            </small>
          )}
          {replayed.notes.classifier_not_called > 0 && (
            <small>
              {replayed.notes.classifier_not_called} requests would go to the
              classifier under the draft and the log holds no answer for them:
              they are shown with the local score.
            </small>
          )}
          {replayed.notes.prompts_not_embedded > 0 && (
            <small>
              {replayed.notes.prompts_not_embedded} requests have no vector on
              this replica and were not replayed. Run Suggest changes first.
            </small>
          )}
          {replayed.notes.utterances_not_embedded.length > 0 && (
            <small>
              {replayed.notes.utterances_not_embedded.length} examples of the
              draft were never embedded and count for nothing in this replay.
              Only examples of the saved policy and suggested ones can be
              replayed without a call.
            </small>
          )}
        </section>
      )}
    </fieldset>
  );
}
