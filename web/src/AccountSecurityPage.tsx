import { RowMenu } from "./RowMenu";
import { PageTitle } from "./PageTitle";
import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { LifeBuoy, ShieldCheck, X } from "lucide-react";
import { time, type Config } from "./api";
import {
  methodLabel,
  readMFAStatus,
  readRecoveryCodes,
  type MFAFactor,
  type MFAMethod,
  type MFAResult,
  type MFAStatus,
} from "./nativeMFA.ts";
import { mfaRequest, type MFAAuth } from "./mfaClient.ts";
import {
  MFAError,
  PasskeyRegistration,
  ProofForm,
  RecoveryCodesOnce,
  TOTPEnrollment,
  describeFailure,
} from "./NativeMFAParts";

// Account security: every console role manages the factors of
// its own identity. Removing a factor or regenerating recovery codes needs
// a fresh proof first, and then a separate explicit confirmation; the proof
// itself never changes anything.

type Sensitive =
  | { kind: "remove_totp" }
  | { kind: "remove_passkey"; id: string; name: string }
  | { kind: "regenerate" };
type Enroll = "enroll_totp" | "add_passkey";
type Flow =
  | { step: Enroll }
  | { step: "proof"; then: Sensitive | Enroll; note?: string }
  | { step: "confirm"; action: Sensitive; until: string }
  | { step: "codes"; codes: string[]; title: string };

const sessionMethod: Record<string, string> = {
  totp: "an authenticator app",
  webauthn: "a passkey",
  recovery: "a recovery code",
};

function actionText(a: Sensitive): {
  title: string;
  body: string;
  confirm: string;
} {
  if (a.kind === "remove_totp")
    return {
      title: "Remove authenticator app",
      body: "Codes from this authenticator app will stop working for console sign-in.",
      confirm: "Remove authenticator app",
    };
  if (a.kind === "remove_passkey")
    return {
      title: `Remove passkey ${a.name || "without a name"}`,
      body: "This passkey will no longer sign in to the console. The credential may remain on your device; delete it there as well if you no longer need it.",
      confirm: "Remove passkey",
    };
  return {
    title: "Generate new recovery codes",
    body: "A new set replaces every existing recovery code immediately. Codes you saved before stop working.",
    confirm: "Generate new recovery codes",
  };
}

