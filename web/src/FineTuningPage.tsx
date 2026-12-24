import { PageTitle } from "./PageTitle";
import { useEffect, useState } from "react";
import { api, can, time, type Config } from "./api";
import { DataResourceList } from "./DataResourceList";
import { useTeamNames } from "./teamNames";
import "./mcpServers.css";

type FineTuningJob = {
  id: string;
  team_id: string;
  key_id: string;
  provider_id: string;
  model: string;
  upstream_model: string;
  training_file_id: string;
  validation_file_id?: string;
  status: string;
  fine_tuned_model?: string;
  trained_tokens?: number;
  error?: string;
  created_at: string;
  updated_at: string;
  provider_files_deleted: boolean;
};

const finished = ["succeeded", "failed", "cancelled"];

// Fine-tuning jobs. Keys create them through the OpenAI-compatible
// /v1/fine_tuning/jobs; the provider trains. The console shows the ownership
// record with the last state the provider reported and cancels for the
// administrators of the job's team.
export function FineTuningPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [items, setItems] = useState<FineTuningJob[]>([]);
  const [more, setMore] = useState(false);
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
  const [message, setMessage] = useState("");
  async function load() {
    try {
      const j = await api<{ data: FineTuningJob[]; has_more: boolean }>(
        "/fine-tuning/jobs?limit=100",
      );
      setItems(j.data || []);
      setMore(Boolean(j.has_more));
    } catch (e) {
      setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version]);
  return (
    <div className="mcp-servers-page">
      <div className="page-heading">
        <PageTitle title="Fine-tuning">
          Keys upload training JSONL to <code>/v1/files</code> with purpose{" "}
          <code>fine-tune</code> and start <code>/v1/fine_tuning/jobs</code>.
          Training runs at the provider of the alias; each job belongs to the
          key's team. States are the last ones the provider reported to the
          gateway, and training cost is billed by the provider, not shown here.
        </PageTitle>
      </div>
      {message && <div className="identity-message">{message}</div>}
      <DataResourceList
        key={config.admin_user_id || config.admin_role}
        viewer={config.admin_user_id || config.admin_role}
        label="Fine-tuning jobs"
        items={items}
        columns={[
          { label: "Job", width: "3fr" },
          { label: "Status", width: "1.1fr" },
          { label: "Result", width: "1.4fr" },
        ]}
        empty="No fine-tuning jobs yet."
        search={(j) => [
          j.upstream_model,
          j.fine_tuned_model,
          j.status,
          teamName(j.team_id),
          keyName(j.key_id),
        ]}
        detail={(j) => (
          <small>
            Training file {j.training_file_id}
            {j.validation_file_id && (
              <> · Validation file {j.validation_file_id}</>
            )}{" "}
            · Updated {time(j.updated_at)}
            {j.provider_files_deleted && <> · Provider files deleted</>}
          </small>
        )}
        cells={(j) => [
          <div>
            <small>
              <span title={j.team_id}>{teamName(j.team_id)}</span> · key{" "}
              <span title={j.key_id}>{keyName(j.key_id)}</span> · {j.model} →{" "}
              {j.provider_id}/{j.upstream_model} · {time(j.created_at)}
            </small>
          </div>,
          <span>
            <span
              className={j.status === "succeeded" ? "status-on" : "status-off"}
            >
              {j.status}
            </span>
            {j.error && <small>{j.error}</small>}
          </span>,
          <span>
            {j.fine_tuned_model || "—"}
            {j.trained_tokens != null && (
              <small>
                {j.trained_tokens.toLocaleString()} trained tokens
                (provider-reported)
              </small>
            )}
          </span>,
        ]}
        action={
          can(config, "fine_tuning:manage")
            ? {
                label: "Cancel",
                eligible: (j) => !finished.includes(j.status),
                describe: (j) => `Cancel fine-tuning job ${j.id}`,
                run: (j) =>
                  api(
                    `/fine-tuning/jobs/${encodeURIComponent(j.id)}/cancel`,
                    { method: "POST" },
                    csrf,
                  ),
                reload: load,
              }
            : undefined
        }
      />

      {more && (
        <div className="table-note">
          Showing the newest 100 jobs. Use <code>after</code> in the API for
          earlier records.
        </div>
      )}
    </div>
  );
}
