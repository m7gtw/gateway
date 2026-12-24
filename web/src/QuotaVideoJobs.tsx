import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import type { Config } from "./api";
import {
  validVideoJob,
  readVideoMetadata,
  type VideoJob,
} from "./QuotaVideoJobsTypes";
import "./QuotaVideoJobs.css";

// Administrative cookies never authorize video generation or job reads. The
// supplied inference key lives only for the lifetime of this mounted view.
export function QuotaVideoJobs({ config }: { config: Config }) {
  const [key, setKey] = useState("");
  const [model, setModel] = useState("");
  const [prompt, setPrompt] = useState("");
  const [seconds, setSeconds] = useState(5);
  const [ratio, setRatio] = useState("1280:720");
  const [jobs, setJobs] = useState<VideoJob[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [offset, setOffset] = useState(0);
  const generation = useRef(0);
  const controller = useRef<AbortController | null>(null);
  const intent = useRef<string | null>(null);
  useEffect(
    () => () => {
      generation.current++;
      controller.current?.abort();
    },
    [],
  );
  function invalidate() {
    generation.current++;
    controller.current?.abort();
    setBusy(false);
    setJobs([]);
    setOffset(0);
    intent.current = null;
  }
  const models = config.models.filter(
    (item) =>
      !item.disabled &&
      item.capabilities?.includes("video") &&
      item.targets.length === 1 &&
      config.providers.some(
        (p) => p.id === item.targets[0].provider && p.protocol === "runway",
      ),
  );
  async function request(
    path: string,
    method = "GET",
    body?: unknown,
    idem?: string,
  ) {
    controller.current?.abort();
    const abort = new AbortController();
    controller.current = abort;
    const timeout = window.setTimeout(() => abort.abort(), 30000);
    const id = ++generation.current;
    setBusy(true);
    setError("");
    try {
      const response = await fetch(path, {
        method,
        headers: {
          Authorization: `Bearer ${key}`,
          ...(body === undefined ? {} : { "Content-Type": "application/json" }),
          ...(idem ? { "Idempotency-Key": idem } : {}),
        },
        ...(body === undefined ? {} : { body: JSON.stringify(body) }),
        signal: abort.signal,
        credentials: "omit",
        cache: "no-store",
        redirect: "error",
        referrerPolicy: "no-referrer",
      });
      if (response.status >= 400)
        throw new Error(
          `Video request returned HTTP ${response.status}. A retained reservation is never released by a timeout or cancellation.`,
        );
      const data: unknown = await readVideoMetadata(response);
      if (abort.signal.aborted || generation.current !== id) return;
      if (method === "GET" && path.startsWith("/v1/video-jobs?")) {
        if (
          !data ||
          typeof data !== "object" ||
          !("items" in data) ||
          !Array.isArray(data.items) ||
          data.items.length > 25 ||
          !data.items.every(validVideoJob)
        )
          throw new Error("Invalid video inventory response");
        setJobs(data.items);
      } else {
        if (!validVideoJob(data)) throw new Error("Invalid video job response");
        setJobs((old) =>
          [data, ...old.filter((j) => j.id !== data.id)].slice(0, 25),
        );
      }
    } catch (e) {
      if (!abort.signal.aborted && generation.current === id)
        setError(e instanceof Error ? e.message : "Video request failed");
    } finally {
      window.clearTimeout(timeout);
      if (generation.current === id) setBusy(false);
    }
  }
  return (
    <section
      className="quota-video panel"
      aria-labelledby="quota-video-heading"
    >
      <header className="page-heading">
        <div>
          <p className="eyebrow">ASYNC / VIDEO BUDGETS</p>
          <h2 id="quota-video-heading">Video jobs</h2>
          <p>
            Runway Gen-4.5 text-to-video · 2–10 seconds · MP4. Each submission
            can incur provider charges.
          </p>
        </div>
      </header>
      <label data-records-filter>
        Inference key
        <input
          type="password"
          value={key}
          autoComplete="off"
          onChange={(e) => {
            invalidate();
            setKey(e.target.value);
          }}
          placeholder="Gateway inference key"
        />
      </label>
      <div className="quota-video-toolbar" data-records-filter>
        <button
          className="btn secondary"
          disabled={!key || busy}
          onClick={() =>
            void request(`/v1/video-jobs?limit=25&offset=${offset}`)
          }
        >
          Load my jobs
        </button>
        <span role="status">{jobs.length} jobs on this page</span>
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <div className="quota-video-list" data-records>
        {jobs.length === 0 ? (
          <p>No jobs loaded. Enter an inference key and load its inventory.</p>
        ) : (
          jobs.map((job) => (
            <article key={job.id} className="quota-video-job">
              <div>
                <h3>{job.model}</h3>
                <span className="badge">{job.state}</span>
                <p>
                  {job.seconds} seconds · {job.variant} · version {job.version}
                </p>
                <code>{job.id}</code>
                {job.owner_kind && (
                  <p>
                    Owner at creation: {job.owner_kind} {job.owner_id}
                  </p>
                )}
                {job.outputs?.map((output) => (
                  <p key={output}>
                    <a
                      href={output}
                      target="_blank"
                      rel="noopener noreferrer"
                      referrerPolicy="no-referrer"
                    >
                      Open generated video
                    </a>{" "}
                    · Temporary provider URL; save the output before it expires.
                  </p>
                ))}
                <p>
                  Request ID: <code>{job.request_id}</code>
                </p>
                {job.reservation_id && (
                  <p>
                    Reservation: <code>{job.reservation_id}</code>
                  </p>
                )}
              </div>
              <div className="quota-video-actions">
                <button
                  className="btn secondary"
                  disabled={
                    busy ||
                    ["failed", "cancelled", "deleted"].includes(job.state)
                  }
                  onClick={() =>
                    void request(`/v1/video-jobs/${job.id}/refresh`, "POST", {
                      version: job.version,
                    })
                  }
                >
                  Refresh status
                </button>
                <button
                  className="btn secondary"
                  disabled={busy || job.state === "deleted"}
                  onClick={() => {
                    if (
                      window.confirm(
                        "Cancel the provider task or delete its output? This does not prove zero charges or release its reservation.",
                      )
                    )
                      void request(`/v1/video-jobs/${job.id}`, "DELETE", {
                        version: job.version,
                      });
                  }}
                >
                  Cancel / delete
                </button>
              </div>
            </article>
          ))
        )}
      </div>
      <div className="quota-video-toolbar">
        <button
          className="btn secondary"
          disabled={busy || !key || offset === 0}
          onClick={() => {
            const next = Math.max(0, offset - 25);
            setOffset(next);
            void request(`/v1/video-jobs?limit=25&offset=${next}`);
          }}
        >
          Previous
        </button>
        <span>Page {Math.floor(offset / 25) + 1}</span>
        <button
          className="btn secondary"
          disabled={busy || !key || jobs.length < 25 || offset >= 10000}
          onClick={() => {
            const next = offset + 25;
            setOffset(next);
            void request(`/v1/video-jobs?limit=25&offset=${next}`);
          }}
        >
          Next
        </button>
      </div>
      <details className="feature-group">
        <summary>Submit a paid generation</summary>
        <form
          className="quota-video-form"
          onSubmit={(e) => {
            e.preventDefault();
            intent.current ??= crypto.randomUUID();
            void request(
              "/v1/videos/generations",
              "POST",
              {
                model,
                promptText: prompt,
                ratio,
                duration: seconds,
                outputFormat: "mp4",
              },
              intent.current,
            );
          }}
        >
          <h3 aria-label="Submit a paid generation">
            Submit a paid generation
            <Help>
              Repeated submit with unchanged fields reuses its idempotency key
              and never recreates the job, including after an unknown outcome.
              Editing fields starts a new intent. Leaving this page clears the
              key and local intent.
            </Help>
          </h3>
          <div className="quota-video-fields">
            <label>
              Model alias
              <select
                aria-label="Model alias"
                value={model}
                required
                onChange={(e) => {
                  intent.current = null;
                  setModel(e.target.value);
                }}
              >
                <option value="">Select Runway alias</option>
                {models.map((m) => (
                  <option key={m.id} value={m.id}>
                    {m.id}
                  </option>
                ))}
              </select>
            </label>
            <label>
              Duration (seconds)
              <input
                type="number"
                min={2}
                max={10}
                step={1}
                required
                value={seconds}
                onChange={(e) => {
                  intent.current = null;
                  setSeconds(Number(e.target.value));
                }}
              />
            </label>
            <label>
              Ratio
              <select
                value={ratio}
                onChange={(e) => {
                  intent.current = null;
                  setRatio(e.target.value);
                }}
              >
                <option>1280:720</option>
                <option>720:1280</option>
              </select>
            </label>
          </div>
          <label>
            Prompt
            <textarea
              value={prompt}
              required
              maxLength={1000}
              rows={3}
              onChange={(e) => {
                intent.current = null;
                setPrompt(e.target.value);
              }}
            />
          </label>
          <div className="quota-video-toolbar">
            <button
              className="btn primary"
              disabled={!key || busy || !model || !prompt}
            >
              Submit generation
            </button>
            <button
              className="btn secondary"
              type="button"
              disabled={busy}
              onClick={() => {
                intent.current = null;
                setPrompt("");
              }}
            >
              New submission intent
            </button>
          </div>
        </form>
      </details>
      <details className="feature-group">
        <summary>About video jobs</summary>
        <p className="quota-video-note">
          The console session grants no inference access. Enter a key with
          route:video and access to the selected alias. Only that key’s jobs are
          visible. No automatic polling, retries or generation occurs.
          Failed/cancelled jobs retain unknown charges until proven
          reconciliation. TPM cannot be inferred from video seconds.
        </p>
      </details>
    </section>
  );
}
