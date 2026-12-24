import { Modal } from "./Modal";
import { PageTitle } from "./PageTitle";
import { RowMenu } from "./RowMenu";
import { useTeamNames } from "./teamNames";
import { Help, More } from "./Help";
import { entityEnum } from "./entityConstraints.ts";
import { useEffect, useRef, useState } from "react";
import { Bot, Plus, ShieldOff, X } from "lucide-react";
import {
  api,
  type Config,
  type ConsoleUser,
  type KeyOwner,
  type ManagedKey,
  type Team,
  type Workload,
} from "./api";
import { Empty } from "./components";
import { ListToolbar } from "./ListToolbar";
import "./workloads.css";
import { TeamInventoryPicker, inventoryAccessKey } from "./identityInventory";

type WorkloadPage = {
  items: Workload[];
  total: number;
  limit: number;
  offset: number;
};
type WorkloadDetail = {
  workload: Workload;
  managed_keys: ManagedKey[];
  declared_keys: ManagedKey[];
  keys_note: string;
};

const pageSize = 50;

export function ownerLabel(owner?: KeyOwner | null) {
  if (!owner) return "No owner";
  return `${owner.kind === "user" ? "User" : "Workload"} ${owner.id}`;
}

// Users are listed only for global administrators (users:manage). Other
// roles see raw IDs; the selector never infers ownership from names.
export function useOwnerDirectory(config: Config | null, team: string) {
  const [users, setUsers] = useState<ConsoleUser[]>([]);
  const [workloads, setWorkloads] = useState<Workload[]>([]);
  const enabled =
    !!config?.features.identity_ownership && config.admin_role === "admin";
  useEffect(() => {
    if (!enabled) return setUsers([]);
    let current = true;
    api<{ data: ConsoleUser[] }>("/users")
      .then((r) => current && setUsers(r.data.filter((u) => !u.disabled_at)))
      .catch(() => current && setUsers([]));
    return () => {
      current = false;
    };
  }, [enabled]);
  useEffect(() => {
    setWorkloads([]);
    if (!enabled || !team) return;
    let current = true;
    api<WorkloadPage>(
      `/workloads?status=active&limit=100&team=${encodeURIComponent(team)}`,
    )
      .then((r) => current && setWorkloads(r.items))
      .catch(() => current && setWorkloads([]));
    return () => {
      current = false;
    };
  }, [enabled, team]);
  // A user owner must belong to the key team unless the role is global.
  const eligibleUsers = users.filter(
    (u) =>
      ["admin", "viewer", "operator"].includes(u.role) ||
      (!!team && u.team_ids.includes(team)),
  );
  return { enabled, users: eligibleUsers, workloads };
}

export function OwnerFields({
  value,
  onChange,
  users,
  workloads,
  team,
}: {
  value: KeyOwner | null;
  onChange: (owner: KeyOwner | null) => void;
  users: ConsoleUser[];
  workloads: Workload[];
  team: string;
}) {
  const kind = value?.kind || "";
  return (
    <div className="identity-grid owner-fields">
      <div className="field-with-help">
        <label>
          Owner
          <select
            aria-label="Owner type"
            value={kind}
            onChange={(e) => {
              const next = e.target.value;
              onChange(
                entityEnum("keys[].owner.kind").values.includes(next)
                  ? { kind: next as KeyOwner["kind"], id: "" }
                  : null,
              );
            }}
          >
            <option value="">No owner</option>
            {entityEnum("keys[].owner.kind").values.map((kind) => (
              <option
                key={kind}
                value={kind}
                disabled={kind === "workload" && !team}
              >
                {kind === "user" ? "Console user" : "Team workload"}
              </option>
            ))}
          </select>
        </label>
        <Help>
          Attribution only: an owner receives usage reporting and
          accountability, never models, routes or console access.
        </Help>
      </div>
      {kind === "user" && (
        <label>
          User
          <select
            aria-label="Owner user"
            value={value?.id || ""}
            onChange={(e) => onChange({ kind: "user", id: e.target.value })}
          >
            <option value="">Select a user</option>
            {users.map((u) => (
              <option key={u.id} value={u.id}>
                {u.name} · {u.role} ({u.id})
              </option>
            ))}
          </select>
        </label>
      )}
      {kind === "workload" && (
        <label>
          Workload
          <select
            aria-label="Owner workload"
            value={value?.id || ""}
            onChange={(e) => onChange({ kind: "workload", id: e.target.value })}
          >
            <option value="">Select a workload of this team</option>
            {workloads.map((w) => (
              <option key={w.id} value={w.id}>
                {w.name} ({w.id})
              </option>
            ))}
          </select>
        </label>
      )}
    </div>
  );
}

