import { BackgroundField } from "./BackgroundField";
import { ThemeSwitch } from "./ThemeSwitch";
import { useEffect, useId, useRef, useState } from "react";
import { ArrowRight, Fingerprint, KeyRound, ShieldCheck } from "lucide-react";
import { BrandMark } from "./BrandingEditor";
import type { Branding } from "./branding";
import {
  methodLabel,
  normalizeTicket,
  readPendingView,
  ticketValid,
  type EnrollMethod,
  type MFAResult,
  type PendingView,
} from "./nativeMFA.ts";
import { mfaRequest, passkeysSupported, readSession } from "./mfaClient.ts";
import {
  MFAError,
  PasskeyRegistration,
  ProofForm,
  RecoveryCodesOnce,
  TOTPEnrollment,
  describeFailure,
} from "./NativeMFAParts";

// The restricted second step of a console sign-in. A pending
// flow grants nothing: this screen has no navigation and calls only the
// pending-flow routes with the challenge header.
export function NativeMFALogin({
  view: initial,
  branding,
  onAuthenticated,
  onExit,
}: {
  view: PendingView;
  branding?: Branding | null;
  onAuthenticated: (csrf: string) => void;
  onExit: (notice: string) => void;
}) {
  const [view, setView] = useState(initial);
  const [enroll, setEnroll] = useState<EnrollMethod | null>(null);
  const [codes, setCodes] = useState<{ codes: string[]; csrf: string } | null>(
    null,
  );
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const heading = useRef<HTMLHeadingElement>(null);
  const auth = { challenge: view.challenge_csrf_token };
  const expired = () =>
    onExit("Your MFA sign-in expired or was replaced. Sign in again.");
  const handlers = { onFlowInvalid: expired };
  const step = codes ? "codes" : view.stage + (enroll ? ":" + enroll : "");
  // Move focus to the step title so assistive technology announces it.
  useEffect(() => heading.current?.focus(), [step]);
  // Clear one-time material when this screen goes away.
  useEffect(() => () => setCodes(null), []);

  // Once the proof succeeded the pending flow is gone: no step may remount
  // (and call a pending route again) while the session is read.
  const [entering, setEntering] = useState(false);
  async function enter(fallbackCSRF: string) {
    setEntering(true);
    const session = await readSession();
    if (session.kind === "session") onAuthenticated(session.csrf);
    else if (session.kind === "pending") {
      const next = readPendingView(session.view);
      setEntering(false);
      if (next) setView(next);
      else expired();
    } else if (fallbackCSRF) onAuthenticated(fallbackCSRF);
    else expired();
  }
  function finished(result: MFAResult) {
    const csrf = result.csrf_token ?? "";
    if (result.recovery_codes?.length) {
      setCodes({ codes: result.recovery_codes, csrf });
      return;
    }
    void enter(csrf);
  }
  async function cancel() {
    setBusy(true);
    setCodes(null);
    try {
      await mfaRequest("/mfa/cancel", auth, "POST", {});
    } catch {
      /* An expired flow is already gone; the session check decides. */
    }
    const session = await readSession();
    setBusy(false);
    // An earlier session survives a cancelled new sign-in.
    if (session.kind === "session") onAuthenticated(session.csrf);
    else onExit("");
  }

  const title = codes
    ? "Save your recovery codes"
    : view.stage === "verify"
      ? "Verify it’s you"
      : view.stage === "ticket"
        ? "Enter your enrollment ticket"
        : "Set up multi-factor authentication";
  const intro = codes
    ? "Your new factor is active. Keep these codes before you open the console."
    : view.stage === "verify"
      ? "Your console access uses multi-factor authentication. Confirm with one of your methods."
      : view.stage === "ticket"
        ? "An administrator reset your MFA and gave you a one-time ticket. Enter it to set up a new factor."
        : "A second factor is required before the console opens. Choose how you want to verify future sign-ins.";
  return (
    <div className="login-shell">
      <BackgroundField variant="entry" />
      <div className="login-theme">
        <ThemeSwitch />
      </div>
      <div
        className="login-card mfa-card"
        role="region"
        aria-label="Multi-factor sign-in"
      >
        <div className="login-brand">
          <BrandMark branding={branding} size={25} large />
          <div className="login-brand-name">
            <span>{branding?.product_name || "m7gtw"}</span>
            <strong>Control plane</strong>
          </div>
        </div>
        <div className="login-copy">
          <h1 ref={heading} tabIndex={-1}>
            {title}
          </h1>
          <p>{intro}</p>
          {view.principal_kind === "shared" && !codes && (
            <p className="login-hint">
              You signed in with a shared token. Its MFA protects every holder
              of that token.
            </p>
          )}
        </div>
        {entering ? (
          <p role="status">Opening the console…</p>
        ) : codes ? (
          <RecoveryCodesOnce
            codes={codes.codes}
            product={branding?.product_name || "m7gtw"}
            doneLabel="Continue to console"
            onDone={() => {
              const csrf = codes.csrf;
              setCodes(null);
              void enter(csrf);
            }}
          />
        ) : view.stage === "verify" ? (
          <ProofForm
            methods={view.methods}
            auth={auth}
            handlers={handlers}
            onVerified={finished}
          />
        ) : view.stage === "ticket" ? (
          <TicketForm
            auth={auth}
            onFlowInvalid={expired}
            onAccepted={(next) => {
              setEnroll(null);
              setView(next);
            }}
          />
        ) : enroll === "totp" ? (
          <TOTPEnrollment
            auth={auth}
            handlers={handlers}
            onDone={finished}
            onCancel={
              view.enroll_methods.length > 1 ? () => setEnroll(null) : undefined
            }
          />
        ) : enroll === "webauthn" ? (
          <PasskeyRegistration
            auth={auth}
            handlers={handlers}
            onDone={finished}
            onCancel={
              view.enroll_methods.length > 1 ? () => setEnroll(null) : undefined
            }
          />
        ) : (
          <EnrollChooser
            methods={view.enroll_methods}
            onChoose={(m) => {
              setError("");
              setEnroll(m);
            }}
          />
        )}
        <MFAError message={error} />
        {!codes && !entering && (
          <button
            type="button"
            className="secondary full mfa-cancel"
            disabled={busy}
            onClick={() => {
              setError("");
              void cancel().catch((e) => setError(describeFailure(e, {})));
            }}
          >
            Cancel sign-in
          </button>
        )}
        <div className="login-foot">
          <ShieldCheck size={15} /> Complete this step before{" "}
          {new Date(view.expires_at).toLocaleTimeString(undefined, {
            hour: "2-digit",
            minute: "2-digit",
          })}
        </div>
      </div>
    </div>
  );
}

