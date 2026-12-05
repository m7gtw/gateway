import { useEffect, useState } from "react";
import { api, can, time, type Config, type Team } from "./api";
import { Empty } from "./components";
import "./mcpServers.css";

type ContainerRow = {
  id: string;
  owner: string;
  team_id?: string;
  key_id: string;
  provider_id: string;
  name: string;
  status: string;
  source: "api" | "responses";
  created_at: string;
  updated_at: string;
  last_active_at?: number;
  expires_after_minutes?: number;
  memory_limit?: string;
};

// Containers. Keys create them through /v1/containers, or the
// provider creates them when a Responses code interpreter runs in auto
// mode; each belongs to the key's team (or to a key without team). The
// console shows the ownership record with the last state the provider
// reported, and deletes for the administrators of the container's team.
export function ContainersPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [items, setItems] = useState<ContainerRow[]>([]);
  const [more, setMore] = useState(false);
  const [teams, setTeams] = useState<Team[]>([]);
  const [message, setMessage] = useState("");
  async function load() {
    try {
      // Team names are a nicety: /teams needs team_management, and its
      // absence must not hide the containers (the row then shows the ID).
      const [c, t] = await Promise.all([
        api<{ data: ContainerRow[]; has_more: boolean }>(
          "/containers?limit=100",
        ),
        api<{ data: Team[] }>("/teams").catch(() => ({ data: [] as Team[] })),
      ]);
      setItems(c.data || []);
      setMore(Boolean(c.has_more));
      setTeams(t.data || []);
    } catch (e) {
      setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version]);
  const owner = (c: ContainerRow) =>
    c.team_id
      ? teams.find((t) => t.id === c.team_id)?.name || c.team_id
      : "owned by the key (no team)";
  return (
    <div className="mcp-servers-page">
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">DEVELOPER / CONTAINERS</div>
          <h1>Containers</h1>
          <p>
            Sandboxes of the Responses code interpreter. Keys create them with{" "}
            <code>/v1/containers</code>, or the provider creates one when a call
            uses <code>container: {"{type: auto}"}</code>; each belongs to the
            key's team. States are the last ones the provider reported to the
            gateway; sessions are billed by the provider, not shown here.
          </p>
        </div>
      </div>
      {message && <div className="identity-message">{message}</div>}
      {!items.length ? (
        <Empty label="No containers yet" />
      ) : (
        <section className="panel identity-list" aria-label="Containers">
          <div className="identity-list-head">
            <span>CONTAINER</span>
            <span>STATUS</span>
            <span>LIMITS</span>
            <span></span>
          </div>
          {items.map((c) => (
            <div className="identity-row" key={c.id}>
              <div>
                <strong>{c.name || c.id}</strong>
                <small>
                  {c.id} · {owner(c)} · key {c.key_id} · {c.provider_id} ·{" "}
                  {c.source === "responses"
                    ? "created by a Responses call"
                    : "created through the API"}{" "}
                  · {time(c.created_at)}
                </small>
              </div>
              <span>
                <span
                  className={
                    c.status === "running" ? "status-on" : "status-off"
                  }
                >
                  {c.status}
                </span>
                {c.last_active_at != null && (
                  <small>
                    last active{" "}
                    {time(new Date(c.last_active_at * 1000).toISOString())}
                  </small>
                )}
              </span>
              <span>
                {c.memory_limit || "—"}
                {c.expires_after_minutes != null && (
                  <small>
                    expires {c.expires_after_minutes} min after last activity
                  </small>
                )}
              </span>
              <span>
                {can(config, "containers:manage") && (
                  <button
                    className="identity-link"
                    aria-label={`Delete container ${c.id}`}
                    onClick={async () => {
                      setMessage("");
                      try {
                        await api(
                          `/containers/${encodeURIComponent(c.id)}`,
                          { method: "DELETE" },
                          csrf,
                        );
                      } catch (e) {
                        setMessage((e as Error).message);
                      }
                      // Reload either way: a container the provider no
                      // longer has (its 404) was retired by the gateway too.
                      await load();
                    }}
                  >
                    Delete
                  </button>
                )}
              </span>
            </div>
          ))}
        </section>
      )}
      {more && (
        <p className="table-note">
          Showing the newest 100 containers. Use the API with <code>after</code>{" "}
          to page further.
        </p>
      )}
    </div>
  );
}
