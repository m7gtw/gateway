import { useEffect, useRef, useState } from "react";
import { Eye, RefreshCw, RotateCcw, Trash2 } from "lucide-react";
import { api, can, time, type Config, type QueueProfileSettings } from "./api";
import { Empty } from "./components";
import "./mcpServers.css";
import "./mcpExecution.css";

// Durable queues and dead letters. Counts and dead-letter metadata
// need queues:read; inspecting a payload, reprocessing and purging need
// queues:manage. The server checks every action again and audits it.

type Profile = {
  max_depth: number;
  max_attempts: number;
  max_payload_bytes: number;
  visibility_timeout_seconds: number;
  heartbeat_seconds: number;
  job_timeout_seconds: number;
  backoff_base_seconds: number;
  backoff_max_seconds: number;
  concurrency: number;
  completed_retention_hours: number;
  dead_letter_retention_hours: number;
};
type Stats = {
  ready: number;
  delayed: number;
  leased: number;
  dead_letters: number;
  done: number;
  oldest_ready_at?: string;
};
type Queue = {
  name: string;
  description: string;
  workload_ready: boolean;
  profile: Profile;
  stats: Stats;
};
type Job = {
  id: string;
  subject?: string;
  attempts: number;
  max_attempts: number;
  last_error_class?: string;
  payload_bytes: number;
  payload_sha256: string;
  reprocessed: number;
  enqueued_at: string;
  dead_at?: string;
};
type Preview = Job & {
  payload_preview: string;
  payload_truncated: boolean;
  payload_binary: boolean;
};

// The eleven bounds of a queue profile, one row each, under the YAML key
// names of durable_queues.<queue>.
const profileRows: [string, (p: QueueProfileSettings) => string][] = [
  ["Jobs waiting or dead (max_depth)", (p) => `${p.max_depth}`],
  ["Deliveries before dead letter (max_attempts)", (p) => `${p.max_attempts}`],
  ["Largest payload (max_payload_bytes)", (p) => `${p.max_payload_bytes} B`],
  [
    "Lease (visibility_timeout_seconds)",
    (p) => `${p.visibility_timeout_seconds} s`,
  ],
  ["Lease renewal (heartbeat_seconds)", (p) => `${p.heartbeat_seconds} s`],
  ["One attempt (job_timeout_seconds)", (p) => `${p.job_timeout_seconds} s`],
  [
    "Retry delay from (backoff_base_seconds)",
    (p) => `${p.backoff_base_seconds} s`,
  ],
  [
    "Retry delay up to (backoff_max_seconds)",
    (p) => `${p.backoff_max_seconds} s`,
  ],
  ["Jobs per replica (concurrency)", (p) => `${p.concurrency}`],
  [
    "Done jobs kept (completed_retention_hours)",
    (p) => `${p.completed_retention_hours} h`,
  ],
  [
    "Dead letters kept (dead_letter_retention_hours)",
    (p) => `${p.dead_letter_retention_hours} h`,
  ],
];