function EnrollChooser({
  methods,
  onChoose,
}: {
  methods: EnrollMethod[];
  onChoose: (m: EnrollMethod) => void;
}) {
  const usable = methods.filter((m) => m !== "webauthn" || passkeysSupported());
  if (usable.length === 0)
    return (
      <MFAError message="No enrollment method is available in this browser. Ask an administrator." />
    );
  return (
    <div className="mfa-choices" role="group" aria-label="MFA method">
      {usable.map((m) => (
        <button
          key={m}
          type="button"
          className="mfa-choice"
          onClick={() => onChoose(m)}
        >
          {m === "webauthn" ? (
            <Fingerprint size={20} />
          ) : (
            <KeyRound size={20} />
          )}
          <span>
            <strong>
              {m === "webauthn"
                ? "Create a passkey"
                : "Use an authenticator app"}
            </strong>
            <small>
              {m === "webauthn"
                ? "Device biometrics, a phone or a security key."
                : `${methodLabel.totp} with six- or eight-digit codes.`}
            </small>
          </span>
          <ArrowRight size={16} />
        </button>
      ))}
    </div>
  );
}

function TicketForm({
  auth,
  onAccepted,
  onFlowInvalid,
}: {
  auth: { challenge: string };
  onAccepted: (view: PendingView) => void;
  onFlowInvalid: () => void;
}) {
  const [ticket, setTicket] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const id = useId();
  const value = normalizeTicket(ticket);
  return (
    <form
      className="mfa-step"
      onSubmit={async (e) => {
        e.preventDefault();
        if (!ticketValid(value) || busy) return;
        setBusy(true);
        setError("");
        try {
          const { data } = await mfaRequest<unknown>(
            "/mfa/enrollment-ticket",
            auth,
            "POST",
            { ticket: value },
          );
          const next = readPendingView(data);
          setTicket("");
          if (!next) throw new Error("The gateway sent an unusable answer.");
          onAccepted(next);
        } catch (err) {
          setTicket("");
          setError(describeFailure(err, { onFlowInvalid }));
        } finally {
          setBusy(false);
        }
      }}
    >
      <label htmlFor={id}>Enrollment ticket</label>
      <div className="input-wrap">
        <KeyRound size={16} />
        <input
          id={id}
          type="password"
          value={ticket}
          onChange={(e) => setTicket(e.target.value)}
          autoComplete="off"
          spellCheck={false}
          maxLength={160}
          placeholder="mfae_…"
          required
        />
      </div>
      <p className="login-hint mfa-hint">
        The ticket works once and expires. It does not sign you in by itself.
      </p>
      <button className="primary full" disabled={busy || !ticketValid(value)}>
        {busy ? "Checking…" : "Continue"}
      </button>
      <MFAError message={error} />
    </form>
  );
}
