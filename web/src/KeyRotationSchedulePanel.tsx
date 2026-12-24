import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { keyPolicyViewAvailable } from "./keyPolicyState";
import { api, type Config, type ManagedKey } from "./api";
import { KeyExpiryFields } from "./KeyExpiryFields";
import { absoluteKeyDate, keyExpiryInput, neverKeyExpiry } from "./keyExpiry";
import { keyManagementAuthority } from "./keyMetadata";
import {
  readKeySchedule,
  readKeyScheduleState,
  type KeyScheduleState,
} from "./keySchedule";
const denied = new WeakSet<Config>();
export function KeyRotationSchedulePanel({
  identity,
  config,
  csrf,
  onChanged,
}: {
  identity: ManagedKey;
  config: Config;
  csrf: string;
  onChanged: () => Promise<void>;
}) {
  const [state, setState] = useState<KeyScheduleState | null>(null),
    [at, setAt] = useState(""),
    [overlap, setOverlap] = useState(900),
    [expiry, setExpiry] = useState(neverKeyExpiry),
    [secret, setSecret] = useState(""),
    [nonce, setNonce] = useState(""),
    [ack, setAck] = useState(false),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  const loadedScope = useRef("");
  const scope = keyManagementAuthority(config, csrf) + identity.id,
    scopeRef = useRef(scope),
    turn = useRef(0),
    abort = useRef<AbortController | null>(null);
  scopeRef.current = scope;
  const path = `/keys/${encodeURIComponent(identity.id)}/rotation-schedule`;
  const canWrite =
    keyPolicyViewAvailable(config.key_policy_view) &&
    loadedScope.current === scope &&
    config.features.scheduled_key_rotation &&
    config.features.key_rotation &&
    !denied.has(config);
  const pending =
    !!state?.schedule &&
    ["prepared", "armed", "blocked"].includes(state.schedule.status);
  async function load(n: number, c: AbortController) {
    const raw = await api<unknown>(path, { signal: c.signal });
    if (n !== turn.current) return;
    const parsed = readKeyScheduleState(raw, identity.id);
    if (!parsed)
      throw new Error(
        "Rotation schedule response is unavailable or inconsistent",
      );
    loadedScope.current = scope;
    setState(parsed);
  }
  useEffect(() => {
    const n = ++turn.current,
      c = new AbortController();
    abort.current?.abort();
    abort.current = c;
    setState(null);
    setSecret("");
    setNonce("");
    setAck(false);
    setAt("");
    setExpiry(neverKeyExpiry());
    setError("");
    setBusy(true);
    void load(n, c)
      .catch((e) => {
        if (n !== turn.current || c.signal.aborted) return;
        if ([401, 403, 404].includes(e.status)) denied.add(config);
        setError(e.message);
      })
      .finally(() => {
        if (n === turn.current) setBusy(false);
      });
    return () => {
      turn.current++;
      c.abort();
    };
  }, [scope]);
  async function act(action: "prepare" | "confirm" | "cancel") {
    if (
      !state ||
      loadedScope.current !== scope ||
      denied.has(config) ||
      (action !== "cancel" && !canWrite)
    )
      return;
    if (
      action === "prepare" &&
      (!state.access.prepare ||
        pending ||
        !absoluteKeyDate(at) ||
        keyExpiryInput(expiry) === null)
    )
      return;
    if (action === "confirm" && (!state.access.confirm || !ack || !nonce))
      return;
    if (action === "cancel" && (!state.access.cancel || !pending)) return;
    const n = ++turn.current,
      s = scope,
      c = new AbortController();
    abort.current?.abort();
    abort.current = c;
    setBusy(true);
    setError("");
    try {
      const raw = await api<unknown>(
        path + (action === "confirm" ? "/confirm" : ""),
        {
          method: action === "cancel" ? "DELETE" : "POST",
          body: JSON.stringify(
            action === "prepare"
              ? {
                  version: state.version,
                  credential_version: state.credential_version,
                  activate_at: at,
                  overlap_seconds: overlap,
                  ...keyExpiryInput(expiry),
                }
              : action === "confirm"
                ? { version: state.version, confirmation_nonce: nonce }
                : { version: state.version },
          ),
          signal: c.signal,
        },
        csrf,
      );
      if (n !== turn.current || scopeRef.current !== s) return;
      if (action === "prepare") {
        if (!raw || typeof raw !== "object" || Array.isArray(raw))
          throw new Error(
            "Prepared response could not be verified; reload and cancel before restaging",
          );
        const v = raw as Record<string, unknown>,
          schedule = readKeySchedule(v.schedule, identity.id);
        if (
          Object.keys(v).length !== 3 ||
          !schedule ||
          schedule.status !== "prepared" ||
          typeof v.secret !== "string" ||
          !/^gw_[a-f0-9]{64}$/.test(v.secret) ||
          typeof v.confirmation_nonce !== "string" ||
          !/^[a-f0-9]{64}$/.test(v.confirmation_nonce)
        )
          throw new Error(
            "Prepared response could not be verified; reload and cancel before restaging",
          );
        setSecret(v.secret);
        setNonce(v.confirmation_nonce);
        setAck(false);
      } else {
        if (!readKeySchedule(raw, identity.id))
          throw new Error(
            "Schedule update could not be verified; reload before retrying",
          );
        setSecret("");
        setNonce("");
        setAck(false);
      }
      await load(n, c);
      await onChanged();
    } catch (e) {
      if (n !== turn.current || c.signal.aborted) return;
      const x = e as Error & { status?: number };
      if ([401, 403, 404].includes(x.status || 0)) {
        denied.add(config);
        setState(null);
        setSecret("");
        setNonce("");
        setAck(false);
        setAt("");
      }
      setError(x.message);
    } finally {
      if (n === turn.current) setBusy(false);
    }
  }
  return (
    <section aria-label="Scheduled credential rotation">
      <h3 aria-label="Schedule one rotation">
        Schedule one rotation
        <Help>
          The secret is prepared once now and remains inactive until you confirm
          saving it and the worker activates it. No recurring secret generation
          or secret delivery is configured.
        </Help>
      </h3>

      {config.admin_role === "admin" && !config.admin_user_id && (
        <p>
          Shared administrator schedules are durable operator intent. Changing
          the login token or disabling shared login does not cancel an armed
          rotation. Cancel it explicitly.
        </p>
      )}
      {error && <p role="alert">{error}</p>}
      {denied.has(config) && (
        <p>
          Access changed. Recheck permissions and reload the console to restore
          editing.
        </p>
      )}
      {state?.schedule && (
        <div className="key-policy-fields">
          <strong>Schedule: {state.schedule.status}</strong>
          <span>Requested activation: {state.schedule.activate_at}</span>
          <span>
            Expiration:{" "}
            {state.schedule.expires_in
              ? `${state.schedule.expires_in} after actual activation${state.schedule.expires_at ? ` · resolved ${state.schedule.expires_at}` : ""}`
              : state.schedule.expires_at || "Never"}
          </span>
          {state.schedule.activated_at && (
            <span>Actual activation: {state.schedule.activated_at}</span>
          )}
          {state.schedule.last_error && (
            <p>
              Blocked reason: {state.schedule.last_error}. The current
              credential is not retired by a blocked activation.
            </p>
          )}
          <small>
            Schedule version {state.version}; current credential generation{" "}
            {state.credential_version}
          </small>
        </div>
      )}
      {secret && (
        <div className="panel secret-once key-schedule-handoff" role="alert">
          <strong>Copy the scheduled secret now</strong>
          <p>
            This credential is not active. Store it safely before confirming.
            The gateway stores only its hash; a reload discards this one-time
            handoff.
          </p>
          <code>{secret}</code>
          <button
            className="identity-button"
            onClick={() => void navigator.clipboard.writeText(secret)}
          >
            Copy scheduled key
          </button>
          <label className="checkbox-label">
            <input
              type="checkbox"
              checked={ack}
              onChange={(e) => setAck(e.target.checked)}
            />
            I saved the new secret securely
          </label>
          <button
            className="identity-button primary"
            disabled={
              busy || !ack || !nonce || !canWrite || !state?.access.confirm
            }
            onClick={() => void act("confirm")}
          >
            Confirm saved and arm rotation
          </button>
        </div>
      )}
      {state && !pending && (
        <>
          <div className="key-policy-grid">
            <fieldset
              className="key-policy-fields"
              disabled={busy || !canWrite || !state.access.prepare}
            >
              <label>
                Activation date (UTC or explicit offset)
                <input
                  aria-label="Rotation activation date"
                  value={at}
                  onChange={(e) => setAt(e.target.value)}
                  placeholder="2030-01-01T00:00:00Z"
                />
              </label>
              <label>
                Scheduled overlap (seconds)
                <input
                  type="number"
                  min={0}
                  max={86400}
                  step={1}
                  value={overlap}
                  onChange={(e) => setOverlap(Number(e.target.value))}
                />
                <small>
                  Measured from actual activation, capped by the previous
                  credential's existing expiry.
                </small>
              </label>
            </fieldset>
            <KeyExpiryFields
              anchor="activation"
              prefix="Scheduled credential"
              value={expiry}
              onChange={setExpiry}
              disabled={busy || !canWrite || !state.access.prepare}
            />
          </div>
          <p>
            A duration begins at actual activation. A fixed expiration stays
            fixed if activation is delayed.
          </p>
          <button
            className="identity-button primary"
            disabled={
              busy ||
              !canWrite ||
              !state.access.prepare ||
              !absoluteKeyDate(at) ||
              keyExpiryInput(expiry) === null ||
              !Number.isSafeInteger(overlap) ||
              overlap < 0 ||
              overlap > 86400
            }
            onClick={() => void act("prepare")}
          >
            Prepare scheduled credential
          </button>
        </>
      )}
      {pending && loadedScope.current === scope && state?.access.cancel && (
        <div className="key-policy-actions">
          <button
            className="identity-button"
            disabled={busy}
            onClick={() => void act("cancel")}
          >
            Cancel pending rotation
          </button>
          {state.schedule?.status === "prepared" && !nonce && (
            <p>
              This unarmed schedule cannot activate. Its one-time handoff is
              unavailable; cancel and prepare again.
            </p>
          )}
        </div>
      )}
      {!state && !error && <p role="status">Loading schedule…</p>}
    </section>
  );
}
