import { Modal } from "./Modal";
import { useTeamNames } from "./teamNames";
import { RowMenu } from "./RowMenu";
import { PageTitle } from "./PageTitle";
import "./contentCapture.css";
import { Help, More } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import {
  contentLevelLabels,
  contentPermissionShort,
  contentRoleLabels,
  type LadderRung,
} from "./contentAccess";
import {
  identifierLabels,
  identifiersWidening,
  type PolicyIdentifiers,
} from "./providerRequestLabels";

// Content capture: per-team policies, explicit reader
// grants and deletion for the global administrator, and the audited reveal
// of one request's captured content in the request details. What a session
// reads follows the content permissions of its role (the ladder); the server
// decides every read, the console only hides what a session cannot do.

type Policy = {
  team: string;
  capture: "request" | "response" | "both";
  sample_rate: number;
  retention_days: number;
  max_bytes: number;
  keys: string[];
  models: string[];
  disabled: boolean;
  // content_capture_evaluation: the copies of the request a
  // record keeps, who may use it, and the operations captured.
  request_view?: View;
  purposes?: Purpose[];
  operations?: string[];
  // The evaluation purpose's own limits: a share of the captured
  // requests, some models and operations, a shorter retention.
  evaluation?: EvaluationLimits;
  // content_capture_media: the bounds of the team's captured media.
  media?: MediaLimits;
  // How the team's organization, team and key IDs leave the gateway as
  // provider request labels: plain, or hashed.
  identifiers?: PolicyIdentifiers;
  // stored_content_redaction (Enterprise): personal data in what the
  // team's records store becomes typed markers; the provider still gets
  // the request as sent.
  redaction?: Redaction;
};
type RedactionLevel = "off" | "essential" | "strict";
type Redaction = {
  level?: RedactionLevel;
  entities?: string[];
  allow?: string[];
};
const redactionLabels: Record<RedactionLevel, string> = {
  off: "Off: store as captured",
  essential: "Essential: local detectors",
  strict: "Strict: local detectors and the detection service",
};
type MediaLimits = {
  disabled?: boolean;
  max_items?: number;
  max_item_bytes?: number;
  max_team_bytes?: number;
};
type EvaluationLimits = {
  sample_rate?: number;
  retention_days?: number;
  models?: string[];
  operations?: string[];
};
type View = "received" | "sent" | "both";
type Purpose = "audit" | "evaluation" | "app_spans";
// What became of a team's evaluation capture policy when it was folded
// into content capture.
type Fold = {
  team_id: string;
  outcome: "created" | "merged" | "kept_audit" | "skipped";
  folded_at: string;
  detail: {
    reason?: string;
    content_source: string;
    eval_sample_rate: number;
    eval_retention_days: number;
    evaluation_limits?: EvaluationLimits;
  };
};
const allOperations = ["chat", "messages", "responses", "generate_content"];
const operationLabels: Record<string, string> = {
  chat: "Chat Completions",
  messages: "Messages",
  responses: "Responses",
  generate_content: "generateContent",
};
const viewLabels: Record<View, string> = {
  received: "As received (before guardrails)",
  sent: "As sent (after input guardrails)",
  both: "Both views",
};
const foldLabels: Record<Fold["outcome"], string> = {
  created: "Became a policy for evaluation",
  merged: "Audit policy kept, evaluation added",
  kept_audit: "Audit policy kept, evaluation not added",
  skipped: "Not moved",
};
// widening lists what a policy about to be saved captures beyond the team's
// current one, in words. Saving a wider capture asks for a second click:
// more content kept, for longer, or for more readers, is never a slip.
export function widening(
  next: {
    capture: string;
    sample_rate: number;
    retention_days: number;
    max_bytes: number;
    keys: string[];
    models: string[];
    disabled: boolean;
    request_view: View;
    purposes: Purpose[];
    operations: string[];
    evaluation?: EvaluationLimits;
    identifiers?: PolicyIdentifiers;
  },
  current: Policy | undefined,
  views: boolean,
): string[] {
  // The identifiers choice restricts what leaves the gateway whatever the
  // policy captures, so it is checked first and also for a disabled policy.
  const exposed = identifiersWidening(next.identifiers, current?.identifiers);
  if (next.disabled) return exposed;
  if (!current || current.disabled)
    return ["starts capturing this team's requests", ...exposed];
  const out: string[] = [...exposed];
  const sides = (c: string) => (c === "both" ? ["request", "response"] : [c]);
  for (const side of sides(next.capture))
    if (!sides(current.capture).includes(side))
      out.push(`also keeps the ${side}`);
  if (next.sample_rate > current.sample_rate)
    out.push(
      `captures ${(next.sample_rate * 100).toFixed(1)}% of requests instead of ${(current.sample_rate * 100).toFixed(1)}%`,
    );
  if (next.retention_days > current.retention_days)
    out.push(
      `keeps records ${next.retention_days} days instead of ${current.retention_days}`,
    );
  if (next.max_bytes > current.max_bytes)
    out.push(`keeps up to ${next.max_bytes} bytes per side`);
  const filter = (name: string, now: string[], before: string[]) => {
    if (before.length && (!now.length || now.some((v) => !before.includes(v))))
      out.push(
        now.length
          ? `adds ${name} ${now.filter((v) => !before.includes(v)).join(", ")}`
          : `captures every ${name.replace(/s$/, "")}, not only ${before.join(", ")}`,
      );
  };
  filter("keys", next.keys, current.keys);
  filter("models", next.models, current.models);
  if (!views) return out;
  const purposes = current.purposes ?? ["audit"];
  if (next.purposes.includes("evaluation") && !purposes.includes("evaluation"))
    out.push("lets judges and evaluation reviewers read the sent view");
  if (next.purposes.includes("audit") && !purposes.includes("audit"))
    out.push("lets content readers read the records");
  const kept = (v: string) => (v === "both" ? ["received", "sent"] : [v]);
  for (const view of kept(next.request_view))
    if (!kept(current.request_view ?? "received").includes(view))
      out.push(`also keeps the request as ${view}`);
  // The evaluation limits: evaluation reading more of what is captured.
  if (next.purposes.includes("evaluation") && purposes.includes("evaluation")) {
    const now = next.evaluation ?? {};
    const was = current.evaluation ?? {};
    if ((now.sample_rate ?? 1) > (was.sample_rate ?? 1))
      out.push(
        `evaluation reads ${((now.sample_rate ?? 1) * 100).toFixed(1)}% of captured requests instead of ${((was.sample_rate ?? 1) * 100).toFixed(1)}%`,
      );
    const days = (l: EvaluationLimits, p: { retention_days: number }) =>
      l.retention_days || p.retention_days;
    if (days(now, next) > days(was, current))
      out.push(
        `evaluation reads records for ${days(now, next)} days instead of ${days(was, current)}`,
      );
    for (const [name, a, b] of [
      ["models", now.models ?? [], was.models ?? []],
      ["operations", now.operations ?? [], was.operations ?? []],
    ] as [string, string[], string[]][])
      if (b.length && (!a.length || a.some((v) => !b.includes(v))))
        out.push(
          a.length
            ? `evaluation also reads ${name} ${a.filter((v) => !b.includes(v)).join(", ")}`
            : `evaluation reads every captured ${name.replace(/s$/, "")}, not only ${b.join(", ")}`,
        );
  }
  const before = current.operations?.length
    ? current.operations
    : allOperations;
  const added = next.operations.filter((op) => !before.includes(op));
  if (added.length)
    out.push(
      `also captures ${added.map((op) => operationLabels[op] ?? op).join(", ")}`,
    );
  return out;
}

