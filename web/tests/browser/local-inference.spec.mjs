import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// The Local inference screen. Replica state, health, GPU or slice,
// load and restarts for every reader; start and stop behind
// local_inference:operate; the pool list behind local_inference:manage;
// nothing at all with the flag off.

const replica = (id, pool, number, more = {}) => ({
  id,
  pool,
  number,
  backend: "vllm",
  mode: "supervise",
  base_url: `http://127.0.0.1:800${number}/v1`,
  state: "ready",
  desired: "running",
  gpu: true,
  in_flight: 0,
  restarts_total: 0,
  restarts_last_hour: 0,
  circuit: "closed",
  ...more,
});

function view() {
  return {
    version: 7,
    enabled: true,
    flags: {
      local_inference: true,
      local_inference_gpu: true,
      local_inference_metal: false,
      local_inference_nvidia: true,
      local_inference_mig: true,
    },
    source: "yaml",
    declared: true,
    routing_strategies: true,
    metrics_scrape: true,
    scope: "process",
    boot: {
      supervise: true,
      runtimes: {
        llama_cpp: true,
        mlx: false,
        ollama: false,
        container: true,
        nvidia_smi: true,
      },
      model_dirs: ["/models"],
      container_images: ["registry.example/vllm@sha256:abc"],
    },
    limits: { max_pools: 16, max_replicas_per_pool: 16, max_replicas: 32 },
    pools: [
      {
        id: "qwen-mig",
        backend: "vllm",
        mode: "supervise",
        model: "qwen05",
        alias: "local-qwen",
        weights: "/models/qwen",
        replicas: 3,
        port_base: 8001,
        image: "registry.example/vllm@sha256:abc",
        gpu: { mode: "nvidia" },
        effective_mode: "supervise",
        effective_routing_strategy: "least_busy",
        required_flags: [
          "local_inference",
          "local_inference_gpu",
          "local_inference_nvidia",
        ],
        missing_flags: [],
        warnings: [],
        effective: { replicas: 3 },
        metrics_path: "/metrics",
        alias_state: "generated",
        replica_status: [
          replica("qwen-mig-r1", "qwen-mig", 1, {
            pid: 4101,
            container: "gateway-local-qwen-mig-r1",
            device: { id: "MIG-1111", kind: "mig", profile: "1g.5gb" },
            memory_fraction: 0.7,
            in_flight: 3,
            load: { requests_running: 3, requests_waiting: 1 },
            ready_at: "2026-11-24T12:00:00Z",
          }),
          replica("qwen-mig-r2", "qwen-mig", 2, {
            state: "backoff",
            reason: "exited",
            device: { id: "MIG-2222", kind: "mig", profile: "1g.5gb" },
            memory_fraction: 0.7,
            restarts_total: 2,
            restarts_last_hour: 2,
            last_exit: "exit status 1",
            last_output:
              "RuntimeError: NVML_SUCCESS == r INTERNAL ASSERT FAILED",
            circuit: "open",
          }),
          replica("qwen-mig-r3", "qwen-mig", 3, {
            state: "stopped",
            reason: "operator_stop",
            desired: "stopped",
            device: { id: "MIG-3333", kind: "mig", profile: "1g.5gb" },
          }),
        ],
      },
      {
        id: "shared",
        backend: "llama_cpp",
        mode: "supervise",
        model: "qwen05",
        weights: "/models/qwen.gguf",
        replicas: 2,
        port_base: 14201,
        gpu: { mode: "metal", share_device: true },
        extra_args: ["-t", "8"],
        effective_mode: "supervise",
        effective_routing_strategy: "ordered",
        required_flags: [
          "local_inference",
          "local_inference_gpu",
          "local_inference_metal",
        ],
        missing_flags: ["local_inference_metal"],
        warnings: [
          "share_device: several replicas share one GPU without MIG. The gain depends on load. One replica per GPU or MIG slice is the norm.",
        ],
        effective: { replicas: 2 },
        metrics_path: "/metrics",
        replica_status: [
          replica("shared-r1", "shared", 1, {
            backend: "llama_cpp",
            state: "blocked",
            reason: "flag_off:local_inference_metal",
            gpu: false,
          }),
        ],
      },
    ],
  };
}

