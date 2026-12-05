import { useEffect, useState } from "react";
import { api, can, time, type Config, type Team } from "./api";
import { Empty } from "./components";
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
  const [teams, setTeams] = useState<Team[]>([]);
  const [settings, setSettings] = useState<ProviderBatchSettings | null>(null);
  const [message, setMessage] = useState("");
  async function load() {
    try {
      // Team names are a nicety: /teams needs team_management, and its
      // absence must not hide the batches (the row then shows the team ID).
      const [b, t] = await Promise.all([
        api<{ data: Batch[]; provider_batches?: ProviderBatchSettings }>(
          "/batches",
        ),
        api<{ data: Team[] }>("/teams").catch(() => ({ data: [] as Team[] })),
      ]);
      setItems(b.data || []);
      setSettings(b.provider_batches || null);
      setTeams(t.data || []);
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
  const teamName = (id: string) => teams.find((t) => t.id === id)?.name || id;
  return (
    <div className="mcp-servers-page">
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">DEVELOPER / BATCHES</div>
          <h1>Batches</h1>
          <p>
            Keys upload JSONL to <code>/v1/files</code> and start{" "}
            <code>/v1/batches</code>. The gateway runs every line through its
            own pipeline, so any provider works and quotas, guardrails and costs
            apply line by line.
          </p>
        </div>
      </div>
      {message && <div className="identity-message">{message}</div>}
      {config.features.provider_batches && settings && (
        <p className="panel" aria-label="Provider batches">
          Provider batches: files of aliases marked <code>batch: provider</code>{" "}
          go to the provider&apos;s own batch API. Polled every{" "}
          {settings.poll_seconds} s, waited for up to {settings.max_wait_hours}{" "}
          h; a job the provider fails as a whole{" "}
          {settings.on_failure === "gateway"
            ? "runs line by line"
            : "ends failed"}
          . Boot settings (<code>provider_batches</code>), read-only.
        </p>
      )}
      {!items.length ? (
        <Empty label="No batches yet" />
      ) : (
        <div className="panel identity-list" aria-label="Batch results">
          <div className="identity-list-head">
            <span>BATCH</span>
            <span>STATUS</span>
            <span>PROGRESS</span>
            <span></span>
          </div>
          {items.map((b) => (
            <div className="identity-row" key={b.id}>
              <div>
                <strong>{b.id}</strong>
                <small>
                  {teamName(b.team_id)} · key {b.key_id} · {b.endpoint} ·{" "}
                  {b.models.join(", ")} · {time(b.created_at)}
                  {b.mode === "provider" &&
                    ` · provider batch on ${b.provider_id}${b.phase ? ` (${b.phase}${b.provider_state ? `, ${b.provider_state}` : ""})` : ""}`}
                </small>
              </div>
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
              </span>
              <span>
                {b.completed + b.failed}/{b.total}
                {b.failed ? ` · ${b.failed} failed` : ""}
              </span>
              <span>
                {can(config, "batches:manage") &&
                  ["validating", "in_progress", "finalizing"].includes(
                    b.status,
                  ) && (
                    <button
                      className="identity-link"
                      onClick={async () => {
                        try {
                          await api(
                            `/batches/${encodeURIComponent(b.id)}/cancel`,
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
        </div>
      )}
    </div>
  );
}
