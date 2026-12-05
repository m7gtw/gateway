import { useEffect, useRef, useState } from "react";
import { Layers, Plus, X } from "lucide-react";
import { api, getConfig, can, type Config } from "./api";
import { Empty } from "./components";

type AccessGroup = {
  id: string;
  name: string;
  description?: string;
  models: string[];
  mcp_servers?: string[];
  mcp_tools?: string[];
  disabled?: boolean;
  source: "yaml" | "console";
  declared: boolean;
  managed_key_references: number;
  yaml_key_references: number;
  team_policy_references: number;
};
type Draft = {
  id: string;
  name: string;
  description: string;
  models: string[];
  mcp_servers: string[];
  mcp_tools: string;
  disabled: boolean;
};

// toolset parses the comma-separated server/tool list of the draft.
function toolset(draft: { mcp_tools: string }) {
  return draft.mcp_tools
    .split(",")
    .map((x) => x.trim())
    .filter(Boolean);
}

export function AccessGroupsPage({
  config,
  csrf,
  onChanged,
}: {
  config: Config;
  csrf: string;
  onChanged: (config: Config) => void;
}) {
  const canManage =
    !!config.features.access_group_management &&
    can(config, "access_groups:manage");
  // Named after the YAML block (access_groups) the list mirrors.
  const [access_groups, setGroups] = useState<AccessGroup[]>([]);
  const [version, setVersion] = useState(config.version);
  const [draft, setDraft] = useState<Draft | null>(null);
  const [isNew, setIsNew] = useState(false);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const request = useRef(0);
  async function load() {
    const id = ++request.current;
    try {
      const result = await api<{ version: number; data: AccessGroup[] }>(
        "/access-groups",
      );
      if (id !== request.current) return;
      setGroups(result.data);
      setVersion(result.version);
    } catch (e) {
      if (id !== request.current) return;
      setGroups([]);
      setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version]);
  const models = config.models.filter((m) => !m.disabled).map((m) => m.id);
  const references = (g: AccessGroup) =>
    g.managed_key_references + g.yaml_key_references + g.team_policy_references;
  async function save() {
    if (!draft) return;
    const affected = access_groups.find((g) => g.id === draft.id);
    if (
      affected &&
      references(affected) > 0 &&
      !window.confirm(
        `This change applies on the next request to ${references(affected)} referencing key(s)/policy(ies). Continue?`,
      )
    )
      return;
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/access-groups/${encodeURIComponent(draft.id)}`,
        {
          method: "PUT",
          body: JSON.stringify({
            version,
            group: {
              id: draft.id,
              name: draft.name.trim(),
              ...(draft.description.trim()
                ? { description: draft.description.trim() }
                : {}),
              models: draft.models,
              ...(draft.mcp_servers.length
                ? { mcp_servers: draft.mcp_servers }
                : {}),
              ...(toolset(draft).length ? { mcp_tools: toolset(draft) } : {}),
              disabled: draft.disabled,
            },
          }),
        },
        csrf,
      );
      setDraft(null);
      setMessage(`Group ${draft.id} saved`);
      onChanged(await getConfig());
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function remove(g: AccessGroup) {
    if (
      !window.confirm(
        g.declared
          ? `Revert ${g.name} to its YAML declaration?`
          : `Remove ${g.name}? Keys and policies must stop referencing it first.`,
      )
    )
      return;
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/access-groups/${encodeURIComponent(g.id)}`,
        { method: "DELETE", body: JSON.stringify({ version }) },
        csrf,
      );
      onChanged(await getConfig());
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const validID = draft && /^[a-z][a-z0-9_-]{1,63}$/.test(draft.id);
  return (
    <>
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">GOVERNANCE / ACCESS</div>
          <h1>Access groups</h1>
          <p>
            Reusable model sets. Keys and team policies list{" "}
            <code>group:&lt;id&gt;</code> instead of repeating aliases; editing
            a group updates them all on the next request. Team policies, plan
            rights and flags still apply.
          </p>
        </div>
        <span className="count-pill">{access_groups.length} groups</span>
      </div>
      {message && <div className="identity-message">{message}</div>}
      {canManage && !draft && (
        <div className="identity-actions">
          <button
            className="identity-button primary"
            onClick={() => {
              setIsNew(true);
              setDraft({
                id: "",
                name: "",
                description: "",
                models: [],
                mcp_servers: [],
                mcp_tools: "",
                disabled: false,
              });
            }}
          >
            <Plus size={16} /> Create group
          </button>
        </div>
      )}
      {draft && (
        <div className="panel identity-form" aria-label="Access group form">
          <div className="panel-head">
            <h3>{isNew ? "New access group" : `Edit ${draft.id}`}</h3>
            <button
              className="icon-button"
              aria-label="Close group form"
              onClick={() => setDraft(null)}
            >
              <X size={16} />
            </button>
          </div>
          <div className="identity-grid">
            <label>
              ID
              <input
                value={draft.id}
                disabled={!isNew}
                maxLength={64}
                placeholder="chat-models"
                onChange={(e) => setDraft({ ...draft, id: e.target.value })}
              />
            </label>
            <label>
              Name
              <input
                value={draft.name}
                maxLength={128}
                onChange={(e) => setDraft({ ...draft, name: e.target.value })}
              />
            </label>
            <label className="identity-wide">
              Description
              <input
                value={draft.description}
                maxLength={512}
                onChange={(e) =>
                  setDraft({ ...draft, description: e.target.value })
                }
              />
            </label>
            <label className="identity-check-inline">
              <input
                type="checkbox"
                checked={draft.disabled}
                onChange={(e) =>
                  setDraft({ ...draft, disabled: e.target.checked })
                }
              />
              Disabled (grants nothing)
            </label>
          </div>
          <div className="identity-field-title">Models</div>
          <div className="identity-checks">
            {models.map((m) => (
              <label key={m}>
                <input
                  type="checkbox"
                  checked={draft.models.includes(m)}
                  onChange={(e) =>
                    setDraft({
                      ...draft,
                      models: e.target.checked
                        ? [...draft.models, m]
                        : draft.models.filter((x) => x !== m),
                    })
                  }
                />
                {m}
              </label>
            ))}
          </div>
          {(config.mcp_servers || []).length > 0 && (
            <>
              <div className="identity-field-title">
                MCP servers (each must also require group:{draft.id || "<id>"}{" "}
                in its scopes)
              </div>
              <div className="identity-checks">
                {config.mcp_servers.map((m) => (
                  <label key={m.id}>
                    <input
                      type="checkbox"
                      checked={draft.mcp_servers.includes(m.id)}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          mcp_servers: e.target.checked
                            ? [...draft.mcp_servers, m.id]
                            : draft.mcp_servers.filter((x) => x !== m.id),
                        })
                      }
                    />
                    {m.id}
                  </label>
                ))}
              </div>
            </>
          )}
          {draft.mcp_servers.length > 0 && (
            <label className="guardrail-text">
              MCP toolset (optional server/tool, comma separated; empty = every
              granted tool)
              <input
                value={draft.mcp_tools}
                placeholder={`${draft.mcp_servers[0]}/search`}
                onChange={(e) =>
                  setDraft({ ...draft, mcp_tools: e.target.value })
                }
              />
            </label>
          )}
          <div className="identity-form-foot">
            <span>Reference as group:{draft.id || "<id>"}</span>
            <button
              className="identity-button primary"
              disabled={
                busy ||
                !validID ||
                draft.name.trim().length < 2 ||
                !(draft.models.length + draft.mcp_servers.length)
              }
              onClick={() => void save()}
            >
              <Layers size={15} /> Save group
            </button>
          </div>
        </div>
      )}
      {!access_groups.length ? (
        <Empty label="No access groups" />
      ) : (
        <div className="panel identity-list" aria-label="Access group results">
          <div className="identity-list-head">
            <span>GROUP</span>
            <span>MODELS</span>
            <span>REFERENCES</span>
            <span>STATUS</span>
            <span></span>
          </div>
          {access_groups.map((g) => (
            <div className="identity-row" key={g.id}>
              <div>
                <strong>{g.name}</strong>
                <small>
                  group:{g.id} · {g.source === "yaml" ? "YAML" : "console"}
                </small>
              </div>
              <span className="identity-scopes">
                {g.models.join(", ") || "No models"}
                {g.mcp_servers?.length ? (
                  <small>
                    MCP: {g.mcp_servers.join(", ")}
                    {g.mcp_tools?.length
                      ? ` · tools: ${g.mcp_tools.join(", ")}`
                      : ""}
                  </small>
                ) : null}
              </span>
              <span className="identity-scopes">
                {g.managed_key_references} managed key(s)
                <small>
                  {g.yaml_key_references} YAML key(s) ·{" "}
                  {g.team_policy_references} team policy(ies)
                </small>
              </span>
              <span className={g.disabled ? "status-off" : "status-on"}>
                {g.disabled ? "Disabled" : "Active"}
              </span>
              <span>
                {canManage && (
                  <button
                    className="identity-link"
                    disabled={busy}
                    onClick={() => {
                      setIsNew(false);
                      setDraft({
                        id: g.id,
                        name: g.name,
                        description: g.description || "",
                        models: [...g.models],
                        mcp_servers: [...(g.mcp_servers || [])],
                        mcp_tools: (g.mcp_tools || []).join(", "),
                        disabled: !!g.disabled,
                      });
                    }}
                  >
                    Edit
                  </button>
                )}
                {canManage && (g.source === "console" || !g.declared) && (
                  <button
                    className="identity-link"
                    disabled={busy}
                    onClick={() => void remove(g)}
                  >
                    {g.declared ? "Revert" : "Remove"}
                  </button>
                )}
              </span>
            </div>
          ))}
        </div>
      )}
    </>
  );
}
