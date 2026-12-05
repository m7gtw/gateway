import { useEffect, useState } from "react";
import { Check, RefreshCw, RotateCcw, Upload, X } from "lucide-react";
import { api, can, time, type Config } from "./api";
import { Empty } from "./components";
import "./mcpServers.css";
import "./mcpExecution.css";

// Sandboxed extensions. The inventory shows each version's manifest
// digest, runtime (WebAssembly or JavaScript), signature verdict
// and load status without executing anything.
// Global administrators upload signed versions, review submissions with a
// trusted signature, activate and roll back; team administrators submit
// versions and bind plugins to their teams with egress and write-only
// secrets. The server checks every action again and audits it.

type Version = {
  version: string;
  manifest: {
    name: string;
    runtime?: string;
    host_functions: string[];
    egress: string[];
    secrets: string[];
    limits: {
      memory_pages: number;
      timeout_ms: number;
      max_output_bytes: number;
    };
  };
  module_sha256: string;
  module_bytes: number;
  status: string;
  source: string;
  submitted_team?: string;
  submission_notes?: string;
  signature_key_id?: string;
  signature_verdict: string;
  load_status: string;
  created_at: string;
};
type Binding = {
  team_id: string;
  enabled: boolean;
  egress: string[];
  secrets: string[];
};
type Extension = {
  id: string;
  kind: string;
  owner_team?: string;
  active_version?: string;
  previous_version?: string;
  versions: Version[];
  bindings: Binding[];
};
type Execution = {
  id: string;
  runtime?: string;
  hook: string;
  extension_id?: string;
  version?: string;
  team_id: string;
  outcome: string;
  verdict?: string;
  duration_ms: number;
  http_calls: number;
  http_denied: number;
  created_at: string;
};
type Inventory = {
  data: Extension[];
  trusted_keys: { id: string; fingerprint: string }[];
  // The extensions boot block under its YAML names, effective, read-only.
  // Trusted keys come as fingerprints above; plugin egress trust
  // (allow_loopback_http, allowed_private_cidrs) is never served.
  extensions: {
    max_module_bytes: number;
    max_memory_pages: number;
    max_timeout_ms: number;
    max_input_bytes: number;
    max_output_bytes: number;
    max_concurrency: number;
    team_max_concurrency: number;
    audit_retention_days: number;
    http: {
      max_calls: number;
      timeout_ms: number;
      max_response_bytes: number;
    };
    code_mode: {
      max_program_bytes: number;
      max_steps: number;
      timeout_ms: number;
      step_timeout_ms: number;
      max_result_bytes: number;
      max_step_bytes: number;
      memory_pages: number;
      heap_bytes: number;
      search_limit: number;
      team_concurrency: number;
    };
  };
  counters: Record<string, number>;
  abi: string;
  features: Record<string, boolean>;
  javascript_runtime?: { source: string; sha256: string; license: string };
};

function readFile(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => {
      const url = String(reader.result);
      resolve(url.slice(url.indexOf(",") + 1));
    };
    reader.onerror = () => reject(new Error("Cannot read the module file"));
    reader.readAsDataURL(file);
  });
}

// The signature covers the file's exact bytes, so the source is decoded
// strictly: a byte-order mark is kept (ignoreBOM) and invalid UTF-8 is
// refused rather than replaced.
async function readText(file: File): Promise<string> {
  try {
    return new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(
      await file.arrayBuffer(),
    );
  } catch {
    throw new Error("The JavaScript source must be UTF-8 text");
  }
}

const runtimeLabel = (runtime?: string) =>
  runtime === "javascript" ? "JavaScript" : "WebAssembly";

