import { Help } from "./Help";
import { useEffect, useState } from "react";
import { Mail, RotateCcw, Save, Send } from "lucide-react";
import { api, type Config } from "./api";

// SMTP delivery of console invitations. The password is write-only:
// the server reports only whether one is stored.
type Settings = {
  host: string;
  port: number;
  tls: "starttls" | "implicit" | "plaintext";
  username: string;
  from: string;
  console_url: string;
  default_expiry_hours: number;
  password_configured: boolean;
};
type Envelope = {
  version: number;
  source: "console" | "yaml" | "none";
  effective: Settings | null;
  base: Settings | null;
  trust: {
    allow_plaintext_loopback: boolean;
    allowed_private_cidrs: string[];
    require_verified_email?: boolean;
  };
  sso_only: boolean;
  error?: string;
  updated_by?: string;
};

const blank: Settings = {
  host: "",
  port: 587,
  tls: "starttls",
  username: "",
  from: "",
  console_url: "",
  default_expiry_hours: 72,
  password_configured: false,
};

export function InvitationEmailSettings({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const enabled =
    !!config.features.invitation_email &&
    !!config.features.user_invitations &&
    config.can_manage;
  const [envelope, setEnvelope] = useState<Envelope | null>(null);
  const [draft, setDraft] = useState<Settings>(blank);
  const [password, setPassword] = useState("");
  const [clearPassword, setClearPassword] = useState(false);
  const [testTo, setTestTo] = useState("");
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  function apply(next: Envelope) {
    setEnvelope(next);
    setDraft({ ...blank, ...(next.effective ?? {}) });
    setPassword("");
    setClearPassword(false);
  }
  useEffect(() => {
    if (!enabled) return;
    api<Envelope>("/invitation-email")
      .then(apply)
      .catch((e) => setMessage((e as Error).message));
  }, [enabled]);
  if (!enabled) return null;
  async function save() {
    if (!envelope) return;
    setBusy(true);
    setMessage("");
    try {
      apply(
        await api<Envelope>(
          "/invitation-email",
          {
            method: "PUT",
            body: JSON.stringify({
              version: envelope.version,
              host: draft.host,
              port: draft.port,
              tls: draft.tls,
              username: draft.username,
              from: draft.from,
              console_url: draft.console_url,
              default_expiry_hours: draft.default_expiry_hours,
              ...(password ? { password } : {}),
              ...(clearPassword ? { clear_password: true } : {}),
            }),
          },
          csrf,
        ),
      );
      setMessage("Saved. Every replica uses it for the next invitation.");
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function revert() {
    if (!envelope) return;
    setBusy(true);
    setMessage("");
    try {
      apply(
        await api<Envelope>(
          "/invitation-email",
          {
            method: "DELETE",
            body: JSON.stringify({ version: envelope.version }),
          },
          csrf,
        ),
      );
      setMessage("Reverted to the YAML settings.");
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function test() {
    setBusy(true);
    setMessage("");
    try {
      const result = await api<{ delivered: boolean; error_class?: string }>(
        "/invitation-email/test",
        { method: "POST", body: JSON.stringify({ to: testTo.trim() }) },
        csrf,
      );
      setMessage(
        result.delivered
          ? `Test message sent to ${testTo.trim()}.`
          : `The test message was not delivered (${result.error_class}).`,
      );
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const set = <K extends keyof Settings>(key: K, value: Settings[K]) =>
    setDraft((d) => ({ ...d, [key]: value }));
  return (
    <section
      className="panel identity-form"
      aria-label="Invitation e-mail settings"
    >
      <div className="panel-head">
        <div className="heading-with-help">
          <h3>
            <Mail size={16} /> Invitation e-mail
          </h3>
          <Help>
            Invitations with an e-mail address are sent over SMTP. The message
            carries only the single-use link, never a key or password; the mail
            system can read that link, so keep expiry short.
            {envelope?.sso_only &&
              " Single sign-on is configured: an invitation only pre-provisions the user, who signs in through SSO."}
            {envelope?.sso_only &&
              (envelope.trust.require_verified_email === false
                ? " The claim accepts a sign-in without a verified e-mail (require_verified_email: false in YAML)."
                : " The claim needs a verified e-mail from the identity provider (require_verified_email, set in YAML).")}
          </Help>
        </div>
        <span>
          {envelope
            ? envelope.source === "none"
              ? "Not configured"
              : `From ${envelope.source === "console" ? "the console" : "YAML"}`
            : "Loading"}
        </span>
      </div>

      {envelope?.error && (
        <div className="identity-message" role="alert">
          {envelope.error}
        </div>
      )}
      {message && (
        <div className="identity-message" role="status">
          {message}
        </div>
      )}
      <div className="identity-grid">
        <label>
          SMTP host
          <input
            value={draft.host}
            maxLength={253}
            onChange={(e) => set("host", e.target.value)}
            placeholder="smtp.example.com"
          />
        </label>
        <label>
          Port
          <input
            type="number"
            min={1}
            max={65535}
            value={draft.port}
            onChange={(e) => set("port", Number(e.target.value))}
          />
        </label>
        <label>
          TLS
          <select
            value={draft.tls}
            onChange={(e) => set("tls", e.target.value as Settings["tls"])}
          >
            <option value="starttls">STARTTLS (required)</option>
            <option value="implicit">Implicit TLS</option>
            {envelope?.trust.allow_plaintext_loopback && (
              <option value="plaintext">Plaintext (loopback only)</option>
            )}
          </select>
        </label>
        <label>
          Username
          <input
            value={draft.username}
            maxLength={256}
            autoComplete="off"
            onChange={(e) => set("username", e.target.value)}
          />
        </label>
        <label>
          Password
          <input
            type="password"
            value={password}
            maxLength={1024}
            autoComplete="new-password"
            disabled={clearPassword}
            onChange={(e) => setPassword(e.target.value)}
            placeholder={
              envelope?.source === "console" &&
              envelope.effective?.password_configured
                ? "Stored; type to replace"
                : ""
            }
          />
        </label>
        <label>
          From
          <input
            value={draft.from}
            maxLength={320}
            onChange={(e) => set("from", e.target.value)}
            placeholder="m7gtw <gateway@example.com>"
          />
        </label>
        <label>
          Console URL
          <input
            value={draft.console_url}
            maxLength={512}
            onChange={(e) => set("console_url", e.target.value)}
            placeholder="https://gateway.example.com"
          />
        </label>
        <label>
          Default expiry (hours)
          <input
            type="number"
            min={1}
            max={168}
            value={draft.default_expiry_hours}
            onChange={(e) =>
              set("default_expiry_hours", Number(e.target.value))
            }
          />
        </label>
        {envelope?.source === "console" &&
          envelope.effective?.password_configured && (
            <label className="identity-check-inline">
              <input
                type="checkbox"
                checked={clearPassword}
                onChange={(e) => {
                  setClearPassword(e.target.checked);
                  setPassword("");
                }}
              />
              Remove the stored password
            </label>
          )}
      </div>
      <div className="identity-form-foot">
        <span>The password is write-only and stored encrypted.</span>
        <div className="cache-backend-actions">
          {envelope?.source === "console" && (
            <button
              className="identity-button"
              disabled={busy}
              onClick={() => void revert()}
            >
              <RotateCcw size={14} /> Revert to YAML
            </button>
          )}
          <button
            className="identity-button primary"
            disabled={
              busy ||
              !envelope ||
              !draft.host.trim() ||
              !draft.from.trim() ||
              !draft.console_url.trim()
            }
            onClick={() => void save()}
          >
            <Save size={14} /> Save settings
          </button>
        </div>
      </div>
      <div className="identity-form-foot invitation-test">
        <label>
          Send a test message to
          <input
            type="email"
            value={testTo}
            maxLength={320}
            onChange={(e) => setTestTo(e.target.value)}
            placeholder="you@example.com"
          />
        </label>
        <button
          className="identity-button"
          disabled={busy || !testTo.trim() || envelope?.source === "none"}
          onClick={() => void test()}
        >
          <Send size={14} /> Send test
        </button>
      </div>
    </section>
  );
}
