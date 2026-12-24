import { Modal } from "./Modal";
import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { Copy, MailPlus, Upload, X } from "lucide-react";
import { api, type Config, type Team } from "./api";
import { newIdempotencyKey, parseBulkCSV, type BulkRow } from "./bulkImport.ts";

type Invitation = {
  id: string;
  name: string;
  role: string;
  team_ids: string[];
  status: string;
  expires_at: string;
  email?: string;
  sso_only?: boolean;
  emailed_at?: string;
};
type BulkResult = {
  row: number;
  name: string;
  status: string;
  error?: string;
  accept_path?: string;
};

function link(path: string) {
  return window.location.origin + path;
}

export function InvitationsPanel({
  config,
  csrf,
  teams,
}: {
  config: Config;
  csrf: string;
  teams: Team[];
}) {
  const enabled = !!config.features.user_invitations && config.can_manage;
  const bulkEnabled = enabled && !!config.features.user_bulk_management;
  // The link can go straight to the invitee over SMTP.
  const emailEnabled = enabled && !!config.features.invitation_email;
  const [email, setEmail] = useState("");
  const [creating, setCreating] = useState(false);
  const [sent, setSent] = useState("");
  const [items, setItems] = useState<Invitation[]>([]);
  const [name, setName] = useState("");
  const [role, setRole] = useState("team_viewer");
  const [team, setTeam] = useState("");
  const [hours, setHours] = useState(72);
  const [issued, setIssued] = useState("");
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const [csv, setCSV] = useState("");
  const [preview, setPreview] = useState<BulkResult[] | null>(null);
  const [applied, setApplied] = useState<BulkResult[] | null>(null);
  const key = useRef(newIdempotencyKey());
  const scoped = ["team_viewer", "team_admin", "user"].includes(role);
  async function load() {
    try {
      setItems(
        (await api<{ data: Invitation[] }>("/invitations?status=pending")).data,
      );
    } catch (e) {
      setItems([]);
      setMessage((e as Error).message);
    }
  }
  const [ownTeams, setOwnTeams] = useState<Team[]>([]);
  useEffect(() => {
    if (enabled) void load();
    // With paginated inventories the page does not preload teams.
    if (enabled && !teams.length)
      void api<{ data: Team[] }>("/teams")
        .then((r) => setOwnTeams(r.data))
        .catch(() => setOwnTeams([]));
  }, [enabled, teams.length]);
  const teamOptions = teams.length ? teams : ownTeams;
  if (!enabled) return null;
  async function invite() {
    setBusy(true);
    setMessage("");
    setSent("");
    try {
      const to = email.trim();
      const result = await api<{
        accept_path?: string;
        emailed?: boolean;
        invitation?: Invitation;
      }>(
        "/invitations",
        {
          method: "POST",
          body: JSON.stringify({
            name,
            role,
            ...(scoped ? { team_ids: [team] } : {}),
            expires_in_hours: hours,
            ...(emailEnabled && to ? { email: to } : {}),
          }),
        },
        csrf,
      );
      // An e-mailed invitation never returns its link to the administrator.
      if (result.emailed) {
        setIssued("");
        setSent(
          `Invitation e-mailed to ${to}${result.invitation?.sso_only ? "; the invitee signs in through single sign-on" : ""}.`,
        );
      } else if (result.accept_path) setIssued(link(result.accept_path));
      setName("");
      setEmail("");
      setCreating(false);
      await load();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function revoke(id: string) {
    setBusy(true);
    try {
      await api(
        `/invitations/${encodeURIComponent(id)}`,
        { method: "DELETE" },
        csrf,
      );
      await load();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function bulk(dryRun: boolean) {
    const parsed = parseBulkCSV(csv);
    if (parsed.errors.length) {
      setMessage(parsed.errors.join(" · "));
      return;
    }
    setBusy(true);
    setMessage("");
    try {
      const result = await api<{ rows: BulkResult[] }>(
        "/users/bulk",
        {
          method: "POST",
          body: JSON.stringify({
            dry_run: dryRun,
            expires_in_hours: hours,
            rows: parsed.rows as BulkRow[],
            ...(dryRun ? {} : { idempotency_key: key.current }),
          }),
        },
        csrf,
      );
      if (dryRun) {
        setPreview(result.rows);
        setApplied(null);
      } else {
        setApplied(result.rows);
        setPreview(null);
        await load();
      }
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const previewValid = !!preview && preview.every((r) => r.status === "valid");
  return (
    <section className="panel identity-form" aria-label="Invitations">
      <div className="panel-head">
        <h3 aria-label="Invitations">
          Invitations
          <Help>
            The invitee opens a single-use link and receives their own token;
            you never see it. Links expire and can be revoked.
          </Help>
        </h3>
        <span>{items.length} pending</span>
        <button className="identity-button" onClick={() => setCreating(true)}>
          New invitation
        </button>
      </div>

      {message && <div className="identity-message">{message}</div>}
      {sent && (
        <div className="identity-message" role="status">
          {sent}
        </div>
      )}
      {issued && (
        <div className="panel secret-once" role="alert">
          <div>
            <strong>Send this link once</strong>
            <button
              className="icon-button"
              aria-label="Dismiss invitation link"
              onClick={() => setIssued("")}
            >
              <X size={16} />
            </button>
          </div>
          <code>{issued}</code>
          <button
            className="identity-button"
            onClick={() => void navigator.clipboard.writeText(issued)}
          >
            <Copy size={15} /> Copy link
          </button>
        </div>
      )}
      {creating && (
        <Modal
          title="New invitation"
          onClose={() => setCreating(false)}
          busy={busy}
        >
          {message && <p role="alert">{message}</p>}
          <div className="identity-grid">
            <label>
              Name
              <input
                value={name}
                maxLength={128}
                onChange={(e) => setName(e.target.value)}
                placeholder="Alice Example"
              />
            </label>
            <label>
              Role
              <select value={role} onChange={(e) => setRole(e.target.value)}>
                <option value="viewer">Viewer</option>
                <option value="admin">Admin</option>
                {config.features.team_scoped_console && (
                  <option value="team_viewer">Team viewer</option>
                )}
                {config.features.team_admin_console && (
                  <option value="team_admin">Team administrator</option>
                )}
              </select>
            </label>
            {scoped && (
              <label>
                Team
                <select value={team} onChange={(e) => setTeam(e.target.value)}>
                  <option value="">Select a team</option>
                  {teamOptions.map((t) => (
                    <option key={t.id} value={t.id}>
                      {t.name} ({t.id})
                    </option>
                  ))}
                </select>
              </label>
            )}
            {emailEnabled && (
              <label>
                E-mail (optional)
                <input
                  type="email"
                  value={email}
                  maxLength={320}
                  onChange={(e) => setEmail(e.target.value)}
                  placeholder="alice@example.com"
                />
              </label>
            )}
            <label>
              Link valid for
              <select
                value={hours}
                onChange={(e) => setHours(Number(e.target.value))}
              >
                <option value={24}>24 hours</option>
                <option value={72}>3 days</option>
                <option value={168}>7 days</option>
              </select>
            </label>
          </div>
          <div className="identity-form-foot">
            <span>
              Scoped roles start with one team; edit after acceptance.
            </span>
            <button
              className="identity-button primary"
              disabled={busy || name.trim().length < 2 || (scoped && !team)}
              onClick={() => void invite()}
            >
              <MailPlus size={15} />{" "}
              {emailEnabled && email.trim()
                ? "Send invitation"
                : "Create invitation"}
            </button>
          </div>
        </Modal>
      )}
      {items.length > 0 && (
        <div className="identity-list" aria-label="Pending invitations">
          {items.map((inv) => (
            <div className="identity-row" key={inv.id}>
              <div>
                <strong>{inv.name}</strong>
                <small>
                  {inv.id}
                  {inv.email ? ` · e-mailed to ${inv.email}` : ""}
                  {inv.sso_only ? " · SSO" : ""}
                </small>
              </div>
              <span>{inv.role}</span>
              <span className="identity-scopes">
                {inv.team_ids.join(", ") || "Global"}
                <small>
                  Expires {new Date(inv.expires_at).toLocaleString()}
                </small>
              </span>
              <span className="status-on">Pending</span>
              <span>
                <button
                  className="identity-link danger"
                  disabled={busy}
                  onClick={() => void revoke(inv.id)}
                >
                  Revoke
                </button>
              </span>
            </div>
          ))}
        </div>
      )}
      {bulkEnabled && (
        <div className="bulk-import" aria-label="Bulk import">
          <h4 aria-label="Bulk import">
            Bulk import
            <Help>
              One person per line: <code>name,role,team_a;team_b</code>. Rows
              become invitations, never accounts with credentials. Preview
              first; apply runs only when every row is valid and is safe to
              retry.
            </Help>
          </h4>

          <textarea
            aria-label="Bulk import rows"
            rows={4}
            value={csv}
            placeholder={
              "name,role,teams\nAlice Example,team_viewer,team_platform"
            }
            onChange={(e) => {
              setCSV(e.target.value);
              setPreview(null);
              key.current = newIdempotencyKey();
            }}
          />
          <div className="cache-backend-actions">
            <button
              className="identity-button"
              disabled={busy || !csv.trim()}
              onClick={() => void bulk(true)}
            >
              <Upload size={14} /> Preview
            </button>
            <button
              className="identity-button primary"
              disabled={busy || !previewValid}
              onClick={() => void bulk(false)}
            >
              Apply import
            </button>
          </div>
          {(applied || preview) && (
            <div className="identity-list" aria-label="Bulk import results">
              {(applied || preview)!.map((r) => (
                <div className="identity-row" key={r.row}>
                  <div>
                    <strong>
                      {r.row}. {r.name}
                    </strong>
                    {r.error && <small>{r.error}</small>}
                  </div>
                  <span
                    className={
                      ["valid", "created", "existing"].includes(r.status)
                        ? "status-on"
                        : "status-off"
                    }
                  >
                    {r.status}
                  </span>
                  <span className="identity-scopes">
                    {r.accept_path ? link(r.accept_path) : ""}
                  </span>
                </div>
              ))}
            </div>
          )}
        </div>
      )}
    </section>
  );
}
