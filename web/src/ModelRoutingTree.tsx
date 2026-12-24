import { useEffect, useState } from "react";
import { api, type Model } from "./api";
import {
  readActiveResilienceStatus,
  type ActiveResilienceStatus,
} from "./activeResilienceStatus";
import { Help } from "./Help";
import { TestSavedModel, type ModelTestResult } from "./ModelConnectionTest";
import { useModelTargetChecks } from "./TargetProbes";

type Features = Record<string, boolean>;
const destination = (provider: string, model: string) =>
  JSON.stringify([provider, model]);

function observations(
  items: { provider_id: string; model_id: string; state: string }[] = [],
) {
  const states = new Map<string, string | undefined>();
  for (const item of items) {
    const key = destination(item.provider_id, item.model_id);
    // A provider/model can have multiple probe or circuit namespaces.
    states.set(
      key,
      states.has(key) ? undefined : item.state.replaceAll("_", " "),
    );
  }
  return states;
}

function routingStrategy(model: Model, features: Features) {
  if (model.auto_route) return "Automatic routing";
  if (!model.targets.length) return "No resolved targets";
  if (model.targets.length < 2) return "Single target";
  if (features.adaptive_routing && model.adaptive_routing)
    return "Adaptive routing";
  if (features.latency_routing && model.latency_routing)
    return "Latency routing";
  if (features.routing_strategies && model.routing_strategy === "cost")
    return "Lowest cost first";
  if (features.routing_strategies && model.routing_strategy === "least_busy")
    return "Least busy first";
  if (
    features.weighted_routing &&
    model.targets.some((target) => target.weight !== undefined)
  )
    return "Weighted routing";
  return "Ordered fallback";
}