function errorText(e: unknown) {
  return e instanceof Error ? e.message : String(e);
}

export function WorkloadsPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const canManage = config.admin_role === "admin";
  const [page, setPage] = useState<WorkloadPage>({
    items: [],
    total: 0,
    limit: pageSize,
    offset: 0,
  });
  const [loading, setLoading] = useState(true);
  const [message, setMessage] = useState("");
  const [rowMessage, setRowMessage] = useState<{ id: string; text: string }>();
  const [query, setQuery] = useState("");
  const [status, setStatus] = useState("active");
  const [teamFilter, setTeamFilter] = useState("");
  const [applied, setApplied] = useState({
    search: "",
    status: "active",
    team: "",
  });
  const [offset, setOffset] = useState(0);
  const [creating, setCreating] = useState(false);
  const [editing, setEditing] = useState<Workload | null>(null);
  const [detailSnapshot, setDetail] = useState<{
    config: Config;
    value: WorkloadDetail;
  } | null>(null);
  const detail =
    detailSnapshot?.config === config ? detailSnapshot.value : null;
  const [busy, setBusy] = useState(false);
  const [teams, setTeams] = useState<Team[]>([]);
  const [form, setForm] = useState({
    team: "",
    name: "",
    description: "",
    responsible: "",
    disabled: false,
  });
  const generation = useRef(0);
  const paginatedTeams = !!config.features.identity_inventory;
  const { users } = useOwnerDirectory(config, "");
  const detailRequest = useRef(0);
  const teamNames = useTeamNames();
  const userNames = new Map(users.map((user) => [user.id, user.name]));

  async function load(next = offset, filter = applied) {
    const id = ++generation.current;
    setLoading(true);
    const params = new URLSearchParams({
      status: filter.status,
      limit: String(pageSize),
      offset: String(next),
    });
    if (filter.search) params.set("search", filter.search);
    if (filter.team) params.set("team", filter.team);
    try {
      const result = await api<WorkloadPage>(`/workloads?${params}`);
      if (id === generation.current) setPage(result);
    } catch (e) {
      // A denied or failed read must not keep showing older rows.
      if (id === generation.current) {
        setPage({ items: [], total: 0, limit: pageSize, offset: 0 });
        detailRequest.current++;
        setDetail(null);
        setMessage(errorText(e));
      }
    } finally {
      if (id === generation.current) setLoading(false);
    }
  }
  useEffect(() => {
    void load(0);
    return () => {
      generation.current++;
      detailRequest.current++;
    };
  }, [config]);
  useEffect(() => {
    if (!canManage || paginatedTeams) return;
    api<{ data: Team[] }>("/teams")
      .then((r) => setTeams(r.data))
      .catch(() => setTeams([]));
  }, [canManage, paginatedTeams]);

  function startCreate() {
    setEditing(null);
    setForm({
      team: teams.length === 1 ? teams[0].id : "",
      name: "",
      description: "",
      responsible: "",
      disabled: false,
    });
    setCreating(true);
  }
  function startEdit(w: Workload) {
    setCreating(false);
    setEditing(w);
    setForm({
      team: w.team,
      name: w.name,
      description: w.description,
      responsible: w.responsible || "",
      disabled: w.disabled,
    });
  }
  async function save() {
    setBusy(true);
    setMessage("");
    setRowMessage(undefined);
    try {
      if (editing) {
        await api(
          `/workloads/${encodeURIComponent(editing.id)}`,
          {
            method: "PUT",
            body: JSON.stringify({
              name: form.name,
              description: form.description,
              responsible: form.responsible,
              disabled: form.disabled,
              version: editing.version,
            }),
          },
          csrf,
        );
        setRowMessage({
          id: editing.id,
          text: `Workload ${editing.name} updated`,
        });
      } else {
        const created = await api<Workload>(
          "/workloads",
          {
            method: "POST",
            body: JSON.stringify({
              team: form.team,
              name: form.name,
              description: form.description,
              responsible: form.responsible,
              disabled: form.disabled,
            }),
          },
          csrf,
        );
        setMessage(`Workload ${created.id} created`);
      }
      setCreating(false);
      setEditing(null);
      await load(offset);
    } catch (e) {
      setMessage(errorText(e));
    } finally {
      setBusy(false);
    }
  }
  async function openDetail(w: Workload) {
    const request = ++detailRequest.current;
    setMessage("");
    try {
      const next = await api<WorkloadDetail>(
        `/workloads/${encodeURIComponent(w.id)}`,
      );
      if (request === detailRequest.current) {
        setDetail({ config, value: next });
      }
    } catch (e) {
      if (request === detailRequest.current) {
        setDetail(null);
        setMessage(errorText(e));
      }
    }
  }
  async function revokeKeys(w: Workload) {
    if (
      !window.confirm(
        `Revoke every active managed key owned by ${w.name}? Requests using them will be rejected immediately. YAML keys are not changed.`,
      )
    )
      return;
    const request = detailRequest.current;
    setBusy(true);
    setMessage("");
    setRowMessage(undefined);
    try {
      const result = await api<{
        revoked_key_ids: string[];
        declared_key_ids: string[];
      }>(
        `/workloads/${encodeURIComponent(w.id)}/revoke-keys`,
        { method: "POST" },
        csrf,
      );
      setRowMessage({
        id: w.id,
        text:
          `${result.revoked_key_ids.length} managed key(s) revoked` +
          (result.declared_key_ids.length
            ? `. ${result.declared_key_ids.length} YAML key(s) remain active until removed from configuration.`
            : ""),
      });
      await load(offset);
      if (request === detailRequest.current && detail?.workload.id === w.id)
        await openDetail(w);
    } catch (e) {
      setRowMessage({ id: w.id, text: errorText(e) });
    } finally {
      setBusy(false);
    }
  }
  async function remove(w: Workload) {
    if (!window.confirm(`Delete workload ${w.name}? Usage history is kept.`))
      return;
    setBusy(true);
    setMessage("");
    setRowMessage(undefined);
    try {
      await api(
        `/workloads/${encodeURIComponent(w.id)}`,
        { method: "DELETE" },
        csrf,
      );
      if (detail?.workload.id === w.id) setDetail(null);
      setMessage(`Workload ${w.id} deleted`);
      await load(offset);
    } catch (e) {
      setRowMessage({ id: w.id, text: errorText(e) });
    } finally {
      setBusy(false);
    }
  }
  const formValid =
    form.name.trim().length >= 2 &&
    form.name.trim().length <= 128 &&
    form.description.length <= 512 &&
    (!!editing || !!form.team);

  return (
    <div className="workloads-page">
      <div className="page-heading">
        <PageTitle title="Workloads">
          Workloads are non-human owners of API keys, such as agents, jobs or
          services. Disabled workloads accept no new keys. Use Revoke keys to
          stop active managed keys.
        </PageTitle>
        {canManage && (
          <button className="identity-button primary" onClick={startCreate}>
            <Plus size={16} /> Create workload
          </button>
        )}
      </div>
      {rowMessage && !page.items.some((item) => item.id === rowMessage.id) && (
        <div className="identity-message" role="status">
          {rowMessage.text}
        </div>
      )}
      {message && (
        <div className="identity-message" role="status">
          {message}
        </div>
      )}
      {(creating || editing) && canManage && (
        <Modal
          title={editing ? `Edit ${editing.name}` : "New workload"}
          onClose={() => {
            setCreating(false);
            setEditing(null);
          }}
          busy={busy}
        >
          {message && (
            <p role="alert" className="identity-message">
              {message}
            </p>
          )}
          <div className="identity-form">
            <div className="identity-grid">
              {!editing &&
                (paginatedTeams ? (
                  <div className="team-membership">
                    <h4>Team (cannot change later)</h4>
                    <TeamInventoryPicker
                      accessKey={inventoryAccessKey(config)}
                      selected={form.team ? [form.team] : []}
                      onChange={(ids) =>
                        setForm({ ...form, team: ids[0] || "" })
                      }
                    />
                  </div>
                ) : (
                  <label className="identity-wide">
                    Team (cannot change later)
                    <select
                      value={form.team}
                      onChange={(e) =>
                        setForm({ ...form, team: e.target.value })
                      }
                    >
                      <option value="">Select a team</option>
                      {teams.map((t) => (
                        <option key={t.id} value={t.id} title={t.id}>
                          {t.name}
                        </option>
                      ))}
                    </select>
                  </label>
                ))}
              <label>
                Name
                <input
                  value={form.name}
                  maxLength={128}
                  autoFocus
                  onChange={(e) => setForm({ ...form, name: e.target.value })}
                  placeholder="Invoice agent"
                />
              </label>
            </div>
            <More summary="Responsible user, description and status">
              <div className="identity-grid">
                <label>
                  Responsible user
                  <select
                    value={form.responsible}
                    onChange={(e) =>
                      setForm({ ...form, responsible: e.target.value })
                    }
                  >
                    <option value="">None</option>
                    {users.map((u) => (
                      <option key={u.id} value={u.id}>
                        {u.name} · {u.role}
                      </option>
                    ))}
                    {form.responsible &&
                      !users.some((u) => u.id === form.responsible) && (
                        <option value={form.responsible}>
                          {form.responsible}
                        </option>
                      )}
                  </select>
                </label>
                <label className="identity-wide">
                  Description
                  <input
                    value={form.description}
                    maxLength={512}
                    onChange={(e) =>
                      setForm({ ...form, description: e.target.value })
                    }
                    placeholder="What runs with this identity"
                  />
                </label>
                <label className="identity-check-inline">
                  <input
                    type="checkbox"
                    checked={form.disabled}
                    onChange={(e) =>
                      setForm({ ...form, disabled: e.target.checked })
                    }
                  />
                  Disabled (no new keys can be bound)
                </label>
              </div>
            </More>
            <div className="identity-form-foot">
              {editing && (
                <span title={editing.team}>
                  {teamNames[editing.team] || editing.team} · version{" "}
                  {editing.version}
                </span>
              )}
              <button
                className="identity-button primary"
                disabled={busy || !formValid}
                onClick={() => void save()}
              >
                <Bot size={15} />{" "}
                {editing ? "Save workload" : "Create workload"}
              </button>
            </div>
          </div>
        </Modal>
      )}
      <ListToolbar
        label="Workloads"
        query={query}
        onQuery={setQuery}
        count={page.items.length}
        total={page.total}
        maxLength={128}
        onApply={() => {
          const next = {
            search: query.trim(),
            status,
            team: teamFilter.trim(),
          };
          setApplied(next);
          setOffset(0);
          void load(0, next);
        }}
        onReset={() => {
          const next = { search: "", status: "active", team: "" };
          setQuery("");
          setStatus("active");
          setTeamFilter("");
          setApplied(next);
          setOffset(0);
          void load(0, next);
        }}
      >
        <select
          aria-label="Workload status"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
        >
          <option value="active">Active</option>
          <option value="disabled">Disabled</option>
          <option value="all">All</option>
        </select>
        <input
          aria-label="Workload team ID"
          placeholder="Exact team ID"
          maxLength={64}
          value={teamFilter}
          onChange={(e) => setTeamFilter(e.target.value)}
        />
      </ListToolbar>
      {!page.items.length ? (
        !loading ? (
          <p className="workloads-empty" data-records>
            No workloads match these filters.
          </p>
        ) : null
      ) : (
        <div
          className="panel identity-list"
          aria-label="Workload results"
          data-records
        >
          <div className="identity-list-head">
            <span>WORKLOAD</span>
            <span>TEAM</span>
            <span>RESPONSIBLE / KEYS</span>
            <span>STATUS</span>
            <span></span>
          </div>
          {page.items.map((w) => (
            <div className="identity-row" key={w.id}>
              <div>
                <button
                  className="identity-link"
                  aria-label={`View workload ${w.name}`}
                  title={w.id}
                  onClick={() => void openDetail(w)}
                >
                  {w.name}
                </button>
                <small>
                  {w.id} · {w.source === "yaml" ? "YAML" : "console"}
                  {w.description ? ` · ${w.description}` : ""}
                </small>
              </div>
              <span title={w.team}>{teamNames[w.team] || w.team}</span>
              <span
                className="identity-scopes"
                title={w.responsible || undefined}
              >
                {w.responsible
                  ? `${userNames.get(w.responsible) || w.responsible}${w.responsible_state === "disabled" ? " (disabled)" : ""}`
                  : "No responsible user"}
                <small>{w.active_keys} active managed key(s)</small>
              </span>
              <span
                className={w.status === "active" ? "status-on" : "status-off"}
              >
                {w.status === "active" ? "Active" : "Disabled"}
              </span>
              <RowMenu label={`Manage ${w.name}`}>
                {canManage && w.source === "console" && (
                  <button
                    className="identity-link"
                    disabled={busy}
                    onClick={() => startEdit(w)}
                  >
                    Edit
                  </button>
                )}
                {canManage && w.active_keys > 0 && (
                  <button
                    className="identity-link danger"
                    disabled={busy}
                    onClick={() => void revokeKeys(w)}
                  >
                    <ShieldOff size={12} /> Revoke keys
                  </button>
                )}
                {canManage && w.source === "console" && w.active_keys === 0 && (
                  <button
                    className="identity-link danger"
                    disabled={busy}
                    onClick={() => void remove(w)}
                  >
                    Delete
                  </button>
                )}
              </RowMenu>
              {rowMessage?.id === w.id && (
                <div
                  className="identity-message workload-row-message"
                  role="status"
                >
                  {rowMessage.text}
                </div>
              )}
            </div>
          ))}
        </div>
      )}
      {page.total > pageSize && (
        <div className="identity-actions" aria-label="Workload pagination">
          <button
            className="identity-button"
            disabled={offset === 0 || loading}
            onClick={() => {
              const next = Math.max(0, offset - pageSize);
              setOffset(next);
              void load(next);
            }}
          >
            Previous
          </button>
          <span>
            {offset + 1}–{Math.min(offset + pageSize, page.total)} of{" "}
            {page.total}
          </span>
          <button
            className="identity-button"
            disabled={offset + pageSize >= page.total || loading}
            onClick={() => {
              const next = offset + pageSize;
              setOffset(next);
              void load(next);
            }}
          >
            Next
          </button>
        </div>
      )}
      {detail && (
        <section
          className="panel identity-form"
          aria-label="Workload detail"
          key={detail.workload.id}
        >
          <div className="panel-head">
            <h3>{detail.workload.name}</h3>
            <button
              className="icon-button"
              aria-label="Close workload detail"
              onClick={() => {
                detailRequest.current++;
                setDetail(null);
              }}
            >
              <X size={16} />
            </button>
          </div>
          <p>
            {detail.workload.id} · team{" "}
            <span title={detail.workload.team}>
              {teamNames[detail.workload.team] || detail.workload.team}
            </span>{" "}
            · {detail.workload.source === "yaml" ? "YAML" : "console"} ·{" "}
            {detail.workload.status}
            {detail.workload.responsible ? (
              <>
                {" "}
                · responsible{" "}
                <span title={detail.workload.responsible}>
                  {userNames.get(detail.workload.responsible) ||
                    detail.workload.responsible}
                </span>{" "}
                ({detail.workload.responsible_state})
              </>
            ) : (
              ""
            )}
          </p>
          <p className="muted">{detail.keys_note}</p>
          {!detail.managed_keys.length && !detail.declared_keys.length ? (
            <Empty label="This workload owns no keys" compact />
          ) : (
            <div className="identity-list">
              {[...detail.managed_keys, ...detail.declared_keys].map((k) => (
                <div className="identity-row" key={`${k.source}:${k.id}`}>
                  <div>
                    <strong>{k.alias || k.id}</strong>
                    <small>
                      {k.id} · {k.kind.replaceAll("_", " ")}
                    </small>
                  </div>
                  <span title={k.team}>{teamNames[k.team] || k.team}</span>
                  <span className="identity-scopes">{k.scopes.join(", ")}</span>
                  <span className={k.revoked_at ? "status-off" : "status-on"}>
                    {k.revoked_at ? "Revoked" : "Active"}
                  </span>
                  <span>{k.source === "yaml" ? "YAML" : "Managed"}</span>
                </div>
              ))}
            </div>
          )}
        </section>
      )}
    </div>
  );
}
