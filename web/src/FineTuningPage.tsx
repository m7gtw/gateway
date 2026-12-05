import { useEffect, useState } from "react";
import { api, can, time, type Config, type Team } from "./api";
import { Empty } from "./components";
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
  const [teams, setTeams] = useState<Team[]>([]);
  const [message, setMessage] = useState("");
  async function load() {
    try {
      // Team names are a nicety: /teams needs team_management, and its
      // absence must not hide the jobs (the row then shows the team ID).
      const [j, t] = await Promise.all([
        api<{ data: FineTuningJob[]; has_more: boolean }>(
          "/fine-tuning/jobs?limit=100",
        ),
        api<{ data: Team[] }>("/teams").catch(() => ({ data: [] as Team[] })),
      ]);
      setItems(j.data || []);
      setMore(Boolean(j.has_more));
      setTeams(t.data || []);
    } catch (e) {
      setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version]);
  const teamName = (id: string) => teams.find((t) => t.id === id)?.name || id;
  return (
    <div className="mcp-servers-page">
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">DEVELOPER / FINE-TUNING</div>
          <h1>Fine-tuning</h1>
          <p>
            Keys upload training JSONL to <code>/v1/files</code> with purpose{" "}
            <code>fine-tune</code> and start <code>/v1/fine_tuning/jobs</code>.
            Training runs at the provider of the alias; each job belongs to the
            key's team. States are the last ones the provider reported to the
            gateway, and training cost is billed by the provider, not shown
            here.
          </p>
        </div>
      </div>
      {message && <div className="identity-message">{message}</div>}
      {!items.length ? (
        <Empty label="No fine-tuning jobs yet" />
      ) : (
        <section className="panel identity-list" aria-label="Fine-tuning jobs">
          <div className="identity-list-head">
            <span>JOB</span>
            <span>STATUS</span>
            <span>RESULT</span>
            <span></span>
          </div>
          {items.map((j) => (
            <div className="identity-row" key={j.id}>
              <div>
                <strong>{j.id}</strong>
                <small>
                  {teamName(j.team_id)} · key {j.key_id} · {j.model} →{" "}
                  {j.provider_id}/{j.upstream_model} · {time(j.created_at)}
                </small>
              </div>
              <span>
                <span
                  className={
                    j.status === "succeeded" ? "status-on" : "status-off"
                  }
                >
                  {j.status}
                </span>
                {j.error && <small>{j.error}</small>}
              </span>
              <span>
                {j.fine_tuned_model || "—"}
                {j.trained_tokens != null && (
                  <small>
                    {j.trained_tokens.toLocaleString()} trained tokens
                    (provider-reported)
                  </small>
                )}
              </span>
              <span>
                {can(config, "fine_tuning:manage") &&
                  !finished.includes(j.status) && (
                    <button
                      className="identity-link"
                      aria-label={`Cancel fine-tuning job ${j.id}`}
                      onClick={async () => {
                        try {
                          await api(
                            `/fine-tuning/jobs/${encodeURIComponent(j.id)}/cancel`,
                            { method: "POST" },
                            csrf,
                          );
                          await load();
                        } catch (e) {
                          setMessage((e as Error).message);
                        }
                      }}
                    >
                      Cancel
                    </button>
                  )}
              </span>
            </div>
          ))}
        </section>
      )}
      {more && (
        <p className="table-note">
          Showing the newest 100 jobs. Use the API with <code>after</code> to
          page further.
        </p>
      )}
    </div>
  );
}
