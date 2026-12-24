import { Modal } from "./Modal";
import { useRecordColumns } from "./DataResourceList";
import { RowMenu } from "./RowMenu";
import { DataList } from "./DataList";
import { PageTitle } from "./PageTitle";
import { Help, More } from "./Help";
import { useEffect, useRef, useState, type JSX } from "react";
import { Play, Plus, RefreshCw, RotateCw, Square, Trash2 } from "lucide-react";
import { api, can, time, type Config } from "./api";
import {
  actionLabels,
  emptyPool,
  localBackends,
  localFlagLabels,
  poolOfView,
  poolPayload,
  poolSummary,
  replicaActions,
  replicaDevice,
  replicaReason,
  replicaStateLabel,
  replicaStateTone,
  type LocalInferenceView,
  type LocalPool,
  type LocalReplica,
} from "./localInference";
import "./localInference.css";

// Local inference. Reading needs local_inference:read; starting and
// stopping a replica needs local_inference:operate; changing the pool list
// needs local_inference:manage. The server checks each again. Replica
// state belongs to the gateway process that answers and is never stored.

const actionIcons: Record<string, JSX.Element> = {
  start: <Play size={14} />,
  stop: <Square size={14} />,
  restart: <RotateCw size={14} />,
};

export function LocalInferencePage({
  config,
  csrf,
  onChanged,
}: {
  config: Config;
  csrf: string;
  onChanged: () => Promise<void>;
}) {
  const canOperate = can(config, "local_inference:operate");
  const canManage = can(config, "local_inference:manage");
  const [view, setView] = useState<LocalInferenceView | null>(null);
  const [draft, setDraft] = useState<LocalPool[] | null>(null);
  // The version the draft was started from: a save must conflict when
  // someone else saved meanwhile, although the screen keeps refreshing.
  const [draftVersion, setDraftVersion] = useState(0);
  const [editing, setEditing] = useState(0);
  const [selectedPool, selectPool] = useState("");
  const { visible, menu } = useRecordColumns(
    config.admin_user_id || config.admin_role,
    "local-pools",
    ["Replicas", "Status"],
  );
  const [message, setMessage] = useState({ text: "", ok: true });
  const [busy, setBusy] = useState(false);
  const alive = useRef(true);
  useEffect(
    () => () => {
      alive.current = false;
    },
    [],
  );

  async function load(quiet = false) {
    try {
      const reply = await api<LocalInferenceView>("/local-inference");
      if (alive.current) setView(reply);
    } catch (e) {
      if (alive.current && !quiet)
        setMessage({
          text:
            (e as { status?: number }).status === 403
              ? "This console role cannot read local inference."
              : (e as Error).message,
          ok: false,
        });
    }
  }
  useEffect(() => {
    void load();
    // Replica state changes on its own: keep the screen current.
    const timer = window.setInterval(() => void load(true), 5000);
    return () => window.clearInterval(timer);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [config.version]);

  async function act(replica: LocalReplica, action: string) {
    setBusy(true);
    setMessage({ text: "", ok: true });
    try {
      await api(
        `/local-inference/pools/${encodeURIComponent(replica.pool)}/replicas/${replica.number}/${action}`,
        { method: "POST", body: "{}" },
        csrf,
      );
      setMessage({
        text: `${actionLabels[action]} requested for ${replica.id} on this gateway process.`,
        ok: true,
      });
      await load();
    } catch (e) {
      setMessage({ text: (e as Error).message, ok: false });
    } finally {
      setBusy(false);
    }
  }

  async function save(revert: boolean) {
    if (!view || (!revert && !draft)) return;
    setBusy(true);
    setMessage({ text: "", ok: true });
    try {
      const body = revert
        ? { version: view.version }
        : { version: draftVersion, pools: (draft || []).map(poolPayload) };
      const reply = await api<LocalInferenceView>(
        "/local-inference",
        { method: revert ? "DELETE" : "PUT", body: JSON.stringify(body) },
        csrf,
      );
      setView(reply);
      setDraft(null);
      setMessage({
        text: revert
          ? "The pool list of the gateway YAML is in force again."
          : "Pools saved. Replicas of a changed pool are replaced.",
        ok: true,
      });
      await onChanged();
    } catch (e) {
      setMessage({ text: (e as Error).message, ok: false });
    } finally {
      setBusy(false);
    }
  }

  function edit(index: number, change: (pool: LocalPool) => void) {
    setDraft((pools) => {
      if (!pools) return pools;
      const next = JSON.parse(JSON.stringify(pools)) as LocalPool[];
      change(next[index]);
      return next;
    });
  }

  function openEditor(index: number, add = false) {
    if (!view) return;
    const pools = view.pools.map(poolOfView);
    setDraft(add ? [...pools, emptyPool()] : pools);
    setDraftVersion(view.version);
    setEditing(index);
  }

  const flags = view?.flags || config.local_inference?.flags || {};
  const pool = draft?.[editing];
  const supervise = pool?.mode === "supervise";

  return (
    <div className="local-inference-page">
      <div className="page-heading">
        <PageTitle title="Local inference">
          Model servers you host: llama.cpp, MLX and Ollama on a Mac, vLLM on
          NVIDIA. Each replica is a destination of its own. It receives traffic
          only while its health check passes; a replica the gateway started is
          restarted when it dies. The weights are yours: the gateway never
          downloads them.
        </PageTitle>
        {view && canManage ? (
          <button
            type="button"
            className="identity-button primary"
            disabled={
              busy || !!draft || view.pools.length >= view.limits.max_pools
            }
            onClick={() => openEditor(view.pools.length, true)}
          >
            <Plus size={15} /> Add pool
          </button>
        ) : (
          <button
            type="button"
            className="identity-button primary"
            disabled={busy}
            onClick={() => void load()}
          >
            <RefreshCw size={15} /> Refresh
          </button>
        )}
      </div>
      {message.text && (
        <div
          className={
            message.ok ? "identity-message local-ok" : "identity-message error"
          }
          role="status"
        >
          {message.text}
        </div>
      )}

      {view?.override_ignored && (
        <p className="local-note bad" role="alert">
          The pool list saved here is set aside and the gateway YAML's pools are
          in force: {view.override_ignored}
        </p>
      )}
      {view && canManage && draft && (
        <Modal
          title="Pool configuration"
          onClose={() => setDraft(null)}
          busy={busy}
          wide
        >
          {!message.ok && message.text && (
            <p role="alert" className="identity-message">
              {message.text}
            </p>
          )}
          <section className="local-panel">
            <div className="heading-with-help">
              <Help>
                {view.source === "console"
                  ? "This list was saved here and replaces the pools of the gateway YAML."
                  : view.declared
                    ? "These pools come from the gateway YAML. Saving a list here replaces them until you revert."
                    : "No pools are declared. A list saved here is stored and applies to every gateway replica."}{" "}
                At most {view.limits.max_pools} pools,{" "}
                {view.limits.max_replicas_per_pool} replicas per pool and{" "}
                {view.limits.max_replicas} replicas in all.
              </Help>
            </div>
            <div className="local-editor">
              <div className="local-actions" role="tablist" aria-label="Pools">
                {draft.map((d, index) => (
                  <button
                    key={index}
                    type="button"
                    role="tab"
                    aria-selected={index === editing}
                    className="identity-button"
                    onClick={() => setEditing(index)}
                  >
                    {d.id || `pool ${index + 1}`}
                  </button>
                ))}
                <button
                  type="button"
                  className="identity-button"
                  disabled={draft.length >= view.limits.max_pools}
                  onClick={() => {
                    setDraft([...draft, emptyPool()]);
                    setEditing(draft.length);
                  }}
                >
                  <Plus size={14} /> Add pool
                </button>
              </div>
              {pool && (
                <form
                  className="local-form"
                  aria-label="Pool"
                  onSubmit={(e) => {
                    e.preventDefault();
                    void save(false);
                  }}
                >
                  <label>
                    Pool ID
                    <input
                      value={pool.id}
                      required
                      maxLength={40}
                      pattern="[a-z][a-z0-9\-]{0,39}"
                      onChange={(e) =>
                        edit(editing, (p) => {
                          p.id = e.target.value;
                        })
                      }
                    />
                  </label>
                  <label>
                    Backend
                    <select
                      value={pool.backend}
                      onChange={(e) =>
                        edit(editing, (p) => {
                          p.backend = e.target.value;
                        })
                      }
                    >
                      {localBackends.map(([id, label]) => (
                        <option key={id} value={id}>
                          {label}
                        </option>
                      ))}
                    </select>
                  </label>
                  <label>
                    Mode
                    <select
                      value={supervise ? "supervise" : "register"}
                      onChange={(e) =>
                        edit(editing, (p) => {
                          p.mode = e.target.value;
                        })
                      }
                    >
                      <option value="register">
                        register: you run the servers
                      </option>
                      <option value="supervise" disabled={!view.boot.supervise}>
                        supervise: the gateway starts them
                      </option>
                    </select>
                  </label>
                  <label>
                    Served model name
                    <input
                      value={pool.model}
                      required
                      maxLength={128}
                      onChange={(e) =>
                        edit(editing, (p) => {
                          p.model = e.target.value;
                        })
                      }
                    />
                  </label>
                  <label>
                    Generated alias (optional)
                    <input
                      value={pool.alias || ""}
                      maxLength={128}
                      onChange={(e) =>
                        edit(editing, (p) => {
                          p.alias = e.target.value;
                        })
                      }
                    />
                  </label>
                  <label>
                    Alias routing strategy
                    <select
                      value={pool.routing_strategy || ""}
                      onChange={(e) =>
                        edit(editing, (p) => {
                          p.routing_strategy = e.target.value;
                        })
                      }
                    >
                      <option value="">
                        default: least_busy, or ordered on a shared device
                      </option>
                      <option value="least_busy">least_busy</option>
                      <option value="ordered">ordered</option>
                    </select>
                  </label>
                  <label>
                    GPU mode
                    <select
                      value={pool.gpu?.mode || "off"}
                      onChange={(e) =>
                        edit(editing, (p) => {
                          p.gpu = { ...p.gpu, mode: e.target.value };
                        })
                      }
                    >
                      <option value="off">off: CPU only</option>
                      <option value="metal">metal: Apple GPU</option>
                      <option value="nvidia">nvidia</option>
                    </select>
                  </label>
                  <label className="local-check">
                    <input
                      type="checkbox"
                      checked={!!pool.gpu?.share_device}
                      disabled={!pool.gpu?.mode || pool.gpu.mode === "off"}
                      onChange={(e) =>
                        edit(editing, (p) => {
                          p.gpu = { ...p.gpu, share_device: e.target.checked };
                        })
                      }
                    />
                    Several replicas may share one GPU without MIG
                    (share_device). The gain depends on load; one replica per
                    GPU or MIG slice is the norm.
                  </label>
                  {supervise ? (
                    <>
                      <label>
                        Weights path (inside model_dirs)
                        <input
                          value={pool.weights || ""}
                          required
                          maxLength={1024}
                          onChange={(e) =>
                            edit(editing, (p) => {
                              p.weights = e.target.value;
                            })
                          }
                        />
                      </label>
                      <label>
                        Replicas
                        <input
                          type="number"
                          min={1}
                          max={view.limits.max_replicas_per_pool}
                          value={pool.replicas || 1}
                          onChange={(e) =>
                            edit(editing, (p) => {
                              p.replicas = Number(e.target.value);
                            })
                          }
                        />
                      </label>
                      <label>
                        First port (port_base)
                        <input
                          type="number"
                          min={1024}
                          max={65535}
                          required
                          value={pool.port_base || ""}
                          onChange={(e) =>
                            edit(editing, (p) => {
                              p.port_base = Number(e.target.value);
                            })
                          }
                        />
                      </label>
                      <label>
                        Parallel requests per replica (slots)
                        <input
                          type="number"
                          min={0}
                          max={256}
                          value={pool.slots || ""}
                          placeholder="server default"
                          onChange={(e) =>
                            edit(editing, (p) => {
                              p.slots = Number(e.target.value);
                            })
                          }
                        />
                      </label>
                      <label>
                        Context window (context_tokens)
                        <input
                          type="number"
                          min={0}
                          max={1048576}
                          value={pool.context_tokens || ""}
                          placeholder="server default"
                          onChange={(e) =>
                            edit(editing, (p) => {
                              p.context_tokens = Number(e.target.value);
                            })
                          }
                        />
                      </label>
                      {pool.backend === "vllm" && (
                        <label>
                          Container image
                          <select
                            value={pool.image || ""}
                            required
                            onChange={(e) =>
                              edit(editing, (p) => {
                                p.image = e.target.value;
                              })
                            }
                          >
                            <option value="">choose an admitted image</option>
                            {view.boot.container_images.map((image) => (
                              <option key={image} value={image}>
                                {image}
                              </option>
                            ))}
                          </select>
                        </label>
                      )}
                      {pool.gpu?.mode === "nvidia" && (
                        <label>
                          Devices (GPU or MIG UUIDs, comma separated; empty:
                          discovered)
                          <input
                            value={(pool.gpu.devices || []).join(", ")}
                            onChange={(e) =>
                              edit(editing, (p) => {
                                p.gpu = {
                                  ...p.gpu,
                                  devices: e.target.value.split(","),
                                };
                              })
                            }
                          />
                        </label>
                      )}
                      {pool.backend === "vllm" &&
                        pool.gpu?.mode === "nvidia" && (
                          <label>
                            GPU memory fraction (memory_fraction)
                            <input
                              type="number"
                              min={0.05}
                              max={0.95}
                              step={0.01}
                              value={pool.gpu.memory_fraction || ""}
                              placeholder="0.85 of a GPU, 0.70 of a MIG slice"
                              onChange={(e) =>
                                edit(editing, (p) => {
                                  p.gpu = {
                                    ...p.gpu,
                                    memory_fraction: Number(e.target.value),
                                  };
                                })
                              }
                            />
                          </label>
                        )}
                      <label>
                        Restart backoff
                        <input
                          value={pool.restart?.backoff || ""}
                          placeholder="2s"
                          onChange={(e) =>
                            edit(editing, (p) => {
                              p.restart = {
                                ...p.restart,
                                backoff: e.target.value,
                              };
                            })
                          }
                        />
                      </label>
                      <label>
                        Restarts per hour before it is left failed
                        (max_per_hour)
                        <input
                          type="number"
                          min={0}
                          max={60}
                          value={pool.restart?.max_per_hour || ""}
                          placeholder="6"
                          onChange={(e) =>
                            edit(editing, (p) => {
                              p.restart = {
                                ...p.restart,
                                max_per_hour: Number(e.target.value),
                              };
                            })
                          }
                        />
                      </label>
                      <label>
                        Stop grace (stop_grace)
                        <input
                          value={pool.stop_grace || ""}
                          placeholder="10s"
                          onChange={(e) =>
                            edit(editing, (p) => {
                              p.stop_grace = e.target.value;
                            })
                          }
                        />
                      </label>
                      {(pool.extra_args?.length || 0) > 0 && (
                        <p className="feature-help local-wide">
                          Extra arguments from the gateway YAML are kept:{" "}
                          <code>{(pool.extra_args || []).join(" ")}</code>. They
                          are set in the YAML only.
                        </p>
                      )}
                    </>
                  ) : (
                    <>
                      <fieldset className="local-wide">
                        <legend>Replica endpoints</legend>
                        {(pool.endpoints || []).map((endpoint, index) => (
                          <div key={index} className="local-endpoint">
                            <label>
                              Base URL
                              <input
                                value={endpoint.url}
                                placeholder="http://10.0.0.5:8000/v1"
                                maxLength={512}
                                onChange={(e) =>
                                  edit(editing, (p) => {
                                    (p.endpoints || [])[index].url =
                                      e.target.value;
                                  })
                                }
                              />
                            </label>
                            <label>
                              GPU or slice label (device)
                              <input
                                value={endpoint.device || ""}
                                maxLength={96}
                                onChange={(e) =>
                                  edit(editing, (p) => {
                                    (p.endpoints || [])[index].device =
                                      e.target.value;
                                  })
                                }
                              />
                            </label>
                            <button
                              type="button"
                              className="identity-button"
                              aria-label={`Remove endpoint ${index + 1}`}
                              onClick={() =>
                                edit(editing, (p) => {
                                  p.endpoints = (p.endpoints || []).filter(
                                    (_, i) => i !== index,
                                  );
                                })
                              }
                            >
                              <Trash2 size={14} />
                            </button>
                          </div>
                        ))}
                        <button
                          type="button"
                          className="identity-button"
                          onClick={() =>
                            edit(editing, (p) => {
                              p.endpoints = [
                                ...(p.endpoints || []),
                                { url: "" },
                              ];
                            })
                          }
                        >
                          <Plus size={14} /> Add endpoint
                        </button>
                      </fieldset>
                      <label>
                        Environment variable with the replicas' bearer key
                        (api_key_env)
                        <input
                          value={pool.api_key_env || ""}
                          maxLength={128}
                          placeholder="none"
                          onChange={(e) =>
                            edit(editing, (p) => {
                              p.api_key_env = e.target.value;
                            })
                          }
                        />
                      </label>
                    </>
                  )}
                  <div className="local-wide">
                    <More summary="Health checks, metrics and state">
                      <div className="local-form">
                        <label>
                          Health path
                          <input
                            value={pool.health?.path || ""}
                            placeholder="default of the backend"
                            onChange={(e) =>
                              edit(editing, (p) => {
                                p.health = {
                                  ...p.health,
                                  path: e.target.value,
                                };
                              })
                            }
                          />
                        </label>
                        <label>
                          Health check interval
                          <input
                            value={pool.health?.interval || ""}
                            placeholder="5s"
                            onChange={(e) =>
                              edit(editing, (p) => {
                                p.health = {
                                  ...p.health,
                                  interval: e.target.value,
                                };
                              })
                            }
                          />
                        </label>
                        <label>
                          Time to get ready (ready_timeout)
                          <input
                            value={pool.health?.ready_timeout || ""}
                            placeholder="5m"
                            onChange={(e) =>
                              edit(editing, (p) => {
                                p.health = {
                                  ...p.health,
                                  ready_timeout: e.target.value,
                                };
                              })
                            }
                          />
                        </label>
                        <label>
                          Failed checks before it leaves routing
                          (unhealthy_after)
                          <input
                            type="number"
                            min={0}
                            max={20}
                            value={pool.health?.unhealthy_after || ""}
                            placeholder="3"
                            onChange={(e) =>
                              edit(editing, (p) => {
                                p.health = {
                                  ...p.health,
                                  unhealthy_after: Number(e.target.value),
                                };
                              })
                            }
                          />
                        </label>
                        <label className="local-check">
                          <input
                            type="checkbox"
                            checked={pool.scrape_metrics !== false}
                            onChange={(e) =>
                              edit(editing, (p) => {
                                p.scrape_metrics = e.target.checked;
                              })
                            }
                          />
                          Scrape the replicas' own metrics (scrape_metrics;
                          llama.cpp and vLLM)
                        </label>
                        <label className="local-check">
                          <input
                            type="checkbox"
                            checked={!!pool.disabled}
                            onChange={(e) =>
                              edit(editing, (p) => {
                                p.disabled = e.target.checked;
                              })
                            }
                          />
                          Disabled: keep the pool, run and route nothing
                        </label>
                      </div>
                    </More>
                  </div>
                  <div className="local-actions local-wide">
                    <button
                      type="button"
                      className="identity-button"
                      onClick={() => {
                        setDraft(draft.filter((_, i) => i !== editing));
                        setEditing(0);
                      }}
                    >
                      <Trash2 size={14} /> Remove this pool
                    </button>
                  </div>
                </form>
              )}
              <div className="local-actions">
                <button
                  type="button"
                  className="identity-button primary"
                  disabled={busy}
                  onClick={() => void save(false)}
                >
                  Save pools
                </button>
                <button
                  type="button"
                  className="identity-button"
                  disabled={busy}
                  onClick={() => setDraft(null)}
                >
                  Cancel
                </button>
              </div>
            </div>
          </section>
        </Modal>
      )}
      {view &&
        (view.pools.length ? (
          <>
            <div className="list-toolbar">{menu}</div>
            <DataList
              records
              label="Pools"
              columns={[
                { label: "Pool", width: "3fr" },
                { label: "Replicas" },
                { label: "Status" },
                { label: "", width: "6rem" },
              ].filter((column) => visible(column.label))}
            >
              {view.pools.map((p, index) => (
                <div className="identity-row" key={p.id}>
                  <div>
                    <button
                      type="button"
                      className="identity-link"
                      aria-expanded={selectedPool === p.id}
                      onClick={() =>
                        selectPool(selectedPool === p.id ? "" : p.id)
                      }
                    >
                      {p.id}
                    </button>
                    <small>{poolSummary(p)}</small>
                  </div>
                  {visible("Replicas") && (
                    <span>{p.replica_status.length}</span>
                  )}
                  {visible("Status") && (
                    <span
                      className={
                        p.disabled || p.missing_flags.length
                          ? "status-off"
                          : "status-on"
                      }
                    >
                      {p.disabled
                        ? "Disabled"
                        : p.missing_flags.length
                          ? "Blocked"
                          : "Enabled"}
                    </span>
                  )}
                  <div>
                    {canManage && (
                      <RowMenu label={`Manage ${p.id}`}>
                        <button
                          type="button"
                          disabled={busy || !!draft}
                          onClick={() => openEditor(index)}
                        >
                          Edit pool
                        </button>
                      </RowMenu>
                    )}
                  </div>
                </div>
              ))}
            </DataList>
          </>
        ) : (
          <div className="panel list-empty" data-records>
            No pools configured.
          </div>
        ))}
      {view?.pools
        .filter((p) => p.id === selectedPool)
        .map((p) => (
          <section
            key={p.id}
            className="panel local-panel"
            aria-label={`Pool ${p.id}`}
          >
            <div className="local-pool-head">
              <h2>{p.id}</h2>
              {p.disabled && <span className="local-state wait">Disabled</span>}
            </div>
            <p className="feature-help">{poolSummary(p)}</p>
            {p.missing_flags.length > 0 && (
              <p className="local-note bad" role="alert">
                Blocked: turn on {p.missing_flags.join(", ")} for this pool to
                run.
              </p>
            )}
            {p.warnings.map((warning) => (
              <p key={warning} className="local-note warn">
                {warning}
              </p>
            ))}
            {p.replica_status.length === 0 ? (
              <div className="list-empty">No replicas.</div>
            ) : (
              <div className="local-replicas">
                <table
                  className="data-table"
                  aria-label={`Replicas of ${p.id}`}
                >
                  <thead>
                    <tr>
                      <th>Replica</th>
                      <th>State</th>
                      <th>Health</th>
                      <th>GPU or slice</th>
                      <th>Load</th>
                      <th>Restarts</th>
                      {canOperate && <th>Actions</th>}
                    </tr>
                  </thead>
                  <tbody>
                    {p.replica_status.map((r) => (
                      <tr key={r.id}>
                        <td data-label="Replica">
                          <strong>{r.id}</strong>
                          <div>{r.base_url}</div>
                          {r.pid ? <div>process {r.pid}</div> : null}
                          {r.container && r.pid ? (
                            <div>container {r.container}</div>
                          ) : null}
                        </td>
                        <td data-label="State">
                          <span
                            className={`local-state ${replicaStateTone(r.state)}`}
                          >
                            {replicaStateLabel(r.state)}
                          </span>
                        </td>
                        <td data-label="Health">
                          {replicaReason(r) && <div>{replicaReason(r)}</div>}
                          {r.ready_at && r.state === "ready" && (
                            <div>ready since {time(r.ready_at)}</div>
                          )}
                          {r.next_start_at && r.state === "backoff" && (
                            <div>next start {time(r.next_start_at)}</div>
                          )}
                          {r.last_probe_at && (
                            <div>last check {time(r.last_probe_at)}</div>
                          )}
                          <div>
                            circuit {r.circuit === "open" ? "open" : "closed"}
                          </div>
                        </td>
                        <td data-label="GPU or slice">
                          {replicaDevice(r)}
                          {r.memory_fraction ? (
                            <div>
                              memory fraction {r.memory_fraction.toFixed(2)}
                            </div>
                          ) : null}
                        </td>
                        <td data-label="Load">
                          {r.in_flight} in flight here
                          {r.load && (
                            <div>
                              {r.load.requests_running} running ·{" "}
                              {r.load.requests_waiting} waiting at its last
                              scrape
                            </div>
                          )}
                          {!r.load &&
                            p.metrics_path &&
                            !view.metrics_scrape && (
                              <div>
                                its own queue shows with provider_metrics_scrape
                                on
                              </div>
                            )}
                        </td>
                        <td data-label="Restarts">
                          {r.restarts_total} total · {r.restarts_last_hour} in
                          the last hour
                          {r.last_exit && <div>last end: {r.last_exit}</div>}
                          {r.last_output && (
                            <div className="local-output">{r.last_output}</div>
                          )}
                        </td>
                        {canOperate && (
                          <td data-label="Actions">
                            <RowMenu label={`Manage ${r.id}`}>
                              {replicaActions(r).map((action) => (
                                <button
                                  key={action}
                                  type="button"
                                  className="identity-button"
                                  disabled={busy}
                                  aria-label={`${actionLabels[action]} ${r.id}`}
                                  onClick={() => void act(r, action)}
                                >
                                  {actionIcons[action]} {actionLabels[action]}
                                </button>
                              ))}
                            </RowMenu>
                          </td>
                        )}
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </section>
        ))}

      <details className="feature-group">
        <summary>Capabilities and host configuration</summary>
        <section className="panel local-panel" aria-label="Capabilities">
          <h2 aria-label="Capabilities">
            Capabilities
            <Help>
              Each GPU capability has its own flag, off by default. With all of
              them off, pools still serve on the CPU. Flags are changed in
              Settings &amp; sources.
            </Help>
          </h2>
          <ul className="local-flags">
            {Object.entries(localFlagLabels).map(([id, [label, help]]) => (
              <li key={id}>
                <span
                  className={`local-state ${flags[id] ? "ok" : "wait"}`}
                  aria-label={`${label}: ${flags[id] ? "on" : "off"}`}
                >
                  {flags[id] ? "On" : "Off"}
                </span>
                <div>
                  <strong>{label}</strong> <code>{id}</code>
                  <div>{help}</div>
                </div>
              </li>
            ))}
          </ul>
        </section>

        {view && (
          <section className="panel local-panel" aria-label="This host">
            <h2 aria-label="This host">
              This host
              <Help>
                What this gateway may start is read from{" "}
                <code>local_inference</code> in the gateway YAML when it starts
                and is never set from here.
              </Help>
            </h2>
            <dl className="local-facts">
              <div>
                <dt>Starts model servers (supervise)</dt>
                <dd>
                  {view.boot.supervise
                    ? "Yes"
                    : "No: pools here are registered only"}
                </dd>
              </div>
              <div>
                <dt>Admitted executables (runtimes)</dt>
                <dd>
                  {(
                    [
                      ["llama_cpp", view.boot.runtimes.llama_cpp],
                      ["mlx", view.boot.runtimes.mlx],
                      ["ollama", view.boot.runtimes.ollama],
                      ["container", view.boot.runtimes.container],
                      ["nvidia_smi", view.boot.runtimes.nvidia_smi],
                    ] as [string, boolean][]
                  )
                    .filter(([, admitted]) => admitted)
                    .map(([name]) => name)
                    .join(", ") || "none"}
                </dd>
              </div>
              <div>
                <dt>Weights directories (model_dirs)</dt>
                <dd>{view.boot.model_dirs.join(", ") || "none"}</dd>
              </div>
              <div>
                <dt>Container images (container_images)</dt>
                <dd>{view.boot.container_images.join(", ") || "none"}</dd>
              </div>
            </dl>
          </section>
        )}

        {view && canManage && (
          <div className="local-actions">
            <button
              type="button"
              className="identity-button"
              disabled={busy}
              onClick={() => void load()}
            >
              <RefreshCw size={15} /> Refresh
            </button>
            {view.source === "console" && (
              <button
                type="button"
                className="identity-button"
                disabled={busy || !!draft}
                onClick={() => void save(true)}
              >
                Revert to YAML
              </button>
            )}
          </div>
        )}
      </details>
    </div>
  );
}
