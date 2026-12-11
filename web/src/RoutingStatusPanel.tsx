import {
  LatencyRoutingStatus,
  validLatencyStatus,
  type LatencyAliasStatus,
} from "./LatencyRoutingStatus";
import { useEffect, useState } from "react";
import { api, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";
import { routingTargetNote } from "./requestOutcome";
import {
  AdaptiveRoutingStatus,
  type AdaptiveAliasStatus,
} from "./AdaptiveRoutingStatus";
import {
  AffinityRoutingStatus,
  type AffinityAliasStatus,
} from "./AffinityRoutingStatus";
import {
  SharedRoutingStateStatus,
  type SharedRoutingState,
} from "./SharedRoutingStateStatus";
import {
  CanaryRoutingStatus,
  type CanaryAliasStatus,
} from "./CanaryRoutingStatus";

import {
  TrajectoryRoutingStatus,
  type TrajectoryAliasStatus,
} from "./TrajectoryRoutingStatus";
import {
  SessionHoldStatus,
  type SessionHoldAliasStatus,
} from "./ModelSessionHoldFields";

type RoutingStatus = {
  session_holds?: SessionHoldAliasStatus[];
  trajectory?: TrajectoryAliasStatus[];
  latency?: LatencyAliasStatus[];
  adaptive?: AdaptiveAliasStatus[];
  affinity?: AffinityAliasStatus[];
  canary?: CanaryAliasStatus[];
  shared_state?: SharedRoutingState;
  scope: "process";
  process_instance_id: string;
  observed_at: string;
  aliases: {
    alias: string;
    strategy: string;
    responses_ordered: boolean;
    targets: {
      index: number;
      provider_id: string;
      model_id: string;
      weight: number;
      selected: number;
      // Requests in flight to the target's destination; least_busy only.
      in_flight?: number;
    }[];
  }[];
  destinations: {
    destination_id: string;
    provider_id: string;
    model_id: string;
    retired: boolean;
    observed?: boolean;
    max_concurrency: number;
    queue_capacity: number;
    queue_timeout_ms: number;
    in_flight: number;
    remote_in_flight?: number;
    queued: number;
    counters: {
      admitted: number;
      overflow: number;
      displaced?: number;
      timeouts: number;
      canceled: number;
      removed: number;
    };
    /** Tenant fairness (admission_fairness). */
    fairness_by?: "team" | "organization";
    tenants?: {
      tenant: string;
      weight: number;
      queued: number;
      admitted: number;
      overflow: number;
      displaced: number;
      timeouts: number;
      wait_max_ms: number;
    }[];
  }[];
  totals: {
    in_flight: number;
    queued: number;
    overflow: number;
    timeouts: number;
    canceled: number;
  };
};

export function RoutingStatusPanel({ config }: { config: Config }) {
  const [data, setData] = useState<RoutingStatus | null>(null);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [revision, setRevision] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    let active = true;
    setLoading(true);
    setError("");
    void api<RoutingStatus>("/routing-status", { signal: controller.signal })
      .then((value) => {
        if (
          !value ||
          value.scope !== "process" ||
          !validLatencyStatus(value.latency) ||
          typeof value.process_instance_id !== "string" ||
          !Number.isFinite(Date.parse(value.observed_at)) ||
          !Array.isArray(value.aliases) ||
          value.aliases.length > 4096 ||
          !Array.isArray(value.destinations) ||
          value.destinations.length > 4096 ||
          !value.totals ||
          !Number.isFinite(value.totals.in_flight) ||
          !Number.isFinite(value.totals.queued) ||
          value.aliases.some(
            (alias) =>
              !alias ||
              typeof alias.alias !== "string" ||
              typeof alias.strategy !== "string" ||
              !Array.isArray(alias.targets) ||
              alias.targets.some(
                (target) =>
                  !target ||
                  typeof target.provider_id !== "string" ||
                  typeof target.model_id !== "string" ||
                  !Number.isFinite(target.weight) ||
                  !Number.isFinite(target.selected),
              ),
          ) ||
          value.destinations.some(
            (destination) =>
              !destination ||
              typeof destination.provider_id !== "string" ||
              typeof destination.model_id !== "string" ||
              !destination.counters ||
              !Number.isFinite(destination.max_concurrency) ||
              !Number.isFinite(destination.in_flight) ||
              !Number.isFinite(destination.queued),
          )
        ) {
          throw new Error("Invalid process status response");
        }
        if (active) setData(value);
      })
      .catch((e: Error) => {
        if (active) {
          setError(e.message);
          setData(null);
        }
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
      controller.abort();
    };
  }, [config.version, revision]);
  return (
    <InsightPanel
      title="Routing & destination capacity"
      description="Weights, passive header latency, queues and slots observed by the process answering this request. Capacity totals cover limited destinations only. Replicas have independent counters and capacity; FIFO is per destination, not fairness between tenants."
      action="Refresh routing status"
      loading={loading}
      onRefresh={() => setRevision((v) => v + 1)}
    >
      {error && <p role="alert">Routing status unavailable: {error}</p>}
      {data && (
        <>
          <p className="feature-help">
            Process {data.process_instance_id} · observed{" "}
            {new Date(data.observed_at).toLocaleString()} ·{" "}
            {data.totals.in_flight} active · {data.totals.queued} queued ·{" "}
            {data.totals.overflow} overflow · {data.totals.timeouts} timeouts
          </p>
          <div className="settings-list">
            {data.aliases.map((alias) => (
              <div className="setting-row" key={alias.alias}>
                <div>
                  <strong>{alias.alias}</strong>
                  <small>
                    {alias.strategy.replaceAll("_", " ")}
                    {alias.responses_ordered
                      ? " · Responses remains ordered"
                      : ""}
                  </small>
                  {alias.targets.map((target) => (
                    <small key={target.index}>
                      {target.provider_id} / {target.model_id}
                      {alias.strategy === "smooth_weighted"
                        ? ` · weight ${target.weight}`
                        : ""}
                      {` · ${routingTargetNote(alias.strategy, target)}`}
                    </small>
                  ))}
                </div>
              </div>
            ))}
          </div>
          {config.features.latency_routing && (
            <LatencyRoutingStatus items={data.latency || []} />
          )}
          {config.features.adaptive_routing && (
            <AdaptiveRoutingStatus
              items={Array.isArray(data.adaptive) ? data.adaptive : []}
            />
          )}
          {config.features.shared_routing_state && (
            <SharedRoutingStateStatus state={data.shared_state} />
          )}
          {config.features.routing_affinity && (
            <AffinityRoutingStatus
              items={Array.isArray(data.affinity) ? data.affinity : []}
            />
          )}
          {config.features.tool_aware_routing && (
            <TrajectoryRoutingStatus
              items={Array.isArray(data.trajectory) ? data.trajectory : []}
            />
          )}
          {config.features.auto_route_session_hold && (
            <SessionHoldStatus
              items={
                Array.isArray(data.session_holds) ? data.session_holds : []
              }
            />
          )}
          {config.features.canary_routing && (
            <CanaryRoutingStatus
              items={Array.isArray(data.canary) ? data.canary : []}
            />
          )}
          {!data.destinations.length && (
            <p className="list-empty">
              No limited destination observed in this process yet.
            </p>
          )}
          <div className="settings-list">
            {data.destinations.map((destination) => (
              <div className="setting-row" key={destination.destination_id}>
                <div>
                  <strong>
                    {destination.provider_id} / {destination.model_id}
                    {destination.retired
                      ? " · Draining removed configuration"
                      : ""}
                  </strong>
                  {!destination.observed && (
                    <small>
                      Configured ceiling; no admissions observed in this
                      process.
                    </small>
                  )}
                  <small>
                    {destination.in_flight}/{destination.max_concurrency} active
                    {destination.remote_in_flight
                      ? ` (+${destination.remote_in_flight} on other replicas)`
                      : ""}{" "}
                    · {destination.queued}/{destination.queue_capacity} queued ·
                    wait limit {destination.queue_timeout_ms}ms
                  </small>
                  <small>
                    {destination.counters.admitted} admissions ·{" "}
                    {destination.counters.overflow} overflow ·{" "}
                    {destination.counters.timeouts} timeouts ·{" "}
                    {destination.counters.canceled} cancellations
                    {destination.fairness_by
                      ? ` · ${destination.counters.displaced ?? 0} displaced`
                      : ""}
                  </small>
                  {destination.fairness_by && (
                    <small>
                      Fair by {destination.fairness_by}:{" "}
                      {(destination.tenants || []).length
                        ? (destination.tenants || [])
                            .map(
                              (row) =>
                                `${row.tenant || "(none)"} ×${row.weight} ${row.admitted} admitted, ${row.queued} waiting, ${row.overflow} overflow, ${row.displaced} displaced`,
                            )
                            .join(" · ")
                        : "no tenant observed yet"}
                    </small>
                  )}
                </div>
              </div>
            ))}
          </div>
        </>
      )}
    </InsightPanel>
  );
}
