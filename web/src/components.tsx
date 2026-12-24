import { Modal } from "./Modal";
import { BackgroundField } from "./BackgroundField";
import { ThemeSwitch } from "./ThemeSwitch";
import { Help, More } from "./Help";
import "./modelEditor.css";
import { readLoginProviders } from "./loginProviders";
import {
  requestFailed,
  requestOutcomeNote,
  requestOutcomeTitle,
} from "./requestOutcome";
import { readPendingView, type PendingView } from "./nativeMFA.ts";
import { TargetHealthFields } from "./TargetHealthFields";
import {
  activeResilienceDefinitions,
  targetHealthError,
  targetHealthPresent,
  targetHealthAccess,
} from "./activeResilience";
import { ModelPassthroughFields } from "./ModelPassthroughFields";
import {
  passthroughDefinition,
  passthroughModelError,
  passthroughMutationError,
  passthroughAccess,
} from "./modelPassthrough";
import { ModelSystemPromptFields } from "./ModelSystemPromptFields";
import {
  systemPromptDefinition,
  systemPromptError,
  equalSystemPrompt,
  modelPolicySource,
  configuredModelPolicy,
} from "./modelSystemPrompt";
import "./modelSystemPrompt.css";
import { TargetWhenFields } from "./TargetWhenFields";
import {
  targetWhenDefinition,
  targetWhenError,
  targetWhenPresent,
} from "./targetWhen";
import "./targetWhen.css";
import { ModelHubFields } from "./ModelHubFields";
import { ModelCodexFields, codexError } from "./ModelCodexFields";
import { FollowsEditor } from "./ModelFollowsFields";
import "./modelFollows.css";
import { validModelPublication } from "./publicModelHub";
import {
  validCacheDuration,
  validCacheInteger,
  validCacheEnum,
  validCacheThreshold,
} from "./cachePolicy.ts";
import {
  managedPolicy,
  managedRange,
  validManagedDuration,
  validManagedInteger,
  managedDurationNanoseconds,
} from "./managedPolicy.ts";
import { matchingParameterCatalog } from "./parameterCatalog.ts";
import { ModelLatencyFields } from "./ModelLatencyFields";
import {
  ModelAdaptiveFields,
  adaptiveRoutingError,
} from "./ModelAdaptiveFields";
import { ModelCanaryFields, canaryError } from "./ModelCanaryFields";
import { RoutingVersionsPanel } from "./RoutingVersionsPanel";
import { AliasEvaluatorsPanel } from "./AliasEvaluatorsPanel";
import { AliasExperimentsPanel } from "./ExperimentTraces";
import {
  ModelAffinityFields,
  routingAffinityError,
} from "./ModelAffinityFields";
import {
  ModelCompressionFields,
  promptCompressionError,
} from "./ModelCompressionFields";
import {
  ModelContextOverflowFields,
  contextOverflowError,
} from "./ModelContextOverflowFields";
import { ModelRetryFields } from "./ModelRetryFields";
import { ModelCacheFields } from "./ModelCacheFields";
import { ModelSemanticCacheFields } from "./ModelSemanticCacheFields";
import { ModelAutoRouteFields } from "./ModelAutoRouteFields";
import { ModelRoutingStrategyFields } from "./ModelRoutingStrategyFields";
import { ModelStreamUsageField } from "./ModelStreamUsageField";
import { ModelStreamSettleField } from "./ModelStreamSettleField";
import { ModelBatchField } from "./ModelBatchField";
import { ModelSpeechField } from "./ModelSpeechField";
import { speechProblem } from "./modelSpeech.ts";
import { fileDefaultsProblem } from "./modelFileDefaults.ts";
import { ModelFileDefaultsField } from "./ModelFileDefaultsField";
import {
  ModelRequestBodyField,
  validRequestBodyMiB,
} from "./ModelRequestBodyField";
import { RoutingTargetFields, fairnessError } from "./RoutingTargetFields";
import { TargetPromptCacheFields } from "./PromptCacheFields";
import { TargetContextWindowFields } from "./TargetContextWindowFields";
import {
  ModelUnsupportedParametersField,
  TargetRequestPolicyFields,
  TargetThinkingModeField,
  TargetResponseModelsField,
} from "./ModelRequestPolicyFields";
import React, { useEffect, useId, useMemo, useState } from "react";
import { fetchConnectionModels } from "./externalCatalog";
import {
  modelTestAvailable,
  type ModelTestResult,
} from "./ModelConnectionTest";
import { ModelRoutingPresets } from "./ModelRoutingPresets";
import { ModelRoutingTree } from "./ModelRoutingTree";
import { PayloadPreview } from "./PayloadPreview";
import { modelSaveBody } from "./modelSaveBody";
import { BrandMark } from "./BrandingEditor";
import type { Branding } from "./branding";
import {
  ArrowRight,
  Check,
  Copy,
  KeyRound,
  Radar,
  ShieldCheck,
  X,
} from "lucide-react";
import {
  api,
  can,
  type Config,
  type Event,
  type Model,
  type ModelWriteResult,
  type StreamTimeouts,
  type Target,
} from "./api";
import { useTeamNames } from "./teamNames";

// The per-model stream clocks the model editor offers: field, label and the
// deployment default it inherits when empty.
const streamClockFields: [keyof StreamTimeouts, string, string][] = [
  ["first_byte", "Stream first byte timeout", "Inherit deployment"],
  ["idle", "Stream idle timeout", "Inherit deployment (0s off)"],
  ["max_duration", "Stream maximum duration", "Inherit deployment"],
  ["write_stall", "Client write stall timeout", "Inherit deployment"],
];

