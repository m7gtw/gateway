import { Help } from "./Help";
import { useEffect, useState } from "react";
import { Plus, RotateCcw, Save, Trash2, Users } from "lucide-react";
import { api, type Config, type Team } from "./api";

// Exact IdP group IDs to existing teams. A mapping grants a member
// membership tagged idp:<group>; it never grants a role or creates a team.
type Mapping = { group: string; team: string };
type Settings = {
  source: "login" | "scim";
  oidc_groups_claim: string;
  saml_groups_attribute: string;
  mappings: Mapping[];
};
type Envelope = {
  version: number;
  source: "console" | "yaml" | "none";
  effective: Settings;
  error?: string;
};

export function IdPTeamSyncPanel({
  config,
  csrf,
  teams,
}: {
  config: Config;
  csrf: string;
  teams: Team[];
}) {
  const enabled = !!config.features.idp_team_sync && config.can_manage;
  const [envelope, setEnvelope] = useState<Envelope | null>(null);
  const [draft, setDraft] = useState<Settings | null>(null);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const [ownTeams, setOwnTeams] = useState<Team[]>([]);
  function apply(next: Envelope) {
    setEnvelope(next);
    setDraft({
      ...next.effective,
      mappings: [...(next.effective.mappings ?? [])],
    });
  }
  useEffect(() => {
    if (!enabled) return;
    api<Envelope>("/idp-team-sync")
      .then(apply)
      .catch((e) => setMessage((e as Error).message));
    if (!teams.length)
      void api<{ data: Team[] }>("/teams")
        .then((r) => setOwnTeams(r.data))
        .catch(() => setOwnTeams([]));
  }, [enabled, teams.length]);
  if (!enabled) return null;
  const teamOptions = teams.length ? teams : ownTeams;
  async function save() {
    if (!envelope || !draft) return;
    setBusy(true);
    setMessage("");
    try {
      apply(
        await api<Envelope>(
          "/idp-team-sync",
          {
            method: "PUT",
            body: JSON.stringify({
              version: envelope.version,
              source: draft.source,
              oidc_groups_claim: draft.oidc_groups_claim,
              saml_groups_attribute: draft.saml_groups_attribute,
              mappings: draft.mappings.map((m) => ({
                group: m.group.trim(),
                team: m.team,
              })),
            }),
          },
          csrf,
        ),
      );
      setMessage(
        "Saved. Each user is synced at the next sign-in or SCIM update.",
      );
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
          "/idp-team-sync",
          {
            method: "DELETE",
            body: JSON.stringify({ version: envelope.version }),
          },
          csrf,
        ),
      );
      setMessage("Reverted to the YAML mapping.");
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const update = (index: number, change: Partial<Mapping>) =>
    setDraft((d) =>
      d
        ? {
            ...d,
            mappings: d.mappings.map((m, i) =>
              i === index ? { ...m, ...change } : m,
            ),
          }
        : d,
    );
  return (
    <section className="panel identity-form" aria-label="IdP team sync">
      <div className="panel-head">
        <div className="heading-with-help">
          <h3>
            <Users size={16} /> IdP groups to teams
          </h3>
          <Help>
            Members of a mapped group become members of the team, tagged with
            the group. When the group disappears from the user&apos;s sign-in
            claims or SCIM data, that membership is removed. Manual memberships
            are never changed, unknown groups are ignored, and no role or team
            is ever created.
          </Help>
        </div>
        <span>
          {envelope
            ? envelope.source === "none"
              ? "No mapping"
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
      {draft && (
        <>
          <div className="identity-grid">
            <label>
              Groups come from
              <select
                value={draft.source}
                onChange={(e) =>
                  setDraft({
                    ...draft,
                    source: e.target.value as Settings["source"],
                  })
                }
              >
                <option value="login">
                  Sign-in (OIDC claim, SAML attribute)
                </option>
                <option value="scim">SCIM groups</option>
              </select>
            </label>
            <label>
              OIDC groups claim
              <input
                value={draft.oidc_groups_claim}
                maxLength={128}
                onChange={(e) =>
                  setDraft({ ...draft, oidc_groups_claim: e.target.value })
                }
              />
            </label>
            <label>
              SAML groups attribute
              <input
                value={draft.saml_groups_attribute}
                maxLength={256}
                onChange={(e) =>
                  setDraft({ ...draft, saml_groups_attribute: e.target.value })
                }
              />
            </label>
          </div>
          <div className="identity-list" aria-label="Group mappings">
            {draft.mappings.map((m, i) => (
              <div className="identity-row" key={i}>
                <label>
                  IdP group ID
                  <input
                    value={m.group}
                    maxLength={256}
                    onChange={(e) => update(i, { group: e.target.value })}
                  />
                </label>
                <label>
                  Team
                  <select
                    value={m.team}
                    onChange={(e) => update(i, { team: e.target.value })}
                  >
                    <option value="">Select a team</option>
                    {teamOptions.map((t) => (
                      <option key={t.id} value={t.id}>
                        {t.name} ({t.id})
                      </option>
                    ))}
                    {m.team && !teamOptions.some((t) => t.id === m.team) && (
                      <option value={m.team}>{m.team}</option>
                    )}
                  </select>
                </label>
                <span>
                  <button
                    className="identity-link danger"
                    aria-label={`Remove mapping ${i + 1}`}
                    onClick={() =>
                      setDraft({
                        ...draft,
                        mappings: draft.mappings.filter((_, j) => j !== i),
                      })
                    }
                  >
                    <Trash2 size={14} />
                  </button>
                </span>
              </div>
            ))}
          </div>
          <div className="identity-form-foot">
            <button
              className="identity-button"
              disabled={draft.mappings.length >= 200}
              onClick={() =>
                setDraft({
                  ...draft,
                  mappings: [...draft.mappings, { group: "", team: "" }],
                })
              }
            >
              <Plus size={14} /> Add mapping
            </button>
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
                  busy || draft.mappings.some((m) => !m.group.trim() || !m.team)
                }
                onClick={() => void save()}
              >
                <Save size={14} /> Save mapping
              </button>
            </div>
          </div>
        </>
      )}
    </section>
  );
}
