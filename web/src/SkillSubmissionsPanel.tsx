import { useEffect, useRef, useState } from "react";
import { Plus, RefreshCw } from "lucide-react";
import { api, can, time, type Config } from "./api";
import { SkillEditor } from "./SkillEditor";
import { SkillPreview } from "./SkillPreview";
import { newSkill, type SkillDefinition } from "./skillRegistry";

// Members submit skills, the server scans every submission, and a
// global admin other than the submitter approves (publishing the scanned
// revision) or rejects. The console only presents; the server decides.
type Finding = { rule: string; path: string; line: number };
export type SkillSubmission = {
  id: string;
  skill_id: string;
  team: string;
  name: string;
  submitted_by: string;
  status: "pending" | "scan_failed" | "approved" | "rejected";
  version: number;
  content_hash: string;
  files_sha256: string;
  scan: {
    scanner: string;
    passed: boolean;
    findings: Finding[];
    truncated: boolean;
  };
  scanned_at?: string;
  reviewed_by?: string;
  reviewed_at?: string;
  reason?: string;
  published_revision: number | null;
  created_at?: string;
  own: boolean;
  skill?: SkillDefinition;
};
type Page = {
  items: SkillSubmission[];
  total: number;
  limit: number;
  offset: number;
  truncated: boolean;
  reviewer: boolean;
};
const statuses = ["pending", "scan_failed", "approved", "rejected"] as const;
const statusLabel: Record<string, string> = {
  pending: "Pending review",
  scan_failed: "Scan failed",
  approved: "Approved and published",
  rejected: "Rejected",
};
const ruleLabel: Record<string, string> = {
  secret_material: "Secret or credential material",
  remote_code_execution: "Downloads and runs remote code",
  destructive_command: "Destructive command",
  credential_access: "Reads local credentials",
  instruction_override: "Tries to override instructions",
  hidden_unicode: "Hidden or direction-changing characters",
};
function validSubmission(v: unknown): v is SkillSubmission {
  if (!v || typeof v !== "object") return false;
  const o = v as Record<string, unknown>;
  const scan = o.scan as Record<string, unknown> | undefined;
  return (
    typeof o.id === "string" &&
    /^sub_[a-f0-9]{24}$/.test(o.id) &&
    typeof o.skill_id === "string" &&
    typeof o.team === "string" &&
    typeof o.name === "string" &&
    typeof o.submitted_by === "string" &&
    statuses.includes(o.status as never) &&
    Number.isSafeInteger(o.version) &&
    typeof o.own === "boolean" &&
    !!scan &&
    typeof scan.passed === "boolean" &&
    Array.isArray(scan.findings) &&
    scan.findings.every(
      (f) =>
        f &&
        typeof f.rule === "string" &&
        typeof f.path === "string" &&
        Number.isSafeInteger(f.line),
    )
  );
}
function validPage(v: unknown): v is Page {
  if (!v || typeof v !== "object") return false;
  const o = v as Record<string, unknown>;
  return (
    Array.isArray(o.items) &&
    o.items.every(validSubmission) &&
    Number.isSafeInteger(o.total) &&
    typeof o.reviewer === "boolean"
  );
}
export function SkillSubmissionsPanel({
  config,
  csrf,
  onPublished,
}: {
  config: Config;
  csrf: string;
  onPublished: () => void;
}) {
  const canSubmit = can(config, "skills:submit");
  const canReview =
    config.admin_role === "admin" && can(config, "skills:review");
  const [status, setStatus] = useState("");
  const [page, setPage] = useState<Page | null>(null);
  const [selected, setSelected] = useState<SkillSubmission | null>(null);
  const [composing, setComposing] = useState(false);
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [reload, setReload] = useState(0);
  const generation = useRef(0);
  useEffect(() => {
    const abort = new AbortController();
    const params = new URLSearchParams({ limit: "50" });
    if (status) params.set("status", status);
    void api<unknown>(`/skill-submissions?${params}`, { signal: abort.signal })
      .then((value) => {
        if (!validPage(value)) throw new Error("Invalid submissions response");
        setPage(value);
      })
      .catch((cause) => {
        if (!abort.signal.aborted) {
          setPage(null);
          setError((cause as Error).message);
        }
      });
    return () => abort.abort();
  }, [status, reload, config.version]);
  async function open(id: string) {
    const current = ++generation.current;
    setSelected(null);
    setReason("");
    setError("");
    try {
      const value = await api<unknown>(
        `/skill-submissions/${encodeURIComponent(id)}`,
      );
      if (!validSubmission(value) || value.id !== id)
        throw new Error("Invalid submission response");
      if (generation.current === current) setSelected(value);
    } catch (cause) {
      if (generation.current === current) setError((cause as Error).message);
    }
  }
  async function write(path: string, body: unknown) {
    setBusy(true);
    setError("");
    try {
      const value = await api<unknown>(
        path,
        { method: "POST", body: JSON.stringify(body) },
        csrf,
      );
      setReload((v) => v + 1);
      return value;
    } catch (cause) {
      setError((cause as Error).message);
      throw cause;
    } finally {
      setBusy(false);
    }
  }
  return (
    <section className="panel skill-submissions" aria-label="Skill submissions">
      <header>
        <div>
          <h2>{canReview ? "Skill review queue" : "Skill submissions"}</h2>
          <p>
            Every submission is scanned before review. A failed scan cannot be
            approved; approval publishes the scanned revision to its grants.
          </p>
        </div>
        <div className="skill-actions">
          <label>
            Status
            <select
              aria-label="Filter submissions by status"
              value={status}
              onChange={(e) => setStatus(e.target.value)}
            >
              <option value="">All</option>
              {statuses.map((s) => (
                <option key={s} value={s}>
                  {statusLabel[s]}
                </option>
              ))}
            </select>
          </label>
          <button
            className="identity-button"
            type="button"
            disabled={busy}
            onClick={() => setReload((v) => v + 1)}
          >
            <RefreshCw size={15} />
            Refresh submissions
          </button>
          {canSubmit && (
            <button
              className="primary"
              type="button"
              disabled={busy}
              onClick={() => {
                setSelected(null);
                setComposing(true);
              }}
            >
              <Plus size={15} />
              Submit a skill
            </button>
          )}
        </div>
      </header>
      {error && (
        <p className="error-banner" role="alert">
          {error}
        </p>
      )}
      {composing && canSubmit && (
        <SkillEditor
          initial={{
            ...newSkill(),
            team: config.viewer_team_ids?.[0] || "",
            allowed_teams: config.viewer_team_ids?.slice(0, 1) || [],
          }}
          existing={false}
          busy={busy}
          title="Submit a skill for review"
          intro="The gateway scans the content now; a reviewer approves or rejects it. Use an existing skill ID of your team to propose a new revision."
          saveLabel="Submit for review"
          onCancel={() => setComposing(false)}
          onSave={async (skill) => {
            const value = await write("/skill-submissions", {
              skill: { ...skill, published: false, disabled: false },
            });
            setComposing(false);
            if (validSubmission(value)) await open(value.id);
          }}
        />
      )}
      <div className="skill-history-scroll">
        <table>
          <thead>
            <tr>
              <th>Skill</th>
              <th>Team</th>
              <th>Submitted by</th>
              <th>Status</th>
              <th>Scan</th>
              <th>Created</th>
            </tr>
          </thead>
          <tbody>
            {page?.items.map((item) => (
              <tr key={item.id}>
                <td>
                  <button
                    className="link-button"
                    type="button"
                    aria-label={`Open submission ${item.skill_id}`}
                    onClick={() => void open(item.id)}
                  >
                    {item.name} <code>{item.skill_id}</code>
                  </button>
                </td>
                <td>{item.team}</td>
                <td>{item.own ? "You" : item.submitted_by}</td>
                <td>{statusLabel[item.status]}</td>
                <td>
                  {item.scan.passed
                    ? "Passed"
                    : `${item.scan.findings.length} finding${item.scan.findings.length === 1 ? "" : "s"}`}
                </td>
                <td>{item.created_at ? time(item.created_at) : ""}</td>
              </tr>
            ))}
            {page && page.items.length === 0 && (
              <tr>
                <td colSpan={6} className="muted">
                  No submissions.
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>
      {selected && (
        <div
          className="skill-submission-detail"
          data-testid="submission-detail"
        >
          <h3>
            {selected.name} · {statusLabel[selected.status]}
          </h3>
          <p className="muted">
            Scanner {selected.scan.scanner} · content hash{" "}
            <code>{selected.content_hash}</code>
            {selected.published_revision !== null
              ? ` · published revision ${selected.published_revision}`
              : ""}
          </p>
          {selected.scan.findings.length > 0 && (
            <ul className="skill-findings" aria-label="Scan findings">
              {selected.scan.findings.map((f) => (
                <li key={`${f.rule}:${f.path}:${f.line}`}>
                  {ruleLabel[f.rule] || f.rule} · <code>{f.path}</code> line{" "}
                  {f.line}
                </li>
              ))}
              {selected.scan.truncated && <li>More findings were cut.</li>}
            </ul>
          )}
          {selected.reason && (
            <p>
              Review note: <q>{selected.reason}</q>
            </p>
          )}
          {canReview &&
            !selected.own &&
            (selected.status === "pending" ||
              selected.status === "scan_failed") && (
              <div className="skill-review-actions">
                <button
                  className="primary"
                  type="button"
                  disabled={busy || selected.status !== "pending"}
                  onClick={() => {
                    if (
                      window.confirm(
                        `Approve and publish ${selected.skill_id} to its team grants?`,
                      )
                    )
                      void write(`/skill-submissions/${selected.id}/approve`, {
                        version: selected.version,
                      })
                        .then(() => {
                          onPublished();
                          return open(selected.id);
                        })
                        .catch(() => {});
                  }}
                >
                  Approve and publish
                </button>
                <label>
                  Rejection reason
                  <textarea
                    aria-label="Rejection reason"
                    value={reason}
                    maxLength={500}
                    rows={2}
                    disabled={busy}
                    onChange={(e) => setReason(e.target.value)}
                  />
                </label>
                <button
                  className="identity-button"
                  type="button"
                  disabled={busy || !reason.trim()}
                  onClick={() =>
                    void write(`/skill-submissions/${selected.id}/reject`, {
                      version: selected.version,
                      reason: reason.trim(),
                    })
                      .then(() => open(selected.id))
                      .catch(() => {})
                  }
                >
                  Reject submission
                </button>
              </div>
            )}
          {canReview && selected.own && (
            <p className="muted">
              Another administrator must review your own submission.
            </p>
          )}
          {selected.skill && (
            <SkillPreview
              skill={selected.skill}
              hash={selected.files_sha256}
              revision="Submitted content"
            />
          )}
        </div>
      )}
    </section>
  );
}