export function ExtensionsPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const canManage = can(config, "extensions:manage");
  const canSubmit = can(config, "extensions:submit");
  const canBind = can(config, "extensions:bind");
  const [inventory, setInventory] = useState<Inventory | null>(null);
  const [executions, setExecutions] = useState<Execution[]>([]);
  const [message, setMessage] = useState({ text: "", ok: true });
  const [busy, setBusy] = useState(false);
  const [manifest, setManifest] = useState("");
  const [module, setModule] = useState<File | null>(null);
  const [signature, setSignature] = useState("");
  const [team, setTeam] = useState(config.viewer_team_ids?.[0] || "");
  const [bindTeam, setBindTeam] = useState<Record<string, string>>({});
  const [secret, setSecret] = useState<Record<string, string>>({});

  async function refresh() {
    setBusy(true);
    try {
      setInventory(await api<Inventory>("/extensions"));
      const audit = await api<{ data: Execution[] }>("/extensions/executions");
      setExecutions(audit.data);
    } catch (e) {
      setMessage({
        text:
          (e as { status?: number }).status === 403
            ? "This console role cannot read extensions."
            : (e as Error).message,
        ok: false,
      });
    } finally {
      setBusy(false);
    }
  }
  useEffect(() => {
    void refresh();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [config.version]);

  async function run(action: () => Promise<unknown>, done: string) {
    setBusy(true);
    setMessage({ text: "", ok: true });
    try {
      await action();
      setMessage({ text: done, ok: true });
      await refresh();
    } catch (e) {
      setMessage({ text: (e as Error).message, ok: false });
    } finally {
      setBusy(false);
    }
  }
  const send = (method: string, path: string, body?: unknown) =>
    api(
      path,
      { method, ...(body === undefined ? {} : { body: JSON.stringify(body) }) },
      csrf,
    );
  function parseSignature(): unknown {
    try {
      return JSON.parse(signature);
    } catch {
      throw new Error(
        'Paste the signature JSON from extsign: {"key_id": ..., "value": ...}',
      );
    }
  }
  async function upload(asSubmission: boolean) {
    let parsed: { runtime?: unknown };
    try {
      parsed = JSON.parse(manifest);
    } catch {
      throw new Error("The manifest is not JSON");
    }
    // A javascript manifest carries its signed source as text; any other
    // manifest is a WebAssembly module sent in base64.
    const javascript = parsed?.runtime === "javascript";
    if (!module)
      throw new Error(
        javascript ? "Choose the .js source file" : "Choose a .wasm module",
      );
    const body: Record<string, unknown> = javascript
      ? { manifest: parsed, source: await readText(module) }
      : { manifest: parsed, module_base64: await readFile(module) };
    if (asSubmission) body.team_id = team;
    else {
      body.signature = parseSignature();
      body.activate = true;
    }
    await send(
      "POST",
      asSubmission ? "/extensions/submissions" : "/extensions",
      body,
    );
  }

  const enc = encodeURIComponent;
  return (
    <div className="mcp-servers-page">
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">SETTINGS / EXTENSIONS</div>
          <h1>Extensions</h1>
          <p>
            Signed WebAssembly or JavaScript plugins run in a sandbox with no
            files, environment, sockets or clock: a fresh instance per call,
            with memory, time, output and per-team concurrency limits. They
            reach the network only through the gateway, to origins their signed
            manifest and the team&apos;s binding both allow. This view never
            runs plugin code.
          </p>
        </div>
        <button
          type="button"
          className="identity-button"
          disabled={busy}
          onClick={() => void refresh()}
        >
          <RefreshCw size={15} /> Refresh
        </button>
      </div>
      {message.text && (
        <div
          className={message.ok ? "identity-message" : "identity-message error"}
          role="status"
        >
          {message.text}
        </div>
      )}
      {inventory && (
        <section className="panel mcp-execution" aria-label="Runtime">
          <h2>Runtime</h2>
          <p>
            ABI {inventory.abi} · trusted keys:{" "}
            {inventory.trusted_keys.length === 0
              ? "none (nothing can load)"
              : inventory.trusted_keys
                  .map((k) => `${k.id} (${k.fingerprint})`)
                  .join(", ")}
          </p>
          <p>
            Ceilings: {inventory.extensions.max_memory_pages} pages ·{" "}
            {inventory.extensions.max_timeout_ms} ms ·{" "}
            {inventory.extensions.max_concurrency} calls per replica,{" "}
            {inventory.extensions.team_max_concurrency} per team
          </p>
          <p aria-label="Extension limits">
            Module up to {inventory.extensions.max_module_bytes} bytes · input{" "}
            {inventory.extensions.max_input_bytes} and output{" "}
            {inventory.extensions.max_output_bytes} bytes · execution records
            kept {inventory.extensions.audit_retention_days} days · http_call:{" "}
            {inventory.extensions.http.max_calls} calls of{" "}
            {inventory.extensions.http.timeout_ms} ms and{" "}
            {inventory.extensions.http.max_response_bytes} bytes (extensions,
            boot settings, restart required to change)
          </p>
          <p aria-label="Code mode limits">
            Code mode: program up to{" "}
            {inventory.extensions.code_mode.max_program_bytes} bytes,{" "}
            {inventory.extensions.code_mode.max_steps} steps, run{" "}
            {inventory.extensions.code_mode.timeout_ms} ms and step{" "}
            {inventory.extensions.code_mode.step_timeout_ms} ms · result{" "}
            {inventory.extensions.code_mode.max_result_bytes} and step answer{" "}
            {inventory.extensions.code_mode.max_step_bytes} bytes ·{" "}
            {inventory.extensions.code_mode.memory_pages} pages and{" "}
            {inventory.extensions.code_mode.heap_bytes} heap bytes · search
            returns {inventory.extensions.code_mode.search_limit} tools ·{" "}
            {inventory.extensions.code_mode.team_concurrency} runs per team
          </p>
          <p aria-label="Outcome counters">
            This replica:{" "}
            {Object.keys(inventory.counters).length === 0
              ? "no executions yet"
              : Object.entries(inventory.counters)
                  .map(([k, v]) => `${k} ${v}`)
                  .join(" · ")}
          </p>
          {inventory.javascript_runtime && (
            <p>
              JavaScript: {inventory.javascript_runtime.source} (
              {inventory.javascript_runtime.license}) sha256{" "}
              <code>{inventory.javascript_runtime.sha256.slice(0, 16)}…</code>
            </p>
          )}
        </section>
      )}
      <section className="panel mcp-execution" aria-label="Plugins">
        <h2>Plugins</h2>
        {!inventory || inventory.data.length === 0 ? (
          <Empty label="No plugins" />
        ) : (
          inventory.data.map((e) => {
            const active = e.versions.find(
              (v) => v.version === e.active_version,
            );
            return (
              <article
                key={e.id}
                style={{ minWidth: 0 }}
                aria-label={`Plugin ${e.id}`}
              >
                <h3>
                  {e.id}{" "}
                  <small>
                    {e.kind} ·{" "}
                    {e.owner_team ? `team ${e.owner_team}` : "global"} · active{" "}
                    {e.active_version || "none"}
                  </small>
                </h3>
                {canManage && e.previous_version && (
                  <button
                    type="button"
                    className="identity-link"
                    disabled={busy}
                    onClick={() =>
                      void run(
                        () =>
                          send("POST", `/extensions/${enc(e.id)}/rollback`, {}),
                        `${e.id} rolled back to ${e.previous_version}`,
                      )
                    }
                  >
                    <RotateCcw size={14} /> Roll back to {e.previous_version}
                  </button>
                )}
                <div className="mcp-search-results">
                  <table
                    className="data-table"
                    aria-label={`Versions of ${e.id}`}
                  >
                    <thead>
                      <tr>
                        <th>Version</th>
                        <th>Status</th>
                        <th>Signature</th>
                        <th>Grants</th>
                        <th></th>
                      </tr>
                    </thead>
                    <tbody>
                      {e.versions.map((v) => (
                        <tr key={v.version}>
                          <td>
                            {v.version}
                            <div>{runtimeLabel(v.manifest.runtime)}</div>
                            <div>
                              <code>{v.module_sha256.slice(0, 12)}…</code> ·{" "}
                              {Math.round(v.module_bytes / 1024)} KiB ·{" "}
                              {time(v.created_at)}
                            </div>
                          </td>
                          <td>
                            {v.status}
                            <div>
                              {v.source}
                              {v.submitted_team
                                ? ` by ${v.submitted_team}`
                                : ""}{" "}
                              · {v.load_status}
                            </div>
                          </td>
                          <td>
                            {v.signature_verdict}
                            {v.signature_key_id
                              ? ` (${v.signature_key_id})`
                              : ""}
                          </td>
                          <td>
                            {v.manifest.host_functions.join(", ") ||
                              "no host functions"}
                            {v.manifest.egress.length > 0 && (
                              <div>egress {v.manifest.egress.join(", ")}</div>
                            )}
                            <div>
                              {v.manifest.limits.memory_pages} pages ·{" "}
                              {v.manifest.limits.timeout_ms} ms
                            </div>
                          </td>
                          <td>
                            {canManage &&
                              v.status === "approved" &&
                              v.version !== e.active_version && (
                                <button
                                  type="button"
                                  className="identity-link"
                                  disabled={busy}
                                  onClick={() =>
                                    void run(
                                      () =>
                                        send(
                                          "POST",
                                          `/extensions/${enc(e.id)}/activate`,
                                          { version: v.version },
                                        ),
                                      `${e.id} ${v.version} is active`,
                                    )
                                  }
                                >
                                  Activate
                                </button>
                              )}
                            {canManage && v.status === "pending_review" && (
                              <>
                                <button
                                  type="button"
                                  className="identity-link"
                                  disabled={busy || !signature}
                                  aria-label={`Approve ${e.id} ${v.version}`}
                                  onClick={() =>
                                    void run(
                                      () =>
                                        send(
                                          "POST",
                                          `/extensions/${enc(e.id)}/versions/${enc(v.version)}/approve`,
                                          {
                                            signature: parseSignature(),
                                          },
                                        ),
                                      `${e.id} ${v.version} approved`,
                                    )
                                  }
                                >
                                  <Check size={14} /> Approve
                                </button>
                                <button
                                  type="button"
                                  className="identity-link"
                                  disabled={busy}
                                  aria-label={`Reject ${e.id} ${v.version}`}
                                  onClick={() =>
                                    void run(
                                      () =>
                                        send(
                                          "POST",
                                          `/extensions/${enc(e.id)}/versions/${enc(v.version)}/reject`,
                                          {},
                                        ),
                                      `${e.id} ${v.version} rejected`,
                                    )
                                  }
                                >
                                  <X size={14} /> Reject
                                </button>
                              </>
                            )}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
                <h4>Team bindings</h4>
                {e.bindings.length === 0 ? (
                  <p>No team has bound this plugin: it runs without network.</p>
                ) : (
                  <ul aria-label={`Bindings of ${e.id}`}>
                    {e.bindings.map((b) => (
                      <li key={b.team_id}>
                        {b.team_id} · {b.enabled ? "enabled" : "disabled"} ·
                        egress {b.egress.join(", ") || "none"} · secrets{" "}
                        {b.secrets.join(", ") || "none"}
                        {canBind && (
                          <button
                            type="button"
                            className="identity-link"
                            disabled={busy}
                            onClick={() =>
                              void run(
                                () =>
                                  send(
                                    "DELETE",
                                    `/extensions/${enc(e.id)}/bindings/${enc(b.team_id)}`,
                                  ),
                                `Binding of ${b.team_id} removed`,
                              )
                            }
                          >
                            Remove
                          </button>
                        )}
                      </li>
                    ))}
                  </ul>
                )}
                {canBind && active && (
                  <div className="mcp-execution-grid">
                    <label>
                      Team
                      <input
                        aria-label={`Team for ${e.id}`}
                        value={bindTeam[e.id] ?? team}
                        onChange={(ev) =>
                          setBindTeam({ ...bindTeam, [e.id]: ev.target.value })
                        }
                      />
                    </label>
                    <button
                      type="button"
                      className="identity-button"
                      disabled={busy || !(bindTeam[e.id] ?? team)}
                      onClick={() =>
                        void run(
                          () =>
                            send(
                              "PUT",
                              `/extensions/${enc(e.id)}/bindings/${enc(bindTeam[e.id] ?? team)}`,
                              {
                                enabled: true,
                                egress: active.manifest.egress,
                              },
                            ),
                          `${e.id} bound to ${bindTeam[e.id] ?? team}`,
                        )
                      }
                    >
                      Bind with signed egress
                    </button>
                    {active.manifest.secrets.map((name) => (
                      <label key={name}>
                        Secret {name}
                        <input
                          type="password"
                          autoComplete="off"
                          aria-label={`Secret ${name} for ${e.id}`}
                          value={secret[`${e.id}/${name}`] || ""}
                          onChange={(ev) =>
                            setSecret({
                              ...secret,
                              [`${e.id}/${name}`]: ev.target.value,
                            })
                          }
                        />
                        <button
                          type="button"
                          className="identity-link"
                          disabled={busy || !secret[`${e.id}/${name}`]}
                          onClick={() =>
                            void run(async () => {
                              await send(
                                "PUT",
                                `/extensions/${enc(e.id)}/bindings/${enc(bindTeam[e.id] ?? team)}/secrets/${enc(name)}`,
                                { value: secret[`${e.id}/${name}`] },
                              );
                              setSecret({ ...secret, [`${e.id}/${name}`]: "" });
                            }, `Secret ${name} stored`)
                          }
                        >
                          Save secret
                        </button>
                      </label>
                    ))}
                  </div>
                )}
              </article>
            );
          })
        )}
      </section>
      {(canManage || (canSubmit && inventory?.features.submissions)) && (
        <section className="panel mcp-execution" aria-label="Add a version">
          <h2>
            {canManage ? "Upload or review" : "Submit a version for review"}
          </h2>
          <div className="mcp-execution-grid">
            <label>
              Manifest (canonical JSON)
              <textarea
                aria-label="Manifest"
                rows={6}
                value={manifest}
                onChange={(e) => setManifest(e.target.value)}
              />
            </label>
            <label>
              Module (.wasm) or JavaScript source (.js)
              <input
                type="file"
                accept=".wasm,application/wasm,.js,text/javascript"
                aria-label="Module file"
                onChange={(e) => setModule(e.target.files?.[0] || null)}
              />
            </label>
            {canManage ? (
              <label>
                Signature (extsign JSON; also used to approve)
                <input
                  aria-label="Signature"
                  value={signature}
                  onChange={(e) => setSignature(e.target.value)}
                />
              </label>
            ) : (
              <label>
                Team
                <input
                  aria-label="Submission team"
                  value={team}
                  onChange={(e) => setTeam(e.target.value)}
                />
              </label>
            )}
          </div>
          <button
            type="button"
            className="identity-button"
            disabled={busy}
            onClick={() =>
              void run(
                () => upload(!canManage),
                canManage
                  ? "Version uploaded and activated"
                  : "Version submitted for review",
              )
            }
          >
            <Upload size={15} />{" "}
            {canManage ? "Upload and activate" : "Submit for review"}
          </button>
        </section>
      )}
      <section className="panel mcp-execution" aria-label="Executions">
        <h2>Recent executions</h2>
        {executions.length === 0 ? (
          <Empty label="No executions" />
        ) : (
          <div className="mcp-search-results">
            <table className="data-table" aria-label="Execution audit">
              <thead>
                <tr>
                  <th>When</th>
                  <th>Hook</th>
                  <th>Plugin</th>
                  <th>Team</th>
                  <th>Outcome</th>
                </tr>
              </thead>
              <tbody>
                {executions.map((x) => (
                  <tr key={x.id}>
                    <td>{time(x.created_at)}</td>
                    <td>
                      {x.hook}
                      {x.runtime ? ` · ${runtimeLabel(x.runtime)}` : ""}
                    </td>
                    <td>
                      {x.extension_id
                        ? `${x.extension_id} ${x.version}`
                        : "code mode"}
                    </td>
                    <td>{x.team_id || "-"}</td>
                    <td>
                      {x.outcome}
                      {x.verdict ? ` · ${x.verdict}` : ""} · {x.duration_ms} ms
                      {x.http_calls ? ` · ${x.http_calls} http` : ""}
                      {x.http_denied ? ` (${x.http_denied} denied)` : ""}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </div>
  );
}
