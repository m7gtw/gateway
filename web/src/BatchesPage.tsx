import { PageTitle } from "./PageTitle";
import { useEffect, useState } from "react";
import { api, can, time, type Config } from "./api";
import { DataResourceList } from "./DataResourceList";
import { useTeamNames } from "./teamNames";
import "./mcpServers.css";

type Batch = {
  id: string;
  team_id: string;
  key_id: string;
  endpoint: string;
  models: string[];
  status: string;
  total: number;
  completed: number;
  failed: number;
  error?: string;
  created_at: string;
  completed_at?: string;
  // Provider batches: the provider's own batch API runs the file.
  mode?: "gateway" | "provider";
  provider_id?: string;
  phase?: string;
  provider_state?: string;
};

// The effective provider_batches boot block, read-only.
type ProviderBatchSettings = {
  poll_seconds: number;
  max_wait_hours: number;
  on_failure: string;
};

// Batches run by the gateway. Keys create them through the
// OpenAI-compatible /v1/files and /v1/batches; the console follows progress
// and cancels.
export function BatchesPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [items, setItems] = useState<Batch[]>([]);
  const teams = useTeamNames();
  const teamName = (id: string) =>
    config.features.team_management &&
    can(config, "teams:read") &&
    (["admin", "viewer", "operator"].includes(config.admin_role) ||
      config.viewer_team_ids?.includes(id))
      ? teams[id] || id
      : id;
  const keyName = (id: string) =>
    config.keys.find((key) => key.id === id)?.principal || id;
  const [settings, setSettings] = useState<ProviderBatchSettings | null>(null);
  const [message, setMessage] = useState("");
  async function load() {
    try {
      const b = await api<{
        data: Batch[];
        provider_batches?: ProviderBatchSettings;
      }>("/batches");
      setItems(b.data || []);
      setSettings(b.provider_batches || null);
    } catch (e) {
      setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version]);
  useEffect(() => {
    if (
      !items.some((b) =>
        ["validating", "in_progress", "finalizing"].includes(b.status),
      )
    )
      return;
    const timer = window.setTimeout(() => void load(), 2000);
    return () => window.clearTimeout(timer);
  }, [items]);
  return (
    <div className="mcp-servers-page">
      <div className="page-heading">
        <PageTitle title="Batches">
          Keys upload JSONL to <code>/v1/files</code> and start{" "}
          <code>/v1/batches</code>. The gateway runs every line through its own
          pipeline, so any provider works and quotas, guardrails and costs apply
          line by line.
        </PageTitle>
      </div>
      {message && <div className="identity-message">{message}</div>}
      <DataResourceList
        key={config.admin_user_id || config.admin_role}
        viewer={config.admin_user_id || config.admin_role}
        label="Batch results"
        items={items}
        columns={[
          { label: "Batch", width: "3fr" },
          { label: "Status", width: "1.1fr" },
          { label: "Progress", width: "1.4fr" },
        ]}
        empty="No batches yet."
        search={(b) => [
          b.endpoint,
          b.status,
          ...b.models,
          teamName(b.team_id),
          keyName(b.key_id),
        ]}
        detail={(b) => (
          <small>
            {b.completed} completed · {b.failed} failed
            {b.completed_at && <> · Completed {time(b.completed_at)}</>}
          </small>
        )}
        cells={(b) => [
          <div>
            <small>
              <span title={b.team_id}>{teamName(b.team_id)}</span> · key{" "}
              <span title={b.key_id}>{keyName(b.key_id)}</span> · {b.endpoint} ·{" "}
              {b.models.join(", ")} · {time(b.created_at)}
              {b.mode === "provider" &&
                ` · provider batch on ${b.provider_id}${b.phase ? ` (${b.phase}${b.provider_state ? `, ${b.provider_state}` : ""})` : ""}`}
            </small>
          </div>,
          <span>
            <span
              className={
                b.status === "completed" && !b.failed
                  ? "status-on"
                  : "status-off"
              }
            >
              {b.status}
            </span>
            {b.error && <small>{b.error}</small>}
          </span>,
          <span>
            {b.completed + b.failed}/{b.total}
            {b.failed ? ` · ${b.failed} failed` : ""}
          </span>,
        ]}
        action={
          can(config, "batches:manage")
            ? {
                label: "Cancel",
                eligible: (b) =>
                  ["validating", "in_progress", "finalizing"].includes(
                    b.status,
                  ),
                describe: (b) => `Cancel ${b.id}`,
                run: (b) =>
                  api(
                    `/batches/${encodeURIComponent(b.id)}/cancel`,
                    { method: "POST" },
                    csrf,
                  ),
                reload: load,
              }
            : undefined
        }
      />

      {config.features.provider_batches && settings && (
        <details className="feature-group">
          <summary>Provider batches</summary>
          <div className="list-empty">
            Provider batches: files of aliases marked{" "}
            <code>batch: provider</code> go to the provider&apos;s own batch
            API. Polled every {settings.poll_seconds} s, waited for up to{" "}
            {settings.max_wait_hours} h; a job the provider fails as a whole{" "}
            {settings.on_failure === "gateway"
              ? "runs line by line"
              : "ends failed"}
            . Boot settings (<code>provider_batches</code>), read-only.
          </div>
        </details>
      )}
    </div>
  );
}