// The view a policy has when none is chosen: it follows the purposes.
function defaultView(purposes: Purpose[]): View {
  const audit = purposes.includes("audit");
  const evaluation = purposes.includes("evaluation");
  return audit && evaluation ? "both" : evaluation ? "sent" : "received";
}
type PolicyView = {
  policy: Policy;
  source: "yaml" | "console";
  yaml?: Policy;
  updated_by?: string;
  updated_at?: string;
};
type Reader = {
  user_id: string;
  all_teams: boolean;
  teams: string[];
  granted_by: string;
  granted_at: string;
};
type Overview = {
  enabled: boolean;
  // views: request view, purposes and operations apply
  // (content_capture_evaluation); live_evaluation: rules judge the records
  // kept for evaluation.
  views?: boolean;
  live_evaluation?: boolean;
  migrated?: Fold[];
  // The parts kept beside the request and the answer, each behind its own
  // flag, what the teams' media uses, and the ladder of the built-in roles.
  media?: boolean;
  reasoning?: boolean;
  redaction?: boolean;
  media_usage?: { team_id: string; items: number; bytes: number }[];
  media_limits?: Record<string, number>;
  ladder?: LadderRung[];
  policies: PolicyView[];
  readers: Reader[];
  key: {
    configured: boolean;
    current_ref?: string;
    previous_ref?: string;
    rotation?: KeyRotation;
  };
};
// content_key_rotation: live record counts per key.
type KeyRotation = {
  enabled: boolean;
  current_records: number;
  previous_records: number;
  unknown_records: number;
  complete: boolean;
};
export type CaptureRecord = {
  id: string;
  request_id: string;
  team_id: string;
  key_id: string;
  model: string;
  operation: string;
  status: number;
  captured: string;
  stream: boolean;
  request_bytes: number;
  response_bytes: number;
  request_truncated: boolean;
  response_truncated: boolean;
  output_blocked: boolean;
  occurred_at: string;
  expires_at: string;
  request_view?: View | "none";
  purposes?: Purpose[];
  media_count?: number;
  media_bytes?: number;
  reasoning_bytes?: number;
};
type MediaRef = {
  id: string;
  source: string;
  kind: string;
  content_type: string;
  bytes: number;
  stored: boolean;
  reason?: string;
};
type Side = {
  content_type?: string;
  format: string;
  encoding: string;
  body: string;
  truncated: boolean;
  // A sent view: its API shape, and whether no guardrail changed it (the
  // body is then the received one's).
  dialect?: string;
  same_as_received?: boolean;
};
// A reveal answers what the session's permissions cover of the record's
// team: the exchanged bytes, or input and output as text for a reader
// without the reasoning and media permissions.
type Revealed = {
  level?: string;
  withheld?: string[];
  request?: Side;
  request_sent?: Side;
  response?: Side;
  reasoning?: Side;
  media?: MediaRef[];
  input?: unknown;
  input_unreadable?: boolean;
  output?: string;
  output_truncated?: boolean;
};

const emptyPolicy = {
  team: "",
  capture: "both",
  sample_rate: "1",
  retention_days: "30",
  max_bytes: "65536",
  keys: "",
  models: "",
  disabled: false,
  request_view: "" as View | "",
  purposes: ["audit"] as Purpose[],
  operations: allOperations,
  identifiers: "plain" as PolicyIdentifiers,
  // Redaction of stored content; empty level means essential.
  redaction_level: "" as RedactionLevel | "",
  redaction_entities: "",
  redaction_allow: "",
  // Evaluation limits; empty means the policy's own value.
  eval_sample_rate: "",
  eval_retention_days: "",
  eval_models: "",
  eval_operations: "",
  // Media bounds; empty means the default.
  media_disabled: false,
  media_max_items: "",
  media_max_item_bytes: "",
  media_max_team_bytes: "",
};

// mediaText says a policy's media bounds in words.
function mediaText(m: MediaLimits | undefined): string {
  if (!m) return "default bounds";
  if (m.disabled) return "off for this team";
  const parts: string[] = [];
  if (m.max_items) parts.push(`${m.max_items} per record`);
  if (m.max_item_bytes) parts.push(`${m.max_item_bytes} bytes each`);
  if (m.max_team_bytes) parts.push(`${m.max_team_bytes} bytes for the team`);
  return parts.length ? parts.join(" · ") : "default bounds";
}

// limitsText says a policy's evaluation limits in words.
function limitsText(l: EvaluationLimits | undefined): string {
  if (!l) return "";
  const parts: string[] = [];
  if (l.sample_rate !== undefined)
    parts.push(`${(l.sample_rate * 100).toFixed(1)}% of captured requests`);
  if (l.operations?.length)
    parts.push(l.operations.map((op) => operationLabels[op] ?? op).join(", "));
  if (l.models?.length) parts.push(`models ${l.models.join(", ")}`);
  if (l.retention_days) parts.push(`${l.retention_days} days`);
  return parts.join(" · ");
}

