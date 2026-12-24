import { Help } from "./Help";
import { useState } from "react";
import { managedPolicy, managedPreset, managedRange } from "./managedPolicy.ts";
import type { Target } from "./api";

export type RoutingTarget = Target & {
  weight?: number;
  admission?: {
    max_concurrency: number;
    queue_capacity: number;
    queue_timeout?: string;
    /** Tenant fairness in a saturated queue (admission_fairness). */
    fairness?: {
      by: "team" | "organization";
      weights?: Record<string, number>;
    };
  };
};

/** Weights as "tenant=weight" lines, as the server bounds them. */
function weightsText(weights?: Record<string, number>): string {
  return Object.entries(weights || {})
    .map(([tenant, weight]) => `${tenant}=${weight}`)
    .join("\n");
}

export function parseFairnessWeights(
  text: string,
): Record<string, number> | string {
  const out: Record<string, number> = {};
  for (const raw of text.split("\n")) {
    const line = raw.trim();
    if (!line) continue;
    const at = line.lastIndexOf("=");
    const tenant = at > 0 ? line.slice(0, at).trim() : "";
    const weight = Number(line.slice(at + 1).trim());
    if (
      !tenant ||
      tenant.length > 128 ||
      !Number.isInteger(weight) ||
      weight < 1 ||
      weight > 100
    )
      return "Each weight line is tenant=weight, with a weight of 1–100.";
    out[tenant] = weight;
  }
  if (Object.keys(out).length > 64) return "At most 64 weighted tenants.";
  return out;
}

/** Bounds mirror the server's fairness validation. */
export function fairnessError(target: RoutingTarget): string {
  const f = target.admission?.fairness;
  if (!f) return "";
  if (f.by !== "team" && f.by !== "organization")
    return "Fairness is by team or by organization.";
  const parsed = parseFairnessWeights(weightsText(f.weights));
  return typeof parsed === "string" ? parsed : "";
}

function FairnessFields({
  policy,
  enabled,
  onChange,
}: {
  policy: NonNullable<RoutingTarget["admission"]>;
  enabled: boolean;
  onChange: (policy: NonNullable<RoutingTarget["admission"]>) => void;
}) {
  const f = policy.fairness;
  const [text, setText] = useState(weightsText(f?.weights));
  const parsed = parseFairnessWeights(text);
  return (
    <div className="target-fairness" aria-label="Tenant fairness">
      <label>
        <input
          type="checkbox"
          checked={Boolean(f)}
          onChange={(e) =>
            onChange({
              ...policy,
              fairness: e.target.checked ? { by: "team" } : undefined,
            })
          }
        />
        Share the queue fairly across tenants
      </label>
      <small>
        {enabled
          ? "Tenant fairness enabled"
          : "Tenant fairness disabled; stored policy is inactive"}
      </small>
      {f && (
        <>
          <label>
            Tenant
            <select
              value={f.by}
              onChange={(e) =>
                onChange({
                  ...policy,
                  fairness: {
                    ...f,
                    by: e.target.value as "team" | "organization",
                  },
                })
              }
            >
              <option value="team">Team</option>
              <option value="organization">Organization</option>
            </select>
          </label>
          <div className="field-with-help">
            <label>
              Weights (one tenant=weight per line)
              <textarea
                rows={3}
                placeholder="team-gold=3"
                value={text}
                onChange={(e) => {
                  setText(e.target.value);
                  const next = parseFairnessWeights(e.target.value);
                  if (typeof next !== "string")
                    onChange({
                      ...policy,
                      fairness: {
                        by: f.by,
                        ...(Object.keys(next).length ? { weights: next } : {}),
                      },
                    });
                }}
              />
            </label>
            <Help>
              Waiters are admitted by weighted round robin across the tenants
              that are waiting (default weight 1, up to 100), first in first out
              within one. A full queue makes room for a tenant under its share
              by refusing the newest waiter of the tenant furthest over its own.
            </Help>
          </div>

          {typeof parsed === "string" && <p role="alert">{parsed}</p>}
        </>
      )}
    </div>
  );
}