export function AccountSecurityPage({
  config,
  csrf,
  product,
  onSignedOut,
}: {
  config: Config;
  csrf: string;
  product: string;
  onSignedOut: () => void;
}) {
  const auth: MFAAuth = { csrf };
  const [status, setStatus] = useState<MFAStatus | null>(null);
  const [flow, setFlow] = useState<Flow | null>(null);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState(false);
  const [choosing, setChoosing] = useState(false);
  const turn = useRef(0);
  const flowHeading = useRef<HTMLHeadingElement>(null);
  async function load() {
    const mine = ++turn.current;
    try {
      const { data } = await mfaRequest<unknown>("/mfa", auth, "GET");
      if (mine !== turn.current) return;
      const value = readMFAStatus(data);
      if (!value)
        throw new Error(
          "Account security status is unavailable or incompatible.",
        );
      setStatus(value);
    } catch (e) {
      if (mine === turn.current) setError(describeFailure(e, {}));
    }
  }
  useEffect(() => {
    setStatus(null);
    setFlow(null);
    void load();
    return () => {
      turn.current++;
    };
  }, [csrf, config.admin_user_id, config.admin_role]);
  useEffect(() => {
    if (flow) flowHeading.current?.focus();
  }, [flow?.step]);
  function close() {
    // One-time material (secrets, codes) lives only in the flow state.
    setFlow(null);
    setError("");
  }
  function start(next: Enroll) {
    setNotice("");
    setError("");
    setFlow({ step: next });
  }
  function ask(action: Sensitive) {
    setNotice("");
    setError("");
    setFlow({ step: "proof", then: action });
  }
  function enrolled(result: MFAResult, what: string) {
    void load();
    const codes = readRecoveryCodes(result.recovery_codes);
    if (codes) setFlow({ step: "codes", codes, title: `${what} added` });
    else {
      setFlow(null);
      setNotice(`${what} added.`);
    }
  }
  async function execute(action: Sensitive) {
    setBusy(true);
    setError("");
    try {
      if (action.kind === "regenerate") {
        const { data } = await mfaRequest<{ recovery_codes?: unknown }>(
          "/mfa/recovery-codes",
          auth,
          "POST",
          {},
        );
        const codes = readRecoveryCodes(data?.recovery_codes);
        void load();
        if (!codes)
          throw new Error(
            "The gateway did not return a usable set of recovery codes.",
          );
        setFlow({ step: "codes", codes, title: "New recovery codes" });
        return;
      }
      const path =
        action.kind === "remove_totp"
          ? "/mfa/totp"
          : `/mfa/passkeys/${encodeURIComponent(action.id)}`;
      const { data } = await mfaRequest<{
        removed?: boolean;
        signed_out?: boolean;
      }>(path, auth, "DELETE");
      if (data?.signed_out) {
        setFlow(null);
        onSignedOut();
        return;
      }
      setFlow(null);
      setNotice(
        action.kind === "remove_totp"
          ? "Authenticator app removed."
          : "Passkey removed.",
      );
      void load();
    } catch (e) {
      const cause = e as { code?: string };
      if (cause.code === "fresh_proof_required")
        setFlow({
          step: "proof",
          then: action,
          note: "Your verification expired or was already used. Verify again to continue.",
        });
      else setError(describeFailure(e, {}));
    } finally {
      setBusy(false);
    }
  }

  const s = status;
  const on = !!s?.enabled;
  const canAddApp = on && !!s?.methods.totp && !s.totp;
  const canAddPasskey =
    on && !!s?.methods.webauthn && s.passkeys.length < s.limits.max_passkeys;
  const proofHandlers = (then: Enroll) => ({
    onNeedProof: () => setFlow({ step: "proof", then }),
  });
  return (
    <div className="account-security">
      <div className="page-heading compact">
        <div>
          <PageTitle title="Account security">
            Second factors that protect your console sign-in. Changes apply to
            this identity only.
          </PageTitle>
        </div>
        {s && on && (
          <button
            type="button"
            className="identity-button primary"
            disabled={!!flow || (!canAddApp && !canAddPasskey)}
            onClick={() => {
              if (canAddApp && canAddPasskey) setChoosing((value) => !value);
              else start(canAddApp ? "enroll_totp" : "add_passkey");
            }}
          >
            {canAddApp && !canAddPasskey
              ? "Set up authenticator app"
              : canAddPasskey && !canAddApp
                ? "Add passkey"
                : "Add factor"}
          </button>
        )}
      </div>
      {!flow && <MFAError message={error} />}
      {notice && (
        <div className="success-banner" role="status">
          <ShieldCheck size={17} /> {notice}
        </div>
      )}
      {s && (
        <>
          <section
            className="panel mfa-panel"
            aria-label="Security factors"
            data-records
          >
            {s.totp && (
              <FactorRow
                factor={s.totp}
                detail={`${s.totp.algorithm ?? "SHA1"} · ${s.totp.digits ?? 6} digits · ${s.totp.period_seconds ?? 30} s`}
                removeLabel="Remove authenticator app"
                disabled={!on || !!flow}
                onRemove={() => ask({ kind: "remove_totp" })}
              />
            )}
            {s.passkeys.map((p) => (
              <FactorRow
                key={p.id}
                factor={p}
                removeLabel={`Remove passkey ${p.name || p.id}`}
                disabled={!on || !!flow}
                onRemove={() =>
                  ask({ kind: "remove_passkey", id: p.id, name: p.name })
                }
              />
            ))}
            {!s.enrolled && <p>No factor enrolled.</p>}
            <div className="mfa-summary">
              <span className="mfa-pill">
                {s.required ? "Required by policy" : "Optional for this role"}
              </span>
              <span className="mfa-pill">
                {s.methods.webauthn
                  ? `${s.passkeys.length} of ${s.limits.max_passkeys} passkeys`
                  : "Passkeys unavailable"}
              </span>
              {!s.methods.totp && (
                <span className="mfa-pill">Authenticator app unavailable</span>
              )}
              {s.session_method && (
                <span className="mfa-pill">
                  This session verified with{" "}
                  {sessionMethod[s.session_method] ?? s.session_method}
                </span>
              )}
              {s.principal_kind === "shared" && (
                <span className="mfa-pill">
                  Shared token{" "}
                  <Help>
                    These factors protect every holder of the shared token.
                  </Help>
                </span>
              )}
            </div>
            {!on && (
              <p className="mfa-warning" role="note">
                Ask your operator to enable native console MFA before changing
                factors.
              </p>
            )}
            {on && s.required && !s.enrolled && (
              <p className="mfa-warning" role="note">
                Add a second factor before your next sign-in.
              </p>
            )}
          </section>
          <details className="feature-group">
            <summary>Recovery codes</summary>
            <section className="panel mfa-panel" aria-label="Recovery codes">
              <div className="panel-head">
                <div className="heading-with-help">
                  <h3>
                    <LifeBuoy size={17} /> Recovery codes
                  </h3>
                  <Help>
                    One-time codes for when your other factors are unavailable.
                  </Help>
                </div>
                <span>
                  {s.recovery_remaining} of {s.limits.recovery_code_count} left
                </span>
              </div>
              {s.enrolled && s.recovery_remaining <= 2 && (
                <p>Few codes remain; generate a new set.</p>
              )}

              <button
                className="identity-button"
                disabled={!on || !s.methods.recovery || !s.enrolled || !!flow}
                onClick={() => ask({ kind: "regenerate" })}
              >
                Generate new recovery codes
              </button>
            </section>
          </details>
        </>
      )}
      {choosing && !flow && canAddApp && canAddPasskey && (
        <section className="panel mfa-panel" aria-label="Choose a factor">
          <div className="mfa-actions">
            <button
              type="button"
              className="identity-button"
              onClick={() => {
                setChoosing(false);
                start("enroll_totp");
              }}
            >
              Set up authenticator app
            </button>
            <button
              type="button"
              className="identity-button"
              onClick={() => {
                setChoosing(false);
                start("add_passkey");
              }}
            >
              Add passkey
            </button>
          </div>
        </section>
      )}
      {flow && (
        <section
          className="panel mfa-panel mfa-flow"
          aria-label="Security change in progress"
        >
          <div className="panel-head">
            <h3 ref={flowHeading} tabIndex={-1}>
              {flow.step === "enroll_totp"
                ? "Set up authenticator app"
                : flow.step === "add_passkey"
                  ? "Add a passkey"
                  : flow.step === "proof"
                    ? "Verify it’s you"
                    : flow.step === "confirm"
                      ? actionText(flow.action).title
                      : flow.step === "codes"
                        ? flow.title
                        : ""}
            </h3>
            {flow.step !== "codes" && (
              <button
                className="icon-button"
                aria-label="Cancel security change"
                onClick={close}
              >
                <X size={16} />
              </button>
            )}
          </div>
          {flow.step === "enroll_totp" && (
            <TOTPEnrollment
              auth={auth}
              handlers={proofHandlers("enroll_totp")}
              onDone={(r) => enrolled(r, "Authenticator app")}
            />
          )}
          {flow.step === "add_passkey" && (
            <PasskeyRegistration
              auth={auth}
              handlers={proofHandlers("add_passkey")}
              onDone={(r) => enrolled(r, "Passkey")}
            />
          )}
          {flow.step === "proof" && (
            <FreshProof
              key={JSON.stringify(flow.then) + (flow.note ?? "")}
              auth={auth}
              note={flow.note}
              purpose={
                typeof flow.then === "string"
                  ? flow.then === "enroll_totp"
                    ? "add an authenticator app"
                    : "add a passkey"
                  : actionText(flow.then).title.toLowerCase()
              }
              onVerified={(until) =>
                setFlow(
                  typeof flow.then === "string"
                    ? { step: flow.then }
                    : { step: "confirm", action: flow.then, until },
                )
              }
            />
          )}
          {flow.step === "confirm" && (
            <div className="mfa-step">
              <p className="mfa-ok" role="status">
                Identity verified. Confirm before {time(flow.until)}; the
                verification works for one change.
              </p>
              <p>{actionText(flow.action).body}</p>
              <MFAError message={error} />
              <div className="mfa-actions">
                <button
                  className="identity-button mfa-danger"
                  disabled={busy}
                  onClick={() => void execute(flow.action)}
                >
                  {busy ? "Working…" : actionText(flow.action).confirm}
                </button>
                <button
                  className="identity-button"
                  disabled={busy}
                  onClick={close}
                >
                  Keep current settings
                </button>
              </div>
            </div>
          )}
          {flow.step === "codes" && (
            <RecoveryCodesOnce
              codes={flow.codes}
              product={product}
              doneLabel="Done"
              onDone={() => {
                setFlow(null);
                setNotice(
                  "Recovery codes saved. They will not be shown again.",
                );
              }}
            />
          )}
          {flow.step !== "confirm" && <MFAError message={error} />}
        </section>
      )}
      {!s && !error && <p role="status">Loading account security…</p>}
    </div>
  );
}

