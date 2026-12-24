import { Modal } from "./Modal";
import { useAccessColumns } from "./AccessListTools";
import { RowMenu } from "./RowMenu";
import { PageTitle } from "./PageTitle";
import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { MCPCatalog, catalogServerID } from "./MCPCatalog";
import { MCPDiscoveryHistory } from "./MCPDiscoveryHistory";
import {
  MCPArgumentConditions,
  type ArgumentCondition,
} from "./MCPArgumentConditions";
import { FlaskConical, Plus, ShieldCheck, Upload, X } from "lucide-react";
import { api, can, time, type Config, type Team } from "./api";
import "./mcpServers.css";
import "./mcpConnections.css";
import "./mcpExecution.css";

type SnapshotTool = {
  name: string;
  description?: string;
  schema_sha256: string;
  // Outside the validated JSON Schema profile: shown, never approvable.
  unsupported?: boolean;
  // What the listing scan matched in the name and whole description
  // (mcp_tool_scan): detector names, never the text.
  findings?: string[];
};

// What each finding of the listing scan means to a reviewer.
const findingLabels: Record<string, string> = {
  prompt_injection: "injection phrasing",
  hidden_instruction: "an instruction hidden from the user",
  tool_redirection: "tells the model which tools to call",
  hidden_characters: "invisible characters",
  sensitive_path: "names a credential file",
  secret_key: "contains a secret key",
  private_key: "contains a private key",
};
type Managed = {
  id: string;
  name: string;
  endpoint_url: string;
  auth: "none" | "per_user_oauth" | "team_credential";
  // openapi: a reviewed source generated from an OpenAPI document.
  kind?: "mcp" | "openapi";
  status: "draft" | "pending_review" | "active" | "rejected" | "disabled";
  drift_pending: boolean;
  source: "console" | "import" | "openapi";
  submitted_by: string;
  reviewed_by?: string;
  reviewed_at?: string;
  review_notes?: string;
  approved_snapshot?: number;
  version: number;
  approvals: {
    name: string;
    schema_sha256: string;
    allowed_team_ids: string[];
    arguments?: ArgumentCondition[];
  }[];
  latest_snapshot?: { id: number; captured_at: string; tools: SnapshotTool[] };
};
// The generated HTTP mapping a reviewer approves, per tool.
type Mapping = {
  tool: string;
  method: string;
  path: string;
  read_only: boolean;
  credential: boolean;
  unsupported?: string[];
  notes?: string[];
};
type Review = {
  server: Managed;
  grants: Record<string, string[]>;
  // Argument conditions per tool, sent with its grant.
  conditions: Record<string, ArgumentCondition[]>;
  notes: string;
  mapping?: Record<string, Mapping>;
  base_url?: string;
  acknowledge: boolean;
};
type OpenAPIDraft = {
  id: string;
  name: string;
  base_url: string;
  auth: "none" | "team_credential";
  security_scheme: string;
  spec: string;
};

const statusLabel: Record<Managed["status"], string> = {
  draft: "Draft",
  pending_review: "Pending review",
  active: "Active",
  rejected: "Rejected",
  disabled: "Disabled",
};

