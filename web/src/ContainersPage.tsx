import { PageTitle } from "./PageTitle";
import { useEffect, useState } from "react";
import { api, can, time, type Config } from "./api";
import { DataResourceList } from "./DataResourceList";
import { useTeamNames } from "./teamNames";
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
  const teams = useTeamNames();
  const teamName = (id: string) =>
    config.features.team_management &&
    can(config, "teams:read") &&
    (["admin", "viewer", "operator"].includes(config.admin_role) ||
      config.viewer_team_ids?.includes(id))
      ? teams[id] || id
      : id;
  const keyName = (id: string) =>
    config.keys.find((key) => key.id === id)?.principal || id;
  const [message, setMessage] = useState("");
  async function load() {
    try {
      const c = await api<{ data: ContainerRow[]; has_more: boolean }>(
        "/containers?limit=100",
      );
      setItems(c.data || []);
      setMore(Boolean(c.has_more));
    } catch (e) {
      setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version]);
  return (
    <div className="mcp-servers-page">
      <div className="page-heading">
        <PageTitle title="Containers">
          Sandboxes of the Responses code interpreter. Keys create them with{" "}
          <code>/v1/containers</code>, or the provider creates one when a call
          uses <code>container: {"{type: auto}"}</code>; each belongs to the
          key's team. States are the last ones the provider reported to the
          gateway; sessions are billed by the provider, not shown here.
        </PageTitle>
      </div>
      {message && <div className="identity-message">{message}</div>}
      <DataResourceList
        key={config.admin_user_id || config.admin_role}
        viewer={config.admin_user_id || config.admin_role}
        label="Containers"
        items={items}
        columns={[
          { label: "Container", width: "3fr" },
          { label: "Status", width: "1.1fr" },
          { label: "Limits", width: "1.4fr" },
        ]}
        empty="No containers yet."
        search={(c) => [
          c.name,
          c.provider_id,
          c.status,
          c.team_id ? teamName(c.team_id) : undefined,
          keyName(c.key_id),
        ]}
        detail={(c) => <small>Updated {time(c.updated_at)}</small>}
        name={(c) => c.name || c.id}
        cells={(c) => [
          <div>
            <small>
              {c.id} ·{" "}
              <span title={c.team_id}>
                {c.team_id ? teamName(c.team_id) : "owned by the key (no team)"}
              </span>{" "}
              · key <span title={c.key_id}>{keyName(c.key_id)}</span> ·{" "}
              {c.provider_id} ·{" "}
              {c.source === "responses"
                ? "created by a Responses call"
                : "created through the API"}{" "}
              · {time(c.created_at)}
            </small>
          </div>,
          <span>
            <span
              className={c.status === "running" ? "status-on" : "status-off"}
            >
              {c.status}
            </span>
            {c.last_active_at != null && (
              <small>
                last active{" "}
                {time(new Date(c.last_active_at * 1000).toISOString())}
              </small>
            )}
          </span>,
          <span>
            {c.memory_limit || "—"}
            {c.expires_after_minutes != null && (
              <small>
                expires {c.expires_after_minutes} min after last activity
              </small>
            )}
          </span>,
        ]}
        action={
          can(config, "containers:manage")
            ? {
                label: "Delete",
                eligible: () => true,
                describe: (c) => `Delete container ${c.id}`,
                run: (c) =>
                  api(
                    `/containers/${encodeURIComponent(c.id)}`,
                    { method: "DELETE" },
                    csrf,
                  ),
                reload: load,
              }
            : undefined
        }
      />

      {more && (
        <div className="table-note">
          Showing the newest 100 containers. Use <code>after</code> in the API
          for earlier records.
        </div>
      )}
    </div>
  );
}
