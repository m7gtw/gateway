import assert from "node:assert/strict";
import test from "node:test";
import {
  poolOfView,
  poolPayload,
  poolSummary,
  replicaActions,
  replicaDevice,
  replicaReason,
  replicaStateTone,
} from "../src/localInference.ts";

// The console side of local_inference.
test("a supervised pool sends only what its mode uses", () => {
  assert.deepEqual(
    poolPayload({
      id: " qwen ",
      backend: "vllm",
      mode: "supervise",
      model: " qwen05 ",
      alias: "local-qwen",
      weights: "/models/qwen",
      replicas: 2,
      slots: 0,
      port_base: 8001,
      image: "registry.example/vllm@sha256:abc",
      gpu: {
        mode: "nvidia",
        devices: [" MIG-1 ", "", "MIG-2"],
        memory_fraction: 0.7,
      },
      endpoints: [{ url: "http://stale.example/v1" }],
      api_key_env: "STALE",
      health: { interval: " 5s ", unhealthy_after: 0 },
      restart: { max_per_hour: 4 },
      scrape_metrics: true,
    }),
    {
      id: "qwen",
      backend: "vllm",
      mode: "supervise",
      model: "qwen05",
      alias: "local-qwen",
      gpu: {
        mode: "nvidia",
        devices: ["MIG-1", "MIG-2"],
        memory_fraction: 0.7,
      },
      weights: "/models/qwen",
      port_base: 8001,
      replicas: 2,
      image: "registry.example/vllm@sha256:abc",
      health: { interval: "5s" },
      restart: { max_per_hour: 4 },
    },
  );
});

test("a registered pool sends its endpoints and no supervise field", () => {
  assert.deepEqual(
    poolPayload({
      id: "k8s",
      backend: "vllm",
      model: "qwen05",
      weights: "/models/ignored",
      replicas: 3,
      port_base: 9000,
      gpu: { mode: "off", share_device: true, devices: ["GPU-1"] },
      endpoints: [
        { url: " http://10.0.0.5:8000/v1 ", device: " MIG-1 " },
        { url: "" },
        { url: "http://10.0.0.6:8000/v1", device: "" },
      ],
      restart: { backoff: "5s" },
      scrape_metrics: false,
      disabled: true,
    }),
    {
      id: "k8s",
      backend: "vllm",
      mode: "register",
      model: "qwen05",
      endpoints: [
        { url: "http://10.0.0.5:8000/v1", device: "MIG-1" },
        { url: "http://10.0.0.6:8000/v1" },
      ],
      scrape_metrics: false,
      disabled: true,
    },
  );
});

test("extra arguments set in the YAML are kept on a save", () => {
  const sent = poolPayload({
    id: "a",
    backend: "llama_cpp",
    mode: "supervise",
    model: "m",
    weights: "/models/m.gguf",
    port_base: 14201,
    extra_args: ["-t", "8"],
  });
  assert.deepEqual(sent.extra_args, ["-t", "8"]);
});

test("the editor starts from the configured pool, not the computed view", () => {
  const pool = poolOfView({
    id: "qwen",
    backend: "llama_cpp",
    mode: "supervise",
    model: "qwen05",
    replicas: 3,
    effective_mode: "supervise",
    effective_routing_strategy: "least_busy",
    required_flags: ["local_inference"],
    missing_flags: [],
    warnings: [],
    replica_status: [],
    effective: { replicas: 3 },
    metrics_path: "/metrics",
    alias_state: "generated",
  });
  assert.deepEqual(pool, {
    id: "qwen",
    backend: "llama_cpp",
    mode: "supervise",
    model: "qwen05",
    replicas: 3,
  });
});

test("a replica's state is explained in words", () => {
  assert.equal(
    replicaReason({ state: "blocked", reason: "flag_off:local_inference_mig" }),
    "The feature flag local_inference_mig is off.",
  );
  assert.match(
    replicaReason({ state: "failed", reason: "restart_limit" }),
    /Restarted too often/,
  );
  assert.match(replicaReason({ state: "starting" }), /receives no traffic yet/);
  assert.equal(replicaReason({ state: "ready" }), "");
  assert.equal(
    replicaReason({ state: "blocked", reason: "something_new" }),
    "something_new",
  );
  assert.equal(replicaStateTone("ready"), "ok");
  assert.equal(replicaStateTone("backoff"), "wait");
  assert.equal(replicaStateTone("failed"), "bad");
});

test("device, actions and the pool line", () => {
  const base = {
    id: "p-r1",
    pool: "p",
    number: 1,
    backend: "vllm",
    mode: "supervise",
    base_url: "http://127.0.0.1:8001/v1",
    state: "ready",
    desired: "running",
    gpu: true,
    in_flight: 0,
    restarts_total: 0,
    restarts_last_hour: 0,
  };
  assert.equal(replicaDevice({ ...base, gpu: false }), "CPU");
  assert.equal(
    replicaDevice({ ...base, device: { id: "metal", kind: "metal" } }),
    "Apple GPU (Metal)",
  );
  assert.equal(
    replicaDevice({
      ...base,
      device: { id: "MIG-1", kind: "mig", profile: "1g.5gb" },
    }),
    "MIG slice MIG-1 (1g.5gb)",
  );
  assert.deepEqual(replicaActions(base), ["stop", "restart"]);
  assert.deepEqual(replicaActions({ ...base, mode: "register" }), ["stop"]);
  assert.deepEqual(replicaActions({ ...base, desired: "stopped" }), ["start"]);
  assert.deepEqual(replicaActions({ ...base, state: "failed" }), ["start"]);
  assert.equal(
    poolSummary({
      backend: "vllm",
      effective_mode: "register",
      model: "qwen05",
      alias: "local-qwen",
      alias_state: "generated",
      effective_routing_strategy: "least_busy",
    }),
    "vLLM · registered · model qwen05 · alias local-qwen (least_busy)",
  );
});
