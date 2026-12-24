import { Modal } from "./Modal";
import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config, type ConsoleUser } from "./api";
import { featureAvailable } from "./featureAccess";
import {
  blankSAMLPolicy,
  samlServiceAddresses,
  readSAMLSettings,
  validSAMLPolicy,
  type SAMLPolicy,
  type SAMLSettingsView,
} from "./samlSettingsClient";
import "./SAMLSettings.css";

export function SAMLSettings({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const allowed =
    config.admin_role === "admin" &&
    can(config, "users:manage") &&
    featureAvailable(config, "saml_management");
  const context = JSON.stringify([
    csrf,
    config.admin_user_id,
    config.admin_role,
    config.permissions,
    config.version,
    allowed,
  ]);
  const current = useRef(context);
  current.current = context;
  const abort = useRef<AbortController | null>(null);
  const [view, setView] = useState<{
    context: string;
    settings: SAMLSettingsView;
  } | null>(null);
  const [draft, setDraft] = useState<SAMLPolicy | null>(null);
  const [mappings, setMappings] = useState<[string, string][]>([]);
  const [users, setUsers] = useState<ConsoleUser[]>([]);
  const [busy, setBusy] = useState(false),
    [conflict, setConflict] = useState(false),
    [denied, setDenied] = useState(false);
  const [error, setError] = useState(""),
    [reload, setReload] = useState(0);
  useEffect(() => {
    abort.current?.abort();
    setView(null);
    setDraft(null);
    setMappings([]);
    setUsers([]);
    setError("");
    setConflict(false);
    setDenied(false);
    if (!allowed) {
      setBusy(false);
      return;
    }
    const controller = new AbortController();
    abort.current = controller;
    setBusy(true);
    Promise.all([
      api<unknown>("/saml/settings", { signal: controller.signal }),
      api<{ data: ConsoleUser[] }>("/users", { signal: controller.signal }),
    ])
      .then(([raw, result]) => {
        if (controller.signal.aborted || current.current !== context) return;
        const settings = readSAMLSettings(raw);
        setView({ context, settings });
        setUsers(result.data ?? []);
      })
      .catch(() => {
        if (!controller.signal.aborted && current.current === context)
          setError(
            "SAML settings are unavailable. Refresh your session or ask an administrator to check the configuration.",
          );
      })
      .finally(() => {
        if (!controller.signal.aborted && current.current === context)
          setBusy(false);
      });
    return () => controller.abort();
  }, [context, allowed, reload]);
  const settings = view?.context === context ? view.settings : null;
  const subjects = Object.fromEntries(mappings);
  // Optional fields are sent only when set, so a cleared URL means none.
  const candidate = draft
    ? (Object.fromEntries(
        Object.entries({ ...draft, subject_users: subjects }).filter(
          ([k, v]) =>
            !(
              (k === "idp_slo_url" || k === "slo_url") &&
              (v === "" || v === undefined)
            ) && !(k === "require_encrypted_assertions" && !v),
        ),
      ) as SAMLPolicy)
    : null;
  const valid =
    !!candidate &&
    validSAMLPolicy(candidate) &&
    mappings.every(([name, id]) => !!name.trim() && !!id) &&
    new Set(mappings.map(([name]) => name)).size === mappings.length;
  async function mutate(remove: boolean) {
    if (
      !allowed ||
      denied ||
      busy ||
      conflict ||
      !settings ||
      (!remove && !valid)
    )
      return;
    abort.current?.abort();
    const controller = new AbortController();
    abort.current = controller;
    setBusy(true);
    setError("");
    // On success the reload clears busy once the stored settings are back;
    // clearing it here first enabled the form for a frame, and what was typed
    // then was discarded by the reload.
    let reloading = false;
    try {
      await api<void>(
        "/saml/settings",
        {
          method: remove ? "DELETE" : "PUT",
          signal: controller.signal,
          body: JSON.stringify(
            remove
              ? { version: settings.version }
              : { version: settings.version, saml: candidate },
          ),
        },
        csrf,
      );
      if (!controller.signal.aborted && current.current === context) {
        reloading = true;
        setReload((v) => v + 1);
      }
    } catch (e) {
      if (controller.signal.aborted || current.current !== context) return;
      const status = (e as { status?: number }).status;
      if (status === 409) setConflict(true);
      if (status === 401 || status === 403) {
        setDenied(true);
        setView(null);
        setDraft(null);
        setMappings([]);
        setUsers([]);
      }
      setError(
        status === 409
          ? "Settings changed elsewhere. Reload and review before saving; your draft has been kept."
          : status === 400
            ? "The SAML policy was rejected. Check its URLs, pinned signing certificates, exact subject mappings and supported limits."
            : status === 401 || status === 403
              ? "Your session or permissions changed. Sign in again before managing SAML."
              : "SAML settings could not be confirmed. Reload to verify the stored state.",
      );
    } finally {
      if (
        !controller.signal.aborted &&
        current.current === context &&
        !reloading
      )
        setBusy(false);
    }
  }
  if (!allowed) return null;
  const update = <K extends keyof SAMLPolicy>(key: K, value: SAMLPolicy[K]) =>
    setDraft((old) => (old ? { ...old, [key]: value } : null));
  return (
    <section className="panel saml-settings" aria-label="SAML login settings">
      <div className="panel-head">
        <h3 aria-label="SAML single sign-on">
          SAML single sign-on
          <Help>
            SP-initiated login with mandatory signed responses and assertions.
            Only explicitly mapped local users can sign in; identity-provider
            roles and email never grant access. Token login remains available
            for recovery.
          </Help>
        </h3>
        <span className="badge">
          {settings
            ? `${settings.enabled ? "Enabled" : "Disabled"} · ${settings.source}`
            : "Unavailable"}
        </span>
      </div>

      {!draft && error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {busy && <p role="status">Loading or saving SAML settings…</p>}
      {!settings && !busy && (
        <button
          type="button"
          className="secondary"
          onClick={() => setReload((v) => v + 1)}
        >
          Reload SAML settings
        </button>
      )}
      {settings && <p className="feature-help">Version {settings.version}</p>}
      {settings && (
        <button
          type="button"
          className="identity-button"
          disabled={busy}
          onClick={() => {
            setDraft(
              settings.saml
                ? structuredClone(settings.saml)
                : blankSAMLPolicy(settings.defaults, window.location.origin),
            );
            setMappings(Object.entries(settings.saml?.subject_users ?? {}));
          }}
        >
          Edit SAML settings
        </button>
      )}
      {settings && draft && (
        <Modal
          title="SAML single sign-on settings"
          onClose={() => setDraft(null)}
          busy={busy}
          wide
        >
          {error && <p role="alert">{error}</p>}
          <form
            className="saml-settings-form"
            onSubmit={(e) => {
              e.preventDefault();
              void mutate(false);
            }}
          >
            <fieldset disabled={busy || denied}>
              <legend>Trusted identity provider</legend>
              <div className="saml-settings-grid">
                {(
                  [
                    ["label", "Login button label"],
                    ["entity_id", "SP entity ID"],
                    ["acs_url", "ACS URL"],
                    ["idp_entity_id", "IdP entity ID"],
                    ["idp_sso_url", "IdP SSO URL"],
                    ["session_epoch", "Session epoch"],
                  ] as const
                ).map(([key, label]) => (
                  <label key={key}>
                    {label}
                    <input
                      required
                      value={draft[key]}
                      maxLength={
                        key === "label"
                          ? 80
                          : key === "session_epoch"
                            ? 64
                            : 2048
                      }
                      autoComplete="off"
                      onChange={(e) => update(key, e.target.value)}
                    />
                  </label>
                ))}
              </div>
              <button
                type="button"
                className="secondary"
                onClick={() => update("session_epoch", crypto.randomUUID())}
              >
                Generate session epoch
              </button>
              {!settings.saml && (
                <p className="feature-help">
                  {samlServiceAddresses(window.location.origin)
                    ? "The SP entity ID and ACS URL are this gateway's own: register them at the identity provider (the entity ID is its Client ID)."
                    : "This console is not served over HTTPS, so the SP entity ID and ACS URL are left for you: enter the HTTPS address the identity provider reaches, ending in /saml and /api/v1/admin/saml/callback."}
                </p>
              )}
              <p className="feature-help">
                Use the exact HTTPS callback /api/v1/admin/saml/callback. Policy
                changes invalidate existing SAML sessions and pending login
                flows.
              </p>
              {draft.idp_signing_certificates_pem.map((pem, index) => (
                <div className="saml-certificate" key={index}>
                  <label>
                    IdP signing certificate {index + 1}
                    <textarea
                      required
                      rows={5}
                      maxLength={16384}
                      spellCheck={false}
                      value={pem}
                      onChange={(e) =>
                        update(
                          "idp_signing_certificates_pem",
                          draft.idp_signing_certificates_pem.map((v, i) =>
                            i === index ? e.target.value : v,
                          ),
                        )
                      }
                    />
                  </label>
                  <button
                    type="button"
                    className="secondary"
                    disabled={draft.idp_signing_certificates_pem.length === 1}
                    onClick={() =>
                      update(
                        "idp_signing_certificates_pem",
                        draft.idp_signing_certificates_pem.filter(
                          (_, i) => i !== index,
                        ),
                      )
                    }
                  >
                    Remove certificate {index + 1}
                  </button>
                </div>
              ))}
              <button
                type="button"
                className="secondary"
                disabled={draft.idp_signing_certificates_pem.length >= 8}
                onClick={() =>
                  update("idp_signing_certificates_pem", [
                    ...draft.idp_signing_certificates_pem,
                    "",
                  ])
                }
              >
                Add signing certificate
              </button>
            </fieldset>
            <fieldset disabled={busy || denied}>
              <legend>Explicit identity bindings</legend>
              <p className="feature-help">
                Bind the IdP's exact persistent NameID to an existing local
                user. This does not create users or change roles.
              </p>
              {mappings.map(([subject, id], index) => (
                <div className="saml-mapping" key={index}>
                  <label>
                    Persistent NameID {index + 1}
                    <input
                      required
                      value={subject}
                      maxLength={255}
                      autoComplete="off"
                      onChange={(e) =>
                        setMappings((rows) =>
                          rows.map((row, i) =>
                            i === index ? [e.target.value, row[1]] : row,
                          ),
                        )
                      }
                    />
                  </label>
                  <label>
                    Local user {index + 1}
                    <select
                      required
                      value={id}
                      onChange={(e) =>
                        setMappings((rows) =>
                          rows.map((row, i) =>
                            i === index ? [row[0], e.target.value] : row,
                          ),
                        )
                      }
                    >
                      <option value="">Choose an existing user</option>
                      {id && !users.some((u) => u.id === id) && (
                        <option value={id}>{id} · unavailable</option>
                      )}
                      {users.map((user) => (
                        <option key={user.id} value={user.id}>
                          {user.name} · {user.id}
                          {user.disabled_at ? " · disabled" : ""}
                        </option>
                      ))}
                    </select>
                  </label>
                  <button
                    type="button"
                    className="secondary"
                    onClick={() =>
                      setMappings((rows) => rows.filter((_, i) => i !== index))
                    }
                  >
                    Remove binding {index + 1}
                  </button>
                </div>
              ))}
              <button
                type="button"
                className="secondary"
                disabled={mappings.length >= 1000}
                onClick={() => setMappings((rows) => [...rows, ["", ""]])}
              >
                Add identity binding
              </button>
            </fieldset>
            <fieldset disabled={busy || denied}>
              <legend>Validation and resource limits</legend>
              <div className="saml-settings-grid">
                {(
                  [
                    ["request_ttl", "Login request TTL · 1m–10m"],
                    ["assertion_max_age", "Maximum assertion age · 1m–10m"],
                    ["clock_skew", "Clock skew · 0s–2m"],
                  ] as const
                ).map(([key, label]) => (
                  <label key={key}>
                    {label}
                    <input
                      required
                      value={draft[key]}
                      maxLength={32}
                      onChange={(e) => update(key, e.target.value)}
                    />
                  </label>
                ))}
                <label>
                  Maximum response bytes
                  <input
                    type="number"
                    required
                    min={16384}
                    max={1048576}
                    step={1}
                    value={draft.max_response_bytes}
                    onChange={(e) =>
                      update("max_response_bytes", Number(e.target.value))
                    }
                  />
                </label>
                <label>
                  Maximum XML tokens
                  <input
                    type="number"
                    required
                    min={1000}
                    max={50000}
                    step={1}
                    value={draft.max_xml_tokens}
                    onChange={(e) =>
                      update("max_xml_tokens", Number(e.target.value))
                    }
                  />
                </label>
                <label>
                  Maximum concurrent callbacks
                  <input
                    type="number"
                    required
                    min={1}
                    max={64}
                    step={1}
                    value={draft.max_concurrent_callbacks}
                    onChange={(e) =>
                      update("max_concurrent_callbacks", Number(e.target.value))
                    }
                  />
                </label>
              </div>
            </fieldset>
            <fieldset disabled={busy || denied}>
              <legend>Encryption and Single Logout</legend>
              <p className="feature-help">
                Decryption and logout signing use the service provider key from
                admin.saml_service_provider in YAML, never a value stored here.
                Encrypted assertions need saml_encrypted_assertions; Single
                Logout needs saml_single_logout and both URLs.
              </p>
              <label className="checkbox-row">
                <input
                  type="checkbox"
                  checked={!!draft.require_encrypted_assertions}
                  onChange={(e) =>
                    update("require_encrypted_assertions", e.target.checked)
                  }
                />
                Refuse unencrypted assertions
              </label>
              <div className="saml-settings-grid">
                <label>
                  IdP Single Logout URL
                  <input
                    type="url"
                    value={draft.idp_slo_url ?? ""}
                    maxLength={2048}
                    autoComplete="off"
                    placeholder="https://idp.example.com/.../logout"
                    onChange={(e) => update("idp_slo_url", e.target.value)}
                  />
                </label>
                <label>
                  Gateway logout URL
                  <input
                    type="url"
                    value={draft.slo_url ?? ""}
                    maxLength={2048}
                    autoComplete="off"
                    placeholder="https://gateway.example.com/api/v1/admin/saml/slo"
                    onChange={(e) => update("slo_url", e.target.value)}
                  />
                </label>
              </div>
            </fieldset>
            <div className="saml-settings-actions">
              <button
                type="submit"
                className="primary"
                disabled={busy || conflict || denied || !valid}
              >
                Save SAML policy
              </button>
              <button
                type="button"
                className="secondary"
                disabled={busy}
                onClick={() => setReload((v) => v + 1)}
              >
                Reload SAML settings
              </button>
              <button
                type="button"
                className="secondary"
                disabled={
                  busy || conflict || denied || settings.source !== "console"
                }
                onClick={() => void mutate(true)}
              >
                Revert SAML to YAML
              </button>
            </div>
            <p className="feature-help">
              Saved policies apply atomically; reverting restores the YAML
              baseline. API writes require the same administrator permission and
              CSRF protection.
            </p>
            {settings.enabled && settings.metadata_url && (
              <a href={settings.metadata_url} target="_blank" rel="noreferrer">
                Download SP metadata
              </a>
            )}
          </form>
        </Modal>
      )}
    </section>
  );
}