async function open(
  page,
  viewport,
  { enabled = true, permissions = ["local_inference:read"] } = {},
) {
  await page.setViewportSize(viewport);
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.local_inference = enabled;
  config.permissions = [...(config.permissions || []), ...permissions];
  config.local_inference = {
    enabled,
    flags: view().flags,
    pools: 2,
    supervise: true,
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path, body: req.postDataJSON() });
      if (path === "/local-inference")
        return route.fulfill({ json: { ...view(), source: "console" } });
      return route.fulfill({ status: 202, json: { scope: "process" } });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/local-inference") data = view();
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await toggle.isVisible()) await toggle.click();
  return writes;
}

async function openPage(page) {
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Local inference", exact: true })
    .click();
  await expect(
    page.getByRole("heading", { name: "Local inference", exact: true }),
  ).toBeVisible();
}

for (const viewport of [
  { width: 1440, height: 1000 },
  { width: 390, height: 844 },
]) {
  test(`replicas show state, health, slice, load and restarts at ${viewport.width}px`, async ({
    page,
  }) => {
    const writes = await open(page, viewport, {
      permissions: ["local_inference:read", "local_inference:operate"],
    });
    await openPage(page);
    await page.getByRole("button", { name: "qwen-mig", exact: true }).click();
    const pool = page.getByRole("region", { name: "Pool qwen-mig" });
    await expect(
      pool.getByText(
        "vLLM · started by the gateway · model qwen05 · alias local-qwen (least_busy)",
      ),
    ).toBeVisible();
    const rows = pool.locator("tbody tr");
    await expect(rows).toHaveCount(3);
    await expect(rows.nth(0)).toContainText("Ready");
    await expect(rows.nth(0)).toContainText("MIG slice MIG-1111 (1g.5gb)");
    await expect(rows.nth(0)).toContainText("memory fraction 0.70");
    await expect(rows.nth(0)).toContainText("3 in flight here");
    await expect(rows.nth(0)).toContainText(
      "3 running · 1 waiting at its last scrape",
    );
    await expect(rows.nth(1)).toContainText("Restarting");
    await expect(rows.nth(1)).toContainText(
      "The model server ended. It is restarted after a backoff.",
    );
    await expect(rows.nth(1)).toContainText("2 total · 2 in the last hour");
    await expect(rows.nth(1)).toContainText("last end: exit status 1");
    await expect(rows.nth(1)).toContainText("NVML_SUCCESS == r INTERNAL");
    await expect(rows.nth(1)).toContainText("circuit open");
    await expect(rows.nth(2)).toContainText(
      "Stopped by an operator on this gateway process.",
    );

    // The pool whose flag is off says which, and carries its warning.
    await page.getByRole("button", { name: "shared", exact: true }).click();
    const shared = page.getByRole("region", { name: "Pool shared" });
    await expect(shared.getByRole("alert")).toContainText(
      "Blocked: turn on local_inference_metal",
    );
    await expect(shared).toContainText(
      "One replica per GPU or MIG slice is the norm.",
    );
    await expect(shared).toContainText(
      "The feature flag local_inference_metal is off.",
    );

    // The five flags, each with its own state.
    await page
      .getByText("Capabilities and host configuration", { exact: true })
      .click();
    const flags = page.getByRole("region", { name: "Capabilities" });
    await expect(flags.getByLabel("Metal backend: off")).toBeVisible();
    await expect(flags.getByLabel("MIG slices: on")).toBeVisible();
    await expect(page.getByRole("region", { name: "This host" })).toContainText(
      "llama_cpp, container, nvidia_smi",
    );

    // Actions follow the state: a running replica stops or restarts, a
    // stopped one starts.
    await page.getByRole("button", { name: "qwen-mig", exact: true }).click();
    await pool.getByRole("button", { name: "Manage qwen-mig-r1" }).click();
    await expect(
      page.getByRole("button", { name: "Start qwen-mig-r1", exact: true }),
    ).toHaveCount(0);
    await page
      .getByRole("button", { name: "Stop qwen-mig-r1", exact: true })
      .click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0]).toMatchObject({
      method: "POST",
      path: "/local-inference/pools/qwen-mig/replicas/1/stop",
    });
    await expect(page.getByRole("status")).toContainText(
      "Stop requested for qwen-mig-r1 on this gateway process.",
    );
    await pool.getByRole("button", { name: "Manage qwen-mig-r3" }).click();
    await page
      .getByRole("button", { name: "Start qwen-mig-r3", exact: true })
      .click();
    await expect.poll(() => writes.length).toBe(2);
    expect(writes[1].path).toBe(
      "/local-inference/pools/qwen-mig/replicas/3/start",
    );
    // Operate is not manage: no pool editor.
    await expect(formDialog(page, "Pool configuration")).toHaveCount(0);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });
}