export function RoutingTargetFields({
  target,
  onChange,
  features,
}: {
  target: RoutingTarget;
  onChange: (target: RoutingTarget) => void;
  features: Record<string, boolean>;
}) {
  const policy = target.admission;
  return (
    <fieldset
      className="target-routing"
      aria-label="Target routing and admission"
    >
      <legend aria-label="Routing & destination limits">
        Routing & destination limits
        <Help>
          Local to each process. Responses keeps its original target order.
          Missing weights preserve ordered fallback.
        </Help>
      </legend>

      <label>
        Selection weight
        <input
          type="number"
          min={1}
          max={10000}
          step={1}
          placeholder="Unset: ordered fallback"
          value={target.weight ?? ""}
          onChange={(e) =>
            onChange({
              ...target,
              weight:
                e.target.value === "" ? undefined : Number(e.target.value),
            })
          }
        />
      </label>
      <small>
        {features.weighted_routing
          ? "Weighted routing enabled"
          : "Weighted routing disabled; stored weights are inactive"}
      </small>
      <div className="heading-with-help">
        <label>
          <input
            type="checkbox"
            checked={Boolean(policy)}
            onChange={(e) =>
              onChange({
                ...target,
                admission: e.target.checked
                  ? {
                      max_concurrency: Number(
                        managedPreset(
                          "models[].targets[].admission.max_concurrency",
                        ),
                      ),
                      queue_capacity: Number(
                        managedPreset(
                          "models[].targets[].admission.queue_capacity",
                        ),
                      ),
                      queue_timeout: managedPreset(
                        "models[].targets[].admission.queue_timeout",
                      ),
                    }
                  : undefined,
              })
            }
          />
          Configure destination admission
        </label>
        <Help>
          Aliases without their own policy inherit any ceiling configured by
          another active alias for this provider/model.
        </Help>
      </div>

      {policy && (
        <>
          <p>
            Same provider/model shares slots across aliases and routes. Each
            configured policy contributes a ceiling; the most restrictive
            settings win across active aliases. A slot is held until the
            response body or stream ends.
          </p>
          <label>
            Maximum concurrent requests
            <input
              type="number"
              min={Number(
                managedPolicy("models[].targets[].admission.max_concurrency")
                  .minimum,
              )}
              max={Number(
                managedPolicy("models[].targets[].admission.max_concurrency")
                  .maximum,
              )}
              step={1}
              required
              value={policy.max_concurrency}
              onChange={(e) =>
                onChange({
                  ...target,
                  admission: {
                    ...policy,
                    max_concurrency: Number(e.target.value),
                  },
                })
              }
            />
          </label>
          <label>
            Queue capacity
            <input
              type="number"
              min={Number(
                managedPolicy("models[].targets[].admission.queue_capacity")
                  .minimum,
              )}
              max={Number(
                managedPolicy("models[].targets[].admission.queue_capacity")
                  .maximum,
              )}
              step={1}
              required
              value={policy.queue_capacity}
              onChange={(e) =>
                onChange({
                  ...target,
                  admission: {
                    ...policy,
                    queue_capacity: Number(e.target.value),
                  },
                })
              }
            />
          </label>
          <label>
            Queue timeout
            <input
              value={
                policy.queue_timeout ??
                managedPolicy("models[].targets[].admission.queue_timeout")
                  .default!
              }
              required
              placeholder={
                managedPolicy("models[].targets[].admission.queue_timeout")
                  .default!
              }
              onChange={(e) =>
                onChange({
                  ...target,
                  admission: { ...policy, queue_timeout: e.target.value },
                })
              }
            />
          </label>
          <small>
            {managedRange("models[].targets[].admission.queue_timeout")}. FIFO
            per destination unless tenant fairness is set; overflow and timeout
            return 503.
          </small>
          {(features.admission_fairness || policy.fairness) && (
            <FairnessFields
              policy={policy}
              enabled={Boolean(features.admission_fairness)}
              onChange={(next) => onChange({ ...target, admission: next })}
            />
          )}
        </>
      )}
      <small>
        {features.destination_limits
          ? "Destination limits enabled"
          : "Destination limits disabled; stored limits are inactive"}
      </small>
    </fieldset>
  );
}
