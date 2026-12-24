import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import {
  cloneLocalMFAPolicy,
  countFields,
  durationFields,
  durationSeconds,
  durationText,
  fieldLabel,
  localMFAAuthority,
  localMFAPayload,
  localMFAPolicyError,
  localMFARoles,
  readLocalMFACatalog,
  roleLabels,
  sameLocalMFAPolicy,
  type LocalMFACatalog,
  type LocalMFAPolicy,
  type LocalMFARole,
} from "./localMFA.ts";
import { mfaProblemText } from "./nativeMFA.ts";
import "./nativeMFA.css";

// Settings → Security: the mutable native console MFA policy
// (admin.local_mfa). WebAuthn relying-party trust is boot-only and
// shown read only. Writes carry the reviewed version and YAML fingerprint.
const denied = new WeakSet<Config>();
const featureLabels: Record<keyof LocalMFACatalog["features"], string> = {
  local_mfa: "Native console MFA",
  local_totp: "Authenticator apps",
  local_webauthn: "Passkeys",
  local_mfa_recovery: "Recovery codes",
};

export function LocalMFASettings({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const allowed =
    config.admin_role === "admin" && can(config, "native_mfa:manage");
  const signature = localMFAAuthority(config, csrf),
    current = useRef(signature),
    loaded = useRef("");
  const generation = useRef(0),
    abort = useRef<AbortController | null>(null);
  const [catalog, setCatalog] = useState<LocalMFACatalog | null>(null),
    [draft, setDraft] = useState<LocalMFAPolicy | null>(null),
    [busy, setBusy] = useState(false),
    [error, setError] = useState(""),
    [notice, setNotice] = useState("");
  if (current.current !== signature) {
    current.current = signature;
    generation.current++;
    abort.current?.abort();
  }
  const writable =
    allowed && loaded.current === signature && !denied.has(config);
  function cancel() {
    generation.current++;
    abort.current?.abort();
    setDraft(null);
    setBusy(false);
  }
  function fail(e: unknown) {
    const cause = e as Error & {
      status?: number;
      body?: { error?: { code?: string; message?: string } };
    };
    if ([401, 403, 404].includes(cause.status ?? 0)) {
      denied.add(config);
      setCatalog(null);
      cancel();
    }
    const code = cause.body?.error?.code;
    setError(
      code === "invalid_local_mfa"
        ? cause.message
        : code
          ? mfaProblemText({ code, message: cause.message })
          : cause.message || "Console MFA policy unavailable.",
    );
  }
  async function load(keepDraft = false) {
    const turn = ++generation.current,
      controller = new AbortController();
    abort.current?.abort();
    abort.current = controller;
    if (!keepDraft) setDraft(null);
    setBusy(true);
    try {
      const raw = await api<unknown>("/security/local-mfa", {
        signal: controller.signal,
      });
      if (
        controller.signal.aborted ||
        turn !== generation.current ||
        current.current !== signature
      )
        return;
      const value = readLocalMFACatalog(raw);
      if (!value)
        throw Error("Console MFA policy is unavailable or incompatible.");
      loaded.current = signature;
      setCatalog(value);
    } catch (e) {
      if (!controller.signal.aborted && turn === generation.current) fail(e);
    } finally {
      if (turn === generation.current) setBusy(false);
    }
  }
  useEffect(() => {
    setCatalog(null);
    setDraft(null);
    setError("");
    if (allowed) void load();
    return () => {
      generation.current++;
      abort.current?.abort();
    };
  }, [signature, allowed]);
  async function mutate(method: "PUT" | "DELETE") {
    if (!catalog || !writable || busy) return;
    if (
      method === "PUT" &&
      (!draft || localMFAPolicyError(draft, catalog.limits))
    )
      return;
    const turn = ++generation.current,
      controller = new AbortController();
    abort.current?.abort();
    abort.current = controller;
    setBusy(true);
    setError("");
    setNotice("");
    try {
      await api<void>(
        "/security/local-mfa",
        {
          method,
          signal: controller.signal,
          body: JSON.stringify({
            version: catalog.version,
            expected_base_fingerprint: catalog.base_fingerprint,
            ...(method === "PUT" ? { local_mfa: localMFAPayload(draft!) } : {}),
          }),
        },
        csrf,
      );
      if (
        controller.signal.aborted ||
        turn !== generation.current ||
        current.current !== signature
      )
        return;
      setNotice(
        method === "PUT"
          ? "Console MFA policy saved. It applies to new sign-ins and fresh proofs."
          : "Console MFA policy reverted to YAML.",
      );
      await load();
    } catch (e) {
      // A conflict keeps the reviewed draft; the operator reloads to compare.
      if (!controller.signal.aborted && turn === generation.current) fail(e);
    } finally {
      if (turn === generation.current) setBusy(false);
    }
  }
  if (!allowed) return null;
  const invalid =
    draft && catalog ? localMFAPolicyError(draft, catalog.limits) : "";
  const set = (patch: Partial<LocalMFAPolicy>) =>
    setDraft((d) => (d ? { ...d, ...patch } : d));
  const setTOTP = (patch: Partial<LocalMFAPolicy["totp"]>) =>
    setDraft((d) => (d ? { ...d, totp: { ...d.totp, ...patch } } : d));
  const e = catalog?.effective;
  return (
    <section className="panel local-mfa-settings" aria-label="Console MFA">
      <header className="panel-head">
        <div>
          <h2 aria-label="Console MFA">
            Console MFA
            <Help>
              Authenticator apps, passkeys and recovery codes for console
              sign-in, verified by the gateway itself. Federated MFA proof is
              configured separately.
            </Help>
          </h2>
        </div>
        <button
          className="identity-button"
          disabled={busy}
          onClick={() => {
            setError("");
            setNotice("");
            void load();
          }}
        >
          Reload console MFA policy
        </button>
      </header>
      <div aria-live="assertive">{error && <p role="alert">{error}</p>}</div>
      {notice && <p role="status">{notice}</p>}
      {denied.has(config) && (
        <p role="alert">
          Access changed. Recheck permissions and reload the console to restore
          editing.
        </p>
      )}
      {catalog && e && (
        <>
          <p>
            Configuration v{catalog.version} · Source {catalog.source} · Changes
            apply without a restart to new sign-ins, challenges and tickets.
          </p>
          <div className="local-mfa-facts" aria-label="Console MFA switches">
            {(Object.keys(featureLabels) as (keyof typeof featureLabels)[]).map(
              (k) => (
                <article key={k}>
                  <strong>{featureLabels[k]}</strong>
                  <span>
                    {catalog.features[k] ? "On" : "Off"} · <code>{k}</code>
                  </span>
                </article>
              ),
            )}
          </div>
          {!catalog.features.local_mfa && (
            <p role="note">
              Native console MFA is off. The policy can be staged, but no factor
              is requested or managed until the local_mfa switch is on.
            </p>
          )}
          {!catalog.encryption_key_available && (
            <p role="alert">
              No provider encryption key is available. Authenticator-app secrets
              cannot be stored, so authenticator enrollment and verification
              fail until the operator configures the key.
            </p>
          )}
          <div className="local-mfa-facts" aria-label="WebAuthn trust">
            <article>
              <strong>Relying party ID</strong>
              <span>{catalog.webauthn.rp_id || "Not configured"}</span>
            </article>
            <article>
              <strong>Allowed origins</strong>
              <span>
                {catalog.webauthn.origins.length
                  ? catalog.webauthn.origins.join(", ")
                  : "None"}
              </span>
            </article>
            <article>
              <strong>Display name</strong>
              <span>{catalog.webauthn.display_name || "Default"}</span>
            </article>
            <article>
              <strong>Passkey trust</strong>
              <span>
                {catalog.webauthn.configured ? "Configured" : "Not configured"}{" "}
                · set in YAML, restart required
              </span>
            </article>
          </div>
          {!catalog.webauthn.configured && (
            <p>
              Passkeys stay unavailable until admin.local_mfa.webauthn sets a
              relying party ID and exact origins in YAML and the gateway
              restarts.
            </p>
          )}
          {catalog.base_mismatch && (
            <div role="alert">
              <p>
                The YAML base changed since the console override was saved.
                Review the declared policy; saving or reverting records the
                current YAML base.
              </p>
              <details>
                <summary>Review declared console MFA policy</summary>
                <pre>{JSON.stringify(catalog.declared, null, 2)}</pre>
              </details>
            </div>
          )}
          <div className="local-mfa-facts" aria-label="Effective console MFA">
            <article>
              <strong>Required for roles</strong>
              <span>
                {e.required_roles.length
                  ? e.required_roles.map((r) => roleLabels[r]).join(", ")
                  : "No role (optional for everyone)"}
              </span>
            </article>
            <article>
              <strong>Shared tokens</strong>
              <span>
                Bootstrap admin{" "}
                {e.protect_bootstrap ? "protected" : "not protected"} · shared
                viewer {e.protect_shared_viewer ? "protected" : "not protected"}
              </span>
            </article>
            <article>
              <strong>Attempts</strong>
              <span>
                {e.max_attempts} per{" "}
                {durationText(durationSeconds(e.attempt_window) ?? 0)} · lockout{" "}
                {durationText(durationSeconds(e.lockout_duration) ?? 0)}
              </span>
            </article>
            <article>
              <strong>Authenticator codes</strong>
              <span>
                {e.totp.algorithm} · {e.totp.digits} digits ·{" "}
                {e.totp.period_seconds} s · issuer {e.totp.issuer}
              </span>
            </article>
          </div>
          {!draft ? (
            <button
              className="identity-button"
              disabled={!writable || busy}
              onClick={() => {
                setDraft(cloneLocalMFAPolicy(e));
                setError("");
                setNotice("");
              }}
            >
              Review console MFA policy
            </button>
          ) : (
            <form
              aria-label="Console MFA policy editor"
              onSubmit={(ev) => {
                ev.preventDefault();
                void mutate("PUT");
              }}
            >
              <div className="panel-head">
                <h3>Console MFA policy</h3>
                <button
                  type="button"
                  className="identity-button"
                  onClick={cancel}
                >
                  Close console MFA review
                </button>
              </div>
              <fieldset disabled={!writable || busy}>
                <fieldset>
                  <legend>Require MFA for these roles</legend>
                  <div className="local-mfa-roles">
                    {localMFARoles
                      .filter((r) => catalog.limits.required_roles.includes(r))
                      .map((r) => (
                        <label className="local-mfa-toggle" key={r}>
                          <input
                            type="checkbox"
                            checked={draft.required_roles.includes(r)}
                            onChange={(ev) =>
                              set({
                                required_roles: ev.target.checked
                                  ? [...draft.required_roles, r]
                                  : draft.required_roles.filter(
                                      (x: LocalMFARole) => x !== r,
                                    ),
                              })
                            }
                          />
                          {roleLabels[r]}
                        </label>
                      ))}
                  </div>
                  <p>
                    Named users with a required role enroll at their next
                    sign-in. Enrolled identities are always asked for a factor.
                  </p>
                </fieldset>
                <fieldset>
                  <legend>Shared tokens</legend>
                  <label className="local-mfa-toggle">
                    <input
                      type="checkbox"
                      checked={draft.protect_bootstrap}
                      onChange={(ev) =>
                        set({ protect_bootstrap: ev.target.checked })
                      }
                    />
                    Protect the bootstrap admin token
                  </label>
                  {draft.protect_bootstrap && (
                    <p role="note">
                      This also blocks Bearer use of the shared admin token on
                      the administrative API: a Bearer call cannot present a
                      second factor. Use named users or scoped keys for
                      automation.
                    </p>
                  )}
                  <label className="local-mfa-toggle">
                    <input
                      type="checkbox"
                      checked={draft.protect_shared_viewer}
                      onChange={(ev) =>
                        set({ protect_shared_viewer: ev.target.checked })
                      }
                    />
                    Protect the shared viewer token
                  </label>
                </fieldset>
                <fieldset>
                  <legend>Lifetimes</legend>
                  <div className="local-mfa-grid">
                    {durationFields.map((f) => (
                      <label key={f}>
                        {fieldLabel(f)} ({catalog.limits[f][0]}–
                        {catalog.limits[f][1]})
                        <input
                          value={draft[f]}
                          spellCheck={false}
                          maxLength={32}
                          onChange={(ev) => set({ [f]: ev.target.value })}
                        />
                      </label>
                    ))}
                  </div>
                  <p>
                    Durations use whole seconds, minutes or hours, for example
                    90s, 5m or 1h30m.
                  </p>
                </fieldset>
                <fieldset>
                  <legend>Limits</legend>
                  <div className="local-mfa-grid">
                    {countFields.map((f) => (
                      <label key={f}>
                        {fieldLabel(f)} ({catalog.limits[f][0]}–
                        {catalog.limits[f][1]})
                        <input
                          type="number"
                          step={1}
                          min={catalog.limits[f][0]}
                          max={catalog.limits[f][1]}
                          value={Number.isFinite(draft[f]) ? draft[f] : ""}
                          onChange={(ev) =>
                            set({ [f]: ev.target.valueAsNumber })
                          }
                        />
                      </label>
                    ))}
                  </div>
                </fieldset>
                <fieldset>
                  <legend>Authenticator apps</legend>
                  <div className="local-mfa-grid">
                    <label>
                      Issuer shown in the app
                      <input
                        value={draft.totp.issuer}
                        maxLength={catalog.limits.totp_issuer_bytes}
                        onChange={(ev) => setTOTP({ issuer: ev.target.value })}
                      />
                    </label>
                    <label>
                      Algorithm
                      <select
                        value={draft.totp.algorithm}
                        onChange={(ev) =>
                          setTOTP({
                            algorithm: ev.target
                              .value as LocalMFAPolicy["totp"]["algorithm"],
                          })
                        }
                      >
                        {catalog.limits.totp_algorithm.map((a) => (
                          <option key={a} value={a}>
                            {a}
                            {a === "SHA1" ? " (widest app support)" : ""}
                          </option>
                        ))}
                      </select>
                    </label>
                    <label>
                      Digits
                      <select
                        value={draft.totp.digits}
                        onChange={(ev) =>
                          setTOTP({
                            digits: Number(ev.target.value) as 6 | 8,
                          })
                        }
                      >
                        {catalog.limits.totp_digits.map((d) => (
                          <option key={d} value={d}>
                            {d}
                          </option>
                        ))}
                      </select>
                    </label>
                    <label>
                      Period in seconds ({catalog.limits.totp_period_seconds[0]}
                      –{catalog.limits.totp_period_seconds[1]})
                      <input
                        type="number"
                        step={1}
                        min={catalog.limits.totp_period_seconds[0]}
                        max={catalog.limits.totp_period_seconds[1]}
                        value={
                          Number.isFinite(draft.totp.period_seconds)
                            ? draft.totp.period_seconds
                            : ""
                        }
                        onChange={(ev) =>
                          setTOTP({ period_seconds: ev.target.valueAsNumber })
                        }
                      />
                    </label>
                    <label>
                      Accepted clock skew in steps (
                      {catalog.limits.totp_skew_steps[0]}–
                      {catalog.limits.totp_skew_steps[1]})
                      <input
                        type="number"
                        step={1}
                        min={catalog.limits.totp_skew_steps[0]}
                        max={catalog.limits.totp_skew_steps[1]}
                        value={
                          Number.isFinite(draft.totp.skew_steps)
                            ? draft.totp.skew_steps
                            : ""
                        }
                        onChange={(ev) =>
                          setTOTP({ skew_steps: ev.target.valueAsNumber })
                        }
                      />
                    </label>
                  </div>
                  <p>
                    Algorithm, digits and period apply to new enrollments;
                    existing authenticator apps keep the settings they were
                    enrolled with.
                  </p>
                </fieldset>
                {invalid && <p role="alert">{invalid}</p>}
                {!invalid && sameLocalMFAPolicy(draft, e) && (
                  <p>No change from the effective policy.</p>
                )}
                <div className="mfa-actions">
                  <button
                    className="identity-button primary"
                    type="submit"
                    disabled={!!invalid || sameLocalMFAPolicy(draft, e)}
                  >
                    Save console MFA policy
                  </button>
                  <button
                    type="button"
                    className="identity-button"
                    disabled={catalog.override === null}
                    onClick={() => {
                      if (
                        window.confirm(
                          "Revert the console MFA policy to YAML? New sign-ins use the YAML policy immediately.",
                        )
                      )
                        void mutate("DELETE");
                    }}
                  >
                    Revert console MFA to YAML
                  </button>
                </div>
              </fieldset>
            </form>
          )}
        </>
      )}
    </section>
  );
}