export function DurableQueuesPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const canManage = can(config, "queues:manage");
  const [queues, setQueues] = useState<Queue[]>([]);
  const [selected, setSelected] = useState("");
  const [letters, setLetters] = useState<Job[]>([]);
  const [next, setNext] = useState("");
  const [errorClass, setErrorClass] = useState("");
  const [preview, setPreview] = useState<Preview | null>(null);
  const [message, setMessage] = useState({ text: "", ok: true });
  const [busy, setBusy] = useState(false);
  const active = useRef<AbortController | null>(null);
  useEffect(() => () => active.current?.abort(), []);

  async function loadQueues() {
    const reply = await api<{ data: Queue[] }>("/queues");
    setQueues(reply.data);
    if (!selected && reply.data.length) setSelected(reply.data[0].name);
    return reply.data;
  }
  async function loadLetters(queue: string, cursor?: string) {
    active.current?.abort();
    const controller = new AbortController();
    active.current = controller;
    const params = new URLSearchParams({ limit: "50" });
    if (errorClass.trim()) params.set("error_class", errorClass.trim());
    if (cursor) params.set("cursor", cursor);
    const reply = await api<{ data: Job[]; next_cursor?: string }>(
      `/queues/${encodeURIComponent(queue)}/dead-letters?${params}`,
      { signal: controller.signal },
    );
    setLetters(cursor ? (rows) => [...rows, ...reply.data] : reply.data);
    setNext(reply.next_cursor || "");
  }
  async function refresh() {
    setBusy(true);
    try {
      const list = await loadQueues();
      const queue = selected || list[0]?.name;
      if (queue) await loadLetters(queue);
    } catch (e) {
      if (!active.current?.signal.aborted)
        setMessage({
          text:
            (e as { status?: number }).status === 403
              ? "This console role cannot read durable queues."
              : (e as Error).message,
          ok: false,
        });
    } finally {
      setBusy(false);
    }
  }
  useEffect(() => {
    void refresh();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [config.version, selected]);

  async function run(action: () => Promise<unknown>, done: string) {
    setBusy(true);
    setMessage({ text: "", ok: true });
    try {
      await action();
      setMessage({ text: done, ok: true });
      setPreview(null);
      await loadQueues();
      if (selected) await loadLetters(selected);
    } catch (e) {
      setMessage({ text: (e as Error).message, ok: false });
    } finally {
      setBusy(false);
    }
  }
  const base = `/queues/${encodeURIComponent(selected)}/dead-letters`;
  async function inspect(id: string) {
    setBusy(true);
    setMessage({ text: "", ok: true });
    try {
      setPreview(await api<Preview>(`${base}/${encodeURIComponent(id)}`));
    } catch (e) {
      setMessage({ text: (e as Error).message, ok: false });
    } finally {
      setBusy(false);
    }
  }
  const post = (path: string, body: unknown) =>
    api(path, { method: "POST", body: JSON.stringify(body) }, csrf);
  const current = queues.find((q) => q.name === selected);
  // The boot profiles, keyed as the YAML block durable_queues keys them.
  const durable_queues = config.durable_queues;
  const profiles: [string, QueueProfileSettings][] = durable_queues
    ? [
        ["alert_delivery", durable_queues.alert_delivery],
        ["fx_refresh", durable_queues.fx_refresh],
        ["log_delivery", durable_queues.log_delivery],
      ]
    : [];

  return (
    <div className="mcp-servers-page">
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">SETTINGS / QUEUES</div>
          <h1>Durable queues</h1>
          <p>
            Background work that must survive a restart waits here in
            PostgreSQL. A job that keeps failing becomes a dead letter after its
            last attempt; inspect it, send it back to the queue or purge it.
            Every inspection, reprocess and purge is audited.
          </p>
        </div>
        <button
          type="button"
          className="identity-button"
          disabled={busy}
          onClick={() => void refresh()}
        >
          <RefreshCw size={15} /> Refresh
        </button>
      </div>
      {message.text && (
        <div
          className={message.ok ? "identity-message" : "identity-message error"}
          role="status"
        >
          {message.text}
        </div>
      )}
      <section className="panel mcp-execution" aria-label="Queues">
        <h2>Queues</h2>
        {queues.length === 0 ? (
          <Empty label="No queues" />
        ) : (
          <div className="mcp-search-results">
            <table className="data-table" aria-label="Queue counts">
              <thead>
                <tr>
                  <th>Queue</th>
                  <th>Waiting</th>
                  <th>In flight</th>
                  <th>Dead letters</th>
                  <th>Profile</th>
                </tr>
              </thead>
              <tbody>
                {queues.map((q) => (
                  <tr key={q.name}>
                    <td>
                      <button
                        type="button"
                        className="identity-link"
                        aria-pressed={q.name === selected}
                        onClick={() => setSelected(q.name)}
                      >
                        {q.name}
                      </button>
                      <div>{q.description}</div>
                      {!q.workload_ready && (
                        <div>Workload off: jobs wait without attempts.</div>
                      )}
                    </td>
                    <td>
                      {q.stats.ready} ready · {q.stats.delayed} retrying
                      {q.stats.oldest_ready_at && (
                        <div>oldest {time(q.stats.oldest_ready_at)}</div>
                      )}
                    </td>
                    <td>{q.stats.leased}</td>
                    <td>
                      <strong>{q.stats.dead_letters}</strong>
                      <div>{q.stats.done} done (retained)</div>
                    </td>
                    <td>
                      depth {q.profile.max_depth} · {q.profile.max_attempts}{" "}
                      attempts
                      <div>
                        lease {q.profile.visibility_timeout_seconds}s · backoff{" "}
                        {q.profile.backoff_base_seconds}–
                        {q.profile.backoff_max_seconds}s · dead letters kept{" "}
                        {q.profile.dead_letter_retention_hours}h
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
      {profiles.length > 0 && (
        <section className="panel mcp-execution" aria-label="Queue profiles">
          <h2>Queue profiles</h2>
          <p>
            The bounds each queue runs with, defaults applied. Read at startup
            from durable_queues; restart required to change.
          </p>
          <div className="mcp-search-results">
            <table className="data-table" aria-label="Queue profile bounds">
              <thead>
                <tr>
                  <th>Bound</th>
                  {profiles.map(([name]) => (
                    <th key={name}>{name}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {profileRows.map(([label, value]) => (
                  <tr key={label}>
                    <th scope="row">{label}</th>
                    {profiles.map(([name, profile]) => (
                      <td key={name}>{value(profile)}</td>
                    ))}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}
      {current && (
        <section className="panel mcp-execution" aria-label="Dead letters">
          <div className="mcp-execution-heading">
            <div>
              <h2>Dead letters of {current.name}</h2>
              <p>
                Metadata only; the payload is shown on inspection. Error classes
                are short identifiers, never error text.
              </p>
            </div>
          </div>
          <div className="mcp-execution-grid">
            <label>
              Error class
              <input
                value={errorClass}
                maxLength={64}
                onChange={(e) => setErrorClass(e.target.value)}
                placeholder="Any class, e.g. timeout"
              />
            </label>
          </div>
          <div className="identity-actions">
            <button
              type="button"
              className="identity-button"
              disabled={busy}
              onClick={() => void run(() => loadLetters(current.name), "")}
            >
              Filter
            </button>
            {canManage && (
              <>
                <button
                  type="button"
                  className="identity-button"
                  disabled={busy || letters.length === 0}
                  onClick={() =>
                    void run(
                      () =>
                        post(`${base}/reprocess`, {
                          all: true,
                          ...(errorClass.trim()
                            ? { error_class: errorClass.trim() }
                            : {}),
                        }),
                      "Dead letters sent back to the queue",
                    )
                  }
                >
                  <RotateCcw size={15} /> Reprocess all
                </button>
                <button
                  type="button"
                  className="identity-button danger"
                  disabled={busy || letters.length === 0}
                  onClick={() => {
                    if (
                      !window.confirm(
                        "Purge these dead letters for good? This cannot be undone.",
                      )
                    )
                      return;
                    void run(
                      () =>
                        post(`${base}/purge`, {
                          all: true,
                          confirm: true,
                          ...(errorClass.trim()
                            ? { error_class: errorClass.trim() }
                            : {}),
                        }),
                      "Dead letters purged",
                    );
                  }}
                >
                  <Trash2 size={15} /> Purge all
                </button>
              </>
            )}
          </div>
          {letters.length === 0 ? (
            <Empty label="No dead letters" />
          ) : (
            <div className="mcp-search-results">
              <table className="data-table" aria-label="Dead letters">
                <thead>
                  <tr>
                    <th>Job</th>
                    <th>Failure</th>
                    <th>Payload</th>
                    <th></th>
                  </tr>
                </thead>
                <tbody>
                  {letters.map((j) => (
                    <tr key={j.id}>
                      <td>
                        <code>{j.id}</code>
                        <div>
                          {j.subject ? `${j.subject} · ` : ""}queued{" "}
                          {time(j.enqueued_at)}
                        </div>
                      </td>
                      <td>
                        {j.last_error_class || "failed"}
                        <div>
                          {j.attempts}/{j.max_attempts} attempts
                          {j.dead_at ? ` · dead ${time(j.dead_at)}` : ""}
                          {j.reprocessed
                            ? ` · reprocessed ${j.reprocessed}×`
                            : ""}
                        </div>
                      </td>
                      <td>{j.payload_bytes} bytes</td>
                      <td>
                        {canManage && (
                          <>
                            <button
                              className="identity-link"
                              disabled={busy}
                              aria-label={`Inspect ${j.id}`}
                              onClick={() => void inspect(j.id)}
                            >
                              <Eye size={14} /> Inspect
                            </button>
                            <button
                              className="identity-link"
                              disabled={busy}
                              aria-label={`Reprocess ${j.id}`}
                              onClick={() =>
                                void run(
                                  () =>
                                    post(
                                      `${base}/${encodeURIComponent(j.id)}/reprocess`,
                                      {},
                                    ),
                                  `${j.id} sent back to the queue`,
                                )
                              }
                            >
                              <RotateCcw size={14} /> Reprocess
                            </button>
                            <button
                              className="identity-link"
                              disabled={busy}
                              aria-label={`Purge ${j.id}`}
                              onClick={() => {
                                if (
                                  !window.confirm(
                                    `Purge ${j.id} for good? This cannot be undone.`,
                                  )
                                )
                                  return;
                                void run(
                                  () =>
                                    api(
                                      `${base}/${encodeURIComponent(j.id)}`,
                                      { method: "DELETE" },
                                      csrf,
                                    ),
                                  `${j.id} purged`,
                                );
                              }}
                            >
                              <Trash2 size={14} /> Purge
                            </button>
                          </>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
              {next && (
                <button
                  type="button"
                  className="identity-button"
                  disabled={busy}
                  onClick={() =>
                    void run(() => loadLetters(current.name, next), "")
                  }
                >
                  Load more
                </button>
              )}
            </div>
          )}
          {preview && (
            <details open aria-label="Dead letter payload">
              <summary>
                {preview.id} · {preview.payload_bytes} bytes · sha256{" "}
                {preview.payload_sha256.slice(0, 16)}…
              </summary>
              {preview.payload_binary ? (
                <p>Binary payload: no text preview.</p>
              ) : (
                <pre>{preview.payload_preview}</pre>
              )}
              {preview.payload_truncated && (
                <p>Showing the first 4096 bytes.</p>
              )}
            </details>
          )}
        </section>
      )}
    </div>
  );
}