// MCP servers added at runtime. Nothing runs before an
// administrator approves tools of a tested snapshot for explicit teams; a
// tool whose schema changes later is quarantined until reviewed again.
export function MCPServersPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const canManage = can(config, "mcp_connect:manage");
  // Diffs, lineage and grant revisions; a re-approval names its
  // reviewed base snapshot.
  const history = Boolean(config.features.mcp_discovery_history);
  const argumentConditions = Boolean(config.features.mcp_argument_conditions);
  const columns = useAccessColumns(config.admin_user_id || "", "mcp-servers", [
    "Approved tools",
    "Review",
  ]);
  const [items, setItems] = useState<Managed[]>([]);
  const [teams, setTeams] = useState<Team[]>([]);
  const [message, setMessageState] = useState({ text: "", ok: true });
  const setMessage = (text: string, ok = false) =>
    setMessageState({ text, ok });
  const [busy, setBusy] = useState(false);
  const [draft, setDraft] = useState<{
    id: string;
    name: string;
    endpoint_url: string;
    auth: Managed["auth"];
  } | null>(null);
  const [importing, setImporting] = useState<string | null>(null);
  const [discover, setDiscover] = useState(false);
  // Headers the registry lists for the chosen server, shown on the form.
  const [needs, setNeeds] = useState("");
  const [review, setReview] = useState<Review | null>(null);
  const [openapi, setOpenAPI] = useState<OpenAPIDraft | null>(null);
  const request = useRef(0);
  async function load() {
    const id = ++request.current;
    try {
      const [m, t] = await Promise.all([
        api<{ data: Managed[] }>("/mcp/managed-servers"),
        api<{ data: Team[] }>("/teams"),
      ]);
      if (id !== request.current) return;
      setItems(m.data);
      setTeams(t.data);
    } catch (e) {
      if (id === request.current) setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version]);
  async function run<T>(action: () => Promise<T>, done: (r: T) => string) {
    setBusy(true);
    setMessage("");
    try {
      const result = await action();
      setMessage(done(result), true);
      await load();
      return result;
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const post = (path: string, body?: unknown, method = "POST") =>
    api(
      path,
      { method, ...(body === undefined ? {} : { body: JSON.stringify(body) }) },
      csrf,
    );
  function openReview(m: Managed) {
    const grants: Record<string, string[]> = {};
    const conditions: Record<string, ArgumentCondition[]> = {};
    for (const a of m.approvals) {
      grants[a.name] = [...a.allowed_team_ids];
      if (a.arguments?.length) conditions[a.name] = a.arguments;
    }
    setReview({ server: m, grants, conditions, notes: "", acknowledge: false });
    if (m.kind === "openapi" && m.latest_snapshot)
      void api<{ base_url: string; operations: Mapping[] }>(
        `/mcp/openapi-sources/${encodeURIComponent(m.id)}/snapshots/${m.latest_snapshot.id}`,
      )
        .then((spec) =>
          setReview((current) =>
            current?.server.id === m.id
              ? {
                  ...current,
                  base_url: spec.base_url,
                  mapping: Object.fromEntries(
                    spec.operations.map((op) => [op.tool, op]),
                  ),
                }
              : current,
          ),
        )
        .catch((e) => setMessage((e as Error).message));
  }
  // A generated tool that is not GET or HEAD can change data upstream; its
  // approval needs the explicit acknowledgement the gateway also requires.
  const sideEffects =
    review?.server.kind === "openapi" &&
    Object.entries(review.grants).some(
      ([name, teamIDs]) =>
        teamIDs.length > 0 && review.mapping?.[name]?.read_only === false,
    );
  async function approve() {
    if (!review?.server.latest_snapshot) return;
    // Send the hash on screen: the gateway refuses it if the snapshot moved
    // on, and grants left over from an older snapshot are dropped here.
    const shown = new Map(
      review.server.latest_snapshot.tools.map((t) => [t.name, t]),
    );
    const tools = Object.entries(review.grants)
      .filter(
        ([name, teamIDs]) =>
          teamIDs.length > 0 &&
          shown.has(name) &&
          !shown.get(name)!.unsupported,
      )
      .map(([name, allowed_team_ids]) => ({
        name,
        schema_sha256: shown.get(name)!.schema_sha256,
        allowed_team_ids,
        ...(review.conditions[name]?.length
          ? { arguments: review.conditions[name] }
          : {}),
      }));
    await run(
      () =>
        post(
          `/mcp/managed-servers/${encodeURIComponent(review.server.id)}/approve`,
          {
            snapshot_id: review.server.latest_snapshot!.id,
            version: review.server.version,
            notes: review.notes,
            tools,
            ...(review.server.kind === "openapi"
              ? { acknowledge_side_effects: review.acknowledge }
              : {}),
            ...(history && review.server.approved_snapshot
              ? { base_snapshot_id: review.server.approved_snapshot }
              : {}),
          },
        ),
      () => `${review.server.name} approved with ${tools.length} tool(s)`,
    );
    setReview(null);
  }
  const teamName = (id: string) => teams.find((t) => t.id === id)?.name || id;
  return (
    <div className="mcp-servers-page mcp-managed-page">
      <div className="page-heading">
        <div>
          <PageTitle title="MCP servers">
            Add or import remote MCP servers. Test records a snapshot of their
            tools; nothing runs until you approve tools of that snapshot for
            explicit teams. A tool whose schema changes afterwards is
            quarantined until reviewed again.
          </PageTitle>
        </div>
        {canManage && (
          <button
            className="identity-button primary"
            onClick={() => {
              setNeeds("");
              setDraft({
                id: "",
                name: "",
                endpoint_url: "https://",
                auth: "none",
              });
            }}
          >
            <Plus size={16} /> Add server
          </button>
        )}
      </div>
      {message.text && (
        <div
          className={message.ok ? "success-banner" : "identity-message"}
          role="status"
        >
          {message.text}
        </div>
      )}
      {draft && (
        <Modal
          title="New MCP server"
          onClose={() => setDraft(null)}
          busy={busy}
          help={<Help>Saved as a draft; it does not run yet.</Help>}
        >
          {!message.ok && message.text && (
            <p role="alert" className="identity-message">
              {message.text}
            </p>
          )}
          <div className="identity-form">
            <div className="panel-head">
              <div className="panel-head-actions">
                <button
                  className="identity-button primary"
                  disabled={busy || !draft.id || !draft.name.trim()}
                  onClick={async () => {
                    const ok = await run(
                      () =>
                        post("/mcp/managed-servers", {
                          ...draft,
                          name: draft.name.trim(),
                        }),
                      () => `${draft.id} saved as draft`,
                    );
                    if (ok !== undefined) setDraft(null);
                  }}
                >
                  Save draft
                </button>
              </div>
            </div>
            <div className="identity-grid">
              <label>
                ID
                <input
                  value={draft.id}
                  maxLength={64}
                  placeholder="docs"
                  onChange={(e) => setDraft({ ...draft, id: e.target.value })}
                />
              </label>
              <label>
                Name
                <input
                  value={draft.name}
                  maxLength={80}
                  onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                />
              </label>
              <label className="identity-wide">
                Endpoint URL
                <input
                  value={draft.endpoint_url}
                  maxLength={2048}
                  onChange={(e) =>
                    setDraft({ ...draft, endpoint_url: e.target.value })
                  }
                />
              </label>
              <label>
                Authentication
                <select
                  value={draft.auth}
                  onChange={(e) =>
                    setDraft({
                      ...draft,
                      auth: e.target.value as Managed["auth"],
                    })
                  }
                >
                  <option value="none">None</option>
                  {config.features.mcp_user_oauth && (
                    <option value="per_user_oauth">
                      Each user's own OAuth account
                    </option>
                  )}
                </select>
              </label>
            </div>
            {needs && <p role="note">{needs}</p>}
          </div>
        </Modal>
      )}
      {openapi && (
        <Modal
          title="Import OpenAPI document"
          onClose={() => setOpenAPI(null)}
          busy={busy}
          help={
            config.mcp_execution && (
              <Help>
                <span aria-label="OpenAPI source limits">
                  Boot limits (mcp_execution.openapi, restart required to
                  change): a document up to{" "}
                  {config.mcp_execution.openapi.max_spec_bytes} bytes and{" "}
                  {config.mcp_execution.openapi.max_operations} operations; a
                  call answer up to{" "}
                  {config.mcp_execution.openapi.max_response_bytes} bytes within{" "}
                  {config.mcp_execution.openapi.request_timeout_seconds} s.
                </span>
              </Help>
            )
          }
        >
          {!message.ok && message.text && (
            <p role="alert" className="identity-message">
              {message.text}
            </p>
          )}
          <div className="identity-form">
            <div className="panel-head">
              <div className="panel-head-actions">
                <button
                  className="identity-button primary"
                  disabled={
                    busy ||
                    !openapi.id ||
                    !openapi.name.trim() ||
                    !openapi.spec.trim()
                  }
                  onClick={async () => {
                    const r = await run(
                      () =>
                        post("/mcp/openapi-sources", {
                          ...openapi,
                          name: openapi.name.trim(),
                        }) as Promise<{
                          operations: { unsupported?: string[] }[];
                          diagnostics: string[];
                        }>,
                      (x) =>
                        `${openapi.id}: ${x.operations.filter((o) => !o.unsupported?.length).length} of ${x.operations.length} operation(s) generated as draft tools` +
                        (x.diagnostics.length
                          ? `; ${x.diagnostics.join("; ")}`
                          : ""),
                    );
                    if (r !== undefined) setOpenAPI(null);
                  }}
                >
                  <Upload size={15} /> Generate draft tools
                </button>
              </div>
            </div>

            <div className="identity-grid">
              <label>
                Source ID
                <input
                  value={openapi.id}
                  maxLength={64}
                  placeholder="billing-api"
                  onChange={(e) =>
                    setOpenAPI({ ...openapi, id: e.target.value })
                  }
                />
              </label>
              <label>
                Source name
                <input
                  value={openapi.name}
                  maxLength={80}
                  onChange={(e) =>
                    setOpenAPI({ ...openapi, name: e.target.value })
                  }
                />
              </label>
              <label className="identity-wide">
                API base URL
                <input
                  value={openapi.base_url}
                  maxLength={2048}
                  onChange={(e) =>
                    setOpenAPI({ ...openapi, base_url: e.target.value })
                  }
                />
              </label>
              <label>
                Credential
                <select
                  value={openapi.auth}
                  onChange={(e) =>
                    setOpenAPI({
                      ...openapi,
                      auth: e.target.value as OpenAPIDraft["auth"],
                      security_scheme:
                        e.target.value === "none"
                          ? ""
                          : openapi.security_scheme,
                    })
                  }
                >
                  <option value="none">None</option>
                  {config.features.mcp_team_credentials && (
                    <option value="team_credential">Per-team credential</option>
                  )}
                </select>
              </label>
              {openapi.auth === "team_credential" && (
                <label>
                  Security scheme
                  <input
                    value={openapi.security_scheme}
                    maxLength={128}
                    placeholder="bearerAuth"
                    onChange={(e) =>
                      setOpenAPI({
                        ...openapi,
                        security_scheme: e.target.value,
                      })
                    }
                  />
                </label>
              )}
            </div>
            <label className="guardrail-text">
              OpenAPI 3.0 or 3.1 document (JSON or YAML; never fetched by URL)
              <textarea
                rows={10}
                value={openapi.spec}
                spellCheck={false}
                onChange={(e) =>
                  setOpenAPI({ ...openapi, spec: e.target.value })
                }
              />
            </label>
            <p>
              Approve the draft tools and acknowledge side effects for non-GET
              methods.
            </p>
          </div>
        </Modal>
      )}
      {importing !== null && (
        <Modal
          title="Import mcp.json"
          onClose={() => setImporting(null)}
          busy={busy}
          help={<Help>Nothing becomes executable on import.</Help>}
        >
          {!message.ok && message.text && (
            <p role="alert" className="identity-message">
              {message.text}
            </p>
          )}
          <div className="identity-form">
            <div className="panel-head">
              <div className="panel-head-actions">
                <button
                  className="identity-button primary"
                  disabled={busy || !importing.trim()}
                  onClick={async () => {
                    let parsed: unknown;
                    try {
                      parsed = JSON.parse(importing);
                    } catch {
                      setMessage("The configuration is not valid JSON");
                      return;
                    }
                    const r = await run(
                      () =>
                        post("/mcp/managed-servers/import", parsed) as Promise<{
                          imported: unknown[];
                          skipped: { name: string; reason: string }[];
                          errors: { name: string; reason: string }[];
                        }>,
                      (x) =>
                        `Imported ${x.imported.length} as draft(s)` +
                        (x.skipped.length
                          ? `; skipped ${x.skipped.map((s) => s.name).join(", ")} (local command)`
                          : "") +
                        (x.errors.length
                          ? `; errors: ${x.errors.map((e) => `${e.name}: ${e.reason}`).join("; ")}`
                          : ""),
                    );
                    if (r !== undefined) setImporting(null);
                  }}
                >
                  <Upload size={15} /> Import as drafts
                </button>
              </div>
            </div>
            <label className="guardrail-text">
              Claude Desktop or Cursor configuration (remote servers become
              drafts; local commands are refused)
              <textarea
                rows={8}
                value={importing}
                onChange={(e) => setImporting(e.target.value)}
                placeholder='{"mcpServers": {"docs": {"url": "https://docs.example.com/mcp"}}}'
              />
            </label>
          </div>
        </Modal>
      )}
      {review && (
        <Modal
          title={`Review ${review.server.name}`}
          onClose={() => setReview(null)}
          busy={busy}
          wide
        >
          {!message.ok && message.text && <p role="alert">{message.text}</p>}
          <div className="panel identity-form" aria-label="Tool review">
            <div className="panel-head">
              <h3>Review {review.server.name}</h3>
              <button
                className="icon-button"
                aria-label="Close review"
                onClick={() => setReview(null)}
              >
                <X size={16} />
              </button>
            </div>
            {!review.server.latest_snapshot ? (
              <p className="mcp-review-hint">
                Test the server first to record its tools.
              </p>
            ) : (
              <>
                <p className="mcp-review-hint">
                  Snapshot #{review.server.latest_snapshot.id} from{" "}
                  {time(review.server.latest_snapshot.captured_at)}. Only
                  checked teams can call a tool; unchecked tools never run.
                </p>
                {config.features.mcp_apps && (
                  <p className="mcp-review-hint">
                    MCP Apps is on: tests and calls declare it to the server,
                    which may list other tools than without it. After turning
                    mcp_apps on or off, test and review again.
                  </p>
                )}
                {history && (
                  <MCPDiscoveryHistory
                    serverID={review.server.id}
                    latest={review.server.latest_snapshot.id}
                    approved={review.server.approved_snapshot}
                  />
                )}
                <div className="mcp-review-tools">
                  {review.server.latest_snapshot.tools.map((tool) => (
                    <fieldset key={tool.name} className="mcp-review-tool">
                      <legend>
                        <code>{tool.name}</code>
                        {review.server.approvals.find(
                          (a) =>
                            a.name === tool.name &&
                            a.schema_sha256 !== tool.schema_sha256,
                        ) && <span className="status-off">Schema changed</span>}
                      </legend>
                      {tool.description && <small>{tool.description}</small>}
                      {tool.findings?.length ? (
                        <small
                          className="status-off"
                          aria-label={`Scan findings for ${tool.name}`}
                        >
                          Scan findings:{" "}
                          {tool.findings
                            .map((f) => findingLabels[f] || f)
                            .join(", ")}
                          . Read the tool's full description at its server
                          before you approve it: only the first 300 characters
                          are shown here.
                        </small>
                      ) : null}
                      {review.mapping?.[tool.name] && (
                        <small className="mcp-hash">
                          {review.mapping[tool.name].method} {review.base_url}
                          {review.mapping[tool.name].path}
                          {review.mapping[tool.name].read_only
                            ? " · read-only"
                            : " · changes data"}
                          {review.mapping[tool.name].credential
                            ? " · sends the team credential"
                            : ""}
                          {review.mapping[tool.name].unsupported?.length
                            ? ` · ${review.mapping[tool.name].unsupported!.join("; ")}`
                            : ""}
                        </small>
                      )}
                      <small className="mcp-hash">
                        schema {tool.schema_sha256.slice(0, 12)}
                      </small>
                      {tool.unsupported ? (
                        <small className="status-off">
                          Not offered: its input schema uses constructs the
                          gateway does not validate (combinators, references or
                          formats)
                        </small>
                      ) : (
                        <div className="identity-checks">
                          {teams.map((t) => (
                            <label key={t.id}>
                              <input
                                type="checkbox"
                                aria-label={`Allow ${t.name} to call ${tool.name}`}
                                checked={(
                                  review.grants[tool.name] || []
                                ).includes(t.id)}
                                onChange={(e) => {
                                  const current =
                                    review.grants[tool.name] || [];
                                  setReview({
                                    ...review,
                                    grants: {
                                      ...review.grants,
                                      [tool.name]: e.target.checked
                                        ? [...current, t.id]
                                        : current.filter((x) => x !== t.id),
                                    },
                                  });
                                }}
                              />
                              {t.name}
                            </label>
                          ))}
                        </div>
                      )}
                      {!tool.unsupported &&
                        (argumentConditions ||
                          (review.conditions[tool.name]?.length ?? 0) > 0) && (
                          <MCPArgumentConditions
                            tool={tool.name}
                            enabled={argumentConditions}
                            conditions={review.conditions[tool.name] || []}
                            onChange={(next) =>
                              setReview({
                                ...review,
                                conditions: {
                                  ...review.conditions,
                                  [tool.name]: next,
                                },
                              })
                            }
                          />
                        )}
                    </fieldset>
                  ))}
                </div>
                <label className="guardrail-text">
                  Review notes
                  <input
                    value={review.notes}
                    maxLength={500}
                    onChange={(e) =>
                      setReview({ ...review, notes: e.target.value })
                    }
                  />
                </label>
                {sideEffects && (
                  <label className="mcp-execution-consent">
                    <input
                      type="checkbox"
                      checked={review.acknowledge}
                      onChange={(e) =>
                        setReview({ ...review, acknowledge: e.target.checked })
                      }
                    />
                    I acknowledge that approved non-GET tools change data in
                    this API when called; calls are never retried
                  </label>
                )}
                <div className="identity-form-foot">
                  <span>Approval pins each tool to the reviewed schema</span>
                  <button
                    className="identity-button primary"
                    disabled={
                      busy ||
                      !Object.values(review.grants).some((g) => g.length) ||
                      (sideEffects && !review.acknowledge)
                    }
                    onClick={() => void approve()}
                  >
                    <ShieldCheck size={15} /> Approve
                  </button>
                </div>
              </>
            )}
          </div>
        </Modal>
      )}
      {!!items.length && <div className="list-toolbar">{columns.menu}</div>}
      {!items.length ? (
        <p className="table-note" data-records>
          No MCP servers added from the console.
        </p>
      ) : (
        <div
          className="panel identity-list"
          aria-label="MCP server results"
          data-records
        >
          <div className="identity-list-head">
            <span>SERVER</span>
            <span>STATUS</span>
            <span hidden={columns.hide(0)}>APPROVED TOOLS</span>
            <span hidden={columns.hide(1)}>REVIEW</span>
            <span></span>
          </div>
          {items.map((m) => (
            <div className="identity-row" key={m.id}>
              <div>
                <strong title={m.id}>{m.name}</strong>
                <small>
                  {m.id} · {m.endpoint_url} ·{" "}
                  {m.auth === "per_user_oauth"
                    ? "per-user OAuth"
                    : m.auth === "team_credential"
                      ? "per-team credential"
                      : "no auth"}
                  {m.source === "import" ? " · imported" : ""}
                  {m.kind === "openapi" ? " · OpenAPI" : ""}
                </small>
              </div>
              <span>
                <span
                  className={
                    m.status === "active" && !m.drift_pending
                      ? "status-on"
                      : "status-off"
                  }
                >
                  {statusLabel[m.status]}
                </span>
                {m.drift_pending && (
                  <small className="mcp-drift">
                    {" "}
                    · tools changed, review needed
                  </small>
                )}
              </span>
              <span className="identity-scopes" hidden={columns.hide(0)}>
                {m.approvals.length
                  ? m.approvals
                      .map(
                        (a) =>
                          `${a.name} (${a.allowed_team_ids.map(teamName).join(", ")})${a.arguments?.length ? ` when ${a.arguments.map((c) => (c.max !== undefined ? `${c.name} ≤ ${c.max}` : `${c.name} in [${(c.allowed_values || []).join(", ")}]`)).join(" and ")}` : ""}`,
                      )
                      .join("; ")
                  : "None"}
              </span>
              <span hidden={columns.hide(1)}>
                {m.reviewed_by
                  ? `${m.reviewed_by}${m.reviewed_at ? ` · ${time(m.reviewed_at)}` : ""}`
                  : "Not reviewed"}
                {m.review_notes && <small>{m.review_notes}</small>}
              </span>
              <span className="mcp-server-actions">
                <RowMenu label={`Manage ${m.id}`}>
                  {canManage &&
                    m.status !== "disabled" &&
                    m.kind !== "openapi" && (
                      <button
                        className="identity-link"
                        disabled={busy}
                        aria-label={`Test ${m.id}`}
                        onClick={() =>
                          void run(
                            () =>
                              post(
                                `/mcp/managed-servers/${encodeURIComponent(m.id)}/test`,
                              ) as Promise<{
                                tools: SnapshotTool[];
                                mcp_apps_declared?: boolean;
                              }>,
                            (r) =>
                              `${m.id}: ${r.tools.length} tool(s) recorded in a new snapshot` +
                              (r.mcp_apps_declared
                                ? " (MCP Apps declared)"
                                : ""),
                          )
                        }
                      >
                        <FlaskConical size={14} /> Test
                      </button>
                    )}
                  {canManage && m.status !== "disabled" && (
                    <button
                      className="identity-link"
                      disabled={busy}
                      aria-label={`Review ${m.id}`}
                      onClick={() => openReview(m)}
                    >
                      Review
                    </button>
                  )}
                  {canManage &&
                    ["draft", "pending_review", "active"].includes(
                      m.status,
                    ) && (
                      <button
                        className="identity-link"
                        disabled={busy}
                        aria-label={`Reject ${m.id}`}
                        onClick={() =>
                          void run(
                            () =>
                              post(
                                `/mcp/managed-servers/${encodeURIComponent(m.id)}/reject`,
                                { version: m.version },
                              ),
                            () => `${m.id} rejected`,
                          )
                        }
                      >
                        Reject
                      </button>
                    )}
                  {canManage && m.status !== "disabled" && (
                    <button
                      className="identity-link"
                      disabled={busy}
                      aria-label={`Disable ${m.id}`}
                      onClick={() =>
                        void run(
                          () =>
                            post(
                              `/mcp/managed-servers/${encodeURIComponent(m.id)}/disable`,
                              { version: m.version },
                            ),
                          () => `${m.id} disabled`,
                        )
                      }
                    >
                      Disable
                    </button>
                  )}
                  {canManage && m.status !== "active" && (
                    <button
                      className="identity-link"
                      disabled={busy}
                      aria-label={`Delete ${m.id}`}
                      onClick={() => {
                        if (window.confirm(`Delete ${m.name}?`))
                          void run(
                            () =>
                              post(
                                `/mcp/managed-servers/${encodeURIComponent(m.id)}`,
                                { version: m.version },
                                "DELETE",
                              ),
                            () => `${m.id} deleted`,
                          );
                      }}
                    >
                      Delete
                    </button>
                  )}
                </RowMenu>
              </span>
            </div>
          ))}
        </div>
      )}
      {canManage && (
        <details className="feature-group">
          <summary>Import and discover servers</summary>
          {!draft && importing === null && !openapi && (
            <div className="identity-actions">
              <button
                className="identity-button"
                onClick={() => setImporting("")}
              >
                <Upload size={16} /> Import mcp.json
              </button>
              {config.features.mcp_openapi_tools && (
                <button
                  className="identity-button"
                  onClick={() =>
                    setOpenAPI({
                      id: "",
                      name: "",
                      base_url: "https://",
                      auth: "none",
                      security_scheme: "",
                      spec: "",
                    })
                  }
                >
                  <Upload size={16} /> Import OpenAPI
                </button>
              )}
              {config.features.mcp_catalog && (
                <button
                  className="identity-button"
                  aria-expanded={discover}
                  onClick={() => setDiscover(!discover)}
                >
                  Discover
                </button>
              )}
            </div>
          )}
          {discover && (
            <MCPCatalog
              onUse={(entry) => {
                const remote = entry.remotes[0];
                setDraft({
                  id: catalogServerID(entry),
                  name: entry.title.slice(0, 80),
                  endpoint_url: remote.url,
                  auth: "none",
                });
                setNeeds(
                  remote.headers.length
                    ? `The registry lists ${remote.headers
                        .map(
                          (h) =>
                            `${h.name}${h.required ? " (required)" : ""}${h.secret ? ", a secret" : ""}`,
                        )
                        .join(
                          "; ",
                        )}. Add it as the team's credential after saving.`
                    : "",
                );
              }}
            />
          )}
        </details>
      )}
    </div>
  );
}
