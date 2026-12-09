---
title: "Graceful shutdown"
description: "Configure the same shutdown behavior in the binary, Docker, Compose, NPX or Kubernetes. Application durations belong in the behavior YAML; the orchestrator's..."
---

Configure the same shutdown behavior in the binary, Docker, Compose, NPX or Kubernetes. Application durations belong in the behavior YAML; the orchestrator's termination deadline remains a deployment setting.

- **Defaults:** a drain delay of `2s` (`10s` in a Kubernetes Pod) and a shutdown timeout of `130s`.
- **Stop it with one signal** (Ctrl+C or SIGTERM) and wait; a second one more than 1 second later forces the exit.
- **The shipped external grace period is 180 seconds** in Kubernetes and Compose.

```yaml
lifecycle:
  drain_delay: 10s
  shutdown_timeout: 130s
```

| Parameter | Default | Allowed values | Effect | Existing environment override |
| --- | --- | --- | --- | --- |
| `lifecycle.drain_delay` | `2s`; `10s` in a Kubernetes Pod | Duration string, `0s`–`30s` inclusive; `0s` turns the delay off | How long readiness stays 503 while every request is still served, before new operations are refused | `GATEWAY_DRAIN_DELAY` |
| `lifecycle.shutdown_timeout` | `130s` | Duration string, `1s`–`5m` inclusive | How long accepted requests may finish after the drain delay before the remaining HTTP connections close | `GATEWAY_SHUTDOWN_TIMEOUT` |

Both are read at startup: a change needs a restart or a rollout.

## How values are parsed and which one wins

Use YAML string scalars with Go duration syntax, including compound values such as `2m10s`.

- Plain `0s` and quoted `"0"` are valid zero strings; bare numeric scalars (`0`, `0.0`, `0e0`, `0x0`) are rejected consistently.
- Null/omitted values use the default. An explicit `0s` disables only the drain delay.
- A nonempty environment override wins over nonempty YAML, then the default applies; an empty override falls back.
- Explicit values retain their source even when equal to a default.
- Invalid YAML is rejected even when an override wins or the settings view is disabled.

`gateway validate` now checks both these YAML values and environment overrides before database/exporter startup; a failure at that stage is not an exported runtime event.

The refusals name the key and its range:

| Input | Message |
| --- | --- |
| A bare number, such as `drain_delay: 0` | `lifecycle durations must be YAML strings` |
| Not a duration, or out of range, in YAML or the environment | `lifecycle.drain_delay must be a duration between 0s and 30s` or `lifecycle.shutdown_timeout must be a duration between 1s and 5m0s` |

## Why the drain delay is longer in Kubernetes

The drain delay defaults to 10 seconds in a Kubernetes Pod, detected by the `KUBERNETES_SERVICE_HOST` variable the kubelet sets in every container, and to 2 seconds everywhere else.

