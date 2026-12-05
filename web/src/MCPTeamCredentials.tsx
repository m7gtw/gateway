import { useEffect, useState } from "react";
import { api } from "./api";

type Item = { server_id: string; team_id: string; updated_at: string };
type Team = { id: string; name: string };

// MCPTeamCredentials lets an operator set a per-team upstream credential
// (BYOK) for a trusted server. Values are write-only: only the team list and
// update time come back.
export function MCPTeamCredentials({
  serverID,
  csrf,
}: {
  serverID: string;
  csrf: string;
}) {
  const [items, setItems] = useState<Item[]>([]);
  const [teams, setTeams] = useState<Team[]>([]);
  const [team, setTeam] = useState("");
  const [secret, setSecret] = useState("");
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const base = `/mcp/servers/${encodeURIComponent(serverID)}/credentials`;
  async function load() {
    try {
      const [list, teamList] = await Promise.all([
        api<{ items: Item[] }>(base),
        api<{ data: Team[] }>("/teams"),
      ]);
      setItems(list.items);
      setTeams(teamList.data);
    } catch (e) {
      setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [serverID]);
  async function act(method: "PUT" | "DELETE", target: string) {
    setBusy(true);
    setMessage("");
    try {
      await api(
        `${base}/${encodeURIComponent(target)}`,
        method === "PUT"
          ? { method, body: JSON.stringify({ credential: secret }) }
          : { method },
        csrf,
      );
      setSecret("");
      setMessage(method === "PUT" ? "Credential saved" : "Credential removed");
      await load();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <details className="mcp-team-credentials">
      <summary>Team credentials ({items.length})</summary>
      {message && <small role="status">{message}</small>}
      <ul>
        {items.map((i) => (
          <li key={i.team_id}>
            <code>{i.team_id}</code>
            <button
              type="button"
              className="identity-link danger"
              disabled={busy}
              onClick={() => void act("DELETE", i.team_id)}
            >
              Remove
            </button>
          </li>
        ))}
      </ul>
      <div className="mcp-team-credentials-form">
        <select
          aria-label="Credential team"
          value={team}
          onChange={(e) => setTeam(e.target.value)}
        >
          <option value="">Select a team</option>
          {teams.map((t) => (
            <option key={t.id} value={t.id}>
              {t.name}
            </option>
          ))}
        </select>
        <input
          type="password"
          autoComplete="off"
          aria-label="Team credential"
          placeholder="16+ characters"
          value={secret}
          onChange={(e) => setSecret(e.target.value)}
        />
        <button
          type="button"
          className="identity-link"
          disabled={busy || !team || secret.length < 16}
          onClick={() => void act("PUT", team)}
        >
          Save
        </button>
      </div>
    </details>
  );
}
