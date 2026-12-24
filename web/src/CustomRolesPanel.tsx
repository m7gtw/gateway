import { Modal } from "./Modal";
import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { contentPermissionLabels } from "./contentAccess";
import { topicsPermissionLabels } from "./topicsModel.ts";
import { routeExperimentPermissionLabels } from "./routeExperiments.ts";
import { api, can, type Config, type ConsoleUser } from "./api";
import {
  customRoleAuthority,
  editableCustomRole,
  customRoleBases,
  customRoleError,
  readCustomRoles,
  type CustomRole,
  type CustomRoleCatalog,
} from "./customRoles";
import "./customRoles.css";
// What a permission lets a role do, where the bare ID says too little.
const permissionLabels: Record<string, string> = {
  ...contentPermissionLabels,
  ...topicsPermissionLabels,
  ...routeExperimentPermissionLabels,
};
const denied = new WeakSet<Config>();
export function CustomRolesPanel({
  config,
  csrf,
  users,
  onChanged,
}: {
  config: Config;
  csrf: string;
  users: ConsoleUser[];
  onChanged: () => void;
}) {
  const [catalog, setCatalog] = useState<CustomRoleCatalog | null>(null),
    [draft, setDraft] = useState<CustomRole | null>(null),
    [message, setMessage] = useState(""),
    [busy, setBusy] = useState(false),
    [selectedUser, setSelectedUser] = useState(""),
    [selectedRole, setSelectedRole] = useState("");
  const loadedAuthority = useRef("");
  const signature = customRoleAuthority(config, csrf),
    turn = useRef(0),
    current = useRef(signature),
    controller = useRef<AbortController | null>(null);
  if (current.current !== signature) {
    current.current = signature;
    turn.current++;
    controller.current?.abort();
  }
  // The catalog route requires roles:manage, which a custom ceiling can remove
  // from an administrator; without it the panel neither mounts nor requests.
  const accessible =
    config.admin_role === "admin" &&
    !!config.features.console_users &&
    can(config, "roles:manage");
  const canWrite =
    accessible &&
    !!config.features.custom_roles_management &&
    loadedAuthority.current === signature &&
    !!catalog?.access.write &&
    !denied.has(config);
  useEffect(() => {
    setDraft(null);
    setCatalog(null);
    setSelectedUser("");
    setSelectedRole("");
    setBusy(false);
    if (accessible) void load();
    return () => {
      turn.current++;
      controller.current?.abort();
    };
  }, [signature]);
  function error(e: unknown) {
    const x = e as Error & { status?: number };
    if ([401, 403, 404].includes(x.status || 0)) {
      denied.add(config);
      setDraft(null);
      setSelectedUser("");
      setSelectedRole("");
      setCatalog(null);
    }
    setMessage(x.message || "Custom role operation unavailable.");
  }
  async function load() {
    const generation = ++turn.current;
    controller.current?.abort();
    const c = new AbortController();
    controller.current = c;
    setBusy(true);
    setDraft(null);
    setMessage("");
    try {
      const raw = await api<unknown>("/custom-roles", { signal: c.signal });
      if (generation !== turn.current || signature !== current.current) return;
      const v = readCustomRoles(raw);
      if (!v)
        throw Error("Custom role catalog is unavailable or incompatible.");
      loadedAuthority.current = signature;
      setCatalog(v);
    } catch (e) {
      if (generation === turn.current && !c.signal.aborted) error(e);
    } finally {
      if (generation === turn.current) setBusy(false);
    }
  }
  function cancel() {
    turn.current++;
    controller.current?.abort();
    setDraft(null);
    setBusy(false);
    setMessage("");
  }
  async function write(
    path: string,
    method: string,
    extra: Record<string, unknown> = {},
  ) {
    if (!catalog || !canWrite || busy) return;
    const reviewed = catalog;
    const generation = ++turn.current;
    const c = new AbortController();
    controller.current?.abort();
    controller.current = c;
    setBusy(true);
    setMessage("");
    try {
      await api(
        path,
        {
          method,
          signal: c.signal,
          body: JSON.stringify({
            version: reviewed.version,
            expected_base_fingerprint: reviewed.base_fingerprint,
            ...extra,
          }),
        },
        csrf,
      );
      if (generation !== turn.current || signature !== current.current) return;
      setDraft(null);
      setSelectedUser("");
      setSelectedRole("");
      onChanged();
      await load();
    } catch (e) {
      if (generation === turn.current && !c.signal.aborted) error(e);
    } finally {
      if (generation === turn.current) setBusy(false);
    }
  }
  if (!accessible) return null;
  const user = users.find((u) => u.id === selectedUser),
    binding = catalog?.bindings.find((b) => b.user_id === selectedUser),
    userVersion = binding?.user_version ?? user?.version;
  const validation = draft && catalog ? customRoleError(draft, catalog) : "";
  return (
    <section
      className="panel custom-roles-panel"
      aria-label="Custom role ceilings"
    >
      <div className="panel-head">
        <div>
          <h3 aria-label="Custom role ceilings">
            Custom role ceilings
            <Help>
              A custom role only narrows the user's built-in role. Membership,
              resource, plan and feature checks still apply.
            </Help>
          </h3>
        </div>
        <button
          className="identity-button"
          disabled={busy}
          onClick={() => void load()}
        >
          Reload custom roles
        </button>
      </div>
      {denied.has(config) && (
        <p role="alert">
          Access changed. Recheck permissions and reload the console to restore
          editing.
        </p>
      )}
      {!draft && message && (
        <p className="error-banner" role="alert">
          {message}
        </p>
      )}
      {catalog && (
        <>
          <p>
            {catalog.enabled
              ? "Runtime restrictions enabled."
              : "Runtime disabled: users assigned a custom role are denied access."}{" "}
            {catalog.management_enabled
              ? "Management enabled."
              : "Management disabled; this catalog is read only."}{" "}
            Reviewed configuration version {catalog.version}.
          </p>
          {catalog.base_mismatch && (
            <div role="alert">
              <p>
                The declared YAML base changed. Review its roles and bindings
                before adoption; an existing binding never silently becomes
                unrestricted.
              </p>
              <button
                className="identity-button"
                disabled={!canWrite || busy}
                onClick={() => {
                  if (
                    window.confirm(
                      "Adopt the current declared YAML roles and bindings? Review removals and assigned users before continuing.",
                    )
                  )
                    void write("/custom-roles/adopt-base", "POST");
                }}
              >
                Adopt reviewed YAML base
              </button>
            </div>
          )}
          <div className="custom-roles-list">
            {catalog.roles.map((r) => (
              <article key={r.id}>
                <div>
                  <strong>{r.name}</strong>
                  <code>{r.id}</code>
                  <span>
                    {r.base_role} ceiling · {r.source}
                    {r.disabled ? " · Disabled" : ""}
                  </span>
                  <p>
                    {r.permissions.length
                      ? r.permissions.join(", ")
                      : "No permissions"}
                  </p>
                </div>
                <div className="custom-roles-actions">
                  <button
                    className="identity-button"
                    disabled={busy}
                    onClick={() => {
                      cancel();
                      setDraft(editableCustomRole(r));
                    }}
                  >
                    Review {r.id}
                  </button>
                  {r.source === "console" && (
                    <button
                      className="identity-button"
                      disabled={!canWrite || busy}
                      onClick={() => {
                        if (
                          window.confirm(
                            `Revert the override for ${r.id}? Declared YAML is restored when present.`,
                          )
                        )
                          void write(
                            `/custom-roles/${encodeURIComponent(r.id)}`,
                            "DELETE",
                          );
                      }}
                    >
                      Revert {r.id}
                    </button>
                  )}
                </div>
              </article>
            ))}
          </div>
          {!draft && (
            <button
              className="identity-button"
              disabled={
                !canWrite ||
                busy ||
                catalog.roles.length >= catalog.limits.max_roles
              }
              onClick={() =>
                setDraft({
                  id: "",
                  name: "",
                  base_role: "viewer",
                  permissions: [],
                  disabled: false,
                })
              }
            >
              Create custom role
            </button>
          )}
          {draft && (
            <Modal title="Custom role definition" onClose={cancel} busy={busy}>
              {message && (
                <p role="alert" className="identity-message">
                  {message}
                </p>
              )}
              <form
                className="custom-role-editor"
                onSubmit={(e) => {
                  e.preventDefault();
                  if (!validation)
                    void write(
                      `/custom-roles/${encodeURIComponent(draft.id)}`,
                      "PUT",
                      { role: editableCustomRole(draft) },
                    );
                }}
              >
                <fieldset disabled={!canWrite || busy}>
                  <div className="custom-roles-fields">
                    <label>
                      Role ID
                      <input
                        value={draft.id}
                        disabled={catalog.roles.some((r) => r.id === draft.id)}
                        maxLength={catalog.limits.id_max_bytes}
                        onChange={(e) =>
                          setDraft({ ...draft, id: e.target.value })
                        }
                      />
                    </label>
                    <label>
                      Role name
                      <input
                        value={draft.name}
                        onChange={(e) =>
                          setDraft({ ...draft, name: e.target.value })
                        }
                      />
                    </label>
                    <label>
                      Built-in ceiling
                      <select
                        value={draft.base_role}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            base_role: e.target.value,
                            permissions: [],
                          })
                        }
                      >
                        {customRoleBases.map((b) => (
                          <option key={b}>{b}</option>
                        ))}
                      </select>
                    </label>
                  </div>
                  <label className="custom-role-check">
                    <input
                      type="checkbox"
                      checked={draft.disabled}
                      onChange={(e) =>
                        setDraft({ ...draft, disabled: e.target.checked })
                      }
                    />
                    Disabled
                  </label>
                  <div className="custom-role-permissions">
                    {catalog.permission_catalog
                      .filter((p) => p.base_roles.includes(draft.base_role))
                      .map((p) => (
                        <label className="custom-role-check" key={p.id}>
                          <input
                            type="checkbox"
                            checked={draft.permissions.includes(p.id)}
                            onChange={(e) =>
                              setDraft({
                                ...draft,
                                permissions: e.target.checked
                                  ? [...draft.permissions, p.id]
                                  : draft.permissions.filter((x) => x !== p.id),
                              })
                            }
                          />
                          <span>
                            {permissionLabels[p.id]
                              ? `${permissionLabels[p.id]} (${p.id})`
                              : p.id}
                            {p.requires_delegation
                              ? " — still requires team authority/delegation"
                              : ""}
                          </span>
                        </label>
                      ))}
                  </div>
                </fieldset>
                {validation && <p role="status">{validation}</p>}
                <div className="custom-roles-actions">
                  <button
                    className="identity-button primary"
                    disabled={!canWrite || busy || !!validation}
                  >
                    Save custom role
                  </button>
                  <button
                    type="button"
                    className="identity-button"
                    onClick={cancel}
                  >
                    Close role review
                  </button>
                </div>
              </form>
            </Modal>
          )}
          <form
            className="custom-role-editor"
            aria-label="Assign custom role"
            onSubmit={(e) => {
              e.preventDefault();
              if (userVersion !== undefined && selectedUser)
                void write(
                  `/users/${encodeURIComponent(selectedUser)}/custom-role`,
                  "PUT",
                  {
                    user_version: userVersion,
                    role_id: selectedRole || null,
                  },
                );
            }}
          >
            <h4 aria-label="User assignment">
              User assignment
              <Help>
                Unrestricted keeps the existing built-in role; an explicit clear
                overrides YAML. Revert restores the declared binding. The user's
                built-in role does not change.
              </Help>
            </h4>

            <div className="custom-roles-fields">
              <label>
                Named user
                <select
                  disabled={!canWrite || busy}
                  value={selectedUser}
                  onChange={(e) => {
                    setSelectedUser(e.target.value);
                    setSelectedRole(
                      catalog.bindings.find((b) => b.user_id === e.target.value)
                        ?.role_id || "",
                    );
                  }}
                >
                  <option value="">Choose a loaded user</option>
                  {users
                    .filter((u) => u.role !== "admin" && !u.disabled_at)
                    .map((u) => (
                      <option key={u.id} value={u.id}>
                        {u.name} ({u.role})
                      </option>
                    ))}
                </select>
              </label>
              <label>
                Custom role
                <select
                  disabled={!canWrite || busy || !user}
                  value={selectedRole}
                  onChange={(e) => setSelectedRole(e.target.value)}
                >
                  <option value="">Unrestricted built-in role</option>
                  {catalog.roles
                    .filter((r) => r.base_role === user?.role && !r.disabled)
                    .map((r) => (
                      <option key={r.id} value={r.id}>
                        {r.name}
                      </option>
                    ))}
                </select>
              </label>
            </div>
            {binding && (
              <p>
                Current binding: {binding.role_id || "Explicitly unrestricted"}{" "}
                · {binding.source} · user version {binding.user_version}
              </p>
            )}
            <div className="custom-roles-actions">
              <button
                className="identity-button"
                disabled={
                  !canWrite || busy || !user || userVersion === undefined
                }
              >
                Save user ceiling
              </button>
              <button
                type="button"
                className="identity-button"
                disabled={
                  !canWrite ||
                  busy ||
                  !user ||
                  !binding ||
                  binding.source !== "console"
                }
                onClick={() => {
                  if (userVersion !== undefined)
                    void write(
                      `/users/${encodeURIComponent(selectedUser)}/custom-role`,
                      "DELETE",
                      { user_version: userVersion },
                    );
                }}
              >
                Revert user binding
              </button>
            </div>
          </form>
        </>
      )}
    </section>
  );
}
