---
title: "High availability on Kubernetes"
description: "For production, run several gateway replicas with autoscaling, a PodDisruptionBudget and spreading across nodes, and shut down each pod without dropping in-f..."
---

For production, run several gateway replicas with autoscaling, a PodDisruptionBudget and spreading across nodes, and shut down each pod without dropping in-flight requests. The high availability profile uses only generic Kubernetes APIs. The default installation still has a single replica.

- **Install it** with the [Helm values](#helm) or the [Kustomize component](#kustomize-component).
- **Each Pod drains** before it stops: 10 s of drain delay in a Pod, 130 s of shutdown, 180 s of external grace ([process drain](#process-drain)).
- **Scale on load** instead of CPU with [KEDA](#optional-keda).

## What the profile covers, and what it does not

**The profile covers the gateway.** The availability of PostgreSQL, the Collector, the ingress and across regions needs its own planning, and the profile must be validated on your cluster.

[Run on Kubernetes in production](/docs/operate/kubernetes-production/) is that plan, step by step: zones, a managed database in HA and its failover, Vault, NetworkPolicy, the load balancer, logs, alerts, upgrades and several regions, each with the values that were measured.

**HTTP input budgets come from the behavior YAML.** The base does not pin the read budget through an environment default; Helm leaves `gateway.httpReadTimeoutSeconds` unset by default and retains explicit overrides.

A timeout change needs a rollout; the safe settings view does not change HPA, replicas, termination grace or shutdown behavior. See [HTTP budgets](/docs/operate/http-input-limits/).

**Cluster probes are independent of the CLI healthcheck.** Kubernetes HTTP GET probes use their configured manifest paths and ports independently of `server.healthcheck_url`, which selects the binary's standalone probe. Changing the CLI target does not rewrite cluster probes or certify readiness. See [CLI healthcheck](/docs/reference/cli/#healthcheck).

## Helm

### Install the HA profile with Helm

1. Render the profile:

   ```bash
   helm template gateway deploy/helm/gateway \
     --namespace m7gtw \
     -f deploy/helm/gateway/values-ha.yaml
   ```

   You should see: the manifests on standard output, including a `HorizontalPodAutoscaler` (`autoscaling/v2`) and a `PodDisruptionBudget`, and a Deployment without `replicas`.

   If it fails: Helm stops with one of the messages in [what the chart refuses to render](#what-the-chart-refuses-to-render).

2. With the Secret and a shared PostgreSQL ready, apply it with `helm upgrade --install`, `--atomic --wait`, and a timeout that covers streams and drain, for example `--timeout 10m`:

   ```bash
   helm upgrade --install gateway deploy/helm/gateway \
     --namespace m7gtw \
     -f deploy/helm/gateway/values-ha.yaml \
     --atomic --wait --timeout 10m
   ```

   You should see: Helm reports the release as deployed. With `--atomic`, a release that does not become ready within the timeout is rolled back.

3. Check the autoscaler and the disruption budget:

   ```bash
   kubectl -n m7gtw get hpa,pdb
   ```

   You should see: the HPA with a minimum of 2 and a maximum of 6 replicas and a CPU target of 70%, and the PDB with `maxUnavailable` 1 and `ALLOWED DISRUPTIONS` 1 once two Pods are ready.

   If it fails:

   - **The HPA has no CPU reading:** HPA needs `metrics.k8s.io`, usually provided by Metrics Server; a Pod that has just started has no reading yet.
   - **Pods stay Pending:** with `DoNotSchedule`, the scheduler refuses a placement that breaks `maxSkew: 1` between eligible nodes; check the nodes and their free resources ([the profile needs enough nodes](#kustomize-component)).

### Helm values of the HA profile

The `HA profile` column is what `deploy/helm/gateway/values-ha.yaml` sets; an empty cell keeps the default.

| Parameter | Default | HA profile | Allowed values | Effect |
| --- | --- | --- | --- | --- |
| `replicaCount` | `1` | `2` | Integer, at least 1 | Fixed replicas when HPA is off |
| `autoscaling.enabled` | `false` | `true` | `true`, `false` | Renders an `autoscaling/v2` HPA; the Deployment stops declaring `replicas` so it does not compete with the autoscaler |
| `autoscaling.minReplicas` | `2` | `2` | `1`–`100` | Fewest replicas the HPA keeps |
| `autoscaling.maxReplicas` | `6` | `6` | `1`–`100`, at least `minReplicas` | Most replicas the HPA runs |
| `autoscaling.targetCPUUtilizationPercentage` | `70` | | `1`–`1000` or `null` | 70% by default and in the profile; depends on CPU requests and the cluster's metrics API. `null` drops the CPU metric |
| `autoscaling.targetMemoryUtilizationPercentage` | `null` (off) | | `1`–`1000` or `null` | Adds a memory metric beside CPU, against `resources.requests.memory` |
| `autoscaling.scaleDownStabilizationSeconds` | `300` | | `0`–`3600` | Scale-down stabilization window of the HPA |
| `podDisruptionBudget.enabled` | `false` | `true` | `true`, `false` | Renders the PDB; requires a minimum of two replicas |
| `podDisruptionBudget.maxUnavailable` | `1` | `1` | `0`–`99` or `null`; below the minimum replicas | The profile tolerates one voluntary disruption |
| `podDisruptionBudget.minAvailable` | `null` | | `1`–`99` or `null`; below the minimum replicas | Set it, together with `maxUnavailable: null`, to state how many Pods must stay instead of how many may go |
| `rollout.maxSurge` | `1` | | `1`–`10` | Extra Pods during an update; an update needs capacity for the additional pod |
| `rollout.maxUnavailable` | `0` | | `0`–`99` | Pods an update may take down before their replacements are ready |
| `rollout.minReadySeconds` | `5` | | `0`–`300` | How long a new Pod must stay ready before the rollout counts it and moves on |
| `topologySpread.enabled` | `false` | `true` | `true`, `false` | Spreads the Pods by hostname |
| `topologySpread.whenUnsatisfiable` | `ScheduleAnyway` | `DoNotSchedule` | `ScheduleAnyway`, `DoNotSchedule` | `DoNotSchedule` requires enough eligible nodes |
| `topologySpread.maxSkew` | `1` | | `1`–`10` | The largest difference in gateway Pods between two nodes the scheduler accepts |
| `metrics.serviceAnnotations` | `false` | `true` | `true`, `false` | Annotates `/metrics` for scraping; does not install Prometheus or enable its flag in the application |
| `gateway.lifecycle.terminationGracePeriodSeconds` | `180` | | `15`–`400`, at least drain + shutdown + 40 | Drain, HTTP deadline and termination period aligned ([external grace](/docs/operate/shutdown/#size-the-external-grace-period)) |

### What the chart refuses to render

The schema validates the values, and the template rejects:

- an inverted HPA;
- an HPA with neither metric;
- a metric without its resource request;
- an invalid PDB;
- a grace period below the known selected lifecycle durations plus the 40-second cleanup allowance (external configuration remains the operator's responsibility).

| Refusal | Message |
| --- | --- |
| Inverted HPA | `autoscaling.maxReplicas must be >= minReplicas` |
| HPA with neither metric | `autoscaling needs targetCPUUtilizationPercentage, targetMemoryUtilizationPercentage or both` |
| CPU target without its request | `autoscaling requires resources.requests.cpu` |
| Memory target without its request | `autoscaling.targetMemoryUtilizationPercentage requires resources.requests.memory` |
| Both PDB fields set | `podDisruptionBudget.minAvailable and podDisruptionBudget.maxUnavailable are mutually exclusive: set podDisruptionBudget.maxUnavailable=null to use minAvailable` |
| Neither PDB field set | `podDisruptionBudget needs maxUnavailable or minAvailable` |
| PDB with fewer than two replicas | `PDB requires at least two replicas` |
| `maxUnavailable` at or above the minimum replicas | `PDB requires at least two replicas and maxUnavailable below the minimum` |
| `minAvailable` at or above the minimum replicas | `podDisruptionBudget.minAvailable must be below the minimum replicas, or no Pod can ever be evicted` |
| Grace period too short | `termination grace must cover selected lifecycle durations and 40s cleanup allowance` |
| KEDA and the HPA together | `keda.enabled and autoscaling.enabled are mutually exclusive` |
| KEDA without Prometheus | `keda.prometheus.serverAddress is required` |
| Inverted KEDA bounds | `keda.minReplicas must not exceed keda.maxReplicas` |

HPA needs `metrics.k8s.io`, usually provided by Metrics Server. Its CPU-based control does not reflect queue size or upstream latency; see the [official HPA documentation](https://kubernetes.io/docs/concepts/workloads/autoscaling/horizontal-pod-autoscale/).

### Memory as a second HPA metric

```yaml
autoscaling:
  enabled: true
  targetCPUUtilizationPercentage: 70
  targetMemoryUtilizationPercentage: 80
```

With both targets the HPA computes a replica count for each and applies the larger one, so memory can only add replicas that CPU would not.

**Memory falls late after a peak.** A gateway's memory follows in-flight streams, request bodies and caches rather than request rate, and Go returns freed memory to the operating system slowly. The scale-down stabilization window (`scaleDownStabilizationSeconds`, 300 s) absorbs that.

Use memory as a backstop against a replica approaching its limit, and keep CPU (or [KEDA](#optional-keda) on load) as the scaling signal.

The rules the chart applies to the two targets:

- Setting `targetCPUUtilizationPercentage: null` with a memory target leaves memory as the only metric.
- Setting both to `null` is refused.
- Each metric needs its request (`resources.requests.cpu` or `.memory`), because utilization is a share of the request. The chart refuses the release otherwise instead of rendering an HPA that never scales.

**Tested on 2026-11-08 with metrics-server:**

- Both metrics rendered.
- The HPA held two replicas from the memory reading (29% of the 96 Mi request against an 80% target) while the CPU reading was still pending for a Pod that had just started.
- Three minutes later it read both (CPU 1%, memory 18%).

### PodDisruptionBudget with `minAvailable`

```yaml
podDisruptionBudget:
  enabled: true
  maxUnavailable: null   # the PodDisruptionBudget API takes one of the two
  minAvailable: 1
```

`maxUnavailable: 1` stays the default, so existing values render the same PDB. Which of the two to set:

| Value | Suits |
| --- | --- |
| `minAvailable` | A fixed floor ("never fewer than two serving Pods") whatever the HPA has scaled to |
| `maxUnavailable` | A fixed disruption size as the fleet grows |

Setting both is refused with a message that names `maxUnavailable: null`, and so is setting neither.

:::caution[A floor at the minimum replica count blocks node drains]
`minAvailable` must stay below the minimum replica count (`replicaCount`, or `autoscaling.minReplicas` with the HPA): otherwise no Pod can ever be evicted, and every node drain blocks.
:::

**Tested on 2026-11-08 with two replicas and `minAvailable: 1`:**

1. The first eviction was accepted.
2. The second, while the replacement was starting, was refused with 429 (`Cannot evict pod as it would violate the pod's disruption budget`).
3. `ALLOWED DISRUPTIONS` returned to 1 once the replacement was ready.

**What a PDB does not do.** A PDB covers voluntary disruptions through the eviction mechanism; it does not prevent node failure or determine availability during a rolling update. The Deployment strategy is separate, as described in [disruptions in Kubernetes](https://kubernetes.io/docs/concepts/workloads/pods/disruptions/).

## Kustomize component

1. In the environment's root `kustomization.yaml`, add:

   ```yaml
   components:
     - deploy/profiles/ha
   ```

2. Apply the namespace once, then the root, from the root's directory:

   ```sh
   kubectl apply -f deploy/base/namespace.yaml
   kubectl apply -k .
   ```

3. Check the objects the component adds:

   ```sh
   kubectl -n m7gtw get hpa,pdb
   ```

   You should see: the HPA `m7gtw` with a minimum of 2 and a maximum of 6 replicas on a 70% CPU target, and the PDB `m7gtw` with `maxUnavailable` 1.

The directory is a **Component**, not a standalone installation (`kubectl apply -k deploy/profiles/ha` does not work on its own). The component:

- preserves the base's hashed ConfigMap;
- adds the HPA and PDB;
- removes `replicas` from the Deployment;
- spreads the pods by hostname.

:::note[The profile needs enough nodes]
The profile does not work around a lack of nodes or resources. In a single-node environment, the operator can use the development base or adjust spreading explicitly; two replicas on the same node offer no tolerance to losing that node.
:::

## Process drain

All modes consume the same [lifecycle YAML, precedence and applied-source contract](/docs/operate/shutdown/).

| Duration | Parameter | Default |
| --- | --- | --- |
| Drain delay | `lifecycle.drain_delay` | 10s in a Pod (2s elsewhere) |
| Shutdown | `lifecycle.shutdown_timeout` | 130s |
| External grace (base, Compose, Helm) | `gateway.lifecycle.terminationGracePeriodSeconds` in Helm, `GATEWAY_STOP_GRACE_PERIOD` in Compose | 180s |

- **Helm:** legacy Helm seconds are optional explicit overrides, with null defaults so YAML can apply. The chart checks known durations plus 40s cleanup allowance, not an aggregate process-exit guarantee; an external ConfigMap/Secret needs operator alignment.
- **Compose** exposes `GATEWAY_STOP_GRACE_PERIOD`.
- **NPX on macOS and Linux:** the wrapper runs the binary in a process group of its own, forwards each signal it receives once (SIGHUP as SIGTERM) and waits for it. The binary ignores a repeated signal within 1 second of the first, so a stop delivered to both drains once.
- **NPX on Windows:** the console delivers Ctrl+C and Ctrl+Break to the binary itself, so the wrapper only waits ([stopping it](/docs/operate/shutdown/#stop-it-from-a-terminal-or-a-process-manager)).

### Why readiness does not check PostgreSQL

**Readiness never depends on PostgreSQL**, by design:

- **The database is shared.** When it is down, every replica is equally unable to serve, so taking them out of the Service would leave no endpoint.
- **What clients would lose:** the gateway's own fast `503` with a `request_id`, in exchange for a load-balancer error. The request log, the metrics and the console would go dark too.
- **During the outage:** managed-key calls answer `503` and recover by themselves when the database returns.
- **Liveness never checks the database either.** Restarting every Pod cannot fix a database.
- **A stale configuration does not withdraw readiness either.** A replica that has not heard from the database for 30 s may be missing an emergency stop or a revocation. It answers its data plane (`/v1`, `/v1beta`, `/a2a`, `/ag-ui`) with `503 stale_config` and `Retry-After` itself, and serves again after one successful refresh ([the configuration sync](/docs/operate/managed-postgres/#the-configuration-sync-between-replicas)).
- **Why not withdraw readiness for it:** in a database outage every replica is stale at once, so the load balancer would have no endpoint. This way clients keep getting the gateway's `503`, not connection errors.
- **The tradeoff:** one replica cut off from a database its peers still reach answers `503` to its share of the traffic rather than leaving the Service. Alert on `gateway_control_stale`. A refresh the database answered but the replica refused (`gateway_control_refresh_rejected`) is not an outage and refuses nothing.
- **During the boot** nothing listens until the database steps are done: a replica retrying a slow or lost database within `startup_timeout` is not ready, and is not restarted for it as long as the `startupProbe` allows that long.

Alert on `gateway_database_up` instead. Each `/metrics` scrape pings PostgreSQL once, bounded by `storage.database.acquire_timeout`, and reports `1` or `0`, plus `gateway_database_ping_seconds`:

```yaml
- alert: GatewayDatabaseDown
  expr: gateway_database_up == 0
  for: 2m
```

This rule ships in `deploy/observability/alert-rules.yml` with the other [alert rules](/docs/features/observability/#alert-rules) (open circuit, provider error rate and latency, usage write, secret manager and OTLP failures).

- **The bundled Prometheus** loads them.
- **With the Prometheus Operator,** set `serviceMonitor.enabled` and `serviceMonitor.alertRules` in the Helm chart to get them as a `PrometheusRule`.

:::tip[Page from this rule]
The gateway's own [operational events](/docs/features/alerting/#operational-events) cannot deliver `database_down` during the outage, because their outbox is in PostgreSQL: page from this rule.
:::

### What happens at SIGTERM

On SIGTERM/SIGINT, in order:

1. **Readiness switches to 503 and liveness stays 200**, while every request is still served for the drain delay. kube-proxy on each node stops sending new connections when the endpoint removal reaches it, and what arrives before that is answered.
2. **HTTP keep-alive turns off at the same time.** Idle client connections close and every later response carries `Connection: close`, so a client reconnects through the Service to a ready replica.
3. **When the delay ends,** new operations get a correlatable 503 (`draining`), the listener closes and the HTTP server waits for accepted handlers.
4. **The main function waits for Shutdown to finish before** closing synchronization, the remaining connections, the database or exporters. That way, nothing is closed while a response is still going out.

There is no public endpoint to start a drain.

### Background work during a drain

Background work stops at SIGTERM, without waiting for the drain delay (it does not arrive through the Service, so there is nothing to wait for):

- Batches and evaluation runs stop sending new items.
- Durable queues and live-evaluation rules stop claiming jobs.
- Items already sent finish (their in-process calls are admitted like the request that started them) within the same deadline; past it they are cancelled and stay pending.
- The replica then releases their lease, so another replica resumes them; nothing is marked failed by the drain.
- Capture writes still in flight are awaited too.

### What the drain does not promise

The default deadline covers the current two-minute request budget. When it expires, connections are closed and the process logs a forced shutdown.

:::caution[Limits of the drain]
There is no promise to complete streams longer than the deadlines, to survive SIGKILL or to recover jobs.
:::

Endpoint/Load Balancer behavior and readiness propagation depend on the environment, as described in the [pod lifecycle](https://kubernetes.io/docs/concepts/workloads/pods/pod-lifecycle/).

### Measured on a multi-node cluster

On 2026-11-20, the setup was:

- GKE 1.36.4 with one node per zone in three zones;
- three replicas behind a ClusterIP Service;
- a client sending 20 requests per second over keep-alive connections (a quarter of them streams).

| Disruption | Build, `drain_delay` | Sent | `503 draining` | Failed |
| --- | --- | --- | --- | --- |
| Rolling upgrade | before the fix, 2 s | 2,060 | 67 | 5 refused connections |
| Rolling restart | before the fix, 10 s | 1,120 | 430 (every request of the client for about 10 s) | 0 |
| Rolling restart | with keep-alive off at drain, 10 s | 1,100 | 9 | 0 |
| Rolling restart | with keep-alive off at drain, 2 s | 900 | 10 | 1 refused connection |
| Pod deleted (`kubectl delete pod`) | with the fix, 2 s | 540 | 0 | 0 |
| Node drained (`kubectl drain`) | with the fix, 2 s | 1,040 | 0 | 0 |
| Rolling restart (Kustomize) | serving through the delay, 10 s default in a Pod | 920 | 0 | 0 |
| Pod deleted (Kustomize) | serving through the delay, 10 s | 660 | 0 | 0 |
| Node drained (Kustomize) | serving through the delay, 10 s | 3,560 | 0 | 0 |

**The last three rows** are the follow-up on a fresh cluster of the same shape, deployed with the root Kustomization and its `ha` component (image `157d991d`): readiness withdrawn at SIGTERM while requests are still served, admission stopped only when the 10 s delay ends.

The Pod deleted in that run logged its 10 s delay and answered 7 requests with `200` after SIGTERM, the ones the first rows refused.

Before that change:

- **The remaining `503 draining`** (about 1% during a rolling restart) are requests on new connections that kube-proxy still sent to a terminating Pod before its endpoint removal reached every node.
  - Each gets one refusal and closes, and the client's next request reaches a ready replica.
  - They are the documented refusal, with `request_id`; the official OpenAI and Anthropic SDKs retry a 503 by default.
- **A refused connection** happens when the drain delay ends, and the listener closes, before every node has removed the endpoint. On this cluster the refusals of a draining Pod kept arriving for up to about 3.5 s after SIGTERM, so 2 s was short and 10 s left none.

**What to set on a multi-node cluster:**

- Set `lifecycle.drain_delay` above your measured endpoint propagation (5–10 s is typical); with keep-alive off at drain, a longer delay no longer costs extra refusals.
- Keep `terminationGracePeriodSeconds` at or above drain + shutdown + 40 s (Helm checks it).

## Shared state and updates

**Shared by every replica.** All replicas must point to the same PostgreSQL and the same external Secret references, including the session signing key and the master encryption key. The profile does not generate or rotate these secrets.

Overrides and versions stay under the existing control; authentication, RPM and team policies do not switch to local state because of the HPA. There is a synchronization window for configuration snapshots, which needs to be measured in your environment.

**Per process.** Weighted sequences, queues and counters remain **per process**; circuits are per process unless `shared_circuit_breaker` shares them through PostgreSQL (see below). Autoscaling can multiply local capacity; it is not the same as a global provider limit.

PostgreSQL, the Collector, Ingress and storage need their own operational profiles.

**The console during a rollout.** The console is a self-contained package: the HTML carries the JavaScript and CSS from the image itself. Navigating does not require fetching files from another pod, so replicas of different versions during a rollout do not break open pages.

## Optional KEDA

The chart creates a `ScaledObject` with `keda.enabled=true` and `keda.prometheus.serverAddress` (default trigger: `sum(gateway_http_inflight)` per Pod, threshold `"20"`).

- **Exclusive with the HPA.** It is mutually exclusive with `autoscaling.enabled` and removes `replicas` from the Deployment.
- **Requirements.** It requires KEDA installed and `metrics_endpoint` being scraped.
- **Scale to zero.** `minReplicas: 0` is accepted, but the first request after idling waits for the cold start.
- **Scale before admission is full.** Each replica admits up to `network.max_inflight_requests` concurrent inferences; scale before that, because a rising `gateway_inference_rejections_total` means 503s for clients.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `keda.enabled` | `false` | `true`, `false`; not with `autoscaling.enabled` | Renders the `ScaledObject` |
| `keda.minReplicas` | `2` | `0`–`100`, at most `maxReplicas` | Fewest replicas; `0` allows scaling to zero with a cold start |
| `keda.maxReplicas` | `10` | `1`–`100` | Most replicas KEDA may run |
| `keda.pollingInterval` | `15` | `5`–`300` | Seconds between two queries of the trigger |
| `keda.cooldownPeriod` | `300` | `30`–`3600` | Seconds after the last active trigger before scaling down to `minReplicas` |
| `keda.prometheus.serverAddress` | required (empty) | An `http://` or `https://` URL | Address of the Prometheus that scrapes the gateway's `/metrics` |
| `keda.prometheus.query` | `sum(gateway_http_inflight{app_kubernetes_io_name="gateway"})` | PromQL, 1–1024 characters | The PromQL whose value drives the scale |
| `keda.prometheus.threshold` | `"20"` | A decimal number as a string, such as `"20"` or `"0.5"` | Target value of the query per replica, as a string |

KEDA owns the replica count when on: with a PodDisruptionBudget, a `keda.minReplicas` lower than `replicaCount` is the minimum the PDB checks use, so `keda.minReplicas: 0` or `1` with a PDB is refused (`PDB requires at least two replicas`).

### Scaling on tokens per second

In-flight requests are a coarse proxy for LLM load: one long stream and one short completion count the same.

With `metrics_endpoint`, `gateway_tokens_total{type="output"}` counts the output tokens providers reported, per replica, so the trigger can follow generation throughput instead ([inference series](/docs/features/observability/#inference-series)):

```yaml
keda:
  enabled: true
  prometheus:
    serverAddress: http://prometheus.monitoring:9090
    query: sum(rate(gateway_tokens_total{type="output",app_kubernetes_io_name="gateway"}[2m]))
    threshold: "400" # output tokens per second per replica; measure yours
```

**Pick the threshold from your own load:** output tokens per second that one replica sustains before `gateway_inference_rejections_total` or p95 `gateway_time_to_first_token_seconds` rise.

**Streams without usage add no tokens.** A stream without known usage (`stream_usage` off and no usage in the provider's stream) adds no tokens, so keep an in-flight trigger as well when such traffic matters. The chart's `keda.prometheus` takes one query, so a second trigger needs your own `ScaledObject` (the `deploy/profiles/keda` component is a starting point).

:::note[Replicas do not raise a provider's limit]
The gateway does not proxy the provider's own capacity: scaling replicas does not raise a provider's rate limit.
:::

### KEDA with Kustomize

With Kustomize, use the `deploy/profiles/keda` component (instead of `deploy/profiles/ha`, which already includes an HPA): it adds the `ScaledObject` and removes `replicas` from the Deployment. Set `serverAddress` to the Prometheus that scrapes the gateway's `/metrics`.

## See also

- [Run on Kubernetes in production](/docs/operate/kubernetes-production/).
- [Operations on Kubernetes](/docs/operate/operations/).
- [Deployment modes](/docs/operate/deployment-modes/).
- [Weights and capacity per target](/docs/features/routing-and-admission/) and [destination health and circuit state](/docs/features/resilience/): local by default, optionally shared through PostgreSQL.