export function ModelRoutingTree({
  alias,
  route,
  features,
  version,
  resilienceRead,
  test,
  initialTest,
  dirty,
}: {
  alias: Model;
  route?: Model;
  features: Features;
  version?: number;
  resilienceRead: boolean;
  test?: { csrf: string };
  initialTest?: ModelTestResult;
  dirty: boolean;
}) {
  const [snapshot, setSnapshot] = useState<ActiveResilienceStatus>();
  const observe =
    resilienceRead &&
    !dirty &&
    !!route?.targets.length &&
    (features.active_health_checks || features.circuit_breaker) &&
    version !== undefined;

  useEffect(() => {
    if (!observe || version === undefined) return;
    const controller = new AbortController();
    setSnapshot(undefined);
    void api<unknown>("/resilience?version=2", { signal: controller.signal })
      .then((raw) => {
        if (!controller.signal.aborted)
          setSnapshot(
            readActiveResilienceStatus(raw, version, features) ?? undefined,
          );
      })
      .catch(() => {
        // This optional, permission-scoped snapshot does not block editing.
      });
    return () => controller.abort();
  }, [observe, version, features]);

  const current =
    observe && snapshot?.configuration_version === version
      ? snapshot
      : undefined;
  const health = observations(
    current?.health.enabled ? current.health.items : [],
  );
  const circuit = observations(
    current?.circuit.enabled ? current.circuit.items : [],
  );
  const targets = route?.targets ?? [];
  const strategy = route
    ? routingStrategy(route, features)
    : "No resolved route";
  const targetKeys = targets.map((target) =>
    destination(target.provider, target.model),
  );
  const aliasesEnabled =
    !(alias.alias_of || alias.follows) ||
    (features.model_aliases &&
      (!alias.follows ||
        (features.model_follows && alias.follow_resolution?.serving)));
  const inactive = alias.disabled || route?.disabled || !aliasesEnabled;
  const targetChecks = useModelTargetChecks(
    dirty || inactive ? undefined : test?.csrf,
    version,
    alias.id,
    targets,
  );

  function path(result?: ModelTestResult) {
    const completed =
      result && result !== "running" && !("failed" in result)
        ? result
        : undefined;
    const sends = completed?.attempts ?? [];
    const matched = sends.map((send) => {
      const key = destination(send.provider, send.upstream_model);
      const index = targetKeys.indexOf(key);
      return index === targetKeys.lastIndexOf(key) ? index : -1;
    });
    const last = sends.at(-1);
    const answer =
      completed?.ok &&
      last &&
      !last.failed &&
      last.provider === completed.provider
        ? sends.length - 1
        : -1;
    const attemptLabel = (i: number) => {
      const { number, failed, status } = sends[i];
      return (
        <small
          key={i}
          data-outcome={
            i === answer ? "answered" : failed ? "failed" : undefined
          }
        >
          {i === answer ? "Answered" : failed ? "Failed" : "Responded"} ·
          attempt {number}
          {status > 0 ? ` · ${status}` : ""}
        </small>
      );
    };
    return (
      <>
        <div className="routing-tree-root">
          <strong>{alias.id || "New alias"}</strong>
          {route && route.id !== alias.id && <span> → {route.id}</span>}
          <span> → {strategy}</span>
          {inactive && <span> · Not serving</span>}
        </div>
        {targets.length > 0 && (
          <ol className="routing-tree-branches">
            {targets.map((target, i) => {
              const key = targetKeys[i];
              const observedHealth = target.health_check
                ? health.get(key)
                : undefined;
              const observedCircuit = circuit.get(key);
              const probe = targetChecks[i];
              return (
                <li key={i}>
                  <strong>{target.provider || "Choose provider"}</strong>
                  <span> / {target.model || "Choose upstream model"}</span>
                  {(strategy === "Weighted routing" ||
                    target.weight !== undefined) && (
                    <small>
                      Weight {target.weight ?? 1}
                      {strategy !== "Weighted routing" && " (inactive)"}
                    </small>
                  )}
                  {(observedHealth || observedCircuit) && (
                    <small title={current?.observed_at}>
                      {[
                        observedHealth && `Health ${observedHealth}`,
                        observedCircuit && `Circuit ${observedCircuit}`,
                      ]
                        .filter(Boolean)
                        .join(" · ")}
                    </small>
                  )}
                  {matched.map((index, attempt) =>
                    index === i ? attemptLabel(attempt) : null,
                  )}
                  {probe && (
                    <small
                      data-outcome={
                        probe.state === "Failed" ? "failed" : undefined
                      }
                    >
                      Target probe {probe.state.toLowerCase()}
                    </small>
                  )}
                </li>
              );
            })}
          </ol>
        )}
        {route?.auto_route && (
          <ul className="routing-tree-branches">
            {Object.entries(route.auto_route.tiers ?? {}).map(([tier, id]) => (
              <li key={tier}>
                {tier} → {id}
              </li>
            ))}
            {route.auto_route.routes?.map((rule) => (
              <li key={rule.name}>
                {rule.name} → {rule.target}
              </li>
            ))}
            <li>Default → {route.auto_route.default}</li>
          </ul>
        )}
        {(route?.context_window_fallback || route?.content_policy_fallback) && (
          <ul className="routing-tree-branches">
            {route.context_window_fallback && (
              <li>Context window fallback → {route.context_window_fallback}</li>
            )}
            {route.content_policy_fallback && (
              <li>Content policy fallback → {route.content_policy_fallback}</li>
            )}
            {!features.semantic_fallbacks && (
              <li>Semantic fallbacks inactive</li>
            )}
          </ul>
        )}
        {matched.includes(-1) && (
          <ul
            className="routing-tree-branches"
            aria-label="Additional observed attempts"
          >
            {sends.map(
              (send, i) =>
                matched[i] === -1 && (
                  <li key={i}>
                    {send.provider} / {send.upstream_model}
                    {attemptLabel(i)}
                  </li>
                ),
            )}
          </ul>
        )}
        {completed?.attempts_truncated && (
          <small>
            Showing the first {sends.length - 1} attempts and the final attempt.
          </small>
        )}
      </>
    );
  }

  return (
    <section className="model-routing-tree" aria-label="Routing path">
      <div className="model-label-text">
        <strong>Routing path</strong>
        <Help>
          Targets are shown in declared order. For eligible requests, weights
          choose the first target and the others remain available for fallback.
          Conditions and admission can skip a target. Test results show observed
          provider attempts. Health and circuit observations describe the saved
          destinations at the time of the snapshot.
        </Help>
      </div>
      {test && !dirty ? (
        <TestSavedModel
          id={alias.id}
          csrf={test.csrf}
          disabled={!!inactive}
          initialResult={initialTest}
        >
          {path}
        </TestSavedModel>
      ) : (
        <>
          {path()}
          {test && dirty && (
            <small>Save changes to test this routing path.</small>
          )}
        </>
      )}
    </section>
  );
}