A Pod's endpoint removal reaches each node's kube-proxy on its own schedule: on a three-zone GKE cluster, new connections kept reaching a terminating Pod for up to about 3.5 seconds after SIGTERM ([measured](/docs/operate/kubernetes-availability/#measured-on-a-multi-node-cluster)). Outside Kubernetes nothing has to propagate, and a longer delay would only slow a stop.

An explicit value, in YAML or the environment, wins in both places; the shipped profiles leave it out.

:::note[Kubernetes-hosted development environments]
The detection also matches the binary or the NPX package started inside a Kubernetes-hosted development environment (a cloud shell, a CI runner Pod), where a stop then takes up to 10 seconds; set `drain_delay` there if that matters.
:::

## What happens on termination

1. **On SIGTERM/SIGINT,** readiness becomes 503 and liveness remains 200, while **every request is still served normally** for the drain delay. Load balancers stop sending new traffic on their own schedule, and what still arrives in that window is answered, not refused.
2. **HTTP keep-alive turns off at the same moment:** idle client connections close at once, and every response from then on carries `Connection: close`, so a client's next request opens a new connection that a load balancer sends to a ready replica.
3. **When the delay ends,** new operations receive a correlated refusal (`503`, code `draining`), the listener closes and accepted requests may finish within the shutdown timeout.
4. **A timeout** closes remaining HTTP connections; an unfinished stream is not replayed or given a fabricated terminal event.

Background work (durable queues, batches, evaluation runs, live evaluation) does not wait for the delay: it stops claiming new items at SIGTERM, since it does not arrive through a load balancer.

### WebSockets, background work and cleanup order

Realtime WebSockets and background work retain their existing ownership and share the absolute drain-plus-shutdown deadline. HTTP shutdown alone does not wait for hijacked WebSockets. Their explicit wait remains before database teardown, so terminal usage proof and durable receipt settlement keep their existing rules.

Worker, cache-write, log-destination, tracer, database and log-exporter cleanup preserve their current order.

:::caution[Not a whole-process deadline]
Neither duration is a whole-process deadline or a promise to survive SIGKILL. A forced process exit can leave a receipt pending until its lease expires; existing [durable recovery](/docs/features/durable-usage/#recovery) then marks the unproven outcome indeterminate, without replay or automatic release of an unknown charge.
:::

## Stop it from a terminal or a process manager

Send **one** stop signal and wait. Ctrl+C (SIGINT) and SIGTERM both start the drain above, and the gateway exits 0 when it is done, about the drain delay later on an idle gateway (2 seconds outside Kubernetes). The drain's first log line, `gateway draining`, names the signal.

- **The same stop delivered twice drains once.** A signal that arrives within **1 second** of the first is ignored and logged at INFO as `gateway stop signal repeated, ignored`. This is what happens when a process manager signals every process of a group or cgroup and a wrapper around the gateway (the NPX launcher, `npm exec`) forwards its own copy as well. The window is fixed, not a setting.
- **A second Ctrl+C or SIGTERM more than 1 second after the first stops the gateway at once**, without waiting for the requests still running: their connections are cut, the gateway logs `gateway forced exit` at WARN and exits with 130 after SIGINT or 143 after SIGTERM. Use it only when you cannot wait.
- **Closing the terminal (SIGHUP)** stops the native binary at once, without the drain: the gateway itself drains only on SIGINT and SIGTERM. Started through NPX, the launcher turns the hangup into SIGTERM, so the gateway drains and then exits. To keep the gateway running after you close the terminal, start the native binary with `nohup`, or run either one under a process manager.
- **systemd:** the default `KillMode=control-group` drains, so you do not need to change it.
  - It sends SIGTERM to every process of the unit; under NPX the gateway gets it directly and again from the launcher, within the 1-second window, and drains once.
  - `KillMode=mixed` (SIGTERM to the main process only) drains the same way.
  - Set `TimeoutStopSec=` to at least the drain delay plus the shutdown timeout plus the [cleanup allowance](#size-the-external-grace-period) (180 seconds covers the defaults). systemd's own default of 90 seconds is shorter than the shutdown timeout, and when it expires systemd sends SIGKILL.
- **A SIGKILL of the NPX launcher alone or of its process group** (`timeout -k`, `kill -9 -<pgid>`, a test runner stopping its web server) also drains the gateway.
  - The launcher holds the far end of the gateway's lifeline, `GATEWAY_PARENT_LIFELINE_FD`, and its death closes it. The gateway logs `gateway parent launcher gone` and drains as on a first SIGTERM; a lifeline that closes during a drain already running changes nothing.
  - Since nobody asked for that drain, the first signal after it (a cleanup SIGTERM, say) is ignored like a repeat, and only a second one more than 1 second later forces the exit.
  - A SIGKILL sent to the gateway itself still ends it at once.

How the NPX launcher passes these signals on is in [binary and NPX](/docs/operate/deployment-modes/#binary-and-npx).

## Inspect the applied values

With the existing [`boot_settings_view` flag](/docs/operate/http-input-limits/#boot_settings_view-flag) (which requires `ui`) and configuration-read permissions, **Settings & sources → Lifecycle settings** shows two read-only applied/default/source rows. The administrative configuration API, `GET /api/v1/admin/config`, exposes them as the separate `infrastructure.lifecycle_settings` array:

```sh
curl -sS -b "$COOKIE_FILE" "$GATEWAY/api/v1/admin/config" | jq '.infrastructure.lifecycle_settings'
```

Each row has the known `key`, `group: lifecycle`, paired applied `value`/`source` or null, a documented `default` and `restart_required: true`. Sources are default, YAML or environment. The shutdown default may be formatted `2m10s`, equivalent to `130s`.

An uncaptured programmatic factory reports unavailable, not inferred settings. The startup log and administrative snapshot use the same once-captured values consumed by shutdown. Unrelated edits/replica refreshes preserve them; changes require a rollout.

The visibility flag hides this view without disabling drain/shutdown. No hot writer or extra permission is introduced. The three HTTP input-budget rows and startup healthcheck summary are independent. Access loss clears the page's prior snapshots until an authorized refresh succeeds.

## Size the external grace period

The shipped Kubernetes and Compose profiles use **180 seconds**, with the application defaults **10s/130s** in a Pod and **2s/130s** under Compose.

| Parameter | Where | Default | Allowed values | Effect |
| --- | --- | --- | --- | --- |
| `gateway.lifecycle.terminationGracePeriodSeconds` | Helm value | `180` | `15`–`400`, and at least drain + shutdown + 40 ([what Helm checks](#what-helm-checks)) | The Pod's `terminationGracePeriodSeconds`: when it expires, Kubernetes sends SIGKILL |
| `gateway.lifecycle.drainDelaySeconds` | Helm value | `null` | `null` or `0`–`30` | Legacy override, rendered as `GATEWAY_DRAIN_DELAY` |
| `gateway.lifecycle.shutdownTimeoutSeconds` | Helm value | `null` | `null` or `1`–`300` | Legacy override, rendered as `GATEWAY_SHUTDOWN_TIMEOUT` |
| `GATEWAY_STOP_GRACE_PERIOD` | Compose environment | `180s` | A Compose duration | The Compose `stop_grace_period` of the gateway service |

Helm's legacy `gateway.lifecycle.drainDelaySeconds` and `gateway.lifecycle.shutdownTimeoutSeconds` (rendered as `GATEWAY_DRAIN_DELAY` and `GATEWAY_SHUTDOWN_TIMEOUT`) default to null, so they do not mask YAML; an explicit integer, including drain zero, remains an environment override. Compose empty overrides and the base manifests also leave YAML/defaults in charge.

```yaml
gateway:
  lifecycle:
    terminationGracePeriodSeconds: 180
```

### What Helm checks

Helm validates known effective durations, adds them before rounding up to whole seconds, and requires at least that sum **plus a 40-second cleanup allowance** (180 seconds with the defaults in a Pod, 10 s + 130 s + 40 s).

The allowance covers the bounded cleanup windows that run one after another once drain and shutdown have elapsed, 38 seconds in the worst case:

| Cleanup window | Bound |
| --- | --- |
| Chat cache writes | 6s |
| Log destinations | 10s |
| Request events | 5s |
| Queued log records ([asynchronous log writes](/docs/features/observability/#asynchronous-log-writes)) | 2s |
| The final [OTLP metrics](/docs/features/observability/#otlp-metrics) snapshot | 2s |
| Traces | 5s |
| Logs | 5s |
| Spans still queued for the [span store](/docs/features/traces/) | 3s |

The remaining 2 seconds absorb scheduling and process exit.

If it fails: a grace period below that sum stops the render with `termination grace must cover selected lifecycle durations and 40s cleanup allowance`. Raise `gateway.lifecycle.terminationGracePeriodSeconds`, or shorten the lifecycle durations.

:::caution[Not an aggregate bounded-exit guarantee]
Worker and database waits are not bounded, so this is not an aggregate bounded-exit guarantee. Increase the outer grace for your workload and dependencies. A long stream still needs appropriate [stream clocks](/docs/features/stream-timeouts/) and a sufficient application shutdown timeout.
:::

### External ConfigMaps and Secrets

For an existing external ConfigMap, Helm cannot read its lifecycle YAML. It checks only explicit overrides and the permitted lower bounds of unknown fields; the rendered comment marks that limitation. You must align the real configuration and `gateway.lifecycle.terminationGracePeriodSeconds` yourself.

Likewise, Helm cannot inspect additional environment values from an external Secret. Configuration of an endpoint or grace value never provisions infrastructure or certifies the cluster's termination behavior.

### Compose and native process managers

Compose's `GATEWAY_STOP_GRACE_PERIOD` controls its external deadline. Native process managers need their own stop timeout. Kubernetes HTTP GET probes remain independent of the [standalone healthcheck target](/docs/reference/cli/#healthcheck). See [Kubernetes availability](/docs/operate/kubernetes-availability/#process-drain) for readiness propagation and workload placement.

## Validate a rollout

1. Run `gateway validate` with the intended configuration and overrides:

   ```sh
   GATEWAY_CONFIG=config/gateway.yaml gateway validate
   ```

   You should see: `configuration valid`, exit code 0.

   If it fails: the command exits 1 and prints `invalid configuration:` (a YAML value) or `invalid lifecycle configuration:` (an environment override), followed by one of the [refusals above](#how-values-are-parsed-and-which-one-wins).

2. Confirm the applied sources in the console/API ([inspect the applied values](#inspect-the-applied-values)).
3. In an isolated test, start a streaming request and send SIGTERM to the gateway process.
4. Observe readiness withdrawal and refusal of new operations.

   You should see: the log line `gateway draining` with the signal, the delay and the shutdown timeout; readiness answers 503 while liveness stays 200; after the delay, new operations get `503` with code `draining`.

5. Verify completion or cancellation and correlated terminal usage/receipt state.
6. Test WebSockets separately.

Retain logs without payloads or credentials, and remove only your own test resources.

The deterministic gate covers parsing, capture, privacy, clone/permission/flag behavior, controlled HTTP completion/cancellation, and actual Helm duration/grace conformance. Independent native gateway/PostgreSQL/browser/signal profiles complement these checks. Local validation does not certify every process manager, Kubernetes distribution, public provider or installed distribution artifact.
