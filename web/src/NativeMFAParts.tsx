import { useEffect, useId, useRef, useState } from "react";
import { Copy, Download, Fingerprint, KeyRound, LifeBuoy } from "lucide-react";
import {
  groupSecret,
  methodLabel,
  mfaProblemText,
  normalizeRecoveryCode,
  normalizeTOTPCode,
  readRecoveryCodes,
  readTOTPBegin,
  recoveryCodeValid,
  recoveryCodesFile,
  totpCodeValid,
  type MFAMethod,
  type MFAResult,
  type TOTPBegin,
} from "./nativeMFA.ts";
import {
  authenticatePasskey,
  mfaRequest,
  passkeysSupported,
  registerPasskey,
  type MFAAuth,
  type MFAError as MFAErrorShape,
} from "./mfaClient.ts";
import { webauthnErrorMessage } from "./webauthnCodec.ts";
import "./nativeMFA.css";

// Shared steps of native console MFA, used by the pending
// sign-in screen and by Account security. Secrets, codes and tickets live
// only in component state: they disappear when the step unmounts and are
// never written to storage or to the address bar.

export type ProblemHandlers = {
  // The pending sign-in expired or was replaced (401 mfa_flow_invalid).
  onFlowInvalid?: () => void;
  // A session action needs a fresh proof first (403 fresh_proof_required).
  onNeedProof?: () => void;
};

const at = (value: string) =>
  new Date(value).toLocaleTimeString(undefined, {
    hour: "2-digit",
    minute: "2-digit",
  });

// Counts down a lockout announced by Retry-After.
export function useLockout() {
  const [until, setUntil] = useState(0);
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (until <= now) return;
    const t = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(t);
  }, [until, now]);
  const remaining = Math.max(0, Math.ceil((until - now) / 1000));
  return {
    remaining,
    lock(seconds: number) {
      const t = Date.now();
      setNow(t);
      setUntil(t + seconds * 1000);
    },
  };
}

// Turns a failure into visible text and the side effects it implies.
export function describeFailure(
  error: unknown,
  handlers: ProblemHandlers,
  lock?: (seconds: number) => void,
): string {
  const e = error as Partial<MFAErrorShape> & { name?: string };
  if (e?.name === "AbortError" && e.status === undefined) return "";
  const browser = e?.status === undefined ? webauthnErrorMessage(e) : "";
  if (browser) return browser;
  if (e?.code === "mfa_flow_invalid") handlers.onFlowInvalid?.();
  if (e?.code === "fresh_proof_required" && handlers.onNeedProof) {
    handlers.onNeedProof();
    return "";
  }
  if (e?.status === 429 && lock) lock(e.retryAfter ?? 60);
  return mfaProblemText({
    status: e?.status,
    code: e?.code,
    message: e?.message,
    retryAfter: e?.retryAfter,
  });
}

export function MFAError({ message }: { message: string }) {
  return (
    <div className="mfa-live" aria-live="assertive">
      {message && (
        <p className="mfa-error" role="alert">
          {message}
        </p>
      )}
    </div>
  );
}

function MethodIcon({ method }: { method: MFAMethod }) {
  if (method === "webauthn") return <Fingerprint size={16} />;
  if (method === "recovery") return <LifeBuoy size={16} />;
  return <KeyRound size={16} />;
}