function list(value: string): string[] {
  return value
    .split(",")
    .map((v) => v.trim())
    .filter(Boolean);
}

export function ContentCapturePage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [overview, setOverview] = useState<Overview | null>(null);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const teamNames = useTeamNames();
  const [editing, setEditing] = useState(false);
  const [form, setForm] = useState(emptyPolicy);
  const [granting, setGranting] = useState(false);
  const [grant, setGrant] = useState({ user: "", teams: "", all: false });
  const [erase, setErase] = useState({ team: "", request: "", before: "" });
  // Grants need a named administrator granting someone else; the server
  // refuses the rest, the console says so up front.
  const grantor = config.admin_user_id || "";
  const grantBlocked = !grantor
    ? "Sign in as a named administrator to grant content:read"
    : grant.user === grantor
      ? "You cannot grant content:read to yourself"
      : "";
  const request = useRef(0);
  async function load() {
    const id = ++request.current;
    try {
      const next = await api<Overview>("/content-capture");
      if (id === request.current) setOverview(next);
    } catch (e) {
      if (id === request.current) setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version]);
  async function run(action: () => Promise<unknown>, done: string) {
    setBusy(true);
    setMessage("");
    try {
      await action();
      setMessage(done);
      await load();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const views = !!overview?.views;
  // A judge reads the sent view and the answer: a policy that keeps
  // neither cannot serve evaluation, and the server refuses it.
  const evaluation = form.purposes.includes("evaluation");
  const policyBlocked = !views
    ? ""
    : !form.purposes.length
      ? "Choose at least one purpose"
      : !form.operations.length
        ? "Choose at least one operation"
        : evaluation && form.capture !== "both"
          ? "Evaluation needs the request and the response"
          : evaluation && form.request_view === "received"
            ? "Evaluation reads the sent view: choose As sent or Both views"
            : "";
  // The evaluation limits as the API takes them; none when every field is
  // empty or the purpose is off.
  const limitFields: EvaluationLimits = {
    ...(form.eval_sample_rate
      ? { sample_rate: Number(form.eval_sample_rate) }
      : {}),
    ...(form.eval_retention_days
      ? { retention_days: Number(form.eval_retention_days) }
      : {}),
    ...(list(form.eval_models).length
      ? { models: list(form.eval_models) }
      : {}),
    ...(list(form.eval_operations).length
      ? { operations: list(form.eval_operations) }
      : {}),
  };
  const evaluationLimits =
    evaluation && Object.keys(limitFields).length ? limitFields : undefined;
  // The media bounds as the API takes them; none when every field is empty.
  // They travel back unchanged with the flag off: saving must not drop them.
  const mediaFields: MediaLimits = {
    ...(form.media_disabled ? { disabled: true } : {}),
    ...(form.media_max_items
      ? { max_items: Number(form.media_max_items) }
      : {}),
    ...(form.media_max_item_bytes
      ? { max_item_bytes: Number(form.media_max_item_bytes) }
      : {}),
    ...(form.media_max_team_bytes
      ? { max_team_bytes: Number(form.media_max_team_bytes) }
      : {}),
  };
  const mediaLimits = Object.keys(mediaFields).length ? mediaFields : undefined;
  const mediaOn = !!overview?.media;
  // What saving the form would add to the team's current capture, and the
  // exact form the operator confirmed it for.
  const body = {
    capture: form.capture,
    sample_rate: Number(form.sample_rate),
    retention_days: Number(form.retention_days),
    max_bytes: Number(form.max_bytes),
    keys: list(form.keys),
    models: list(form.models),
    disabled: form.disabled,
    // With the views off the stored choices travel back unchanged: saving
    // here must not drop them.
    ...(form.request_view ? { request_view: form.request_view } : {}),
    purposes: form.purposes,
    operations: allOperations.filter((op) => form.operations.includes(op)),
    ...(evaluationLimits ? { evaluation: evaluationLimits } : {}),
    ...(mediaLimits ? { media: mediaLimits } : {}),
    identifiers: form.identifiers,
    ...(form.redaction_level ||
    form.redaction_entities.trim() ||
    form.redaction_allow.trim()
      ? {
          redaction: {
            ...(form.redaction_level ? { level: form.redaction_level } : {}),
            entities: list(form.redaction_entities),
            allow: form.redaction_allow
              .split("\n")
              .map((v) => v.trim())
              .filter(Boolean),
          },
        }
      : {}),
  };
  const wider = widening(
    {
      ...body,
      request_view: form.request_view || defaultView(form.purposes),
    },
    overview?.policies.find((v) => v.policy.team === form.team)?.policy,
    views,
  );
  const formKey = JSON.stringify([form.team, body]);
  const [asking, setAsking] = useState("");
  const toggle = <T extends string>(items: T[], item: T, on: boolean) =>
    on
      ? [...items.filter((x) => x !== item), item]
      : items.filter((x) => x !== item);
  const send = (path: string, method: string, body?: unknown) =>
    api(
      path,
      { method, body: body === undefined ? undefined : JSON.stringify(body) },
      csrf,
    );
  const savePolicy = () =>
    run(async () => {
      await send(
        `/content-capture/policies/${encodeURIComponent(form.team)}`,
        "PUT",
        body,
      );
      setEditing(false);
      setAsking("");
    }, "Capture policy saved");
  return (
    <div className="content-capture-page">
      <div className="page-heading compact">
        <div>
          <PageTitle title="Content capture">
            Stores the request and response bodies of a team's inference
            requests, encrypted, for audit. Nothing is captured without a team
            policy. What a person reads follows the content permissions of their
            role, listed under Who reads what, and every read is recorded in the
            audit log.
            {views
              ? " A policy can also keep the request as it was sent on, after the input guardrails masked it, and let evaluation read that view: judges never read the request as received."
              : ""}{" "}
            Captured prompts and answers can contain personal data. Keep
            retention short and restrict access to the received view.
          </PageTitle>
        </div>
        <button
          type="button"
          className="identity-button primary"
          disabled={busy || !overview || editing}
          onClick={() => {
            setForm(emptyPolicy);
            setAsking("");
            setEditing(true);
          }}
        >
          Add policy
        </button>
      </div>
      {message && <div className="identity-message">{message}</div>}
      {editing && (
        <Modal
          title="Capture policy"
          onClose={() => setEditing(false)}
          busy={busy}
        >
          {message && (
            <p role="alert" className="identity-message">
              {message}
            </p>
          )}
          <div className="identity-form">
            <div className="panel-head">
              <button
                type="button"
                className="identity-button"
                disabled={busy}
                onClick={() => setEditing(false)}
              >
                Cancel
              </button>
            </div>
            <div className="identity-grid">
              <label>
                Team ID
                <input
                  value={form.team}
                  onChange={(e) => setForm({ ...form, team: e.target.value })}
                />
              </label>
              <label>
                Capture
                <select
                  value={form.capture}
                  onChange={(e) =>
                    setForm({ ...form, capture: e.target.value })
                  }
                >
                  <option value="both">Request and response</option>
                  <option value="request">Request only</option>
                  <option value="response">Response only</option>
                </select>
              </label>
              <label>
                Sample rate (0-1]
                <input
                  value={form.sample_rate}
                  onChange={(e) =>
                    setForm({ ...form, sample_rate: e.target.value })
                  }
                />
              </label>
              <label>
                Retention (days, 1-3650)
                <input
                  value={form.retention_days}
                  onChange={(e) =>
                    setForm({ ...form, retention_days: e.target.value })
                  }
                />
              </label>
              <label>
                Max bytes per side (1024-1048576)
                <input
                  value={form.max_bytes}
                  onChange={(e) =>
                    setForm({ ...form, max_bytes: e.target.value })
                  }
                />
              </label>
              {views && (
                <>
                  <fieldset className="capture-choices">
                    <legend>Purposes</legend>
                    <label>
                      <input
                        type="checkbox"
                        checked={form.purposes.includes("audit")}
                        onChange={(e) =>
                          setForm({
                            ...form,
                            purposes: toggle(
                              form.purposes,
                              "audit",
                              e.target.checked,
                            ),
                          })
                        }
                      />{" "}
                      Audit (readers of the received view)
                    </label>
                    <label>
                      <input
                        type="checkbox"
                        checked={evaluation}
                        onChange={(e) =>
                          setForm({
                            ...form,
                            purposes: toggle(
                              form.purposes,
                              "evaluation",
                              e.target.checked,
                            ),
                          })
                        }
                      />{" "}
                      Evaluation (judges and reviewers read the sent view)
                    </label>
                    {config.features.otlp_ingest && (
                      <label>
                        <input
                          type="checkbox"
                          checked={form.purposes.includes("app_spans")}
                          onChange={(e) =>
                            setForm({
                              ...form,
                              purposes: toggle(
                                form.purposes,
                                "app_spans",
                                e.target.checked,
                              ),
                            })
                          }
                        />{" "}
                        Application spans (keep the messages of spans sent over
                        OTLP)
                      </label>
                    )}
                  </fieldset>
                  <label>
                    Request view
                    <select
                      aria-label="Request view"
                      value={form.request_view}
                      onChange={(e) =>
                        setForm({
                          ...form,
                          request_view: e.target.value as View | "",
                        })
                      }
                    >
                      <option value="">
                        Follow the purposes (
                        {viewLabels[defaultView(form.purposes)]})
                      </option>
                      <option value="received">{viewLabels.received}</option>
                      <option value="sent">{viewLabels.sent}</option>
                      <option value="both">{viewLabels.both}</option>
                    </select>
                  </label>
                  <fieldset className="capture-choices">
                    <legend>Operations</legend>
                    {allOperations.map((op) => (
                      <label key={op}>
                        <input
                          type="checkbox"
                          checked={form.operations.includes(op)}
                          onChange={(e) =>
                            setForm({
                              ...form,
                              operations: toggle(
                                form.operations,
                                op,
                                e.target.checked,
                              ),
                            })
                          }
                        />{" "}
                        {operationLabels[op]}
                      </label>
                    ))}
                  </fieldset>
                </>
              )}
            </div>
            <More summary="Scope, redaction and optional limits">
              <div className="identity-grid">
                <label>
                  Identifiers in provider request labels
                  <select
                    aria-label="Identifiers in provider request labels"
                    value={form.identifiers}
                    onChange={(e) =>
                      setForm({
                        ...form,
                        identifiers: e.target.value as PolicyIdentifiers,
                      })
                    }
                  >
                    <option value="plain">{identifierLabels.plain}</option>
                    <option value="hashed">{identifierLabels.hashed}</option>
                  </select>
                </label>
                {overview?.redaction && (
                  <>
                    <label>
                      Redaction of stored content
                      <select
                        aria-label="Redaction of stored content"
                        value={form.redaction_level}
                        onChange={(e) =>
                          setForm({
                            ...form,
                            redaction_level: e.target.value as
                              RedactionLevel | "",
                          })
                        }
                      >
                        <option value="">
                          {redactionLabels.essential} (default)
                        </option>
                        <option value="off">{redactionLabels.off}</option>
                        <option value="essential">
                          {redactionLabels.essential}
                        </option>
                        <option value="strict">{redactionLabels.strict}</option>
                      </select>
                    </label>
                    <label>
                      Only these entity types (comma separated, empty for all)
                      <input
                        aria-label="Redacted entity types"
                        value={form.redaction_entities}
                        onChange={(e) =>
                          setForm({
                            ...form,
                            redaction_entities: e.target.value,
                          })
                        }
                      />
                    </label>
                    <label>
                      Values kept as they are (one RE2 pattern per line)
                      <textarea
                        aria-label="Redaction exceptions"
                        value={form.redaction_allow}
                        onChange={(e) =>
                          setForm({ ...form, redaction_allow: e.target.value })
                        }
                      />
                    </label>
                  </>
                )}
                <label>
                  Only these key IDs (comma separated)
                  <input
                    value={form.keys}
                    onChange={(e) => setForm({ ...form, keys: e.target.value })}
                  />
                </label>
                <label>
                  Only these model aliases (comma separated)
                  <input
                    value={form.models}
                    onChange={(e) =>
                      setForm({ ...form, models: e.target.value })
                    }
                  />
                </label>
                <label className="identity-check-inline">
                  <input
                    type="checkbox"
                    checked={form.disabled}
                    onChange={(e) =>
                      setForm({ ...form, disabled: e.target.checked })
                    }
                  />{" "}
                  Disabled
                </label>
                {views && evaluation && (
                  <fieldset
                    className="capture-choices capture-limits"
                    aria-label="Evaluation limits"
                  >
                    <legend>
                      Evaluation limits (empty: same as the policy)
                    </legend>
                    <label>
                      Share of captured requests (0-1]
                      <input
                        value={form.eval_sample_rate}
                        placeholder="1"
                        onChange={(e) =>
                          setForm({ ...form, eval_sample_rate: e.target.value })
                        }
                      />
                    </label>
                    <label>
                      Evaluation retention (days)
                      <input
                        value={form.eval_retention_days}
                        placeholder={form.retention_days}
                        onChange={(e) =>
                          setForm({
                            ...form,
                            eval_retention_days: e.target.value,
                          })
                        }
                      />
                    </label>
                    <label>
                      Evaluation models (comma separated)
                      <input
                        value={form.eval_models}
                        onChange={(e) =>
                          setForm({ ...form, eval_models: e.target.value })
                        }
                      />
                    </label>
                    <label>
                      Evaluation operations (comma separated)
                      <input
                        value={form.eval_operations}
                        placeholder="chat, messages, responses, generate_content"
                        onChange={(e) =>
                          setForm({ ...form, eval_operations: e.target.value })
                        }
                      />
                    </label>
                  </fieldset>
                )}
                {views && mediaOn && (
                  <fieldset
                    className="capture-choices capture-limits"
                    aria-label="Media bounds"
                  >
                    <legend>Captured images and audio</legend>
                    <label>
                      <input
                        type="checkbox"
                        checked={form.media_disabled}
                        onChange={(e) =>
                          setForm({ ...form, media_disabled: e.target.checked })
                        }
                      />{" "}
                      Keep no media for this team
                    </label>
                    <label>
                      Attachments per record
                      <input
                        type="number"
                        min="1"
                        max={overview?.media_limits?.max_max_items ?? 16}
                        value={form.media_max_items}
                        placeholder={String(
                          overview?.media_limits?.default_max_items ?? 4,
                        )}
                        onChange={(e) =>
                          setForm({ ...form, media_max_items: e.target.value })
                        }
                      />
                    </label>
                    <label>
                      Bytes per attachment
                      <input
                        type="number"
                        min={overview?.media_limits?.min_max_item_bytes ?? 1024}
                        max={
                          overview?.media_limits?.max_max_item_bytes ?? 10485760
                        }
                        value={form.media_max_item_bytes}
                        placeholder={String(
                          overview?.media_limits?.default_max_item_bytes ??
                            2097152,
                        )}
                        onChange={(e) =>
                          setForm({
                            ...form,
                            media_max_item_bytes: e.target.value,
                          })
                        }
                      />
                    </label>
                    <label>
                      Bytes for the whole team
                      <input
                        type="number"
                        min={
                          overview?.media_limits?.min_max_team_bytes ?? 1048576
                        }
                        value={form.media_max_team_bytes}
                        placeholder={String(
                          overview?.media_limits?.default_max_team_bytes ??
                            1073741824,
                        )}
                        onChange={(e) =>
                          setForm({
                            ...form,
                            media_max_team_bytes: e.target.value,
                          })
                        }
                      />
                    </label>
                  </fieldset>
                )}
              </div>
            </More>
            <div className="identity-form-foot">
              <span>
                {policyBlocked ||
                  (views && evaluation && !overview?.live_evaluation
                    ? "Saved now; rules judge these records once live evaluation (eval_capture) is on"
                    : "Replaces the team's YAML entry until removed")}
              </span>
              <button
                className="identity-button primary"
                disabled={busy || !form.team || !!policyBlocked}
                onClick={() => {
                  // A wider capture is saved on the second click, for the form
                  // exactly as it was confirmed.
                  if (wider.length) {
                    setAsking(formKey);
                    return;
                  }
                  void savePolicy();
                }}
              >
                Save policy
              </button>
            </div>
            {asking === formKey && wider.length > 0 && (
              <div
                className="drawer-note capture-confirm"
                role="alert"
                aria-label="Confirm wider capture"
              >
                <strong>
                  This policy captures more than the team's current one:
                </strong>
                <ul>
                  {wider.map((w) => (
                    <li key={w}>{w}</li>
                  ))}
                </ul>
                <span>
                  <button
                    className="identity-button primary"
                    disabled={busy}
                    onClick={() => void savePolicy()}
                  >
                    Confirm and save
                  </button>{" "}
                  <button
                    className="identity-button"
                    onClick={() => setAsking("")}
                  >
                    Cancel
                  </button>
                </span>
              </div>
            )}
          </div>
        </Modal>
      )}
      {!overview?.policies.length ? (
        <p data-records>
          {overview
            ? "No team has a capture policy: nothing is captured"
            : message
              ? "Capture policies unavailable."
              : "Loading capture policies…"}
        </p>
      ) : (
        <div
          className="panel identity-list"
          aria-label="Capture policies"
          data-records
        >
          <div className="identity-list-head">
            <span>Team</span>
            <span>Capture</span>
            <span>Scope and limits</span>
            <span>Status</span>
            <span>Actions</span>
          </div>
          {overview.policies.map((v) => (
            <div className="identity-row" key={v.policy.team}>
              <div>
                <strong title={v.policy.team}>
                  {teamNames[v.policy.team] ?? v.policy.team}
                </strong>
                <small>
                  {v.source === "console"
                    ? `Console${v.updated_by ? ` · ${v.updated_by}` : ""}`
                    : "YAML"}
                </small>
              </div>
              <span>
                {v.policy.capture} · {(v.policy.sample_rate * 100).toFixed(1)}%
                · {v.policy.retention_days} days
              </span>
              <span className="identity-scopes">
                {v.policy.max_bytes} bytes
                {v.policy.keys.length
                  ? ` · keys ${v.policy.keys.join(", ")}`
                  : ""}
                {v.policy.models.length
                  ? ` · models ${v.policy.models.join(", ")}`
                  : ""}
                {v.policy.identifiers === "hashed"
                  ? " · identifiers hashed"
                  : ""}
                {overview?.redaction &&
                  ` · redaction ${v.policy.redaction?.level ?? "essential"}`}
                {views && (
                  <>
                    {" · "}
                    {(v.policy.purposes ?? ["audit"]).join(" + ")} ·{" "}
                    {v.policy.request_view ?? "received"} view
                    {v.policy.operations &&
                    v.policy.operations.length < allOperations.length
                      ? ` · ${v.policy.operations.map((op) => operationLabels[op] ?? op).join(", ")}`
                      : ""}
                    {limitsText(v.policy.evaluation)
                      ? ` · evaluation limited to ${limitsText(v.policy.evaluation)}`
                      : ""}
                  </>
                )}
                {mediaOn && ` · media ${mediaText(v.policy.media)}`}
                {mediaOn &&
                  (() => {
                    const used = overview?.media_usage?.find(
                      (u) => u.team_id === v.policy.team,
                    );
                    return used
                      ? ` (${used.items} stored, ${used.bytes} bytes)`
                      : "";
                  })()}
              </span>
              <span className={v.policy.disabled ? "status-off" : "status-on"}>
                {v.policy.disabled ? "Off" : "Active"}
              </span>
              <RowMenu
                label={`Manage ${teamNames[v.policy.team] ?? v.policy.team}`}
              >
                <button
                  className="identity-button"
                  disabled={busy}
                  onClick={() => {
                    setAsking("");
                    setEditing(true);
                    setForm({
                      team: v.policy.team,
                      capture: v.policy.capture,
                      sample_rate: String(v.policy.sample_rate),
                      retention_days: String(v.policy.retention_days),
                      max_bytes: String(v.policy.max_bytes),
                      keys: v.policy.keys.join(", "),
                      models: v.policy.models.join(", "),
                      disabled: v.policy.disabled,
                      request_view: v.policy.request_view ?? "",
                      identifiers: v.policy.identifiers ?? "plain",
                      redaction_level: v.policy.redaction?.level ?? "",
                      redaction_entities: (
                        v.policy.redaction?.entities ?? []
                      ).join(", "),
                      redaction_allow: (v.policy.redaction?.allow ?? []).join(
                        "\n",
                      ),
                      purposes: v.policy.purposes ?? ["audit"],
                      operations: v.policy.operations?.length
                        ? v.policy.operations
                        : allOperations,
                      eval_sample_rate:
                        v.policy.evaluation?.sample_rate !== undefined
                          ? String(v.policy.evaluation.sample_rate)
                          : "",
                      eval_retention_days: v.policy.evaluation?.retention_days
                        ? String(v.policy.evaluation.retention_days)
                        : "",
                      eval_models: (v.policy.evaluation?.models ?? []).join(
                        ", ",
                      ),
                      eval_operations: (
                        v.policy.evaluation?.operations ?? []
                      ).join(", "),
                      media_disabled: !!v.policy.media?.disabled,
                      media_max_items: v.policy.media?.max_items
                        ? String(v.policy.media.max_items)
                        : "",
                      media_max_item_bytes: v.policy.media?.max_item_bytes
                        ? String(v.policy.media.max_item_bytes)
                        : "",
                      media_max_team_bytes: v.policy.media?.max_team_bytes
                        ? String(v.policy.media.max_team_bytes)
                        : "",
                    });
                  }}
                >
                  Edit
                </button>
                {v.source === "console" && (
                  <button
                    className="identity-button"
                    disabled={busy}
                    onClick={() =>
                      run(
                        () =>
                          send(
                            `/content-capture/policies/${encodeURIComponent(v.policy.team)}`,
                            "DELETE",
                          ),
                        v.yaml
                          ? "Console policy removed; the YAML entry applies"
                          : "Console policy removed",
                      )
                    }
                  >
                    {v.yaml ? "Revert to YAML" : "Remove"}
                  </button>
                )}
              </RowMenu>
            </div>
          ))}
        </div>
      )}
      {overview && (
        <details className="feature-group">
          <summary>Content encryption and rotation</summary>
          <div className="panel">
            {overview && (
              <p className="mcp-review-hint">
                Content key:{" "}
                {overview.key.configured ? (
                  <>
                    configured (reference{" "}
                    <code>{overview.key.current_ref}</code>
                    {overview.key.previous_ref ? (
                      <>
                        , previous <code>{overview.key.previous_ref}</code>
                      </>
                    ) : null}
                    )
                  </>
                ) : (
                  "not configured"
                )}
              </p>
            )}
            {overview?.key.rotation && (
              <div
                className="panel"
                role="region"
                aria-label="Content key rotation"
              >
                <p className="mcp-review-hint">
                  Key rotation: {overview.key.rotation.current_records} records
                  on the current key, {overview.key.rotation.previous_records}{" "}
                  on the previous key
                  {overview.key.rotation.unknown_records > 0
                    ? `, ${overview.key.rotation.unknown_records} on a key that is not configured`
                    : ""}
                  .
                </p>
                <p className="mcp-review-hint">
                  {overview.key.rotation.unknown_records > 0
                    ? "Some records name a key that is not configured: they cannot be read until that key is restored, and the gateway refuses to start until then."
                    : overview.key.rotation.complete
                      ? "Complete: every record uses the current key, so the previous key can be retired."
                      : "In progress: run gateway content-rewrap --apply (safe beside serving replicas, resumable) and keep the previous key until this shows complete."}
                </p>
              </div>
            )}
          </div>
        </details>
      )}
      {views && !!overview?.migrated?.length && (
        <details className="feature-group">
          <summary>
            Moved from evaluation capture
            <Help label="About migrated capture policies">
              Each team's evaluation capture policy became part of its content
              capture policy. Audit goes on as it was, and evaluation reads what
              it read before: nothing is broader than either policy allowed.
            </Help>
          </summary>
          <div
            className="panel identity-list"
            aria-label="Moved from evaluation capture"
          >
            {overview.migrated.map((f) => (
              <div className="identity-row" key={f.team_id}>
                <div>
                  <strong title={f.team_id}>
                    {teamNames[f.team_id] ?? f.team_id}
                  </strong>
                  <small>{new Date(f.folded_at).toLocaleDateString()}</small>
                </div>
                <span>{foldLabels[f.outcome] ?? f.outcome}</span>
                <span className="identity-scopes">
                  {f.detail.reason ||
                    (f.outcome === "merged"
                      ? `Evaluation keeps what it had: ${limitsText(f.detail.evaluation_limits) || "everything the policy captures"}`
                      : `Sampling ${(f.detail.eval_sample_rate * 100).toFixed(1)}%, ${f.detail.eval_retention_days} days`)}
                </span>
              </div>
            ))}
          </div>
        </details>
      )}
      <details className="feature-group">
        <summary>
          Who reads what
          <Help label="About capture permissions">
            What a person reads of captured content follows the content
            permissions of their role. The top role holds all five; each role
            below holds fewer. A custom role ceiling can withhold any of them
            and never adds one. Media store:{" "}
            {overview?.media ? "on" : "off (content_capture_media)"} · reasoning
            part:{" "}
            {overview?.reasoning ? "on" : "off (content_capture_reasoning)"}.
          </Help>
        </summary>
        {overview?.ladder && (
          <div className="panel identity-list" aria-label="Content ladder">
            {overview.ladder.map((rung) => (
              <div className="identity-row" key={rung.role}>
                <div>
                  <strong>{contentRoleLabels[rung.role] ?? rung.role}</strong>
                  <small>
                    <code>{rung.role}</code> · {rung.scope}
                  </small>
                </div>
                <span className="identity-scopes">
                  {rung.permissions
                    .map((p) => contentPermissionShort[p] ?? p)
                    .join(" · ")}
                </span>
              </div>
            ))}
          </div>
        )}
      </details>
      <details className="feature-group">
        <summary>
          Reader grants
          <Help label="About reader grants">
            A grant gives one named user the whole record, received view
            included, for the teams it names. It never reaches a team outside
            the user's own teams or organization, and does not raise a custom
            role ceiling.
          </Help>
        </summary>
        <button className="identity-button" onClick={() => setGranting(true)}>
          New reader grant
        </button>
        {granting && (
          <Modal
            title="New reader grant"
            onClose={() => setGranting(false)}
            busy={busy}
          >
            {message && <p role="alert">{message}</p>}
            <div className="identity-form">
              <div className="identity-grid">
                <label>
                  Console user ID
                  <input
                    value={grant.user}
                    placeholder="usr_..."
                    onChange={(e) =>
                      setGrant({ ...grant, user: e.target.value })
                    }
                  />
                </label>
                <label>
                  Teams (comma separated)
                  <input
                    value={grant.teams}
                    disabled={grant.all}
                    onChange={(e) =>
                      setGrant({ ...grant, teams: e.target.value })
                    }
                  />
                </label>
                <label className="identity-check-inline">
                  <input
                    type="checkbox"
                    checked={grant.all}
                    onChange={(e) =>
                      setGrant({ ...grant, all: e.target.checked })
                    }
                  />{" "}
                  All teams
                </label>
              </div>
              <div className="identity-form-foot">
                <span>
                  {grantBlocked ||
                    "Below the administrator, the received view needs this grant"}
                </span>
                <button
                  className="identity-button primary"
                  disabled={busy || !grant.user || !!grantBlocked}
                  onClick={() =>
                    run(async () => {
                      await send(
                        `/content-capture/readers/${encodeURIComponent(grant.user)}`,
                        "PUT",
                        grant.all
                          ? { all_teams: true }
                          : { teams: list(grant.teams) },
                      );
                      setGranting(false);
                    }, "Reader granted")
                  }
                >
                  Grant content:read
                </button>
              </div>
            </div>
          </Modal>
        )}
        {overview && overview.readers.length > 0 && (
          <div className="panel identity-list" aria-label="Content readers">
            {overview.readers.map((g) => (
              <div className="identity-row" key={g.user_id}>
                <div>
                  <strong>{g.user_id}</strong>
                  <small>granted by {g.granted_by}</small>
                </div>
                <span className="identity-scopes">
                  {g.all_teams
                    ? "All teams"
                    : g.teams.map((id, i) => (
                        <span key={id} title={id}>
                          {i > 0 && ", "}
                          {teamNames[id] ?? id}
                        </span>
                      ))}
                </span>
                <span>{new Date(g.granted_at).toLocaleString()}</span>
                <RowMenu label={`Manage reader ${g.user_id}`}>
                  <button
                    className="identity-button"
                    disabled={busy}
                    onClick={() =>
                      run(
                        () =>
                          send(
                            `/content-capture/readers/${encodeURIComponent(g.user_id)}`,
                            "DELETE",
                          ),
                        "Reader revoked",
                      )
                    }
                  >
                    Revoke
                  </button>
                </RowMenu>
              </div>
            ))}
          </div>
        )}
      </details>
      <details className="feature-group">
        <summary>Delete captured content</summary>
        <div className="panel identity-form" aria-label="Capture deletion form">
          <div className="identity-grid">
            <label>
              Team ID
              <input
                value={erase.team}
                onChange={(e) => setErase({ ...erase, team: e.target.value })}
              />
            </label>
            <label>
              Request ID (optional)
              <input
                value={erase.request}
                onChange={(e) =>
                  setErase({ ...erase, request: e.target.value })
                }
              />
            </label>
            <label>
              Occurred before (optional, RFC 3339)
              <input
                value={erase.before}
                placeholder="2026-01-01T00:00:00Z"
                onChange={(e) => setErase({ ...erase, before: e.target.value })}
              />
            </label>
          </div>
          <div className="identity-form-foot">
            <span>Irreversible; recorded in the audit log with the count</span>
            <button
              className="identity-button danger"
              disabled={busy || !erase.team}
              onClick={() =>
                run(async () => {
                  const out = await send("/content-captures/delete", "POST", {
                    team: erase.team,
                    ...(erase.request ? { request_id: erase.request } : {}),
                    ...(erase.before ? { before: erase.before } : {}),
                  });
                  return out;
                }, "Matching captured records deleted")
              }
            >
              Delete records
            </button>
          </div>
        </div>
      </details>
    </div>
  );
}

// CapturedContent sits in the request details. It renders nothing unless the
// session holds content_structure:read; the content itself is fetched only
// on an explicit click, which the server audits, and only when the session's
// permissions cover more than the record's metadata.
export function CapturedContent({
  config,
  csrf,
  requestId,
}: {
  config: Config | null;
  csrf: string;
  requestId: string;
}) {
  const allowed =
    !!config?.features.content_capture && can(config, "content_structure:read");
  const [records, setRecords] = useState<CaptureRecord[]>([]);
  const [levels, setLevels] = useState<Record<string, string>>({});
  const [shown, setShown] = useState<Record<string, Revealed>>({});
  const [message, setMessage] = useState("");
  const [revealing, setRevealing] = useState<string>();
  const lifetime = useRef<AbortController | null>(null);
  useEffect(() => {
    setRecords([]);
    setShown({});
    setMessage("");
    setRevealing(undefined);
    if (!allowed || !requestId) return;
    const controller = new AbortController();
    lifetime.current = controller;
    api<{ data: CaptureRecord[]; levels?: Record<string, string> }>(
      `/content-captures?request_id=${encodeURIComponent(requestId)}`,
      { signal: controller.signal },
    )
      .then((r) => {
        if (controller.signal.aborted) return;
        setRecords(r.data || []);
        setLevels(r.levels || {});
      })
      .catch((e) => {
        if (!controller.signal.aborted) setMessage((e as Error).message);
      });
    return () => controller.abort();
  }, [allowed, csrf, requestId]);
  if (!allowed) return null;
  if (!records.length)
    return message ? <div className="drawer-note">{message}</div> : null;
  return (
    <section aria-label="Captured content" className="captured-content">
      <h3>Captured payloads</h3>
      {records.map((rec) => {
        const content = shown[rec.id];
        return (
          <div key={rec.id}>
            <p className="drawer-note">
              Captured{" "}
              {rec.captured === "both" ? "request and response" : rec.captured}
              {rec.output_blocked ? " · answer blocked by a guardrail" : ""}
              {rec.purposes?.includes("evaluation")
                ? " · used for evaluation"
                : ""}
              {rec.media_count
                ? ` · ${rec.media_count} media attachment${rec.media_count === 1 ? "" : "s"}`
                : ""}
              {rec.reasoning_bytes ? " · reasoning kept apart" : ""}
              {" · "}kept until {new Date(rec.expires_at).toLocaleDateString()}
            </p>
            {levels[rec.id] === "structure" || levels[rec.id] === "none" ? (
              <p className="drawer-note">
                Your permissions cover this record's metadata, not its content.
              </p>
            ) : !content ? (
              <button
                className="identity-button"
                type="button"
                disabled={revealing !== undefined}
                onClick={async () => {
                  const controller = lifetime.current;
                  if (!controller || controller.signal.aborted) return;
                  setMessage("");
                  setRevealing(rec.id);
                  try {
                    const out = await api<Revealed>(
                      `/content-captures/${encodeURIComponent(rec.id)}/reveal`,
                      { method: "POST", signal: controller.signal },
                      csrf,
                    );
                    if (!controller.signal.aborted)
                      setShown((prev) => ({ ...prev, [rec.id]: out }));
                  } catch (e) {
                    if (!controller.signal.aborted)
                      setMessage((e as Error).message);
                  } finally {
                    if (!controller.signal.aborted) setRevealing(undefined);
                  }
                }}
              >
                Show captured content
              </button>
            ) : (
              <>
                <small>
                  This read was recorded in the audit log. You were shown{" "}
                  {contentLevelLabels[content.level ?? ""] ?? "this record"}.
                </small>
                {content.request && (
                  <CapturedSide
                    label={
                      content.request_sent ? "Request as received" : "Request"
                    }
                    side={content.request}
                  />
                )}
                {content.request_sent &&
                  (content.request_sent.same_as_received ? (
                    <p className="drawer-note">
                      Request as sent: identical to the request as received (no
                      input guardrail changed it).
                    </p>
                  ) : (
                    <CapturedSide
                      label="Request as sent (after input guardrails)"
                      side={content.request_sent}
                    />
                  ))}
                {content.response && (
                  <CapturedSide label="Response" side={content.response} />
                )}
                {content.input !== undefined && (
                  <CapturedPayload
                    label="Request as sent (text)"
                    body={JSON.stringify(content.input, null, 2)}
                  />
                )}
                {content.input_unreadable && (
                  <p className="drawer-note">
                    The sent view cannot be shown as text (truncated or not a
                    conversation).
                  </p>
                )}
                {content.output !== undefined && (
                  <CapturedPayload
                    label="Response (text)"
                    body={content.output}
                    truncated={content.output_truncated}
                  />
                )}
                {content.reasoning && (
                  <CapturedSide
                    label="Model reasoning"
                    side={content.reasoning}
                  />
                )}
                {content.media && content.media.length > 0 && (
                  <div className="captured-side">
                    <strong>Media attachments</strong>
                    <ul className="captured-media">
                      {content.media.map((m) => (
                        <li key={m.id}>
                          {m.kind} · {m.content_type} · {m.bytes} bytes ·{" "}
                          {m.source}
                          {m.stored
                            ? ""
                            : ` · not stored (${(m.reason ?? "limit").replace(/_/g, " ")})`}
                        </li>
                      ))}
                    </ul>
                  </div>
                )}
                {content.withheld && content.withheld.length > 0 && (
                  <p className="drawer-note">
                    Not shown with your permissions:{" "}
                    {content.withheld.join(", ")}.
                  </p>
                )}
              </>
            )}
          </div>
        );
      })}
      {message && <div className="drawer-note">{message}</div>}
    </section>
  );
}

function CapturedSide({ label, side }: { label: string; side: Side }) {
  return (
    <CapturedPayload
      label={label + (side.format === "stream_text" ? " (streamed text)" : "")}
      body={side.body}
      truncated={side.truncated}
      base64={side.encoding === "base64"}
    />
  );
}

function CapturedPayload({
  label,
  body,
  base64,
  truncated,
}: {
  label: string;
  body: string;
  base64?: boolean;
  truncated?: boolean;
}) {
  const [notice, setNotice] = useState("");
  return (
    <section className="captured-side" aria-label={label}>
      <div className="captured-payload-heading">
        <strong>
          {label}
          {truncated ? " · truncated" : ""}
        </strong>
        <button
          type="button"
          className="secondary"
          aria-label={`Copy ${label}`}
          onClick={async () => {
            try {
              await navigator.clipboard.writeText(body);
              setNotice("Copied");
            } catch {
              setNotice("Copy failed");
            }
          }}
        >
          Copy
        </button>
        {notice && <span role="status">{notice}</span>}
      </div>
      <pre>{base64 ? `base64: ${body}` : body}</pre>
    </section>
  );
}
