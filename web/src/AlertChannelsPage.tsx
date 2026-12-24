import { Modal } from "./Modal";
import { RowMenu } from "./RowMenu";
import { useTeamNames } from "./teamNames";
import { PageTitle } from "./PageTitle";
import { Help, More } from "./Help";
import { useEffect, useRef, useState } from "react";
import { BellRing, Plus, Send, X } from "lucide-react";
import { api, can, type Config } from "./api";
import {
  alertChannelPayload,
  alertDigestProblem,
  effectiveAlertDigest,
  type AlertDigestPolicy,
  alertURLProblem,
  alertHeaderDrafts,
  alertHeaderProblem,
  type AlertChannelDraft,
  type AlertHeader,
} from "./alertChannels";
import "./alertChannels.css";

type Channel = {
  id: string;
  name: string;
  kind: AlertChannelDraft["kind"];
  events: string[];
  disabled: boolean;
  digest?: AlertDigestPolicy;
  rule_organizations?: string[];
  rule_teams?: string[];
  source: "yaml" | "console";
  declared: boolean;
  url_env?: string;
  url_configured: boolean;
  url_origin?: string;
  signing_secret_configured: boolean;
  previous_signing_secret_configured?: boolean;
  previous_signing_secret_until?: string;
  previous_signing_secret_env?: string;
  // The webhook's own headers and whether each secret one's variable is
  // set; values of variables are never sent.
  headers?: AlertHeader[];
  header_status?: { name: string; set: boolean; allowed: boolean }[];
  stats: {
    pending: number;
    delivered: number;
    failed: number;
    last_delivered_at?: string;
  };
};
type Setting<T> = { value: T; source: "yaml" | "default" };
type Operational = {
  enabled: boolean;
  events: string[];
  interval: Setting<string>;
  cooldown: Setting<string>;
  provider_error_ratio: Setting<number>;
  provider_min_attempts: Setting<number>;
  provider_slow_p95: Setting<string>;
};
type Delivery = {
  channel_id: string;
  alert_id: string;
  event: string;
  status: "pending" | "delivered" | "failed";
  attempts: number;
  next_attempt_at: string;
  last_http_status?: number;
  last_error_class?: string;
  created_at: string;
  delivered_at?: string;
  digest?: {
    id: string;
    window_start: string;
    window_end: string;
    alert_count: number;
    group_type: string;
    group_id: string;
  };
};
type WebhookHeaders = {
  enabled: boolean;
  max: number;
  gateway_headers: string[];
};
type TestResult = {
  delivered: boolean;
  http_status?: number;
  error_class?: string;
  latency_ms: number;
};

const kindLabel = {
  webhook: "Webhook",
  slack: "Slack",
  teams: "Microsoft Teams",
  email: "Email",
  pagerduty: "PagerDuty",
};

export function AlertChannelsPage(props: { config: Config; csrf: string }) {
  const { config, csrf } = props;
  const authority = JSON.stringify([
    config.admin_user_id,
    config.admin_role,
    [...config.permissions].sort(),
    !!config.features.alert_channels,
    !!config.features.alert_channel_management,
    !!config.features.alert_digests,
    !!config.features.alert_webhook_headers,
    csrf,
  ]);
  return <AlertChannelsContent key={authority} {...props} />;
}

