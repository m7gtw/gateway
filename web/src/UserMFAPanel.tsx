import { useEffect, useRef, useState } from "react";
import { Copy, ShieldCheck, X } from "lucide-react";
import { can, time, type Config, type ConsoleUser } from "./api";
import { readUserMFAStatus, type UserMFAStatus } from "./nativeMFA.ts";
import { mfaRequest } from "./mfaClient.ts";
import { MFAError, describeFailure } from "./NativeMFAParts";

// Presentation only: the server checks the global administrator role and
// native_mfa:manage on every call.
export const canManageUserMFA = (config: Config) =>
  config.admin_role === "admin" && can(config, "native_mfa:manage");

// A named user's MFA status and the administrator reset. The
// reset removes every factor, ends the user's sessions and returns a
// one-time enrollment ticket that is shown here once.
export function UserMFAPanel({
  csrf,
  user,
  onClose,
}: {
  csrf: string;
  user: ConsoleUser;
  onClose: () => void;
}) {
  const [status, setStatus] = useState<UserMFAStatus | null>(null);
  const [ticket, setTicket] = useState<{
    value: string;
    expires: string;
  } | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [copied, setCopied] = useState("");
  const turn = useRef(0);
  const path = `/users/${encodeURIComponent(user.id)}/mfa`;
  async function load() {
    const mine = ++turn.current;
    setBusy(true);
    try {
      const { data } = await mfaRequest<unknown>(path, { csrf }, "GET");
      if (mine !== turn.current) return;
      const value = readUserMFAStatus(data);
      if (!value || value.user_id !== user.id)
        throw new Error("MFA status is unavailable or incompatible.");
      setStatus(value);
    } catch (e) {
      if (mine === turn.current) setError(describeFailure(e, {}));
    } finally {
      if (mine === turn.current) setBusy(false);
    }
  }
  useEffect(() => {
    setStatus(null);
    setTicket(null);
    setError("");
    void load();
    return () => {
      turn.current++;
      // The ticket never outlives this panel.
      setTicket(null);
    };
  }, [user.id, csrf]);
  async function reset() {
    if (!status) return;
    if (
      !window.confirm(
        `Reset MFA for ${user.name}? Every factor and recovery code is removed and their console sessions end. They must enroll again with a one-time ticket.`,
      )
    )
      return;
    setBusy(true);
    setError("");
    try {
      const { data } = await mfaRequest<{
        enrollment_ticket?: unknown;
        ticket_expires_at?: unknown;
      }>(path + "/reset", { csrf }, "POST", { version: status.version });
      if (
        typeof data?.enrollment_ticket !== "string" ||
        !data.enrollment_ticket.startsWith("mfae_")
      )
        throw new Error("The gateway did not return an enrollment ticket.");
      setTicket({
        value: data.enrollment_ticket,
        expires:
          typeof data.ticket_expires_at === "string"
            ? data.ticket_expires_at
            : "",
      });
      void load();
    } catch (e) {
      setError(describeFailure(e, {}));
      if ((e as { code?: string }).code === "version_conflict") void load();
    } finally {
      setBusy(false);
    }
  }
  return (
    <section
      className="panel user-mfa-panel"
      aria-label={`MFA for ${user.name}`}
    >
      <div className="panel-head">
        <h3>MFA · {user.name}</h3>
        <button
          className="icon-button"
          aria-label="Close MFA details"
          onClick={() => {
            setTicket(null);
            onClose();
          }}
        >
          <X size={16} />
        </button>
      </div>
      {status && (
        <dl>
          <div>
            <dt>Policy</dt>
            <dd>{status.required ? "Required" : "Optional"}</dd>
          </div>
          <div>
            <dt>Enrolled</dt>
            <dd>{status.enrolled ? "Yes" : "No"}</dd>
          </div>
          <div>
            <dt>Authenticator app</dt>
            <dd>{status.totp ? "Registered" : "None"}</dd>
          </div>
          <div>
            <dt>Passkeys</dt>
            <dd>{status.passkeys}</dd>
          </div>
          <div>
            <dt>Recovery codes left</dt>
            <dd>{status.recovery_remaining}</dd>
          </div>
          <div>
            <dt>Reset</dt>
            <dd>
              {status.reset_pending
                ? `Pending enrollment${status.ticket_expires_at ? ` · ticket expires ${time(status.ticket_expires_at)}` : ""}`
                : "None"}
            </dd>
          </div>
        </dl>
      )}
      {!status && busy && <p role="status">Loading MFA status…</p>}
      <p>
        Reset only after confirming the person’s identity through another
        channel. A reset never turns MFA off for this account: the next sign-in
        requires the enrollment ticket.
      </p>
      <button
        className="identity-button mfa-danger"
        disabled={busy || !status}
        onClick={() => void reset()}
      >
        Reset MFA
      </button>
      <MFAError message={error} />
      {ticket && (
        <div className="panel secret-once" role="alert">
          <div>
            <ShieldCheck size={20} />
            <strong>Copy the enrollment ticket now</strong>
            <button
              className="icon-button"
              aria-label="Dismiss enrollment ticket"
              onClick={() => setTicket(null)}
            >
              <X size={16} />
            </button>
          </div>
          <p>
            This ticket is shown once
            {ticket.expires ? ` and expires ${time(ticket.expires)}` : ""}. Hand
            it to {user.name} privately (in person or through a trusted
            channel); anyone holding it and the user’s token can enroll a
            factor.
          </p>
          <code>{ticket.value}</code>
          <button
            className="identity-button"
            onClick={() =>
              void navigator.clipboard.writeText(ticket.value).then(
                () => setCopied("Ticket copied to the clipboard."),
                () => setCopied("Copy failed; select the ticket instead."),
              )
            }
          >
            <Copy size={15} /> Copy ticket
          </button>
          <p role="status">{copied}</p>
        </div>
      )}
    </section>
  );
}
