import { useEffect, useState } from "react";
import { api, can, type Config } from "./api";
import type { Guardrail } from "./guardrails";
import "./playground.css";

// Guardrail policies: group
// guardrails, attach them to teams, keys or models, inherit and remove,
// start from a template, and simulate which guardrails a request meets.

type Policy = {
  id: string;
  name: string;
  description?: string;
  inherit?: string;
  guardrails: string[];
  remove?: string[];
  teams?: string[];
  keys?: string[];
  models?: string[];
  source?: string;
};
type Template = {
  id: string;
  name: string;
  description: string;
  guardrails: Guardrail[];
  available: boolean;
  needs?: string;
};
type Step = {
  guardrail: string;
  active: boolean;
  reason: string;
  policy?: string;
};
type Simulation = {
  steps: Step[];
  policies: string[];
  run?: {
    verdict: string;
    triggered_by?: string;
    output?: string;
    results: { id: string; outcome: string }[];
  };
};

const list = (text: string) =>
  text
    .split(",")
    .map((x) => x.trim())
    .filter(Boolean);

const empty: Policy = { id: "", name: "", guardrails: [] };

export function GuardrailPolicies({
  config,
  csrf,
  guardrails,
}: {
  config: Config;
  csrf: string;
  guardrails: Guardrail[];
}) {
  const [data, setData] = useState<{
    version: number;
    data: Policy[];
    templates: Template[];
  } | null>(null);
  const [error, setError] = useState("");
  const [message, setMessage] = useState("");
  const [revision, setRevision] = useState(0);
  const [draft, setDraft] = useState<Policy | null>(null);
  const [attach, setAttach] = useState<Record<string, string>>({});
  const [sim, setSim] = useState({ team: "", key_id: "", model: "", text: "" });
  const [simulation, setSimulation] = useState<Simulation | null>(null);
  const manage = can(config, "guardrails:manage");
  useEffect(() => {
    api<{ version: number; data: Policy[]; templates: Template[] }>(
      "/guardrail-policies",
    )
      .then(setData)
      .catch((e: Error) => setError(e.message));
  }, [config.version, revision]);
  async function send(
    path: string,
    method: string,
    body: object,
    done: string,
  ) {
    setError("");
    setMessage("");
    try {
      await api(path, { method, body: JSON.stringify(body) }, csrf);
      setMessage(done);
      setDraft(null);
      setRevision((n) => n + 1);
    } catch (e) {
      setError((e as Error).message);
    }
  }
  async function simulate() {
    setError("");
    try {
      setSimulation(
        await api<Simulation>(
          "/guardrail-policies/simulate",
          { method: "POST", body: JSON.stringify(sim) },
          csrf,
        ),
      );
    } catch (e) {
      setError((e as Error).message);
    }
  }
  if (!data)
    return error ? (
      <p className="identity-message error" role="alert">
        {error}
      </p>
    ) : (
      <p className="muted">Loading policies…</p>
    );
  // The YAML block these rows come from (guardrail_policies), one name from
  // the file to the screen.
  const guardrail_policies = data.data;
  const names = new Map(guardrails.map((g) => [g.id, g.name || g.id]));
  return (
    <div className="guardrail-catalog">
      {message && (
        <p className="identity-message ok" role="status">
          {message}
        </p>
      )}
      {error && (
        <p className="identity-message error" role="alert">
          {error}
        </p>
      )}
      <section className="panel" aria-label="Policies">
        <div className="panel-head">
          <h2>Policies</h2>
          <small>
            A guardrail with "Off by default" runs only where a policy adds it.
            Removals win over additions, also through inheritance.
          </small>
        </div>
        {!guardrail_policies.length && <p className="muted">No policy yet.</p>}
        <div className="identity-list">
          {guardrail_policies.map((p) => (
            <div className="identity-row" key={p.id}>
              <div>
                <strong>
                  {p.name} <small>({p.id})</small>
                </strong>
                <small>
                  {p.inherit ? `Inherits ${p.inherit} · ` : ""}
                  Adds{" "}
                  {p.guardrails.map((g) => names.get(g) ?? g).join(", ") ||
                    "nothing"}
                  {p.remove?.length
                    ? ` · removes ${p.remove.map((g) => names.get(g) ?? g).join(", ")}`
                    : ""}
                </small>
                <small>
                  Attached to{" "}
                  {[
                    ...(p.teams ?? []).map((x) => `team ${x}`),
                    ...(p.keys ?? []).map((x) => `key ${x}`),
                    ...(p.models ?? []).map((x) => `model ${x}`),
                  ].join(", ") || "nothing yet"}{" "}
                  · {p.source}
                </small>
              </div>
              {manage && (
                <span>
                  <button className="identity-link" onClick={() => setDraft(p)}>
                    Edit
                  </button>
                  {p.source === "console" && (
                    <button
                      className="identity-link"
                      onClick={() =>
                        void send(
                          `/guardrail-policies/${encodeURIComponent(p.id)}`,
                          "DELETE",
                          { version: data.version },
                          `Policy ${p.id} removed.`,
                        )
                      }
                    >
                      Remove
                    </button>
                  )}
                </span>
              )}
            </div>
          ))}
        </div>
        {manage && !draft && (
          <button className="identity-button" onClick={() => setDraft(empty)}>
            New policy
          </button>
        )}
        {draft && (
          <form
            className="playground-media-form"
            aria-label="Policy editor"
            onSubmit={(e) => {
              e.preventDefault();
              void send(
                `/guardrail-policies/${encodeURIComponent(draft.id)}`,
                "PUT",
                { version: data.version, policy: draft },
                `Policy ${draft.id} saved.`,
              );
            }}
          >
            <label htmlFor="policy-id">ID</label>
            <input
              id="policy-id"
              value={draft.id}
              maxLength={64}
              onChange={(e) => setDraft({ ...draft, id: e.target.value })}
            />
            <label htmlFor="policy-name">Name</label>
            <input
              id="policy-name"
              value={draft.name}
              maxLength={80}
              onChange={(e) => setDraft({ ...draft, name: e.target.value })}
            />
            <label htmlFor="policy-inherit">Inherits</label>
            <select
              id="policy-inherit"
              value={draft.inherit ?? ""}
              onChange={(e) =>
                setDraft({ ...draft, inherit: e.target.value || undefined })
              }
            >
              <option value="">Nothing</option>
              {guardrail_policies
                .filter((p) => p.id !== draft.id)
                .map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name}
                  </option>
                ))}
            </select>
            {(["guardrails", "remove"] as const).map((field) => (
              <fieldset
                key={field}
                className="compliance-checks guardrail-eval-sets"
                aria-label={field === "guardrails" ? "Adds" : "Removes"}
              >
                <legend>{field === "guardrails" ? "Adds" : "Removes"}</legend>
                {guardrails.map((g) => (
                  <label key={g.id}>
                    <input
                      type="checkbox"
                      checked={(draft[field] ?? []).includes(g.id)}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          [field]: e.target.checked
                            ? [...(draft[field] ?? []), g.id]
                            : (draft[field] ?? []).filter((x) => x !== g.id),
                        })
                      }
                    />
                    <span>{g.name || g.id}</span>
                  </label>
                ))}
              </fieldset>
            ))}
            {(["teams", "keys", "models"] as const).map((field) => (
              <div key={field}>
                <label htmlFor={`policy-${field}`}>
                  Attach to {field} (comma separated, * for all)
                </label>
                <input
                  id={`policy-${field}`}
                  value={(draft[field] ?? []).join(", ")}
                  onChange={(e) =>
                    setDraft({ ...draft, [field]: list(e.target.value) })
                  }
                />
              </div>
            ))}
            <div className="playground-media-actions">
              <button className="identity-button primary">Save policy</button>
              <button
                className="identity-button"
                type="button"
                onClick={() => setDraft(null)}
              >
                Cancel
              </button>
            </div>
          </form>
        )}
      </section>
      <section className="panel" aria-label="Simulate">
        <div className="panel-head">
          <h2>Simulate</h2>
          <small>
            Which guardrails a request of this team, key and model meets, and
            why. With a text, they run in order; provider guardrails are billed.
          </small>
        </div>
        <div className="playground-media-form">
          {(["team", "key_id", "model"] as const).map((field) => (
            <div key={field}>
              <label htmlFor={`sim-${field}`}>
                {field === "key_id"
                  ? "Key ID"
                  : field[0].toUpperCase() + field.slice(1)}
              </label>
              <input
                id={`sim-${field}`}
                value={sim[field]}
                list={field === "model" ? "sim-models" : undefined}
                onChange={(e) => setSim({ ...sim, [field]: e.target.value })}
              />
            </div>
          ))}
          <datalist id="sim-models">
            {config.models.map((m) => (
              <option key={m.id} value={m.id} />
            ))}
          </datalist>
          <label htmlFor="sim-text">Text (optional)</label>
          <textarea
            id="sim-text"
            rows={2}
            maxLength={8000}
            value={sim.text}
            onChange={(e) => setSim({ ...sim, text: e.target.value })}
          />
          <div className="playground-media-actions">
            <button
              className="identity-button primary"
              disabled={!manage || !sim.model.trim()}
              onClick={() => void simulate()}
            >
              Simulate
            </button>
          </div>
        </div>
        {simulation && (
          <div aria-label="Simulation result">
            <p className="muted">
              Policies attached: {simulation.policies.join(", ") || "none"}
            </p>
            <ul className="cache-ping-steps">
              {simulation.steps.map((s) => (
                <li key={s.guardrail} className={s.active ? "good" : "bad"}>
                  {names.get(s.guardrail) ?? s.guardrail}:{" "}
                  {s.active ? "runs" : "skipped"} · {s.reason}
                  {s.policy ? ` (${s.policy})` : ""}
                </li>
              ))}
            </ul>
            {simulation.run && (
              <p role="status">
                Verdict: <strong>{simulation.run.verdict}</strong>
                {simulation.run.triggered_by
                  ? ` by ${simulation.run.triggered_by}`
                  : ""}
              </p>
            )}
          </div>
        )}
      </section>
      <div className="guardrail-cards" aria-label="Policy templates">
        {data.templates.map((t) => (
          <article className="panel guardrail-card" key={t.id}>
            <header>
              <h3>{t.name}</h3>
              <span className="count-pill">Template</span>
            </header>
            <p>{t.description}</p>
            <small>
              Creates {t.guardrails.map((g) => g.name).join(", ")}, off by
              default
            </small>
            {!t.available && <small>Needs {t.needs}</small>}
            {manage && t.available && (
              <>
                <label htmlFor={`tpl-${t.id}`}>Attach to teams</label>
                <input
                  id={`tpl-${t.id}`}
                  placeholder="team-a, team-b or *"
                  value={attach[t.id] ?? ""}
                  onChange={(e) =>
                    setAttach({ ...attach, [t.id]: e.target.value })
                  }
                />
                <button
                  className="identity-button"
                  disabled={!list(attach[t.id] ?? "").length}
                  aria-label={`Apply ${t.name}`}
                  onClick={() =>
                    void send(
                      `/guardrail-policies/templates/${t.id}/apply`,
                      "POST",
                      {
                        version: data.version,
                        teams: list(attach[t.id] ?? ""),
                      },
                      `${t.name} applied.`,
                    )
                  }
                >
                  Apply
                </button>
              </>
            )}
          </article>
        ))}
      </div>
    </div>
  );
}