function FactorRow({
  factor,
  detail,
  removeLabel,
  disabled,
  onRemove,
}: {
  factor: MFAFactor;
  detail?: string;
  removeLabel: string;
  disabled: boolean;
  onRemove: () => void;
}) {
  return (
    <div className="mfa-factor">
      <div>
        <strong>
          {factor.name ||
            (factor.kind === "totp" ? "Authenticator app" : "Passkey")}
        </strong>
        <small>
          Added {time(factor.created_at)} ·{" "}
          {factor.last_used_at
            ? `last used ${time(factor.last_used_at)}`
            : "not used yet"}
          {detail ? ` · ${detail}` : ""}
        </small>
      </div>
      <span className="status-on">Enrolled</span>
      <RowMenu
        label={`Manage ${factor.name || (factor.kind === "totp" ? "authenticator app" : "passkey")}`}
      >
        <button
          className="identity-link danger"
          disabled={disabled}
          aria-label={removeLabel}
          onClick={onRemove}
        >
          Remove
        </button>
      </RowMenu>
    </div>
  );
}

function FreshProof({
  auth,
  purpose,
  note,
  onVerified,
}: {
  auth: MFAAuth;
  purpose: string;
  note?: string;
  onVerified: (until: string) => void;
}) {
  const [methods, setMethods] = useState<MFAMethod[] | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    const controller = new AbortController();
    mfaRequest<{ methods?: unknown }>(
      "/mfa/challenge",
      auth,
      "POST",
      { purpose: "manage" },
      controller.signal,
    )
      .then(({ data }) => {
        const list = Array.isArray(data?.methods)
          ? (data.methods.filter((m) =>
              ["totp", "webauthn", "recovery"].includes(m as string),
            ) as MFAMethod[])
          : [];
        setMethods(list);
      })
      .catch((e) => {
        if (!controller.signal.aborted) setError(describeFailure(e, {}));
      });
    return () => controller.abort();
  }, []);
  return (
    <div className="mfa-step">
      {note && <p className="mfa-warning">{note}</p>}
      <p>
        To {purpose}, confirm with a current factor
        {methods && methods.length
          ? ` (${methods.map((m) => methodLabel[m].toLowerCase()).join(", ")})`
          : ""}
        . Verifying changes nothing by itself.
      </p>
      {methods && (
        <ProofForm
          methods={methods}
          auth={auth}
          submitLabel="Verify"
          onVerified={(r) => {
            if (r.verified && r.credit_expires_at)
              onVerified(r.credit_expires_at);
            else setError("The gateway did not confirm the verification.");
          }}
        />
      )}
      {!methods && !error && <p role="status">Preparing verification…</p>}
      <MFAError message={error} />
    </div>
  );
}