// Verifies one current factor: a pending sign-in (challenge header) or a
// fresh proof of an authenticated session (CSRF header).
export function ProofForm({
  methods,
  auth,
  onVerified,
  handlers = {},
  submitLabel = "Verify",
}: {
  methods: MFAMethod[];
  auth: MFAAuth;
  onVerified: (result: MFAResult) => void;
  handlers?: ProblemHandlers;
  submitLabel?: string;
}) {
  const usable = methods.filter((m) => m !== "webauthn" || passkeysSupported());
  const [method, setMethod] = useState<MFAMethod>(
    // The server lists methods in its preferred order; recovery codes are
    // a fallback, never the first choice.
    usable.find((m) => m !== "recovery") ?? usable[0] ?? "totp",
  );
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const lockout = useLockout();
  const inputID = useId();
  const mounted = useRef(true);
  useEffect(
    () => () => {
      mounted.current = false;
    },
    [],
  );
  const normalized =
    method === "totp" ? normalizeTOTPCode(code) : normalizeRecoveryCode(code);
  const valid =
    method === "totp"
      ? totpCodeValid(normalized)
      : method === "recovery"
        ? recoveryCodeValid(normalized)
        : true;
  async function run(task: () => Promise<MFAResult>) {
    setBusy(true);
    setError("");
    try {
      const result = await task();
      if (!mounted.current) return;
      setCode("");
      onVerified(result);
    } catch (e) {
      if (!mounted.current) return;
      setCode("");
      setError(describeFailure(e, handlers, lockout.lock));
    } finally {
      if (mounted.current) setBusy(false);
    }
  }
  if (usable.length === 0)
    return (
      <MFAError message="No verification method is available in this browser. Ask an administrator." />
    );
  const locked = lockout.remaining > 0;
  return (
    <div className="mfa-proof">
      {usable.length > 1 && (
        <div
          className="mfa-methods"
          role="group"
          aria-label="Verification method"
        >
          {usable.map((m) => (
            <button
              type="button"
              key={m}
              className="mfa-method"
              aria-pressed={method === m}
              onClick={() => {
                setMethod(m);
                setCode("");
                setError("");
              }}
            >
              <MethodIcon method={m} /> {methodLabel[m]}
            </button>
          ))}
        </div>
      )}
      {method === "webauthn" ? (
        <div className="mfa-step">
          <p>
            Use a passkey saved on this device, a phone nearby or a security
            key.
          </p>
          <button
            type="button"
            className="primary full"
            disabled={busy || locked}
            onClick={() => void run(() => authenticatePasskey(auth))}
          >
            <Fingerprint size={17} />{" "}
            {busy ? "Waiting for passkey…" : "Use passkey"}
          </button>
        </div>
      ) : (
        <form
          className="mfa-step"
          onSubmit={(e) => {
            e.preventDefault();
            if (!valid || busy || locked) return;
            const body = { method, code: normalized };
            void run(
              async () =>
                (await mfaRequest<MFAResult>("/mfa/verify", auth, "POST", body))
                  .data ?? {},
            );
          }}
        >
          <label htmlFor={inputID}>
            {method === "totp" ? "Authentication code" : "Recovery code"}
          </label>
          <div className="input-wrap">
            <MethodIcon method={method} />
            <input
              id={inputID}
              value={code}
              onChange={(e) => setCode(e.target.value)}
              autoComplete={method === "totp" ? "one-time-code" : "off"}
              inputMode={method === "totp" ? "numeric" : "text"}
              spellCheck={false}
              autoCapitalize="off"
              maxLength={method === "totp" ? 11 : 160}
              placeholder={method === "totp" ? "6-digit code" : "mfar_…"}
              aria-describedby={inputID + "-hint"}
              required
            />
          </div>
          <p className="login-hint mfa-hint" id={inputID + "-hint"}>
            {method === "totp"
              ? "Enter the current code from your authenticator app."
              : "Each recovery code works once. Using one does not remove your other factors."}
          </p>
          <button className="primary full" disabled={busy || locked || !valid}>
            {busy ? "Verifying…" : submitLabel}
          </button>
        </form>
      )}
      {locked && (
        <p className="mfa-lockout" role="status">
          Verification is locked. You can try again in {lockout.remaining}{" "}
          {lockout.remaining === 1 ? "second" : "seconds"}.
        </p>
      )}
      <MFAError message={error} />
    </div>
  );
}