function AlertChannelsContent({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const teamNames = useTeamNames();
  const [writeDenied, setWriteDenied] = useState(false);
  const canManage =
    !!config.features.alert_channel_management &&
    can(config, "alerts:manage") &&
    !writeDenied;
  const [channels, setChannels] = useState<Channel[]>([]);
  const [events, setEvents] = useState<string[]>([]);
  const [operational, setOperational] = useState<Operational | null>(null);
  const [signingOverlap, setSigningOverlap] = useState("");
  const [webhookHeaders, setWebhookHeaders] = useState<WebhookHeaders | null>(
    null,
  );
  // alerting.webhook_header_envs: the variables a console channel may name.
  const [headerEnvs, setHeaderEnvs] = useState<string[]>([]);
  const [version, setVersion] = useState(config.version);
  const [deliveries, setDeliveries] = useState<Delivery[]>([]);
  const [status, setStatus] = useState("");
  const [draft, setDraft] = useState<AlertChannelDraft | null>(null);
  const [isNew, setIsNew] = useState(false);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const [tests, setTests] = useState<Record<string, TestResult>>({});
  const editing =
    draft && !isNew ? channels.find((ch) => ch.id === draft.id) : undefined;
  const request = useRef(0);
  const alive = useRef(true);
  const loads = useRef<AbortController | null>(null);
  const actions = useRef(new Set<AbortController>());
  const editor = useRef(0);
  const actionGeneration = useRef(0);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
      actionGeneration.current++;
      request.current++;
      loads.current?.abort();
      for (const action of actions.current) action.abort();
      actions.current.clear();
    };
  }, []);
  // An action reloads after its await; the filter is read then, so a filter
  // chosen meanwhile is not undone by a reload built with the old one.
  const statusRef = useRef(status);
  statusRef.current = status;
  function observedDenial(error: unknown) {
    const status = (error as { status?: number })?.status;
    if (status !== 401 && status !== 403) return false;
    setWriteDenied(true);
    actionGeneration.current++;
    for (const action of actions.current) action.abort();
    actions.current.clear();
    editor.current++;
    setDraft(null);
    setTests({});
    request.current++;
    loads.current?.abort();
    return true;
  }
  async function load() {
    const status = statusRef.current;
    const id = ++request.current;
    loads.current?.abort();
    const controller = new AbortController();
    loads.current = controller;
    try {
      const [list, page] = await Promise.all([
        api<{
          version: number;
          data: Channel[];
          events: string[];
          alerting?: {
            signing_overlap?: string;
            operational?: Operational;
            webhook_headers?: WebhookHeaders;
            webhook_header_envs?: string[];
          };
        }>("/alert-channels", { signal: controller.signal }),
        api<{ items: Delivery[] }>(
          `/alert-deliveries?limit=50${status ? `&status=${status}` : ""}`,
          { signal: controller.signal },
        ),
      ]);
      if (!alive.current || id !== request.current) return;
      setChannels(list.data);
      setEvents(list.events);
      const alerting = list.alerting;
      setOperational(alerting?.operational ?? null);
      setSigningOverlap(alerting?.signing_overlap ?? "");
      setWebhookHeaders(alerting?.webhook_headers ?? null);
      setHeaderEnvs(alerting?.webhook_header_envs ?? []);
      setVersion(list.version);
      setDeliveries(page.items);
    } catch (e) {
      if (!alive.current || id !== request.current) return;
      if (observedDenial(e)) {
        setChannels([]);
        setDeliveries([]);
        setEvents([]);
        setOperational(null);
      }
      setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version, status]);
  async function run(
    action: (signal: AbortSignal) => Promise<unknown>,
    done: string,
  ) {
    if (!alive.current) return;
    const controller = new AbortController();
    const generation = actionGeneration.current;
    actions.current.add(controller);
    setBusy(true);
    setMessage("");
    try {
      await action(controller.signal);
      if (
        !alive.current ||
        generation !== actionGeneration.current ||
        controller.signal.aborted
      )
        return;
      setMessage(done);
      await load();
    } catch (e) {
      if (
        alive.current &&
        generation === actionGeneration.current &&
        !controller.signal.aborted
      ) {
        observedDenial(e);
        setMessage((e as Error).message);
      }
    } finally {
      actions.current.delete(controller);
      if (alive.current && generation === actionGeneration.current)
        setBusy(false);
    }
  }
  const urlProblem = draft ? alertURLProblem(draft.url, isNew, draft.kind) : "";
  const digestProblem = draft ? alertDigestProblem(draft.digest) : "";
  const headerProblem =
    draft?.kind === "webhook"
      ? alertHeaderProblem(draft.headers, webhookHeaders?.max ?? 10)
      : "";
  const headersEditable =
    draft?.kind === "webhook" && !!webhookHeaders?.enabled;
  const digest = effectiveAlertDigest(draft?.digest);
  const validID = draft && /^[a-z][a-z0-9_-]{0,63}$/.test(draft.id);
  function save() {
    if (!draft || !canManage || digestProblem || headerProblem) return;
    const currentEditor = editor.current;
    void run(async (signal) => {
      await api(
        `/alert-channels/${encodeURIComponent(draft.id)}`,
        {
          method: "PUT",
          signal,
          body: JSON.stringify(alertChannelPayload(draft, version)),
        },
        csrf,
      );
      if (alive.current && !signal.aborted && currentEditor === editor.current)
        setDraft(null);
    }, `Channel ${draft.id} saved`);
  }
  function test(ch: Channel) {
    void run(async (signal) => {
      const result = await api<TestResult>(
        `/alert-channels/${encodeURIComponent(ch.id)}/test`,
        { method: "POST", signal },
        csrf,
      );
      if (!alive.current || signal.aborted) return;
      setTests((t) => ({ ...t, [ch.id]: result }));
    }, `Test message sent to ${ch.id}`);
  }
  return (
    <div className="alert-channels-page">
      <div className="page-heading compact">
        <div>
          <PageTitle title="Alert channels">
            Budget alerts, guardrail blocks and MCP health failures are
            delivered through a retrying outbox to webhooks, Slack or Microsoft
            Teams. A new channel only receives alerts raised after it starts.
            URLs are secrets: only the origin is shown. Generic webhooks use
            X-Gateway-Signature (HMAC-SHA256) when a signing secret is set.
          </PageTitle>
        </div>
        {canManage && (
          <button
            className="identity-button primary"
            disabled={busy}
            onClick={() => {
              editor.current++;
              setIsNew(true);
              setDraft({
                id: "",
                name: "",
                kind: "slack",
                events: [...events],
                disabled: false,
                url: "",
                signing_secret: "",
                clear_signing_secret: false,
              });
            }}
          >
            <Plus size={16} /> Add channel
          </button>
        )}
      </div>
      {!draft && message && (
        <div className="identity-message" role="status">
          {message}
        </div>
      )}
      {draft && (
        <Modal
          title={isNew ? "New alert channel" : `Edit ${draft.id}`}
          onClose={() => {
            editor.current++;
            setDraft(null);
          }}
          busy={busy}
          help={
            <Help>
              Each digest isolates its owner group. Pausing preserves its cursor
              and pending summaries; resuming catches up eligible alerts since
              first activation. Interval and size edits apply after the current
              captured window drains. Digests are alert summaries, not spend
              reports.
            </Help>
          }
        >
          {message && (
            <p role="alert" className="identity-message">
              {message}
            </p>
          )}
          <div className="identity-form">
            <div className="identity-grid">
              <label>
                ID
                <input
                  value={draft.id}
                  disabled={!isNew}
                  maxLength={64}
                  placeholder="finance-slack"
                  onChange={(e) =>
                    setDraft({ ...draft, id: e.target.value.toLowerCase() })
                  }
                />
              </label>
              <label>
                Name
                <input
                  value={draft.name}
                  onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                />
              </label>
              <label>
                Kind
                <select
                  value={draft.kind}
                  onChange={(e) =>
                    setDraft({
                      ...draft,
                      kind: e.target.value as AlertChannelDraft["kind"],
                    })
                  }
                >
                  <option value="slack">Slack incoming webhook</option>
                  <option value="teams">Microsoft Teams webhook</option>
                  <option value="webhook">Generic webhook (JSON)</option>
                  <option value="email">Email (SMTP)</option>
                  <option value="pagerduty">PagerDuty (Events API v2)</option>
                </select>
              </label>
              <label>
                {isNew ? "Webhook URL" : "Webhook URL (leave empty to keep)"}
                <input
                  type="password"
                  autoComplete="off"
                  value={draft.url}
                  placeholder={
                    draft.kind === "email"
                      ? "smtps://user:pass@smtp.example.com:465?from=gw@example.com&to=ops@example.com"
                      : draft.kind === "pagerduty"
                        ? "https://events.pagerduty.com/v2/enqueue?routing_key=…"
                        : "https://hooks.example.com/…"
                  }
                  onChange={(e) => setDraft({ ...draft, url: e.target.value })}
                />
              </label>
            </div>
            <div className="identity-field-title">Events</div>
            <div className="identity-checks">
              {events.map((ev) => (
                <label key={ev}>
                  <input
                    type="checkbox"
                    checked={draft.events.includes(ev)}
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        events: e.target.checked
                          ? [...draft.events, ev]
                          : draft.events.filter((x) => x !== ev),
                      })
                    }
                  />
                  {ev}
                </label>
              ))}
            </div>
            <More summary="Signing, headers and channel state">
              <div className="identity-grid">
                {draft.kind === "webhook" && (
                  <label>
                    Signing secret (optional, 16+ chars)
                    <input
                      type="password"
                      autoComplete="off"
                      value={draft.signing_secret}
                      onChange={(e) =>
                        setDraft({ ...draft, signing_secret: e.target.value })
                      }
                    />
                  </label>
                )}
                {draft.kind === "webhook" && !isNew && (
                  <label className="identity-check-inline">
                    <input
                      type="checkbox"
                      checked={draft.clear_signing_secret}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          clear_signing_secret: e.target.checked,
                          rotate_signing_secret: false,
                        })
                      }
                    />
                    Remove stored signing secret
                  </label>
                )}
                {draft.kind === "webhook" &&
                  !isNew &&
                  editing?.signing_secret_configured &&
                  (config.features.alert_signing_rotation ? (
                    <label className="identity-check-inline">
                      <input
                        type="checkbox"
                        aria-label="Rotate with an overlap"
                        checked={!!draft.rotate_signing_secret}
                        disabled={
                          !draft.signing_secret || draft.clear_signing_secret
                        }
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            rotate_signing_secret: e.target.checked,
                          })
                        }
                      />
                      Rotate: the current secret keeps signing next to the new
                      one for the overlap
                      {signingOverlap ? ` (${signingOverlap})` : ""}
                    </label>
                  ) : (
                    <div className="heading-with-help">
                      <span>Signing rotation off</span>
                      <Help>
                        A new secret replaces the current one immediately while
                        alert_signing_rotation is off.
                      </Help>
                    </div>
                  ))}
                {draft.kind === "webhook" &&
                  !isNew &&
                  editing?.previous_signing_secret_configured && (
                    <label className="identity-check-inline">
                      <input
                        type="checkbox"
                        aria-label="End the overlap now"
                        checked={!!draft.end_signing_overlap}
                        disabled={
                          !!draft.signing_secret || draft.clear_signing_secret
                        }
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            end_signing_overlap: e.target.checked,
                          })
                        }
                      />
                      End the overlap now: the previous secret signs until{" "}
                      {editing.previous_signing_secret_until
                        ? new Date(
                            editing.previous_signing_secret_until,
                          ).toLocaleString()
                        : "it is removed"}
                    </label>
                  )}
                <label className="identity-check-inline">
                  <input
                    type="checkbox"
                    checked={draft.disabled}
                    onChange={(e) =>
                      setDraft({ ...draft, disabled: e.target.checked })
                    }
                  />
                  Paused (no individual enqueue; digests pause and retain
                  history)
                </label>
              </div>
              {headersEditable && draft && (
                <div className="alert-headers" data-testid="webhook-headers">
                  <div className="identity-field-title heading-with-help">
                    Headers
                    <Help label="About webhook headers">
                      Sent with every delivery. A secret goes in an environment
                      variable of the gateway, named here: the console never
                      shows its value.
                      {headerEnvs.length
                        ? ` Variables this console may name: ${headerEnvs.join(", ")}.`
                        : " No variable is listed in alerting.webhook_header_envs, so only plain values can be sent."}{" "}
                      Always sent: {webhookHeaders!.gateway_headers.join(", ")}.
                    </Help>
                  </div>
                  {(draft.headers ?? []).map((h, i) => (
                    <div className="alert-header-row" key={i}>
                      <input
                        aria-label={`Header ${i + 1} name`}
                        placeholder="X-Team"
                        value={h.name}
                        onChange={(e) => {
                          const headers = [...(draft.headers ?? [])];
                          headers[i] = { ...h, name: e.target.value };
                          setDraft({ ...draft, headers });
                        }}
                      />
                      <select
                        aria-label={`Header ${i + 1} source`}
                        value={h.source}
                        onChange={(e) => {
                          const headers = [...(draft.headers ?? [])];
                          headers[i] = {
                            ...h,
                            source: e.target.value as "value" | "env",
                            value: "",
                          };
                          setDraft({ ...draft, headers });
                        }}
                      >
                        <option value="value">Plain value</option>
                        <option value="env">Environment variable</option>
                      </select>
                      <input
                        aria-label={`Header ${i + 1} ${h.source === "env" ? "variable" : "value"}`}
                        placeholder={
                          h.source === "env" ? "ALERT_RECEIVER_TOKEN" : "value"
                        }
                        value={h.value}
                        onChange={(e) => {
                          const headers = [...(draft.headers ?? [])];
                          headers[i] = { ...h, value: e.target.value };
                          setDraft({ ...draft, headers });
                        }}
                      />
                      <button
                        className="identity-link"
                        aria-label={`Remove header ${i + 1}`}
                        onClick={() =>
                          setDraft({
                            ...draft,
                            headers: (draft.headers ?? []).filter(
                              (_, j) => j !== i,
                            ),
                          })
                        }
                      >
                        <X size={13} />
                      </button>
                    </div>
                  ))}
                  <button
                    className="identity-link"
                    disabled={
                      (draft.headers ?? []).length >= webhookHeaders!.max
                    }
                    onClick={() =>
                      setDraft({
                        ...draft,
                        headers: [
                          ...(draft.headers ?? []),
                          { name: "", source: "value", value: "" },
                        ],
                      })
                    }
                  >
                    <Plus size={13} /> Add header
                  </button>
                  {headerProblem && (
                    <p className="alert-header-problem" role="alert">
                      {headerProblem}
                    </p>
                  )}
                </div>
              )}
            </More>
            <More summary="Digest and routing">
              <p className="muted" data-testid="digest-feature-state">
                {config.features.alert_digests
                  ? "Feature enabled. Digests add periodic summaries; individual alerts are still delivered immediately."
                  : "Feature disabled (alert_digests). You can stage a policy; no digest is created or sent until the feature is enabled."}
              </p>
              <div className="identity-grid">
                <label className="identity-check-inline identity-wide">
                  <input
                    type="checkbox"
                    checked={digest.enabled}
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        digest: { ...digest, enabled: e.target.checked },
                      })
                    }
                  />
                  Enable periodic digest for this channel
                </label>
                <div className="field-with-help">
                  <label>
                    Digest interval
                    <input
                      aria-label="Digest interval"
                      aria-describedby="alert-digest-interval-help"
                      value={digest.interval}
                      placeholder="24h"
                      disabled={!draft.digest}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          digest: { ...digest, interval: e.target.value },
                        })
                      }
                    />
                  </label>
                  <Help>
                    <span
                      id="alert-digest-interval-help"
                      className="help-paragraph"
                    >
                      Whole seconds, 1m–168h; default 24h.
                    </span>
                  </Help>
                </div>
                <div className="field-with-help">
                  <label>
                    Maximum alerts per digest
                    <input
                      type="number"
                      aria-label="Maximum alerts per digest"
                      aria-describedby="alert-digest-max-help"
                      min={1}
                      max={500}
                      step={1}
                      value={digest.max_alerts}
                      disabled={!draft.digest}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          digest: {
                            ...digest,
                            max_alerts: Number(e.target.value),
                          },
                        })
                      }
                    />
                  </label>
                  <Help>
                    <span id="alert-digest-max-help" className="help-paragraph">
                      1–500; default 100. Overflow stays queued.
                    </span>
                  </Help>
                </div>
              </div>

              {digestProblem && <p role="alert">{digestProblem}</p>}
              {draft.events.includes("alert_rule") && (
                <div className="identity-grid" data-testid="alert-rule-owners">
                  <label>
                    Organizations that may use it in their alert rules
                    <input
                      value={draft.rule_organizations ?? ""}
                      placeholder="organization IDs, by comma"
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          rule_organizations: e.target.value,
                        })
                      }
                    />
                  </label>
                  <div className="field-with-help">
                    <label>
                      Teams that may use it in their alert rules
                      <input
                        value={draft.rule_teams ?? ""}
                        placeholder="team IDs, by comma"
                        onChange={(e) =>
                          setDraft({ ...draft, rule_teams: e.target.value })
                        }
                      />
                    </label>
                    <Help>
                      With the alert_rule event the channel can be attached to
                      alert rules. Global rules may always use it; a team or
                      organization rule only when its team or organization is
                      listed here, because its alerts carry that tenant&apos;s
                      data.
                    </Help>
                  </div>
                </div>
              )}
              {operational && (
                <Help label="Operational alert settings">
                  <span data-testid="operational-alerts">
                    {operational.enabled
                      ? `Operational events (${operational.events.join(", ")}) are recorded on state changes: every ${operational.interval.value}, at most once per ${operational.cooldown.value} per condition; provider error ratio ${operational.provider_error_ratio.value}, slow above p95 ${operational.provider_slow_p95.value}, judged from ${operational.provider_min_attempts.value} attempts.`
                      : "Operational events are off: features.operational_alerts records nothing, even for subscribed channels."}
                  </span>
                </Help>
              )}
            </More>
            <div className="identity-form-foot">
              <span>{urlProblem}</span>
              <button
                className="identity-button primary"
                disabled={
                  busy ||
                  !validID ||
                  !draft.name.trim() ||
                  !draft.events.length ||
                  !!urlProblem ||
                  !!digestProblem ||
                  !!headerProblem ||
                  (!!draft.signing_secret && draft.signing_secret.length < 16)
                }
                onClick={save}
              >
                <BellRing size={15} /> Save channel
              </button>
            </div>
          </div>
        </Modal>
      )}
      {!channels.length ? (
        <p data-records>No alert channels.</p>
      ) : (
        <div
          className="panel identity-list"
          aria-label="Alert channel results"
          data-records
        >
          <div className="identity-list-head">
            <span>CHANNEL</span>
            <span>DESTINATION</span>
            <span>DELIVERIES</span>
            <span>STATUS</span>
            <span></span>
          </div>
          {channels.map((ch) => (
            <div className="identity-row" key={ch.id}>
              <div>
                <strong title={ch.id}>{ch.name}</strong>
                <small>
                  {ch.id} · {kindLabel[ch.kind]} ·{" "}
                  {ch.source === "yaml" ? "YAML" : "console"}
                </small>
                <small>
                  {ch.digest?.enabled
                    ? `Configured digest ${config.features.alert_digests && !ch.disabled ? "enabled" : "paused"} · next-window policy: every ${effectiveAlertDigest(ch.digest).interval} · up to ${effectiveAlertDigest(ch.digest).max_alerts} alerts`
                    : "Digest disabled"}
                  {ch.digest?.enabled &&
                    !config.features.alert_digests &&
                    " · feature disabled"}
                </small>
              </div>
              <span className="identity-scopes">
                {ch.url_origin ||
                  (ch.url_env ? `env ${ch.url_env} unset` : "URL missing")}
                {ch.signing_secret_configured && <small>Signed</small>}
                {!!ch.headers?.length && (
                  <small data-testid={`headers-${ch.id}`}>
                    Headers:{" "}
                    {ch.headers
                      .map((h) => {
                        if (!h.value_env) return h.name;
                        const st = ch.header_status?.find(
                          (x) => x.name === h.name,
                        );
                        return `${h.name} (env ${h.value_env}${st && !st.allowed ? ", not allowed" : st && !st.set ? ", unset" : ""})`;
                      })
                      .join(", ")}
                    {!config.features.alert_webhook_headers &&
                      " · not sent (alert_webhook_headers off)"}
                  </small>
                )}
                {ch.previous_signing_secret_configured && (
                  <small>
                    {config.features.alert_signing_rotation
                      ? "Rotating · previous secret also signs"
                      : "Previous secret stored · not signing (alert_signing_rotation off)"}
                    {ch.previous_signing_secret_until &&
                      ` until ${new Date(ch.previous_signing_secret_until).toLocaleString()}`}
                    {ch.previous_signing_secret_env &&
                      ` · env ${ch.previous_signing_secret_env}`}
                  </small>
                )}
              </span>
              <span className="identity-scopes">
                {ch.stats.delivered} delivered · {ch.stats.pending} pending
                <small>
                  {ch.stats.failed} failed
                  {tests[ch.id] &&
                    ` · test ${tests[ch.id].delivered ? "delivered" : tests[ch.id].error_class || "failed"}${tests[ch.id].http_status ? ` (${tests[ch.id].http_status})` : ""}`}
                </small>
              </span>
              <span className={ch.disabled ? "status-off" : "status-on"}>
                {ch.disabled ? "Paused" : "Active"}
              </span>
              <RowMenu label={`Manage ${ch.name}`}>
                {canManage && (
                  <button
                    className="identity-link"
                    disabled={busy}
                    onClick={() => test(ch)}
                  >
                    <Send size={13} /> Test
                  </button>
                )}
                {canManage && ch.source === "console" && (
                  <>
                    <button
                      className="identity-link"
                      disabled={busy}
                      onClick={() => {
                        editor.current++;
                        setIsNew(false);
                        setDraft({
                          id: ch.id,
                          name: ch.name,
                          kind: ch.kind,
                          events: [...ch.events],
                          disabled: ch.disabled,
                          url: "",
                          signing_secret: "",
                          clear_signing_secret: false,
                          ...(ch.digest === undefined
                            ? {}
                            : { digest: { ...ch.digest } }),
                          rule_organizations: (
                            ch.rule_organizations ?? []
                          ).join(", "),
                          rule_teams: (ch.rule_teams ?? []).join(", "),
                          headers: alertHeaderDrafts(ch.headers),
                        });
                      }}
                    >
                      Edit
                    </button>
                    <button
                      className="identity-link"
                      disabled={busy}
                      onClick={() =>
                        window.confirm(
                          `Remove ${ch.name}? Delivery history is kept.`,
                        ) &&
                        void run(
                          (signal) =>
                            api(
                              `/alert-channels/${encodeURIComponent(ch.id)}`,
                              {
                                method: "DELETE",
                                signal,
                                body: JSON.stringify({ version }),
                              },
                              csrf,
                            ),
                          `Channel ${ch.id} removed`,
                        )
                      }
                    >
                      Remove
                    </button>
                  </>
                )}
              </RowMenu>
            </div>
          ))}
        </div>
      )}
      <details className="feature-group">
        <summary>Recent deliveries</summary>
        <div
          className="panel identity-list alert-deliveries"
          aria-label="Alert deliveries"
        >
          <div
            className="list-toolbar alert-delivery-filter"
            role="search"
            aria-label="Alert delivery filters"
          >
            <select
              aria-label="Delivery status"
              value={status}
              onChange={(e) => setStatus(e.target.value)}
            >
              <option value="">Any status</option>
              <option value="pending">Pending</option>
              <option value="delivered">Delivered</option>
              <option value="failed">Failed</option>
            </select>
          </div>
          {!deliveries.length ? (
            <p>No deliveries yet.</p>
          ) : (
            deliveries.map((d) => (
              <div
                className="identity-row alert-delivery"
                key={d.channel_id + d.alert_id}
              >
                <div>
                  <strong title={d.channel_id}>
                    {channels.find((ch) => ch.id === d.channel_id)?.name ??
                      d.channel_id}
                  </strong>
                  <small>
                    {d.event === "alert_digest" ? "Periodic digest" : d.event} ·{" "}
                    {d.alert_id}
                  </small>
                  {d.event === "alert_digest" &&
                    (d.digest ? (
                      <>
                        <small>
                          {d.digest.alert_count} alerts · {d.digest.group_type}:{" "}
                          <span title={d.digest.group_id}>
                            {d.digest.group_type === "team"
                              ? (teamNames[d.digest.group_id] ??
                                d.digest.group_id)
                              : d.digest.group_id}
                          </span>
                        </small>
                        <small>
                          Observation window:{" "}
                          {new Date(d.digest.window_start).toLocaleString()} –{" "}
                          {new Date(d.digest.window_end).toLocaleString()}
                        </small>
                        {!config.features.alert_digests && (
                          <small>
                            Digest dispatch paused: feature disabled.
                          </small>
                        )}
                      </>
                    ) : (
                      <small>Digest metadata unavailable.</small>
                    ))}
                </div>
                <span className="identity-scopes">
                  {new Date(d.created_at).toLocaleString()}
                  <small>
                    {d.attempts} attempt(s)
                    {d.last_http_status ? ` · HTTP ${d.last_http_status}` : ""}
                    {d.last_error_class ? ` · ${d.last_error_class}` : ""}
                  </small>
                </span>
                <span
                  className={
                    d.status === "delivered"
                      ? "status-on"
                      : d.status === "failed"
                        ? "status-off"
                        : ""
                  }
                >
                  {d.status}
                </span>
                <RowMenu label={`Manage delivery ${d.alert_id}`}>
                  {canManage && d.status === "failed" && (
                    <button
                      className="identity-link"
                      disabled={busy}
                      onClick={() =>
                        void run(
                          (signal) =>
                            api(
                              `/alert-deliveries/${encodeURIComponent(d.channel_id)}/${encodeURIComponent(d.alert_id)}/retry`,
                              { method: "POST", signal },
                              csrf,
                            ),
                          "Delivery re-queued",
                        )
                      }
                    >
                      Retry
                    </button>
                  )}
                </RowMenu>
              </div>
            ))
          )}
        </div>
      </details>
    </div>
  );
}
