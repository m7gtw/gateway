import { useEffect, useState } from "react";
import { api, type Config } from "./api";

type Agent = {
  id: string;
  name: string;
  description?: string;
  url: string;
  card_url?: string;
  auth_header?: string;
  secret_env?: string;
  teams: string[];
  disabled: boolean;
  source?: "yaml" | "console";
  declared?: boolean;
  credential_configured?: boolean;
};
type TestResult = {
  ok: boolean;
  error?: string;
  name?: string;
  version?: string;
  protocol_version?: string;
  skills?: { id?: string; name?: string }[];
};
type Draft = Omit<Agent, "teams"> & { teamsText: string };

const blank: Draft = {
  id: "",
  name: "",
  description: "",
  url: "",
  card_url: "",
  auth_header: "",
  secret_env: "",
  teamsText: "",
  disabled: false,
};

// A2A agents fronted by the gateway. Clients call /a2a/{id}
// with a gateway key; the agent's own credential never leaves the server.
// Console changes are versioned overrides; a YAML agent reverts on delete.
export function AgentsPage({ config, csrf }: { config: Config; csrf: string }) {
  const [agents, setAgents] = useState<Agent[] | null>(null);
  const [version, setVersion] = useState(0);
  const [error, setError] = useState("");
  const [results, setResults] = useState<Record<string, TestResult>>({});
  const [draft, setDraft] = useState<Draft | null>(null);
  const [isNew, setIsNew] = useState(false);
  const canManage = config.permissions.includes("providers:manage");
  async function load() {
    try {
      const r = await api<{ version: number; data: Agent[] }>("/agents");
      setAgents(Array.isArray(r?.data) ? r.data : []);
      setVersion(r?.version || 0);
    } catch (e) {
      setError((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version]);
  async function act(fn: () => Promise<unknown>) {
    setError("");
    try {
      await fn();
      await load();
    } catch (e) {
      setError((e as Error).message);
    }
  }
  async function test(id: string) {
    try {
      const result = await api<TestResult>(
        `/agents/${encodeURIComponent(id)}/test`,
        { method: "POST" },
        csrf,
      );
      setResults((r) => ({ ...r, [id]: result }));
    } catch (e) {
      setResults((r) => ({
        ...r,
        [id]: { ok: false, error: (e as Error).message },
      }));
    }
  }
  const save = (d: Draft) =>
    act(async () => {
      const agent = {
        id: d.id,
        name: d.name.trim(),
        description: d.description || "",
        url: d.url.trim(),
        card_url: d.card_url?.trim() || "",
        auth_header: d.secret_env ? d.auth_header || "Authorization" : "",
        secret_env: d.secret_env?.trim() || "",
        teams: d.teamsText
          .split(",")
          .map((t) => t.trim())
          .filter(Boolean),
        disabled: d.disabled,
      };
      await api(
        `/agents/${encodeURIComponent(agent.id)}`,
        { method: "PUT", body: JSON.stringify({ version, agent }) },
        csrf,
      );
      setDraft(null);
    });
  const killSwitch = (a: Agent) =>
    act(() =>
      api(
        `/agents/${encodeURIComponent(a.id)}/kill_switch`,
        {
          method: "POST",
          body: JSON.stringify({ version, disabled: !a.disabled }),
        },
        csrf,
      ),
    );
  const remove = (a: Agent) =>
    window.confirm(
      a.declared ? `Revert ${a.name} to YAML?` : `Remove ${a.name}?`,
    ) &&
    act(() =>
      api(
        `/agents/${encodeURIComponent(a.id)}`,
        { method: "DELETE", body: JSON.stringify({ version }) },
        csrf,
      ),
    );
  const valid =
    !!draft &&
    /^[a-z0-9][a-z0-9_-]{0,62}$/.test(draft.id) &&
    !!draft.name.trim() &&
    /^https?:\/\//.test(draft.url.trim());
  return (
    <>
      <div className="page-head">
        <div>
          <div className="eyebrow violet">AGENTS / A2A</div>
          <h1>Agents</h1>
          <p>
            Remote A2A agents served at <code>/a2a/{"{id}"}</code>. A key needs
            the <code>agents:invoke</code> scope and a team the agent allows;
            agent cards are rewritten to this gateway.
          </p>
        </div>
        {canManage && (
          <button
            className="identity-button"
            onClick={() => {
              setIsNew(true);
              setDraft({ ...blank });
            }}
          >
            Add agent
          </button>
        )}
      </div>
      {error && <p role="alert">{error}</p>}
      {draft && (
        <form
          className="panel"
          aria-label="Agent form"
          onSubmit={(e) => {
            e.preventDefault();
            if (valid) void save(draft);
          }}
        >
          <label>
            ID
            <input
              value={draft.id}
              disabled={!isNew}
              onChange={(e) => setDraft({ ...draft, id: e.target.value })}
            />
          </label>
          <label>
            Name
            <input
              value={draft.name}
              onChange={(e) => setDraft({ ...draft, name: e.target.value })}
            />
          </label>
          <label>
            JSON-RPC URL
            <input
              value={draft.url}
              placeholder="https://agents.example.com/rpc"
              onChange={(e) => setDraft({ ...draft, url: e.target.value })}
            />
          </label>
          <label>
            Credential environment variable (optional)
            <input
              value={draft.secret_env || ""}
              onChange={(e) =>
                setDraft({ ...draft, secret_env: e.target.value })
              }
            />
          </label>
          <label>
            Teams (comma separated; empty = nobody)
            <input
              value={draft.teamsText}
              onChange={(e) =>
                setDraft({ ...draft, teamsText: e.target.value })
              }
            />
          </label>
          <button className="identity-button" type="submit" disabled={!valid}>
            Save agent
          </button>
          <button
            className="identity-link"
            type="button"
            onClick={() => setDraft(null)}
          >
            Cancel
          </button>
        </form>
      )}
      {agents && agents.length === 0 && (
        <p className="table-note">No agents configured.</p>
      )}
      <div className="catalog-grid">
        {agents?.map((a) => {
          const result = results[a.id];
          return (
            <div className="catalog-card" key={a.id}>
              <h3>{a.name}</h3>
              <small>
                {a.id} · {a.source === "console" ? "console" : "YAML"}
                {a.disabled ? " · disabled" : ""}
              </small>
              {a.description && <p>{a.description}</p>}
              <p className="table-note">
                <code>{a.url}</code>
              </p>
              <p className="table-note">
                Teams:{" "}
                {a.teams.length ? a.teams.join(", ") : "none (no access)"}
                {" · "}
                {a.credential_configured
                  ? "credential configured"
                  : "no credential"}
              </p>
              {canManage && (
                <div>
                  <button
                    className="identity-button"
                    onClick={() => void test(a.id)}
                  >
                    Read agent card
                  </button>
                  <button
                    className="identity-link"
                    onClick={() => void killSwitch(a)}
                  >
                    {a.disabled ? "Enable" : "Disable (kill switch)"}
                  </button>
                  <button
                    className="identity-link"
                    onClick={() => {
                      setIsNew(false);
                      setDraft({
                        ...a,
                        teamsText: a.teams.join(", "),
                      });
                    }}
                  >
                    Edit
                  </button>
                  {(a.source === "console" || !a.declared) && (
                    <button
                      className="identity-link"
                      onClick={() => void remove(a)}
                    >
                      {a.declared ? "Revert to YAML" : "Remove"}
                    </button>
                  )}
                </div>
              )}
              {result && (
                <p
                  role={result.ok ? "status" : "alert"}
                  aria-label={`Card of ${a.id}`}
                >
                  {result.ok
                    ? `${result.name} ${result.version || ""} · protocol ${result.protocol_version || "1.0"} · ${(result.skills || []).map((s) => s.name || s.id).join(", ") || "no skills"}`
                    : result.error}
                </p>
              )}
            </div>
          );
        })}
      </div>
    </>
  );
}
