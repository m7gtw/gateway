// Local inference (local_inference): the console side of the
// local_inference block. Pools of self-hosted model server replicas, their
// state on the answering gateway process, and the pool list a global admin
// may change.

export type LocalReplica = {
  id: string;
  pool: string;
  number: number;
  backend: string;
  mode: string;
  base_url: string;
  state: string;
  reason?: string;
  desired: string;
  gpu: boolean;
  device?: { id: string; kind: string; profile?: string };
  memory_fraction?: number;
  pid?: number;
  container?: string;
  in_flight: number;
  restarts_total: number;
  restarts_last_hour: number;
  last_exit?: string;
  last_output?: string;
  started_at?: string;
  ready_at?: string;
  last_probe_at?: string;
  next_start_at?: string;
  circuit?: string;
  load?: { requests_running: number; requests_waiting: number };
  metrics_scrape?: { up: boolean; reason?: string; series: number };
};

export type LocalPool = {
  id: string;
  backend: string;
  mode?: string;
  model: string;
  alias?: string;
  routing_strategy?: string;
  weights?: string;
  replicas?: number;
  slots?: number;
  context_tokens?: number;
  port_base?: number;
  image?: string;
  gpu?: {
    mode?: string;
    devices?: string[];
    share_device?: boolean;
    memory_fraction?: number;
  };
  endpoints?: { url: string; device?: string }[];
  api_key_env?: string;
  health?: {
    path?: string;
    interval?: string;
    ready_timeout?: string;
    unhealthy_after?: number;
  };
  restart?: { backoff?: string; max_per_hour?: number };
  stop_grace?: string;
  scrape_metrics?: boolean;
  extra_args?: string[];
  disabled?: boolean;
};

export type LocalPoolView = LocalPool & {
  effective_mode: string;
  effective_routing_strategy: string;
  required_flags: string[];
  missing_flags: string[];
  warnings: string[];
  replica_status: LocalReplica[];
  effective: Record<string, string | number>;
  metrics_path?: string;
  alias_state?: string;
};

export type LocalInferenceView = {
  version: number;
  enabled: boolean;
  flags: Record<string, boolean>;
  source: string;
  declared: boolean;
  override_ignored?: string;
  routing_strategies: boolean;
  metrics_scrape: boolean;
  scope: string;
  boot: {
    supervise: boolean;
    runtimes: Record<string, boolean>;
    model_dirs: string[];
    container_images: string[];
  };
  limits: {
    max_pools: number;
    max_replicas_per_pool: number;
    max_replicas: number;
  };
  pools: LocalPoolView[];
};

export const localBackends: [string, string][] = [
  ["llama_cpp", "llama.cpp"],
  ["mlx", "MLX"],
  ["ollama", "Ollama"],
  ["vllm", "vLLM"],
];

// What each flag turns on, in the order the server lists them.
export const localFlagLabels: Record<string, [string, string]> = {
  local_inference: [
    "Local inference",
    "Pools, health checks, routing by replica load and supervision.",
  ],
  local_inference_gpu: [
    "GPU use",
    "Lets a pool use a GPU at all. Off: pools that ask for a GPU are blocked; CPU pools keep serving.",
  ],
  local_inference_metal: [
    "Metal backend",
    "Pools with gpu.mode metal: llama.cpp with Metal and MLX on Apple Silicon.",
  ],
  local_inference_nvidia: [
    "NVIDIA backend",
    "Pools with gpu.mode nvidia: vLLM or llama.cpp bound to NVIDIA GPUs.",
  ],
  local_inference_mig: [
    "MIG slices",
    "One replica bound to each NVIDIA MIG slice by its UUID.",
  ],
};

const stateLabels: Record<string, string> = {
  ready: "Ready",
  starting: "Starting",
  unhealthy: "Unhealthy",
  backoff: "Restarting",
  failed: "Failed",
  blocked: "Blocked",
  stopped: "Stopped",
  stopping: "Stopping",
};

export function replicaStateLabel(state: string): string {
  return stateLabels[state] || state;
}

// ok, wait or bad: how the state is coloured.
export function replicaStateTone(state: string): "ok" | "wait" | "bad" {
  if (state === "ready") return "ok";
  if (["starting", "stopping", "stopped", "backoff"].includes(state))
    return "wait";
  return "bad";
}

const reasons: Record<string, string> = {
  pending: "Waiting for the supervisor of this gateway process.",
  supervise_disabled:
    "local_inference.supervise is off in the gateway YAML, so this process starts no model server.",
  operator_stop: "Stopped by an operator on this gateway process.",
  operator_restart: "Restarting at an operator's request.",
  no_device:
    "No GPU or MIG slice is left for this replica. Add a device, lower replicas or allow share_device.",
  device_discovery_failed: "nvidia-smi could not list the host's devices.",
  port_in_use:
    "Another process already listens on this replica's port; the gateway did not start it.",
  weights_unavailable:
    "The weights are missing or resolve outside local_inference.model_dirs.",
  start_failed: "The model server could not be started.",
  exited: "The model server ended. It is restarted after a backoff.",
  ready_timeout:
    "It did not pass its health check within ready_timeout. It is restarted after a backoff.",
  unresponsive:
    "It stopped answering its health check. It is restarted after a backoff.",
  probe_failed: "The health check could not connect.",
  probe_status: "The health check answered with an error status.",
  restart_limit:
    "Restarted too often in the last hour. Fix the cause, then start it.",
  shutting_down: "The gateway is shutting down.",
};