// Authenticator-app enrollment: begin, scan or type the secret, confirm.
export function TOTPEnrollment({
  auth,
  onDone,
  onCancel,
  handlers = {},
}: {
  auth: MFAAuth;
  onDone: (result: MFAResult) => void;
  onCancel?: () => void;
  handlers?: ProblemHandlers;
}) {
  const [begin, setBegin] = useState<TOTPBegin | null>(null);
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(true);
  const [error, setError] = useState("");
  const [attempt, setAttempt] = useState(0);
  const lockout = useLockout();
  const inputID = useId();
  const handlersRef = useRef(handlers);
  handlersRef.current = handlers;
  useEffect(() => {
    const controller = new AbortController();
    setBusy(true);
    setError("");
    mfaRequest<unknown>("/mfa/totp/begin", auth, "POST", {}, controller.signal)
      .then(({ data }) => {
        if (controller.signal.aborted) return;
        const value = readTOTPBegin(data);
        if (!value)
          throw new Error(
            "The gateway sent an unusable authenticator setup. Try again.",
          );
        setBegin(value);
      })
      .catch((e) => {
        if (!controller.signal.aborted)
          setError(describeFailure(e, handlersRef.current));
      })
      .finally(() => {
        if (!controller.signal.aborted) setBusy(false);
      });
    return () => {
      controller.abort();
      // The secret and QR never outlive this step.
      setBegin(null);
      setCode("");
    };
  }, [attempt]);
  const normalized = normalizeTOTPCode(code);
  const valid = !!begin && totpCodeValid(normalized, begin.digits);
  async function confirm() {
    if (!begin || !valid || busy) return;
    setBusy(true);
    setError("");
    try {
      const { data } = await mfaRequest<MFAResult>(
        "/mfa/totp/confirm",
        auth,
        "POST",
        { factor_id: begin.factor_id, code: normalized },
      );
      setBegin(null);
      setCode("");
      onDone(data ?? {});
    } catch (e) {
      setCode("");
      setError(describeFailure(e, handlers, lockout.lock));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div
      className="mfa-enroll"
      role="group"
      aria-label="Authenticator app setup"
    >
      {!begin && busy && <p role="status">Preparing authenticator setup…</p>}
      {!begin && !busy && (
        <button
          type="button"
          className="identity-button"
          onClick={() => setAttempt((n) => n + 1)}
        >
          Try authenticator setup again
        </button>
      )}
      {begin && (
        <>
          <p>
            Scan this code with an authenticator app, or enter the setup key
            manually. Then type the code the app shows.
          </p>
          <div className="mfa-qr">
            <img
              src={begin.qr_data_uri}
              alt={`QR code to add ${begin.issuer} (${begin.account}) to an authenticator app`}
              width={200}
              height={200}
            />
          </div>
          <dl className="mfa-facts">
            <dt>Setup key</dt>
            <dd>
              <code className="mfa-secret" aria-label="Setup key">
                {groupSecret(begin.secret)}
              </code>
            </dd>
            <dt>Account</dt>
            <dd>
              {begin.issuer} · {begin.account}
            </dd>
            <dt>Settings</dt>
            <dd>
              {begin.algorithm} · {begin.digits} digits · {begin.period_seconds}{" "}
              seconds · time based
            </dd>
          </dl>
          <form
            className="mfa-step"
            onSubmit={(e) => {
              e.preventDefault();
              void confirm();
            }}
          >
            <label htmlFor={inputID}>Code from the app</label>
            <div className="input-wrap">
              <KeyRound size={16} />
              <input
                id={inputID}
                value={code}
                onChange={(e) => setCode(e.target.value)}
                autoComplete="one-time-code"
                inputMode="numeric"
                spellCheck={false}
                maxLength={begin.digits + 3}
                placeholder={`${begin.digits}-digit code`}
                required
              />
            </div>
            <p className="login-hint mfa-hint">
              Finish before {at(begin.expires_at)}.
            </p>
            <button
              className="primary full"
              disabled={busy || !valid || lockout.remaining > 0}
            >
              {busy ? "Confirming…" : "Confirm authenticator app"}
            </button>
          </form>
        </>
      )}
      {lockout.remaining > 0 && (
        <p className="mfa-lockout" role="status">
          Verification is locked. You can try again in {lockout.remaining}{" "}
          seconds.
        </p>
      )}
      <MFAError message={error} />
      {onCancel && (
        <button
          type="button"
          className="identity-button"
          onClick={() => {
            setBegin(null);
            setCode("");
            onCancel();
          }}
        >
          Choose another method
        </button>
      )}
    </div>
  );
}

export function PasskeyRegistration({
  auth,
  onDone,
  onCancel,
  handlers = {},
}: {
  auth: MFAAuth;
  onDone: (result: MFAResult) => void;
  onCancel?: () => void;
  handlers?: ProblemHandlers;
}) {
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const inputID = useId();
  const supported = passkeysSupported();
  async function create() {
    setBusy(true);
    setError("");
    try {
      const result = await registerPasskey(auth, name);
      onDone(result);
    } catch (e) {
      setError(describeFailure(e, handlers));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="mfa-enroll" role="group" aria-label="Passkey setup">
      {!supported ? (
        <MFAError message="This browser does not support passkeys. Use an authenticator app instead." />
      ) : (
        <form
          className="mfa-step"
          onSubmit={(e) => {
            e.preventDefault();
            if (!busy) void create();
          }}
        >
          <p>
            Your browser asks you to create a passkey with this device, a phone
            or a security key. Nothing is shared with the gateway except a
            public key.
          </p>
          <label htmlFor={inputID}>Passkey name (optional)</label>
          <div className="input-wrap">
            <Fingerprint size={16} />
            <input
              id={inputID}
              value={name}
              maxLength={64}
              onChange={(e) => setName(e.target.value)}
              placeholder="For example: Work laptop"
              autoComplete="off"
            />
          </div>
          <button className="primary full" disabled={busy}>
            <Fingerprint size={17} />{" "}
            {busy ? "Waiting for passkey…" : "Create passkey"}
          </button>
        </form>
      )}
      <MFAError message={error} />
      {onCancel && (
        <button type="button" className="identity-button" onClick={onCancel}>
          Choose another method
        </button>
      )}
    </div>
  );
}

// Shows one-time recovery codes until the person confirms they kept them.
export function RecoveryCodesOnce({
  codes,
  product,
  doneLabel,
  onDone,
}: {
  codes: string[];
  product: string;
  doneLabel: string;
  onDone: () => void;
}) {
  const [saved, setSaved] = useState(false);
  const [status, setStatus] = useState("");
  const checkID = useId();
  const valid = readRecoveryCodes(codes);
  if (!valid)
    return (
      <MFAError message="The gateway sent unusable recovery codes. Generate a new set from Account security." />
    );
  function download() {
    const blob = new Blob([recoveryCodesFile(valid!, product, new Date())], {
      type: "text/plain;charset=utf-8",
    });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = "console-recovery-codes.txt";
    a.rel = "noopener";
    document.body.appendChild(a);
    a.click();
    a.remove();
    // The object URL is released right away; the file is the only copy.
    window.setTimeout(() => URL.revokeObjectURL(url), 0);
    setStatus("Downloaded console-recovery-codes.txt.");
  }
  return (
    <section className="mfa-recovery" aria-label="Recovery codes">
      <p className="mfa-warning">
        These {valid.length} recovery codes are shown only now. Each one signs
        you in once if you lose your other factors. Store them somewhere
        private, such as a password manager.
      </p>
      <ol className="mfa-codes">
        {valid.map((c) => (
          <li key={c}>
            <code>{c}</code>
          </li>
        ))}
      </ol>
      <div className="mfa-actions">
        <button
          type="button"
          className="identity-button"
          onClick={() =>
            void navigator.clipboard.writeText(valid.join("\n")).then(
              () => setStatus("Recovery codes copied to the clipboard."),
              () => setStatus("Copy failed; download the file instead."),
            )
          }
        >
          <Copy size={15} /> Copy codes
        </button>
        <button type="button" className="identity-button" onClick={download}>
          <Download size={15} /> Download .txt
        </button>
      </div>
      <p className="mfa-status" role="status" aria-live="polite">
        {status}
      </p>
      <label className="mfa-check" htmlFor={checkID}>
        <input
          id={checkID}
          type="checkbox"
          checked={saved}
          onChange={(e) => setSaved(e.target.checked)}
        />
        I saved these recovery codes
      </label>
      <button
        type="button"
        className="primary full"
        disabled={!saved}
        onClick={onDone}
      >
        {doneLabel}
      </button>
    </section>
  );
}