test("a reader sees the replicas and no action", async ({ page }) => {
  await open(page, { width: 1440, height: 1000 });
  await openPage(page);
  await page.getByRole("button", { name: "qwen-mig", exact: true }).click();
  const pool = page.getByRole("region", { name: "Pool qwen-mig" });
  await expect(pool.locator("tbody tr")).toHaveCount(3);
  await expect(pool.getByRole("button")).toHaveCount(0);
  await expect(pool.getByRole("columnheader", { name: "Actions" })).toHaveCount(
    0,
  );
  await expect(formDialog(page, "Pool configuration")).toHaveCount(0);
});

for (const viewport of [
  { width: 1440, height: 1000 },
  { width: 390, height: 844 },
]) {
  test(`a manager edits the pools and saves the list at ${viewport.width}px`, async ({
    page,
  }) => {
    const writes = await open(page, viewport, {
      permissions: ["local_inference:read", "local_inference:manage"],
    });
    await openPage(page);
    const editor = formDialog(page, "Pool configuration");
    await page
      .getByRole("button", { name: "Manage qwen-mig", exact: true })
      .click();
    await page.getByRole("button", { name: "Edit pool", exact: true }).click();
    const form = editor.getByRole("form", { name: "Pool" });
    await expect(form.getByLabel("Pool ID")).toHaveValue("qwen-mig");
    await expect(form.getByLabel("Replicas", { exact: true })).toHaveValue("3");
    await expect(form.getByLabel("Container image")).toHaveValue(
      "registry.example/vllm@sha256:abc",
    );
    // The YAML's extra arguments are shown, never edited.
    await editor.getByRole("tab", { name: "shared" }).click();
    await expect(form).toContainText(
      "Extra arguments from the gateway YAML are kept",
    );
    // A new registered pool.
    await editor.getByRole("button", { name: "Add pool" }).click();
    await form.getByLabel("Pool ID").fill("k8s");
    await form.getByLabel("Backend").selectOption("vllm");
    await form.getByLabel("Served model name").fill("qwen05");
    await form.getByLabel("Generated alias (optional)").fill("local-k8s");
    await form.getByRole("button", { name: "Add endpoint" }).click();
    await form.getByLabel("Base URL").fill("http://10.0.0.5:8000/v1");
    await form.getByLabel("GPU or slice label (device)").fill("MIG-9999");
    await form
      .getByText("Health checks, metrics and state", { exact: true })
      .click();
    await form.getByLabel("Health check interval").fill("10s");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await editor.getByRole("button", { name: "Save pools" }).click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0]).toMatchObject({
      method: "PUT",
      path: "/local-inference",
    });
    expect(writes[0].body.version).toBe(7);
    expect(writes[0].body.pools).toHaveLength(3);
    expect(writes[0].body.pools[0]).toMatchObject({
      id: "qwen-mig",
      mode: "supervise",
      replicas: 3,
      gpu: { mode: "nvidia" },
    });
    expect(writes[0].body.pools[0].replica_status).toBeUndefined();
    expect(writes[0].body.pools[1].extra_args).toEqual(["-t", "8"]);
    expect(writes[0].body.pools[2]).toEqual({
      id: "k8s",
      backend: "vllm",
      mode: "register",
      model: "qwen05",
      alias: "local-k8s",
      endpoints: [{ url: "http://10.0.0.5:8000/v1", device: "MIG-9999" }],
      health: { interval: "10s" },
    });
    // Saved from the console: the list can be reverted to the YAML's.
    await page
      .getByText("Capabilities and host configuration", { exact: true })
      .click();
    await page.getByRole("button", { name: "Revert to YAML" }).click();
    await expect.poll(() => writes.length).toBe(2);
    expect(writes[1]).toMatchObject({
      method: "DELETE",
      path: "/local-inference",
      body: { version: 7 },
    });
  });
}

test("with the flag off the screen is not in the menu", async ({ page }) => {
  await open(page, { width: 1440, height: 1000 }, { enabled: false });
  await expect(
    page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Local inference", exact: true }),
  ).toHaveCount(0);
});

test("without the read permission the screen is not in the menu", async ({
  page,
}) => {
  await open(page, { width: 1440, height: 1000 }, { permissions: [] });
  await expect(
    page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Local inference", exact: true }),
  ).toHaveCount(0);
});