// Why the replica is in its state, in words. A flag that is off is named.
export function replicaReason(replica: {
  state: string;
  reason?: string;
}): string {
  const reason = replica.reason || "";
  if (reason.startsWith("flag_off:"))
    return `The feature flag ${reason.slice(9)} is off.`;
  if (reasons[reason]) return reasons[reason];
  if (replica.state === "starting")
    return "Started; waiting for its first healthy check. It receives no traffic yet.";
  if (replica.state === "ready") return "";
  return reason;
}

export function replicaDevice(replica: LocalReplica): string {
  if (!replica.gpu && !replica.device) return "CPU";
  const d = replica.device;
  if (!d) return "GPU";
  if (d.kind === "metal") return "Apple GPU (Metal)";
  const kind = d.kind === "mig" ? "MIG slice" : "GPU";
  return `${kind} ${d.id}${d.profile ? ` (${d.profile})` : ""}`;
}

// What the operator may do with a replica in this state.
export function replicaActions(replica: LocalReplica): string[] {
  const supervised = replica.mode === "supervise";
  if (replica.desired === "stopped" || replica.state === "failed")
    return ["start"];
  return supervised ? ["stop", "restart"] : ["stop"];
}

export const actionLabels: Record<string, string> = {
  start: "Start",
  stop: "Stop",
  restart: "Restart",
};

export function emptyPool(): LocalPool {
  return { id: "", backend: "llama_cpp", mode: "register", model: "" };
}

function text(value: string | undefined): string | undefined {
  const v = (value || "").trim();
  return v || undefined;
}
function count(value: number | undefined): number | undefined {
  return value && Number.isFinite(value) && value > 0
    ? Math.trunc(value)
    : undefined;
}

// The pool as it is sent: only what applies to its mode, empty values left
// out so the server's defaults apply.
export function poolPayload(pool: LocalPool): LocalPool {
  const supervise = pool.mode === "supervise";
  const out: LocalPool = {
    id: pool.id.trim(),
    backend: pool.backend,
    mode: supervise ? "supervise" : "register",
    model: pool.model.trim(),
  };
  const alias = text(pool.alias);
  if (alias) out.alias = alias;
  if (pool.routing_strategy) out.routing_strategy = pool.routing_strategy;
  const gpuMode =
    pool.gpu?.mode && pool.gpu.mode !== "off" ? pool.gpu.mode : "";
  if (gpuMode) {
    out.gpu = { mode: gpuMode };
    if (pool.gpu?.share_device) out.gpu.share_device = true;
  }
  if (supervise) {
    out.weights = text(pool.weights);
    out.port_base = count(pool.port_base);
    out.replicas = count(pool.replicas);
    out.slots = count(pool.slots);
    out.context_tokens = count(pool.context_tokens);
    if (pool.backend === "vllm") out.image = text(pool.image);
    if (out.gpu) {
      const devices = (pool.gpu?.devices || [])
        .map((d) => d.trim())
        .filter(Boolean);
      if (devices.length && gpuMode === "nvidia") out.gpu.devices = devices;
      const fraction = pool.gpu?.memory_fraction;
      if (fraction && pool.backend === "vllm")
        out.gpu.memory_fraction = fraction;
    }
    if (pool.extra_args?.length) out.extra_args = pool.extra_args;
  } else {
    out.endpoints = (pool.endpoints || [])
      .map((e) => ({ url: e.url.trim(), device: text(e.device) }))
      .filter((e) => e.url)
      .map((e) => (e.device ? e : { url: e.url }));
    out.api_key_env = text(pool.api_key_env);
  }
  const health = {
    path: text(pool.health?.path),
    interval: text(pool.health?.interval),
    ready_timeout: text(pool.health?.ready_timeout),
    unhealthy_after: count(pool.health?.unhealthy_after),
  };
  if (Object.values(health).some((v) => v !== undefined)) out.health = health;
  const restart = {
    backoff: text(pool.restart?.backoff),
    max_per_hour: count(pool.restart?.max_per_hour),
  };
  if (supervise && Object.values(restart).some((v) => v !== undefined))
    out.restart = restart;
  if (supervise) out.stop_grace = text(pool.stop_grace);
  if (pool.scrape_metrics === false) out.scrape_metrics = false;
  if (pool.disabled) out.disabled = true;
  return JSON.parse(JSON.stringify(out)) as LocalPool;
}

// The configured pool behind a view row: the server's computed fields and
// the replica list are left out.
export function poolOfView(view: LocalPoolView): LocalPool {
  const {
    effective_mode: _mode,
    effective_routing_strategy: _strategy,
    required_flags: _required,
    missing_flags: _missing,
    warnings: _warnings,
    replica_status: _status,
    effective: _effective,
    metrics_path: _metrics,
    alias_state: _alias,
    ...pool
  } = view;
  return JSON.parse(JSON.stringify(pool)) as LocalPool;
}

// A short line for the pool header.
export function poolSummary(pool: {
  backend: string;
  effective_mode: string;
  model: string;
  alias?: string;
  alias_state?: string;
  effective_routing_strategy: string;
}): string {
  const backend =
    localBackends.find(([id]) => id === pool.backend)?.[1] || pool.backend;
  const mode =
    pool.effective_mode === "supervise"
      ? "started by the gateway"
      : "registered";
  const alias = pool.alias
    ? pool.alias_state === "declared_elsewhere"
      ? ` · alias ${pool.alias} is declared in the model catalog`
      : ` · alias ${pool.alias} (${pool.effective_routing_strategy})`
    : " · no generated alias";
  return `${backend} · ${mode} · model ${pool.model}${alias}`;
}