export function Login({
  onLogin,
  onPending,
  branding,
  notice,
}: {
  onLogin: (csrf: string) => void;
  // A 202 answer starts native console MFA: no session yet.
  onPending?: (view: PendingView) => void;
  branding?: Branding | null;
  notice?: string;
}) {
  const [providers, setProviders] = useState<
    Array<{ id: string; label: string; login_url: string }>
  >([]);
  // admin.token_login. Until discovery answers, and when it fails,
  // the shared-token form stays: the server still refuses what it disabled.
  const [tokenFields, setTokenFields] = useState<{
    shared: boolean;
    personal: boolean;
  }>({ shared: true, personal: true });
  // Single sign-on providers the gateway could not read (its database did
  // not answer): the page says so instead of silently showing fewer buttons.
  const [ssoUnavailable, setSSOUnavailable] = useState(false);
  useEffect(() => {
    let active = true;
    api<{
      providers: Array<{ id: string; label: string; login_url: string }>;
      token_login?: boolean;
      personal_tokens?: boolean;
      sso_unavailable?: number;
    }>("/auth/providers")
      .then((result) => {
        if (!active) return;
        setProviders(readLoginProviders(result.providers) ?? []);
        setSSOUnavailable(
          typeof result.sso_unavailable === "number" &&
            result.sso_unavailable > 0,
        );
        // Older gateways omit both fields; only an explicit false hides.
        setTokenFields({
          shared: result.token_login !== false,
          personal: result.personal_tokens !== false,
        });
      })
      .catch(() => {
        /* Token login remains available if federation discovery is unavailable. */
      });
    return () => {
      active = false;
    };
  }, []);
  // First visit: while the gateway has no administrator and its
  // deploy platform generated a setup token, this page creates the first
  // one instead of asking for a sign-in nobody has yet.
  const [setup, setSetup] = useState(false);
  const [setupToken, setSetupToken] = useState("");
  const [setupName, setSetupName] = useState("");
  useEffect(() => {
    let active = true;
    api<{ required?: boolean }>("/setup")
      .then((result) => {
        if (active) setSetup(result.required === true);
      })
      .catch(() => {
        /* An older gateway, or one whose database is away: the sign-in form stays. */
      });
    return () => {
      active = false;
    };
  }, []);
  const [token, setToken] = useState("");
  // The gateway sends a failed federated sign-in back here with a fixed
  // fragment; it carries no detail and is cleared from the address bar.
  const [error, setError] = useState(() => {
    const hash = window.location.hash;
    if (hash !== "#login=failed" && hash !== "#login=pending") return "";
    window.history.replaceState(
      null,
      "",
      window.location.pathname + window.location.search,
    );
    // A first federated login created the account; it waits for
    // an administrator, who also assigns its team.
    if (hash === "#login=pending")
      return "Your account was created and is waiting for an administrator to approve it. Sign in again once you are notified.";
    return "Federated sign-in failed. Restart sign-in, or ask an administrator to check your access.";
  });
  const [busy, setBusy] = useState(false);
  // The invitation travels in the URL fragment, which browsers never send to
  // the server; it is removed from the address bar as soon as it is read.
  const [invite] = useState(() => {
    const match = /^#invite=(gw_invite_[a-f0-9]{64})$/.exec(
      window.location.hash,
    );
    if (window.location.hash.startsWith("#invite="))
      window.history.replaceState(
        null,
        "",
        window.location.pathname + window.location.search,
      );
    return match ? match[1] : "";
  });
  const [invited, setInvited] = useState<{
    name: string;
    secret: string;
    // Created by the first-visit setup, not by an invitation.
    first?: boolean;
  } | null>(null);
  // An SSO-only invitation binds this browser to it; the account is
  // created at the next console OIDC or SAML sign-in.
  const [ssoInvite, setSSOInvite] = useState(false);
  async function acceptInvite() {
    setBusy(true);
    setError("");
    try {
      const result = await api<{
        user?: { name: string };
        secret?: string;
        sso_required?: boolean;
      }>("/invitations/accept", {
        method: "POST",
        body: JSON.stringify({ token: invite }),
      });
      if (result.sso_required) setSSOInvite(true);
      else if (result.user && result.secret)
        setInvited({ name: result.user.name, secret: result.secret });
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function createFirstAdmin(e: React.FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError("");
    try {
      const result = await api<{ user: { name: string }; secret: string }>(
        "/setup",
        {
          method: "POST",
          body: JSON.stringify({ setup_token: setupToken, name: setupName }),
        },
      );
      setSetupToken("");
      setInvited({
        name: result.user.name,
        secret: result.secret,
        first: true,
      });
    } catch (err) {
      // 409: someone finished setup meanwhile; the sign-in form is back.
      if ((err as { status?: number }).status === 409) setSetup(false);
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }
  // 200 opens the console; 202 starts the native MFA step. An unreadable
  // pending answer is reported instead of silently staying on this form.
  function signedIn(result: { csrf_token: string; authenticated?: boolean }) {
    const pending = readPendingView(result);
    if (pending && onPending) return onPending(pending);
    if (result.authenticated === false)
      throw new Error(
        "The gateway asked for a sign-in step this console cannot show. Reload the page and sign in again.",
      );
    onLogin(result.csrf_token);
  }
  async function openWithInvitedToken() {
    if (!invited) return;
    setBusy(true);
    try {
      const result = await api<{ csrf_token: string }>("/login", {
        method: "POST",
        body: JSON.stringify({ token: invited.secret }),
      });
      setInvited(null);
      setSetup(false);
      signedIn(result);
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function submit(e: React.FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError("");
    try {
      const result = await api<{ csrf_token: string }>("/login", {
        method: "POST",
        body: JSON.stringify({ token }),
      });
      setToken("");
      signedIn(result);
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="login-shell">
      <BackgroundField variant="entry" />
      <div className="login-theme">
        <ThemeSwitch />
      </div>
      <div className="login-card">
        <div className="login-brand">
          <BrandMark branding={branding} size={25} large />
          <div className="login-brand-name">
            <span>{branding?.product_name || "m7gtw"}</span>
            <strong>Control plane</strong>
          </div>
        </div>
        <div className="login-copy">
          <h1>{setup ? "Set up your gateway." : "See the whole journey."}</h1>
          <p>
            {setup
              ? "This gateway has no administrator yet. Create the first one to open the console."
              : "Sign in to explore usage, monitor every request, and manage your gateway."}
          </p>
        </div>
        {notice && (
          <div className="form-error" role="alert">
            {notice}
          </div>
        )}
        {invite && ssoInvite && (
          <div
            className="invite-accept"
            role="status"
            aria-label="Finish with single sign-on"
          >
            <p>
              Sign in with single sign-on within 15 minutes to finish. Your
              account is created at that sign-in; no token is issued.
            </p>
            {providers
              .filter((p) => p.id === "oidc" || p.id === "saml")
              .map((provider) => (
                <a
                  className="primary full federated-login"
                  key={provider.id}
                  href={provider.login_url}
                >
                  Continue with {provider.label} <ArrowRight size={17} />
                </a>
              ))}
          </div>
        )}
        {invite && !invited && !ssoInvite && (
          <div className="invite-accept" aria-label="Invitation">
            <p>
              You were invited to this console. Accepting creates your named
              user and shows your personal access token once.
            </p>
            {error && <div className="form-error">{error}</div>}
            <button
              className="primary full"
              disabled={busy}
              onClick={() => void acceptInvite()}
            >
              Accept invitation <ArrowRight size={17} />
            </button>
          </div>
        )}
        {invited && (
          <div
            className="invite-accept"
            role="alert"
            aria-label="Your access token"
          >
            <p>
              {invited.first
                ? `You are the administrator, ${invited.name}. This token is how you sign in from now on: store it in a password manager; it is shown only now. The setup token no longer works.`
                : `Welcome, ${invited.name}. Store this token in a password manager; it is shown only now and replaces the invitation link.`}
            </p>
            {invited.first && error && (
              <div className="form-error">{error}</div>
            )}
            <code className="invite-secret">{invited.secret}</code>
            <button
              type="button"
              className="secondary full"
              onClick={() => void navigator.clipboard.writeText(invited.secret)}
            >
              Copy token
            </button>
            <button
              className="primary full"
              disabled={busy}
              onClick={() => void openWithInvitedToken()}
            >
              Open console <ArrowRight size={17} />
            </button>
          </div>
        )}
        {setup && !invited && (
          <form onSubmit={createFirstAdmin} aria-label="First administrator">
            <label htmlFor="setup-token">Setup token</label>
            <div className="input-wrap">
              <KeyRound size={18} />
              <input
                id="setup-token"
                type="password"
                autoComplete="off"
                value={setupToken}
                onChange={(e) => setSetupToken(e.target.value)}
                placeholder="Value of GATEWAY_SETUP_TOKEN"
                required
              />
            </div>
            <p className="login-hint">
              Your deploy platform generated it: copy the value of{" "}
              <code>GATEWAY_SETUP_TOKEN</code> from the service&apos;s
              environment variables. It works once.
            </p>
            <label htmlFor="setup-name">Your name</label>
            <div className="input-wrap">
              <ShieldCheck size={18} />
              <input
                id="setup-name"
                type="text"
                autoComplete="name"
                minLength={2}
                maxLength={128}
                value={setupName}
                onChange={(e) => setSetupName(e.target.value)}
                placeholder="Shown in the audit trail"
                required
              />
            </div>
            {error && <div className="form-error">{error}</div>}
            <button className="primary full" disabled={busy}>
              {busy ? "Creating…" : "Create administrator"}{" "}
              <ArrowRight size={17} />
            </button>
          </form>
        )}
        {!invite && !setup && ssoUnavailable && (
          <div className="form-error" role="status">
            {providers.length
              ? "Some single sign-on options could not be loaded: the gateway cannot reach its database right now. Reload the page in a moment."
              : "Single sign-on could not be loaded: the gateway cannot reach its database right now. Reload the page in a moment."}
          </div>
        )}
        {!invite &&
          !setup &&
          providers.map((provider) => (
            <a
              className="primary full federated-login"
              key={provider.id}
              href={provider.login_url}
            >
              Continue with {provider.label} <ArrowRight size={17} />
            </a>
          ))}
        {!invite && !setup && tokenFields.shared && (
          <form onSubmit={submit}>
            <label htmlFor="admin-token">Console access token</label>
            <div className="input-wrap">
              <KeyRound size={18} />
              <input
                id="admin-token"
                type="password"
                autoComplete="off"
                value={token}
                onChange={(e) => setToken(e.target.value)}
                placeholder="Enter your admin token"
                required
              />
            </div>
            {error && <div className="form-error">{error}</div>}
            <button className="primary full" disabled={busy}>
              {busy ? "Signing in…" : "Open console"} <ArrowRight size={17} />
            </button>
          </form>
        )}
        {!invite && !setup && !tokenFields.shared && tokenFields.personal && (
          <form onSubmit={submit}>
            <label htmlFor="personal-token">Personal access token</label>
            <div className="input-wrap">
              <KeyRound size={18} />
              <input
                id="personal-token"
                type="password"
                autoComplete="off"
                value={token}
                onChange={(e) => setToken(e.target.value)}
                placeholder="Enter your personal access token"
                required
              />
            </div>
            <p className="login-hint">
              The shared admin token cannot open this console. Use the token you
              received for your own user
              {providers.length > 0 ? ", or single sign-on above" : ""}.
            </p>
            {error && <div className="form-error">{error}</div>}
            <button className="primary full" disabled={busy}>
              {busy ? "Signing in…" : "Open console"} <ArrowRight size={17} />
            </button>
          </form>
        )}
        {!invite && !setup && !tokenFields.shared && !tokenFields.personal && (
          <>
            {error && <div className="form-error">{error}</div>}
            <p className="login-hint">
              {providers.length > 0
                ? "Sign in with single sign-on."
                : "No sign-in method is available. Ask the gateway operator."}
            </p>
          </>
        )}
        <div className="login-foot">
          <ShieldCheck size={15} /> Secure, same-origin session
          {branding?.support_url && (
            <a
              className="brand-support"
              href={branding.support_url}
              target="_blank"
              rel="noopener noreferrer"
            >
              Get help
            </a>
          )}
        </div>
      </div>
      <div className="login-caption">
        m7gtw <span>·</span> CONTROL PLANE
      </div>
    </div>
  );
}

export function Empty({
  label,
  compact: small = false,
  records,
}: {
  label: string;
  compact?: boolean;
  records?: boolean;
}) {
  return (
    <div className={"empty " + (small ? "small" : "")} data-records={records}>
      <Radar size={small ? 21 : 30} />
      <p>{label}</p>
    </div>
  );
}

export function Metric({
  label,
  value,
  icon,
  detail,
  color,
}: {
  label: string;
  value: string;
  icon: React.ReactNode;
  detail: string;
  color: string;
}) {
  return (
    <div className="metric-card">
      <div className="metric-top">
        <span>{label}</span>
        <span className={"metric-icon " + color}>{icon}</span>
      </div>
      <div className="metric-value">{value}</div>
      <div className="metric-detail">{detail}</div>
    </div>
  );
}
export function EventTable({
  events,
  onSelect,
  testCallIDs,
  showOrganization = false,
}: {
  events: Event[];
  onSelect: (e: Event) => void;
  testCallIDs?: ReadonlySet<string>;
  showOrganization?: boolean;
}) {
  const teamNames = useTeamNames();
  return events.length ? (
    <div className="table-scroll">
      <table>
        <thead>
          <tr>
            <th>STATUS</th>
            <th>TIME</th>
            <th>PRINCIPAL</th>
            {showOrganization && <th>ORGANIZATION</th>}
            <th>TEAM</th>
            <th>OPERATION</th>
            <th>MODEL</th>
            <th>PROVIDER</th>
            <th>LATENCY</th>
            <th>REQUEST ID</th>
            <th />
          </tr>
        </thead>
        <tbody>
          {events.map((e) => (
            <tr
              key={e.request_id + e.at + e.trace_id}
              data-test-call={testCallIDs?.has(e.request_id) || undefined}
              onClick={() => onSelect(e)}
            >
              <td>
                <span
                  className={"status " + (requestFailed(e) ? "bad" : "ok")}
                  title={requestOutcomeTitle(e)}
                >
                  <span />
                  {e.status}
                  {requestOutcomeNote(e) && ` · ${requestOutcomeNote(e)}`}
                </span>
              </td>
              <td title={e.at}>{new Date(e.at).toLocaleString()}</td>
              <td className="strong-cell">{e.principal}</td>
              {showOrganization && (
                <td title={e.organization_id}>
                  {e.organization_name || e.organization_id || "Not recorded"}
                </td>
              )}
              <td title={e.team || undefined}>
                {e.team_name || (e.team && teamNames[e.team]) || e.team || "—"}
              </td>
              <td>{e.operation}</td>
              <td>
                <span className="model-tag">{e.model || "—"}</span>
                {e.tags && (
                  <small className="event-usage-tags">
                    Tags: {JSON.stringify(e.tags)}
                  </small>
                )}
              </td>
              <td>{e.provider || "—"}</td>
              <td>{e.duration_ms} ms</td>
              <td>
                <code>{e.request_id.slice(0, 14)}…</code>
                {testCallIDs?.has(e.request_id) && (
                  <span className="tag test-call-label">Test call</span>
                )}
              </td>
              <td>
                <button
                  className="row-open"
                  aria-label={`Open request ${e.request_id}`}
                  onClick={(event) => {
                    event.stopPropagation();
                    onSelect(e);
                  }}
                >
                  <ArrowRight size={16} />
                </button>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  ) : (
    <Empty label="No requests found for this selection" />
  );
}
export function Detail({
  label,
  value,
  copy = false,
}: {
  label: string;
  value: string;
  copy?: boolean;
}) {
  const [done, setDone] = useState(false);
  return (
    <div className="detail">
      <span>{label}</span>
      <div>
        <code>{value}</code>
        {copy && (
          <button
            title={`Copy ${label}`}
            onClick={() => {
              void navigator.clipboard.writeText(value);
              setDone(true);
              setTimeout(() => setDone(false), 1500);
            }}
          >
            {done ? <Check size={16} /> : <Copy size={16} />}
          </button>
        )}
      </div>
    </div>
  );
}
export function ModelEditor({
  catalog,
  features,
  model,
  providers,
  models = [],
  csrf = "",
  onClose,
  onSave,
  onDelete,
  controlVersion,
  onUnpublish,
  onRollback,
  conditionWrite = false,
  writeAllowed = true,
  systemPromptWrite = false,
  passthroughCapability,
  targetHealthCapability,
  promptInventoryAllowed = false,
  modelAuthority = "",
  evaluatorUsageAllowed = false,
  discoveryAllowed = false,
  testAllowed = false,
  initialTest,
  resilienceRead = false,
}: {
  catalog?: unknown;
  features: Record<string, boolean>;
  model: Model;
  providers: Config["providers"];
  models?: Model[];
  csrf?: string;
  onClose: () => void;
  onSave: (m: Model, reviewedVersion?: number) => Promise<void>;
  onDelete: (m: Model, reviewedVersion?: number) => Promise<void>;
  conditionWrite?: boolean;
  writeAllowed?: boolean;
  systemPromptWrite?: boolean;
  passthroughCapability?: unknown;
  targetHealthCapability?: unknown;
  promptInventoryAllowed?: boolean;
  modelAuthority?: string;
  // The evaluators judging through this alias are listed
  // (alias_evaluator_usage).
  evaluatorUsageAllowed?: boolean;
  discoveryAllowed?: boolean;
  testAllowed?: boolean;
  initialTest?: ModelTestResult;
  resilienceRead?: boolean;
  controlVersion?: number;
  onUnpublish?: (m: Model, reviewedVersion: number) => Promise<void>;
  onRollback?: (
    m: Model,
    routingVersion: number,
    reviewedVersion: number,
  ) => Promise<void>;
}) {
  const [preview, setPreview] = useState(false);
  const [targetOrderRevision, setTargetOrderRevision] = useState(0);
  const [draft, setDraft] = useState<Model>(structuredClone(model)),
    [error, setError] = useState(""),
    [busy, setBusy] = useState(false),
    [confirmDelete, setConfirmDelete] = useState(false),
    [confirmUnpublish, setConfirmUnpublish] = useState(false),
    [judgeUsers, setJudgeUsers] = useState({ n: 0, more: false, guards: 0 }),
    [reviewedVersion] = useState(controlVersion);
  const healthDefinition = activeResilienceDefinitions(catalog)?.target ?? null;
  const healthReadonly =
    (targetHealthPresent(configuredModelPolicy(draft.id, models)?.targets) ||
      targetHealthPresent(modelPolicySource(draft, models)?.targets)) &&
    (!healthDefinition || !targetHealthAccess(targetHealthCapability));
  const whenDefinition = targetWhenDefinition(catalog);
  const promptDefinition = systemPromptDefinition(catalog);
  const passthroughMetadata = passthroughDefinition(catalog);
  const passthroughIssue = passthroughMutationError(
    draft,
    models,
    passthroughCapability,
    passthroughMetadata,
  );
  const passthroughRights = passthroughAccess(passthroughCapability);
  const conditionReadonly =
    !writeAllowed ||
    (targetWhenPresent(modelPolicySource(model, models)?.targets) &&
      (!whenDefinition || !conditionWrite));
  // A model alias (model_aliases) declares only its ID, canonical model and
  // disabled state; the rest of the editor does not apply to it.
  // A moving alias (model_follows) likewise declares only what it follows.
  const isFollows = Boolean(draft.follows);
  const isAlias = Boolean(draft.alias_of) || isFollows;
  const savedModelBody = useMemo(
    () => JSON.stringify(modelSaveBody(model)),
    [model],
  );
  const draftChanged = JSON.stringify(modelSaveBody(draft)) !== savedModelBody;
  const followChanged =
    draft.follows &&
    (draft.follows.family !== model.follows?.family ||
      draft.follows.provider !== model.follows?.provider);
  const routingReadOnly = busy || conditionReadonly || healthReadonly;
  const listingPrefix = useId();
  const listingProviders = JSON.stringify(
    discoveryAllowed && !isAlias && !draft.passthrough
      ? [
          ...new Set(
            draft.targets
              .filter((target) =>
                providers.some(
                  (p) => p.id === target.provider && p.model_listing,
                ),
              )
              .map((target) => target.provider),
          ),
        ].sort()
      : [],
  );
  const [listings, setListings] = useState<{
    providers: string;
    byProvider: Map<string, Set<string>>;
  }>();
  useEffect(() => {
    const abort = new AbortController();
    const ids: string[] = JSON.parse(listingProviders);
    setListings({ providers: listingProviders, byProvider: new Map() });
    for (const providerID of ids) {
      void fetchConnectionModels(providerID, abort.signal)
        .then((result) => {
          if (abort.signal.aborted || result.sources[0]?.state !== "fresh")
            return;
          const names = new Set(result.models.map((entry) => entry.id));
          setListings((current) =>
            current?.providers === listingProviders
              ? {
                  providers: listingProviders,
                  byProvider: new Map(current.byProvider).set(
                    providerID,
                    names,
                  ),
                }
              : current,
          );
        })
        .catch(() => {
          // The text field stays usable when a connection cannot list models.
        });
    }
    return () => abort.abort();
  }, [listingProviders, controlVersion]);
  const currentListings =
    listings?.providers === listingProviders ? listings.byProvider : undefined;
  const modelSuggestions = useMemo(
    () =>
      currentListings &&
      Array.from(currentListings, ([provider, names]) => (
        <datalist id={`${listingPrefix}-${provider}`} key={provider}>
          {Array.from(names, (name) => (
            <option key={name} value={name} />
          ))}
        </datalist>
      )),
    [currentListings, listingPrefix],
  );
  const aliasTargets = models.filter(
    (m) =>
      m.id !== draft.id && !m.alias_of && !m.follows && !m.id.endsWith("/*"),
  );
  async function save(e: React.FormEvent) {
    e.preventDefault();
    const passIssue =
      passthroughIssue ||
      passthroughModelError(
        draft,
        passthroughMetadata,
        providers.find((p) => p.id === draft.targets[0]?.provider)?.protocol,
      );
    if (passIssue) {
      setError(passIssue);
      return;
    }
    const healthError = healthReadonly
      ? "Target health configuration is read only."
      : draft.targets
          .map((t) => targetHealthError(t.health_check, healthDefinition))
          .find(Boolean);
    if (healthError) {
      setError(healthError);
      return;
    }
    if (conditionReadonly) {
      setError(
        "Conditional target configuration is read only for this permission or license.",
      );
      return;
    }
    if (
      !equalSystemPrompt(
        configuredModelPolicy(draft.id, models)?.system_prompt,
        modelPolicySource(draft, models)?.system_prompt,
        promptDefinition,
      ) &&
      !systemPromptWrite
    ) {
      setError(
        "System prompt binding changes require current global administrator authority.",
      );
      return;
    }
    const promptError = systemPromptError(
      draft.system_prompt,
      promptDefinition,
    );
    if (promptError) {
      setError(promptError);
      return;
    }
    const codexIssue = isAlias ? "" : codexError(draft.codex);
    if (codexIssue) {
      setError(codexIssue);
      return;
    }
    const conditionError = draft.targets
      .map((t) => targetWhenError(t.when, whenDefinition))
      .find(Boolean);
    if (conditionError) {
      setError(conditionError);
      return;
    }
    if (
      isFollows &&
      (!draft.follows?.family.trim() || !draft.follows?.provider)
    ) {
      setError("A moving alias needs a family and a provider.");
      return;
    }
    if (isAlias) {
      setBusy(true);
      setError("");
      try {
        await onSave(
          isFollows
            ? {
                id: draft.id,
                follows: {
                  family: draft.follows!.family.trim(),
                  provider: draft.follows!.provider,
                },
                targets: [],
                disabled: draft.disabled,
              }
            : {
                id: draft.id,
                alias_of: draft.alias_of,
                targets: [],
                disabled: draft.disabled,
              },
          reviewedVersion,
        );
      } catch (err) {
        setError((err as Error).message);
      } finally {
        setBusy(false);
      }
      return;
    }
    if (!matchingParameterCatalog(catalog)) {
      setError("Policy metadata unavailable");
      return;
    }
    if (!validRequestBodyMiB(draft.max_request_body_mib)) {
      setError("Request body limit must be a whole number from 1 to 64 MiB");
      return;
    }
    const speechIssue = speechProblem(draft);
    if (speechIssue) {
      setError(speechIssue);
      return;
    }
    const fileDefaultsIssue = fileDefaultsProblem(draft);
    if (fileDefaultsIssue) {
      setError(fileDefaultsIssue);
      return;
    }
    if (!validModelPublication(draft)) {
      setError(
        "Public model metadata is malformed or exceeds its accepted limits",
      );
      return;
    }
    const policies: [string, unknown][] = [
      ["models[].request_timeout", draft.request_timeout ?? ""],
      ["models[].attempt_timeout", draft.attempt_timeout ?? ""],
    ];
    for (const [field] of streamClockFields)
      policies.push([
        `models[].stream_timeouts.${field}`,
        draft.stream_timeouts?.[field] ?? "",
      ]);
    if (draft.retry)
      policies.push(
        ["models[].retry.initial_backoff", draft.retry.initial_backoff],
        ["models[].retry.max_backoff", draft.retry.max_backoff],
        ["models[].retry.max_attempts", draft.retry.max_attempts],
      );
    if (draft.latency_routing)
      policies.push(
        ["models[].latency_routing.max_age", draft.latency_routing.max_age],
        [
          "models[].latency_routing.probe_every",
          draft.latency_routing.probe_every,
        ],
      );
    for (const target of draft.targets)
      if (target.admission)
        policies.push(
          [
            "models[].targets[].admission.max_concurrency",
            target.admission.max_concurrency,
          ],
          [
            "models[].targets[].admission.queue_capacity",
            target.admission.queue_capacity,
          ],
          [
            "models[].targets[].admission.queue_timeout",
            target.admission.queue_timeout ?? "",
          ],
        );
    if (
      policies.some(([key, value]) =>
        managedPolicy(key).kind === "managed_integer"
          ? !validManagedInteger(key, value)
          : !validManagedDuration(key, value, true),
      ) ||
      (draft.retry &&
        managedDurationNanoseconds(draft.retry.max_backoff)! <
          managedDurationNanoseconds(draft.retry.initial_backoff)!)
    ) {
      setError("Policy value is outside its accepted range");
      return;
    }
    const adaptiveError =
      adaptiveRoutingError(draft) ||
      routingAffinityError(draft) ||
      canaryError(draft) ||
      promptCompressionError(draft) ||
      contextOverflowError(draft, models) ||
      draft.targets.map((target) => fairnessError(target)).find(Boolean);
    if (adaptiveError) {
      setError(adaptiveError);
      return;
    }
    if (
      (draft.cache &&
        !validCacheDuration("models[].cache.ttl", draft.cache.ttl)) ||
      (draft.semantic_cache &&
        (!validCacheDuration(
          "models[].semantic_cache.ttl",
          draft.semantic_cache.ttl,
        ) ||
          !validCacheInteger(
            "models[].semantic_cache.max_input_chars",
            draft.semantic_cache.max_input_chars ?? 0,
            true,
          ) ||
          !validCacheEnum(
            "models[].semantic_cache.scope",
            draft.semantic_cache.scope,
            true,
          ) ||
          !validCacheThreshold(
            draft.semantic_cache.threshold,
            !!draft.semantic_cache.embedding_model,
          )))
    ) {
      setError("Cache policy value is outside its accepted range");
      return;
    }
    setBusy(true);
    setError("");
    try {
      await onSave(draft, reviewedVersion);
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }

  // Provider and upstream model of a target: what a person fills first.
  const renderEssentials = (target: Target, i: number) => {
    const listing = currentListings?.get(target.provider);
    const unlisted =
      listing &&
      target.model &&
      target.model !== "*" &&
      !listing.has(target.model);
    const warningID = `${listingPrefix}-warning-${i}`;
    const protocol = providers.find((p) => p.id === target.provider)?.protocol;
    return (
      <>
        <label>
          <span className="model-label-text">
            Provider
            {protocol === "gemini" && (
              <Help>
                Gemini uses the <code>generate_content</code> capability, or{" "}
                <code>chat</code>, <code>messages</code> or{" "}
                <code>responses</code> translated to it, with a model ID such as{" "}
                <code>gemini-2.5-flash</code>. A Vertex AI connection also
                serves <code>embeddings</code>. The upstream path is generated
                automatically.
              </Help>
            )}
            {protocol === "anthropic" && (
              <Help>
                Anthropic serves the native <code>messages</code> capability, or{" "}
                <code>chat</code>, <code>responses</code> or{" "}
                <code>generate_content</code> translated to Messages; one
                capability per alias.
              </Help>
            )}
          </span>
          <select
            aria-label="Provider"
            value={target.provider}
            onChange={(e) => {
              const nextProvider = e.target.value;
              const nextProtocol = providers.find(
                (p) => p.id === nextProvider,
              )?.protocol;
              setDraft((d) => ({
                ...d,
                capabilities: d.passthrough
                  ? d.capabilities
                  : d.targets.length === 1
                    ? nextProtocol === "runway"
                      ? ["video"]
                      : nextProtocol === "elevenlabs" ||
                          nextProtocol === "polly" ||
                          nextProtocol === "azure_speech"
                        ? ["audio_speech"]
                        : nextProtocol === "deepgram"
                          ? ["audio_transcriptions"]
                          : nextProtocol === "stability" ||
                              nextProtocol === "replicate" ||
                              nextProtocol === "fal" ||
                              nextProtocol === "bfl"
                            ? ["images"]
                            : nextProtocol === "anthropic"
                              ? ["messages"]
                              : nextProtocol === "gemini"
                                ? ["generate_content"]
                                : nextProtocol === "systemone" ||
                                    nextProtocol === "cloudflare_ai"
                                  ? ["systemone"]
                                  : ["chat"]
                    : d.capabilities,
                targets: d.targets.map((t, n) =>
                  n === i ? { ...t, provider: nextProvider, paths: {} } : t,
                ),
              }));
            }}
          >
            {providers.map((p) => (
              <option key={p.id} value={p.id}>
                {p.id} · {p.protocol}
              </option>
            ))}
          </select>
        </label>
        {providers.find((p) => p.id === target.provider)?.protocol ===
          "openai" &&
          (!draft.passthrough || !!target.api) && (
            <label>
              <span className="model-label-text">
                OpenAI API
                {target.api === "auto" && (
                  <Help>
                    Auto sends a request to Responses only when Chat Completions
                    would refuse it (for example{" "}
                    <code>reasoning_effort: max</code>, or function tools with a
                    reasoning effort) and the translation keeps every field;
                    everything else uses Chat Completions.
                  </Help>
                )}
              </span>
              <select
                aria-label="OpenAI API"
                value={target.api || ""}
                onChange={(e) =>
                  setDraft((d) => ({
                    ...d,
                    targets: d.targets.map((t, n) => {
                      if (n !== i) return t;
                      const next = { ...t };
                      if (e.target.value)
                        next.api = e.target.value as Target["api"];
                      else delete next.api;
                      return next;
                    }),
                  }))
                }
              >
                <option value="">Default for the alias</option>
                <option value="chat_completions">Chat Completions</option>
                <option value="responses">Responses</option>
                <option value="auto">Auto (per request)</option>
              </select>
            </label>
          )}
        <label>
          <span className="model-label-text">
            {draft.passthrough
              ? "Upstream model label (never rewrites the body)"
              : "Upstream model"}
            {protocol === "systemone" && (
              <Help>
                Use the upstream model ID, for example <code>jev</code>. The
                TypeSafe API base URL ends in <code>/v1</code>.
              </Help>
            )}
            {protocol === "cloudflare_ai" && (
              <Help>
                Choose <code>clef</code>, <code>clef-flash</code> or{" "}
                <code>clef-omni</code>. The Workers AI path is generated
                automatically.
              </Help>
            )}
          </span>
          <input
            list={listing ? `${listingPrefix}-${target.provider}` : undefined}
            aria-describedby={unlisted ? warningID : undefined}
            value={target.model}
            onChange={(e) =>
              setDraft((d) => ({
                ...d,
                targets: d.targets.map((t, n) =>
                  n === i ? { ...t, model: e.target.value } : t,
                ),
              }))
            }
            required
          />
        </label>
        {unlisted && (
          <small id={warningID} className="model-listing-warning">
            {target.provider} does not list this model
          </small>
        )}
      </>
    );
  };
  function removeTarget(index: number) {
    setTargetOrderRevision((revision) => revision + 1);
    setDraft((current) => ({
      ...current,
      targets: current.targets.filter((_, position) => position !== index),
    }));
  }
  // Per-target blocks are repeated in the folds below, one per target, titled
  // only when the alias has fallbacks.
  const eachTarget = (render: (target: Target, i: number) => React.ReactNode) =>
    draft.targets.map((target, i) => (
      <div className="model-target-group" key={`${targetOrderRevision}:${i}`}>
        {draft.targets.length > 1 && (
          <div className="model-target-group-title">Target {i + 1}</div>
        )}
        {render(target, i)}
      </div>
    ));
  // Folds open by default when the model being edited already sets
  // something inside them, so nothing set is hidden.
  const openFold = {
    fallback: draft.targets.length > 1,
    routing: Boolean(
      model.routing_strategy ||
      model.latency_routing ||
      model.adaptive_routing ||
      model.affinity ||
      model.canary ||
      model.context_window_fallback ||
      model.content_policy_fallback ||
      model.targets.some(
        (t) =>
          t.when ||
          (t.tags && Object.keys(t.tags).length) ||
          t.health_check ||
          t.weight != null ||
          t.admission,
      ),
    ),
    auto: Boolean(model.auto_route),
    context: Boolean(
      model.input_modalities?.length ||
      model.prompt_compression ||
      model.context_overflow ||
      model.max_request_body_mib,
    ),
    timeouts: Boolean(
      model.request_timeout ||
      model.attempt_timeout ||
      model.stream_timeouts ||
      model.retry,
    ),
    request: Boolean(
      model.unsupported_parameters ||
      model.batch ||
      model.speech ||
      model.file_defaults ||
      model.stream_usage ||
      model.stream_settle_on_disconnect ||
      model.targets.some(
        (t) =>
          t.max_input_tokens ||
          t.response_models?.length ||
          t.thinking_mode ||
          t.prompt_cache ||
          t.request_defaults ||
          t.request_overrides ||
          t.max_output_tokens ||
          t.drop_parameters?.length ||
          t.drop_presets?.length ||
          (t.paths && Object.keys(t.paths).length),
      ),
    ),
    prompt: Boolean(model.passthrough || model.system_prompt || model.codex),
    cache: Boolean(model.cache || model.semantic_cache),
    advanced: Boolean(
      model.alias_of || model.follows || model.disabled || model.hub,
    ),
  };

  return (
    <Modal
      title={model.id ? `Edit ${model.id}` : "Create model"}
      onClose={onClose}
      wide
      help={
        <Help>
          {modelPolicySource(draft, models)?.passthrough
            ? "A native endpoint alias sends unchanged request bytes to one fixed provider target. No retry, fallback, cache or model rewrite."
            : "Ordered fallback is the default. Weighted and other strategies apply to eligible requests. Fallback and retries stop when a response starts."}
        </Help>
      }
    >
      <form className="model-editor" onSubmit={save}>
        {modelSuggestions}
        {conditionReadonly && (
          <p role="status">
            Conditional target configuration is read only. Existing rules are
            retained.
          </p>
        )}
        {passthroughIssue && <p role="status">{passthroughIssue}</p>}
        <div className="editor-label">Model alias</div>
        <input
          className="editor-input"
          value={draft.id}
          disabled={Boolean(model.id)}
          onChange={(e) => setDraft((d) => ({ ...d, id: e.target.value }))}
          required
          placeholder="public-model-alias"
        />
        {!isAlias && !draft.passthrough && !draft.auto_route && (
          <ModelRoutingPresets
            draft={draft}
            providers={providers}
            features={features}
            disabled={routingReadOnly}
            onApply={setDraft}
          />
        )}
        {!isAlias && draft.targets[0] && (
          <div className="model-essentials">
            {renderEssentials(draft.targets[0], 0)}
            {draft.targets.length > 1 &&
              !draft.passthrough &&
              !draft.auto_route && (
                <div className="model-target-actions">
                  <button
                    type="button"
                    className="secondary"
                    onClick={() => removeTarget(0)}
                  >
                    Remove target
                  </button>
                </div>
              )}
          </div>
        )}
        {!isAlias && (
          <>
            <label className="capability-label">
              Capabilities <small>(comma separated)</small>
              <input
                value={(draft.capabilities || []).join(", ")}
                disabled={!!draft.passthrough}
                onChange={(e) =>
                  setDraft((d) => ({
                    ...d,
                    capabilities: e.target.value
                      .split(",")
                      .map((x) => x.trim())
                      .filter(Boolean),
                    targets: d.targets.map((target) => ({
                      ...target,
                      paths: Object.fromEntries(
                        Object.entries(target.paths || {}).filter(
                          ([capability]) =>
                            e.target.value
                              .split(",")
                              .map((x) => x.trim())
                              .includes(capability),
                        ),
                      ),
                    })),
                  }))
                }
                placeholder="chat, responses, embeddings"
              />
            </label>
          </>
        )}
        {!isAlias && !draft.passthrough && !draft.auto_route && (
          <More summary="Fallback targets" defaultOpen={openFold.fallback}>
            {draft.targets.map((target, i) =>
              i === 0 ? null : (
                <div className="target-editor" key={i}>
                  <div className="target-editor-head">
                    <strong>Target {i + 1}</strong>
                  </div>
                  {renderEssentials(target, i)}
                  <div className="model-target-actions">
                    <button
                      type="button"
                      className="secondary"
                      disabled={routingReadOnly || !!draft.canary}
                      onClick={() => {
                        setTargetOrderRevision((revision) => revision + 1);
                        setDraft((d) => {
                          const targets = [...d.targets];
                          [targets[i - 1], targets[i]] = [
                            targets[i],
                            targets[i - 1],
                          ];
                          return { ...d, targets };
                        });
                      }}
                    >
                      Move target earlier
                    </button>
                    <button
                      type="button"
                      className="secondary"
                      onClick={() => removeTarget(i)}
                    >
                      Remove target
                    </button>
                  </div>
                </div>
              ),
            )}
            {!draft.auto_route && !draft.passthrough && (
              <button
                type="button"
                className="add-target"
                onClick={() =>
                  setDraft((d) => ({
                    ...d,
                    targets: [
                      ...d.targets,
                      { provider: providers[0]?.id || "", model: "" },
                    ],
                  }))
                }
              >
                + Add fallback target
              </button>
            )}
          </More>
        )}
        <ModelRoutingTree
          alias={draft}
          route={followChanged ? undefined : modelPolicySource(draft, models)}
          features={features}
          version={controlVersion}
          resilienceRead={resilienceRead}
          test={testAllowed ? { csrf } : undefined}
          initialTest={initialTest}
          dirty={!model.id || draftChanged}
        />
        {!isAlias && (
          <More summary="Routing and health" defaultOpen={openFold.routing}>
            {eachTarget((target, i) => (
              <>
                <TargetWhenFields
                  value={target.when}
                  definition={whenDefinition}
                  writable={conditionWrite}
                  enabled={!!features.conditional_routing}
                  requestEnabled={!!features.request_attribute_routing}
                  busy={busy}
                  onChange={(when) =>
                    setDraft((d) => ({
                      ...d,
                      targets: d.targets.map((t, n) =>
                        n === i ? { ...t, when } : t,
                      ),
                    }))
                  }
                />
                {features.tag_routing && (
                  <TargetTagsField
                    tags={target.tags}
                    onChange={(tags) =>
                      setDraft((d) => ({
                        ...d,
                        targets: d.targets.map((t, n) =>
                          n === i ? { ...t, tags } : t,
                        ),
                      }))
                    }
                  />
                )}
                <TargetHealthFields
                  value={target.health_check}
                  definition={healthDefinition}
                  write={
                    writeAllowed &&
                    targetHealthAccess(targetHealthCapability) &&
                    !healthReadonly
                  }
                  busy={busy}
                  enabled={!!features.active_health_checks}
                  routing={!!features.health_based_routing}
                  onChange={(health_check) =>
                    setDraft((d) => ({
                      ...d,
                      targets: d.targets.map((t, n) =>
                        n === i ? { ...t, health_check } : t,
                      ),
                    }))
                  }
                />
                <RoutingTargetFields
                  target={target}
                  features={features}
                  onChange={(next) =>
                    setDraft((d) => ({
                      ...d,
                      targets: d.targets.map((t, n) => (n === i ? next : t)),
                    }))
                  }
                />
              </>
            ))}
            {(features.semantic_fallbacks ||
              draft.context_window_fallback ||
              draft.content_policy_fallback) &&
              !draft.auto_route && (
                <fieldset
                  className="target-routing"
                  aria-label="Semantic fallbacks"
                >
                  <legend>
                    Semantic fallbacks
                    <Help>
                      When the provider refuses a chat request because the
                      prompt is too long or a content policy blocked it, retry
                      once on another alias the key may use.
                    </Help>
                  </legend>
                  {(
                    [
                      ["context_window_fallback", "Context window exceeded"],
                      ["content_policy_fallback", "Content policy refusal"],
                    ] as const
                  ).map(([field, label]) => (
                    <label key={field}>
                      {label}
                      <select
                        value={draft[field] || ""}
                        onChange={(e) =>
                          setDraft((d) => ({
                            ...d,
                            [field]: e.target.value || undefined,
                          }))
                        }
                      >
                        <option value="">No fallback</option>
                        {models
                          .filter(
                            (m) =>
                              m.id !== draft.id &&
                              !m.auto_route &&
                              !m.id.endsWith("/*"),
                          )
                          .map((m) => (
                            <option key={m.id}>{m.id}</option>
                          ))}
                      </select>
                    </label>
                  ))}
                </fieldset>
              )}
            {(features.routing_strategies || draft.routing_strategy) && (
              <ModelRoutingStrategyFields
                model={draft}
                enabled={Boolean(features.routing_strategies)}
                onChange={setDraft}
              />
            )}
            <ModelLatencyFields
              model={draft}
              enabled={Boolean(features.latency_routing)}
              onChange={setDraft}
            />
            {(features.adaptive_routing || draft.adaptive_routing) && (
              <ModelAdaptiveFields
                model={draft}
                enabled={Boolean(features.adaptive_routing)}
                onChange={setDraft}
              />
            )}
            {(features.routing_affinity || draft.affinity) && (
              <ModelAffinityFields
                model={draft}
                enabled={Boolean(features.routing_affinity)}
                onChange={setDraft}
              />
            )}
            {(features.canary_routing || draft.canary) && (
              <ModelCanaryFields
                model={draft}
                enabled={Boolean(features.canary_routing)}
                shadowEnabled={Boolean(features.canary_shadow)}
                rollbackEnabled={Boolean(features.canary_auto_rollback)}
                onChange={setDraft}
              />
            )}
          </More>
        )}
        {!isAlias && (features.auto_routing || draft.auto_route) && (
          <More summary="Auto routing" defaultOpen={openFold.auto}>
            <>
              <ModelAutoRouteFields
                model={draft}
                saved={model.auto_route}
                toolAware={Boolean(features.tool_aware_routing)}
                sessionHold={Boolean(features.auto_route_session_hold)}
                tuning={Boolean(
                  features.auto_route_tuning && features.content_capture,
                )}
                rankings={Boolean(
                  features.model_rankings && features.external_model_catalog,
                )}
                models={models}
                csrf={csrf}
                onChange={setDraft}
              />
            </>
          </More>
        )}
        {!isAlias && (
          <More summary="Context and inputs" defaultOpen={openFold.context}>
            {!draft.auto_route && !draft.passthrough && (
              <fieldset
                className="target-routing"
                aria-label="Input the alias takes"
              >
                <legend>
                  Input the alias takes
                  <Help>
                    Read by auto-routed aliases with modality routing, before
                    the model catalogs. None ticked: not declared.
                  </Help>
                </legend>
                {(["text", "image", "audio", "file"] as const).map((kind) => (
                  <label key={kind}>
                    <input
                      type="checkbox"
                      checked={(draft.input_modalities || []).includes(kind)}
                      onChange={(e) =>
                        setDraft((d) => {
                          const next = (
                            ["text", "image", "audio", "file"] as const
                          ).filter((k) =>
                            k === kind
                              ? e.target.checked
                              : (d.input_modalities || []).includes(k),
                          );
                          return {
                            ...d,
                            input_modalities: next.length ? next : undefined,
                          };
                        })
                      }
                    />
                    {kind}
                  </label>
                ))}
              </fieldset>
            )}
            {(features.prompt_compression || draft.prompt_compression) && (
              <ModelCompressionFields
                model={draft}
                enabled={Boolean(features.prompt_compression)}
                onChange={setDraft}
              />
            )}
            {(features.context_overflow || draft.context_overflow) && (
              <ModelContextOverflowFields
                model={draft}
                models={models}
                enabled={Boolean(features.context_overflow)}
                onChange={setDraft}
              />
            )}
            <ModelRequestBodyField model={draft} onChange={setDraft} />
          </More>
        )}
        {!isAlias && (
          <More summary="Timeouts and retries" defaultOpen={openFold.timeouts}>
            <label className="editor-label" htmlFor="model-request-timeout">
              <span className="model-label-text">
                Upstream request timeout
                <Help>
                  {managedRange("models[].request_timeout")}. Covers buffered
                  answers and retries.{" "}
                  {features.stream_timeouts
                    ? "Streams use the clocks below."
                    : "Streams also use this total deadline while independent stream clocks are disabled."}{" "}
                  Empty inherits the deployment policy.
                </Help>
              </span>
            </label>
            <input
              id="model-request-timeout"
              aria-label="Upstream request timeout"
              className="editor-input"
              placeholder="Deployment default (e.g. 120s)"
              value={draft.request_timeout || ""}
              onChange={(e) =>
                setDraft((d) => ({
                  ...d,
                  request_timeout: e.target.value || undefined,
                }))
              }
            />
            {(features.attempt_timeouts || draft.attempt_timeout) && (
              <>
                <label className="editor-label" htmlFor="model-attempt-timeout">
                  <span className="model-label-text">
                    Attempt timeout
                    <Help>
                      {managedRange("models[].attempt_timeout")}, below the
                      request timeout. How long each provider attempt may take
                      to start answering; after it the next target is tried,
                      inside the total deadline. It never cuts an answer that
                      has started.{" "}
                      {features.attempt_timeouts
                        ? "Empty turns it off."
                        : "Attempt timeouts are disabled; the stored value is inactive."}
                    </Help>
                  </span>
                </label>
                <input
                  id="model-attempt-timeout"
                  aria-label="Attempt timeout"
                  className="editor-input"
                  placeholder="Off (e.g. 20s)"
                  maxLength={16}
                  disabled={busy}
                  value={draft.attempt_timeout || ""}
                  onChange={(e) =>
                    setDraft((d) => ({
                      ...d,
                      attempt_timeout: e.target.value || undefined,
                    }))
                  }
                />
              </>
            )}
            {streamClockFields.map(([field, label, hint]) => (
              <div key={field}>
                <label
                  className="editor-label"
                  htmlFor={`model-stream-${field}`}
                >
                  <span className="model-label-text">
                    {label}
                    {field === "first_byte" && (
                      <Help>
                        {!features.stream_timeouts &&
                          "Independent stream clocks are disabled. Saved model overrides are retained and inactive. "}
                        Stream clocks: time to the provider&apos;s first byte
                        (before the client gets anything, so the next target can
                        still be tried), the longest silence between bytes (0s
                        turns it off), the whole stream, and the longest a write
                        to a slow client may block. Empty inherits the
                        deployment&apos;s network settings.
                      </Help>
                    )}
                  </span>
                </label>
                <input
                  id={`model-stream-${field}`}
                  aria-label={label}
                  className="editor-input"
                  disabled={!features.stream_timeouts || busy}
                  placeholder={`${managedRange(`models[].stream_timeouts.${field}`)}; ${hint}`}
                  maxLength={16}
                  value={draft.stream_timeouts?.[field] || ""}
                  onChange={(e) =>
                    setDraft((d) => {
                      const next = {
                        ...d.stream_timeouts,
                        [field]: e.target.value || undefined,
                      };
                      const empty = Object.values(next).every((v) => !v);
                      return {
                        ...d,
                        stream_timeouts: empty ? undefined : next,
                      };
                    })
                  }
                />
              </div>
            ))}
            <ModelRetryFields
              model={draft}
              enabled={Boolean(features.inference_retries)}
              geminiRetries={Boolean(features.gemini_retries)}
              onChange={setDraft}
            />
          </More>
        )}
        {!isAlias && (
          <More summary="Request and streaming" defaultOpen={openFold.request}>
            {eachTarget((target, i) => (
              <>
                {!draft.passthrough &&
                  providers.find((p) => p.id === target.provider)?.protocol !==
                    "gemini" &&
                  providers.find((p) => p.id === target.provider)?.protocol !==
                    "cloudflare_ai" && (
                    <>
                      <div className="editor-label">
                        <span className="model-label-text">
                          Upstream paths by capability
                          <Help>
                            Leave a path blank to use the gateway default. Video
                            and rerank require explicit paths.
                          </Help>
                        </span>
                      </div>
                    </>
                  )}
                {!draft.auto_route &&
                  (["anthropic", "bedrock"].includes(
                    providers.find((p) => p.id === target.provider)?.protocol ??
                      "",
                  ) ||
                    target.thinking_mode) && (
                    <TargetThinkingModeField
                      target={target}
                      onChange={(next) =>
                        setDraft((d) => ({
                          ...d,
                          targets: d.targets.map((t, n) =>
                            n === i ? next : t,
                          ),
                        }))
                      }
                    />
                  )}
                {!draft.auto_route && (
                  <TargetPromptCacheFields
                    target={target}
                    protocol={
                      providers.find((p) => p.id === target.provider)?.protocol
                    }
                    onChange={(next) =>
                      setDraft((d) => ({
                        ...d,
                        targets: d.targets.map((t, n) => (n === i ? next : t)),
                      }))
                    }
                  />
                )}
                {!draft.auto_route && (
                  <TargetResponseModelsField
                    target={target}
                    declared={target.response_models}
                    onChange={(next) =>
                      setDraft((d) => ({
                        ...d,
                        targets: d.targets.map((t, n) => (n === i ? next : t)),
                      }))
                    }
                  />
                )}
                {!draft.auto_route && (
                  <TargetContextWindowFields
                    target={target}
                    capabilities={draft.capabilities}
                    enabled={Boolean(features.context_window_check)}
                    onChange={(next) =>
                      setDraft((d) => ({
                        ...d,
                        targets: d.targets.map((t, n) => (n === i ? next : t)),
                      }))
                    }
                  />
                )}
                {!draft.auto_route && (
                  <TargetRequestPolicyFields
                    target={target}
                    enabled={Boolean(features.request_parameter_policy)}
                    onChange={(next) =>
                      setDraft((d) => ({
                        ...d,
                        targets: d.targets.map((t, n) => (n === i ? next : t)),
                      }))
                    }
                  />
                )}
                {(draft.capabilities?.length ? draft.capabilities : ["chat"])
                  .filter(
                    (capability, index, list) =>
                      list.indexOf(capability) === index,
                  )
                  .filter(
                    (capability) =>
                      capability !== "generate_content" &&
                      capability !== "passthrough" &&
                      providers.find((p) => p.id === target.provider)
                        ?.protocol !== "gemini" &&
                      providers.find((p) => p.id === target.provider)
                        ?.protocol !== "cloudflare_ai",
                  )
                  .map((capability) => (
                    <label key={capability}>
                      {capability.replaceAll("_", " ")} path
                      <input
                        value={target.paths?.[capability] || ""}
                        placeholder={
                          capability === "chat"
                            ? "/chat/completions"
                            : "/upstream/path"
                        }
                        onChange={(e) =>
                          setDraft((d) => ({
                            ...d,
                            targets: d.targets.map((t, n) => {
                              if (n !== i) return t;
                              const paths = { ...t.paths };
                              if (e.target.value)
                                paths[capability] = e.target.value;
                              else delete paths[capability];
                              return { ...t, paths };
                            }),
                          }))
                        }
                      />
                    </label>
                  ))}
              </>
            ))}
            {!draft.auto_route && (
              <ModelUnsupportedParametersField
                model={draft}
                enabled={Boolean(features.request_parameter_policy)}
                onChange={setDraft}
              />
            )}
            {!draft.auto_route && (
              <ModelBatchField
                model={draft}
                enabled={Boolean(features.provider_batches)}
                onChange={setDraft}
              />
            )}
            {!draft.auto_route && (
              <ModelStreamUsageField
                model={draft}
                enabled={Boolean(features.stream_usage)}
                onChange={setDraft}
              />
            )}
            {!draft.auto_route && (
              <ModelStreamSettleField
                model={draft}
                enabled={Boolean(
                  features.stream_usage && features.stream_settle_overrides,
                )}
                global={Boolean(
                  features.stream_usage && features.stream_settle_on_disconnect,
                )}
                onChange={setDraft}
              />
            )}
            {!draft.auto_route && (
              <ModelSpeechField
                model={draft}
                bufferEnabled={Boolean(features.speech_buffer)}
                voicesEnabled={Boolean(features.speech_voices)}
                onChange={setDraft}
              />
            )}
            {!draft.auto_route && !draft.alias_of && (
              <ModelFileDefaultsField
                model={draft}
                enabled={Boolean(features.gemini_file_defaults)}
                onChange={setDraft}
              />
            )}
          </More>
        )}
        {!isAlias && (
          <More summary="Prompt and passthrough" defaultOpen={openFold.prompt}>
            {!isAlias && (
              <ModelPassthroughFields
                value={draft.passthrough}
                definition={passthroughMetadata}
                write={
                  writeAllowed && passthroughRights.write && !passthroughIssue
                }
                usageWrite={passthroughRights.usage_write}
                busy={busy}
                enabled={!!features.provider_passthrough}
                usageEnabled={!!features.provider_passthrough_usage}
                protocol={
                  providers.find((p) => p.id === draft.targets[0]?.provider)
                    ?.protocol
                }
                onChange={(passthrough) =>
                  setDraft((d) => ({
                    ...d,
                    passthrough,
                    capabilities: passthrough
                      ? ["passthrough"]
                      : d.capabilities?.includes("passthrough")
                        ? ["chat"]
                        : d.capabilities,
                    targets: passthrough ? d.targets.slice(0, 1) : d.targets,
                  }))
                }
              />
            )}
            {!isAlias && (!draft.passthrough || !!draft.system_prompt) && (
              <ModelSystemPromptFields
                value={draft.system_prompt}
                definition={promptDefinition}
                writable={systemPromptWrite}
                inventoryAllowed={promptInventoryAllowed}
                enabled={!!features.system_prompt}
                busy={busy}
                authority={modelAuthority}
                onChange={(system_prompt) =>
                  setDraft((d) => ({ ...d, system_prompt }))
                }
              />
            )}
            {!isAlias && (
              <ModelCodexFields
                codex={draft.codex}
                enabled={!!features.codex_model_catalog}
                busy={busy}
                onChange={(codex) => setDraft((d) => ({ ...d, codex }))}
              />
            )}
          </More>
        )}
        {!isAlias && (
          <More summary="Caching" defaultOpen={openFold.cache}>
            <ModelCacheFields
              model={draft}
              enabled={Boolean(features.exact_cache)}
              onChange={setDraft}
            />
            {(features.semantic_cache || draft.semantic_cache) && (
              <ModelSemanticCacheFields
                model={draft}
                models={models}
                enabled={Boolean(features.semantic_cache)}
                crossTenant={Boolean(features.chat_cache_cross_tenant)}
                onChange={setDraft}
              />
            )}
          </More>
        )}
        <More summary="Advanced" defaultOpen={openFold.advanced}>
          {(features.model_aliases || model.alias_of) && !isFollows && (
            <>
              <label className="editor-label" htmlFor="model-alias-of">
                <span className="model-label-text">
                  Alias of
                  <Help>
                    {!features.model_aliases &&
                      "Model aliases are disabled: this alias is kept and serves nothing. "}
                    An alias is another client name for a canonical model: it
                    uses that model&apos;s targets, capabilities and policies,
                    and declares none of its own. A key, team or organization
                    allowed the canonical model may also call the alias; one
                    allowed only the alias cannot call the canonical model.
                    Guardrails and model budgets name the canonical model.
                  </Help>
                </span>
              </label>
              <select
                id="model-alias-of"
                aria-label="Alias of"
                className="editor-input"
                value={draft.alias_of || ""}
                disabled={busy}
                onChange={(e) => {
                  const canonical = e.target.value;
                  setDraft((d) =>
                    canonical
                      ? {
                          id: d.id,
                          alias_of: canonical,
                          targets: [],
                          disabled: d.disabled,
                        }
                      : {
                          ...structuredClone(
                            model.alias_of
                              ? {
                                  ...model,
                                  targets: [
                                    {
                                      provider: providers[0]?.id || "",
                                      model: "",
                                    },
                                  ],
                                  capabilities: ["chat"],
                                }
                              : model,
                          ),
                          id: d.id,
                          alias_of: undefined,
                          disabled: d.disabled,
                        },
                  );
                }}
              >
                <option value="">None: this model has its own targets</option>
                {aliasTargets.map((m) => (
                  <option key={m.id} value={m.id}>
                    {m.id}
                  </option>
                ))}
              </select>
            </>
          )}
          {(features.model_follows || model.follows) && !draft.alias_of && (
            <FollowsEditor
              draft={draft}
              model={model}
              providers={providers}
              busy={busy}
              enabled={Boolean(
                features.model_aliases && features.model_follows,
              )}
              onChange={setDraft}
            />
          )}
          {!isAlias && (
            <>
              <ModelHubFields
                model={draft}
                saved={model.hub}
                enabled={Boolean(features.public_model_hub)}
                busy={busy}
                onChange={setDraft}
              />
              {features.routing_versions &&
                onRollback &&
                models.some((m) => m.id === model.id) && (
                  <RoutingVersionsPanel
                    model={model}
                    writeAllowed={writeAllowed}
                    onRollback={(version) =>
                      onRollback(model, version, reviewedVersion!)
                    }
                  />
                )}
              {evaluatorUsageAllowed &&
                models.some((m) => m.id === model.id) && (
                  <AliasEvaluatorsPanel
                    modelID={model.id}
                    onCount={(n, more, guards) =>
                      setJudgeUsers({ n, more, guards })
                    }
                  />
                )}
              {evaluatorUsageAllowed &&
                Boolean(features.experiment_traces) &&
                models.some((m) => m.id === model.id) && (
                  <AliasExperimentsPanel modelID={model.id} />
                )}
            </>
          )}
          <label className="model-status-toggle">
            <input
              type="checkbox"
              checked={Boolean(draft.disabled)}
              onChange={(e) =>
                setDraft((d) => ({ ...d, disabled: e.target.checked }))
              }
            />
            Disable this alias in the data plane
          </label>
        </More>
        {confirmUnpublish && (
          <p className="feature-help">
            This action removes only the saved publication. Other unsaved model
            edits will not be saved.
          </p>
        )}
        {preview && (
          <PayloadPreview build={() => modelSaveBody(draft, reviewedVersion)} />
        )}
        <div className="model-editor-footer">
          {error && <div className="form-error">{error}</div>}
          <div className="editor-actions">
            {model.hub?.published &&
              features.public_model_hub &&
              onUnpublish && (
                <Help label="About unpublishing" align="end">
                  Unpublish uses the version reviewed when this editor opened.
                  On conflict, close and review the model again; this never
                  saves other model changes.
                </Help>
              )}
            {model.hub?.published &&
              features.public_model_hub &&
              onUnpublish && (
                <button
                  type="button"
                  className="secondary"
                  disabled={
                    busy ||
                    !Number.isSafeInteger(reviewedVersion) ||
                    (reviewedVersion ?? -1) < 0
                  }
                  onClick={async () => {
                    if (!confirmUnpublish) {
                      setConfirmUnpublish(true);
                      return;
                    }
                    setBusy(true);
                    setError("");
                    try {
                      await onUnpublish(model, reviewedVersion!);
                    } catch (err) {
                      setError((err as Error).message);
                      setBusy(false);
                    }
                  }}
                >
                  {confirmUnpublish
                    ? "Confirm unpublish"
                    : "Unpublish metadata"}
                </button>
              )}
            {model.id &&
              model.source === "console" &&
              (confirmDelete ? (
                <button
                  type="button"
                  className="secondary"
                  disabled={
                    busy ||
                    conditionReadonly ||
                    !!passthroughIssue ||
                    healthReadonly
                  }
                  onClick={async () => {
                    if (conditionReadonly) return;
                    setBusy(true);
                    setError("");
                    try {
                      await onDelete(model, reviewedVersion);
                    } catch (err) {
                      setError((err as Error).message);
                      setBusy(false);
                    }
                  }}
                >
                  Confirm {model.declared ? "revert" : "delete"}
                  {!model.declared && judgeUsers.n > 0
                    ? ` (${judgeUsers.n}${judgeUsers.more ? "+" : ""} ${judgeUsers.n === 1 && !judgeUsers.more ? "evaluator you can see judges" : "evaluators you can see judge"} through it)`
                    : ""}
                  {!model.declared && judgeUsers.guards > 0
                    ? ` (${judgeUsers.guards} judge guardrail${judgeUsers.guards === 1 ? "" : "s"} judge through it)`
                    : ""}
                </button>
              ) : (
                <button
                  type="button"
                  className="secondary"
                  disabled={
                    busy ||
                    conditionReadonly ||
                    !!passthroughIssue ||
                    healthReadonly
                  }
                  onClick={() => setConfirmDelete(true)}
                >
                  {model.declared ? "Revert to YAML" : "Delete alias"}
                </button>
              ))}
            <button type="button" className="secondary" onClick={onClose}>
              Cancel
            </button>
            <button
              type="button"
              className="secondary"
              aria-expanded={preview}
              onClick={() => setPreview(!preview)}
            >
              Preview
            </button>
            <button
              className="primary"
              disabled={
                busy ||
                conditionReadonly ||
                !!passthroughIssue ||
                healthReadonly
              }
            >
              {busy ? "Saving…" : "Save model"} <ArrowRight size={16} />
            </button>
          </div>
        </div>
      </form>
    </Modal>
  );
}

// Tags reserve a target for requests carrying them (tag_routing). Edited as
// "key=value, key=value"; the text is kept while typing and parsed on blur.
function TargetTagsField({
  tags,
  onChange,
}: {
  tags?: Record<string, string>;
  onChange: (tags?: Record<string, string>) => void;
}) {
  const [text, setText] = useState(
    Object.entries(tags || {})
      .map(([k, v]) => `${k}=${v}`)
      .join(", "),
  );
  return (
    <div className="field-with-help">
      <label>
        Reserved for tags{" "}
        <input
          value={text}
          placeholder="tier=enterprise"
          onChange={(e) => setText(e.target.value)}
          onBlur={() => {
            const next: Record<string, string> = {};
            for (const pair of text.split(",")) {
              const [k, v] = pair.split("=").map((x) => x.trim());
              if (k && v) next[k] = v;
            }
            onChange(Object.keys(next).length ? next : undefined);
          }}
        />
      </label>
      <Help>(key=value, comma separated; empty = all requests)</Help>
    </div>
  );
}

export function ModelSaveConfirmation({
  model,
  result,
  config,
  csrf,
  onClose,
}: {
  model: Model;
  result: ModelWriteResult;
  config: Config;
  csrf: string;
  onClose: () => void;
}) {
  const saved = config.models.find((entry) => entry.id === model.id) ?? model;
  return (
    <section className="model-save-confirmation" aria-label="Model saved">
      <div className="success-banner">
        <div>
          <span role="status">
            Saved {model.id} · version {result.version}
          </span>
          {result.warnings?.map((warning) => (
            <p className="model-listing-warning" key={warning.target_index}>
              Target {warning.target_index + 1} · {warning.model} ·{" "}
              {warning.message}
            </p>
          ))}
        </div>
        <button
          type="button"
          className="text-button"
          aria-label="Dismiss model confirmation"
          onClick={onClose}
        >
          <X size={16} />
        </button>
      </div>
      {modelTestAvailable(config, saved) && (
        <ModelRoutingTree
          key={`${saved.id}:${config.version}`}
          alias={saved}
          route={modelPolicySource(saved, config.models)}
          features={config.features}
          version={config.version}
          resilienceRead={can(config, "providers:read")}
          test={{ csrf }}
          dirty={false}
        />
      )}
    </section>
  );
}
