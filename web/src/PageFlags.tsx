import { useState } from "react";
import { api, can, getConfig, type Config, type Page } from "./api";
import { Help, More } from "./Help";
import "./pageFlags.css";

// The flags each page gates, taken from the `show:` conditions of the
// navigation and the feature checks inside the page. Ids missing from the
// server's feature catalog are skipped, so the list never claims a flag the
// gateway does not have. Keep it accurate rather than exhaustive.
const pageFlagIds: Partial<Record<Page, string[]>> = {
  webhooks: ["event_webhooks"],
  keys: [
    "key_expiry_warnings",
    "key_metadata_tags",
    "key_policies",
    "key_rotation",
    "managed_key_cache",
    "source_ip_controls",
  ],
  providers: [
    "provider_presets",
    "provider_key_rotation",
    "provider_network",
    "proxy_pools",
  ],
  models: [
    "model_registry",
    "model_aliases",
    "model_info",
    "external_model_catalog",
    "automatic_price_catalog",
    "price_book_management",
    "public_model_hub",
  ],
  playground: [
    "playground",
    "playground_agent_builder",
    "playground_streaming",
    "playground_prompt_variants",
    "evals",
    "eval_capture",
  ],
  analytics: [
    "usage_analytics",
    "analytics_export",
    "analytics_saved_views",
    "analytics_rollups",
    "durable_usage",
  ],
  logs: [
    "request_logs",
    "span_store",
    "trace_explorer",
    "request_journey",
    "request_replay",
    "request_log_live_tail",
    "session_tracking",
    "client_ip_logging",
  ],
  teams: ["organizations", "access_groups", "attribution_groups"],
  users: [
    "console_users",
    "user_invitations",
    "custom_roles",
    "granular_rbac",
    "local_mfa",
    "oidc_login",
    "saml_login",
  ],
  rate_policies: [
    "tpm_limits",
    "tpd_limits",
    "end_user_rate_limits",
    "admission_fairness",
  ],
  prompts: [
    "prompt_registry",
    "prompt_api",
    "prompt_labels",
    "prompt_render",
    "prompt_scoped_read",
  ],
  mcp: [
    "mcp_connect",
    "mcp_execution",
    "mcp_submissions",
    "mcp_session_management",
    "mcp_health_checks",
    "mcp_tool_scan",
  ],
  guardrails: [
    "guardrails",
    "guardrail_policies",
    "request_guardrails",
    "guardrail_streaming",
    "guardrail_tool_calls",
    "judge_guardrails",
  ],
  quotas: [
    "budget_limits",
    "hierarchical_quotas",
    "global_budget_limits",
    "provider_budget_limits",
    "end_user_budgets",
    "quota_finance",
    "tpm_limits",
    "tpd_limits",
  ],
};

type Flag = Config["feature_catalog"][number];

export function PageFlags({
  page,
  config,
  csrf,
  onNavigate,
  onChanged,
}: {
  page: Page;
  config: Config | null;
  csrf: string;
  onNavigate: (page: Page) => void;
  onChanged?: (config: Config) => void;
}) {
  const [pending, setPending] = useState("");
  const [error, setError] = useState("");
  // The same read gate as Settings & sources.
  const readable =
    !!config &&
    ["admin", "viewer"].includes(config.admin_role) &&
    can(config, "features:read") &&
    can(config, "config:read");
  const ids = pageFlagIds[page];
  if (!config || !readable || !ids) return null;
  const flags = ids
    .map((id) => config.feature_catalog?.find((f) => f.id === id))
    .filter((f): f is Flag => !!f);
  if (!flags.length) return null;
  const on = flags.filter((f) => f.enabled).length;
  const canWrite = !!config.can_manage && !!config.features.feature_management;

  // Same call and payload as Settings & sources: PUT sets an override,
  // DELETE reverts to the YAML base; the server checks the version.
  async function change(id: string, enabled?: boolean) {
    if (!config) return;
    setPending(id);
    setError("");
    try {
      await api(
        `/features/${encodeURIComponent(id)}`,
        {
          method: enabled === undefined ? "DELETE" : "PUT",
          body: JSON.stringify(
            enabled === undefined
              ? { version: config.version }
              : { version: config.version, enabled },
          ),
        },
        csrf,
      );
      onChanged?.(await getConfig());
    } catch (e) {
      setError((e as Error).message);
      // Show what the server holds now, as Settings & sources does.
      const latest = await getConfig().catch(() => null);
      if (latest) onChanged?.(latest);
    } finally {
      setPending("");
    }
  }

  return (
    <div className="page-flags">
      <More
        summary="Feature flags"
        hint={`${on} on · ${flags.length - on} off`}
      >
        {error && (
          <div role="alert" className="feature-error">
            {error}
          </div>
        )}
        <div className="page-flags-list">
          {flags.map((f) => {
            // A data-integrity flag changes only in Settings & sources, with
            // its full context: never one click away on a task page.
            const editable =
              !!onChanged && canWrite && f.runtime_mutable && !f.integrity;
            return (
              <div className="page-flags-row" key={f.id}>
                <span className="page-flags-name">
                  {f.id.replaceAll("_", " ")}
                  <Help>{f.description}</Help>
                </span>
                <div className="page-flags-actions">
                  <span
                    className={"feature-status " + (f.enabled ? "enabled" : "")}
                  >
                    {f.enabled ? "Enabled" : "Disabled"}
                  </span>
                  {editable && (
                    <>
                      <button
                        className="identity-button"
                        disabled={!!pending}
                        onClick={() => void change(f.id, !f.enabled)}
                      >
                        {pending === f.id
                          ? "Saving…"
                          : f.enabled
                            ? "Disable"
                            : "Enable"}
                      </button>
                      {f.source === "console" && (
                        <button
                          className="identity-button"
                          disabled={!!pending}
                          onClick={() => void change(f.id)}
                        >
                          Revert
                        </button>
                      )}
                    </>
                  )}
                  {!f.runtime_mutable && (
                    <small
                      className="feature-rollout"
                      title="Read once at startup: change YAML and roll the gateway out"
                    >
                      Rollout · applies after a restart
                    </small>
                  )}
                  {f.runtime_mutable && !editable && (
                    <button
                      type="button"
                      className="identity-button"
                      onClick={() => onNavigate("configuration")}
                    >
                      Change in Settings & sources
                    </button>
                  )}
                </div>
                {f.integrity && (
                  <small
                    className={
                      "feature-integrity" +
                      (f.integrity.at_risk ? " at-risk" : "")
                    }
                    role={f.integrity.at_risk ? "alert" : undefined}
                  >
                    Data integrity: {f.integrity.risk}
                  </small>
                )}
              </div>
            );
          })}
        </div>
        <div className="page-flags-foot">
          <button
            type="button"
            className="identity-button"
            onClick={() => onNavigate("configuration")}
          >
            All flags in Settings & sources
          </button>
        </div>
      </More>
    </div>
  );
}
