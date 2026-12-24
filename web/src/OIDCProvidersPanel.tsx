import { Modal } from "./Modal";
import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, type Config } from "./api";
import {
  cloneOIDCPolicy,
  oidcManagementAuthority,
  oidcPolicyError,
  readOIDCProviders,
  type OIDCPolicy,
  type OIDCProvider,
  type OIDCProviderCatalog,
} from "./oidcProviders";
import { oidcVendorSetup, oidcVendorSignInState } from "./oidcVendorSetup";
import "./oidcProviders.css";
const denied = new WeakSet<Config>();
export function OIDCProvidersPanel({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [catalog, setCatalog] = useState<OIDCProviderCatalog | null>(null),
    [selected, setSelected] = useState<OIDCProvider | null>(null),
    [draft, setDraft] = useState<OIDCPolicy | null>(null),
    [links, setLinks] = useState<Array<{ subject: string; user: string }>>([]),
    // Kept as typed, so a trailing space can start the next scope.
    [scopes, setScopes] = useState(""),
    [busy, setBusy] = useState(false),
    [message, setMessage] = useState("");
  const signature = JSON.stringify([
      oidcManagementAuthority(config, csrf),
      config.features.google_oidc_login !== false,
      config.features.microsoft_oidc_login !== false,
    ]),
    current = useRef(signature),
    loaded = useRef(""),
    turn = useRef(0),
    request = useRef<AbortController | null>(null);
  if (current.current !== signature) {
    current.current = signature;
    turn.current++;
    request.current?.abort();
  }
  const enabled =
      config.admin_role === "admin" &&
      config.permissions.includes("oidc_providers:manage"),
    writable =
      enabled &&
      !!config.features.oidc_provider_management &&
      loaded.current === signature &&
      !!catalog?.access.write &&
      !denied.has(config);
  useEffect(() => {
    setCatalog(null);
    close();
    if (enabled) void load();
    return () => {
      turn.current++;
      request.current?.abort();
    };
  }, [signature]);
  function close() {
    turn.current++;
    request.current?.abort();
    setDraft(null);
    setSelected(null);
    setLinks([]);
    setBusy(false);
  }
  function failure(e: unknown) {
    const error = e as Error & { status?: number };
    if ([401, 403, 404].includes(error.status || 0)) {
      denied.add(config);
      setCatalog(null);
      close();
    }
    setMessage(error.message || "Named OIDC policy unavailable.");
  }
  async function load() {
    const generation = ++turn.current,
      c = new AbortController();
    request.current?.abort();
    request.current = c;
    setBusy(true);
    setMessage("");
    setDraft(null);
    setSelected(null);
    setLinks([]);
    try {
      const raw = await api<unknown>("/oidc-providers", { signal: c.signal });
      if (generation !== turn.current || signature !== current.current) return;
      const value = readOIDCProviders(raw);
      if (!value)
        throw Error("Named OIDC catalog is unavailable or incompatible.");
      loaded.current = signature;
      setCatalog(value);
    } catch (e) {
      if (generation === turn.current && !c.signal.aborted) failure(e);
    } finally {
      if (generation === turn.current) setBusy(false);
    }
  }
  function review(item: OIDCProvider) {
    close();
    setMessage("");
    setSelected(item);
    setDraft(cloneOIDCPolicy(item.effective));
    setScopes((item.effective.scopes ?? []).join(" "));
    setLinks(
      Object.entries(item.effective.subject_users).map(([subject, user]) => ({
        subject,
        user,
      })),
    );
  }
  function policy(): OIDCPolicy | null {
    if (!draft || !catalog) return null;
    const subject_users: Record<string, string> = Object.create(null);
    for (const row of links) {
      if (!row.subject || Object.hasOwn(subject_users, row.subject))
        return null;
      subject_users[row.subject] = row.user;
    }
    const requested = scopes.split(/\s+/).filter((x) => x.length),
      { scopes: _, ...rest } = draft,
      p: OIDCPolicy = requested.length
        ? { ...rest, subject_users, scopes: requested }
        : { ...rest, subject_users };
    return oidcPolicyError(p, catalog.limits) ? null : p;
  }
  async function mutate(method: "PUT" | "DELETE" | "POST") {
    if (!catalog || !writable || busy || (method !== "POST" && !selected))
      return;
    const p = method === "PUT" ? policy() : null;
    if (method === "PUT" && !p) return;
    const n = ++turn.current,
      c = new AbortController();
    request.current?.abort();
    request.current = c;
    setBusy(true);
    setMessage("");
    try {
      await api(
        "/oidc-providers" +
          (method === "POST" ? "/adopt-base" : "/" + selected!.id),
        {
          method,
          signal: c.signal,
          body: JSON.stringify({
            version: catalog.version,
            expected_base_fingerprint: catalog.base_fingerprint,
            ...(method === "PUT" ? { provider: p } : {}),
          }),
        },
        csrf,
      );
      if (n !== turn.current || signature !== current.current) return;
      await load();
    } catch (e) {
      if (n === turn.current && !c.signal.aborted) failure(e);
    } finally {
      if (n === turn.current) setBusy(false);
    }
  }
  if (!enabled) return null;
  const vendor = selected
    ? oidcVendorSetup(selected.trust.issuer_url, config.features)
    : null;
  const valid = policy(),
    groupRequired =
      !!catalog?.enabled.runtime && !!config.features.oidc_group_policy;
  return (
    <section
      className="panel oidc-providers-panel"
      aria-label="Named OIDC providers"
    >
      <header className="panel-head">
        <div>
          <h2 aria-label="Named OIDC providers">
            Named OIDC providers
            <Help>
              Independent trusted issuers linked to existing local users. Claims
              never grant a local role or team.
            </Help>
          </h2>
        </div>
        <button
          className="identity-button"
          disabled={busy}
          onClick={() => void load()}
        >
          Reload OIDC providers
        </button>
      </header>
      {!(draft && selected && catalog) && message && (
        <p role="alert">{message}</p>
      )}
      {denied.has(config) && (
        <p role="alert">
          Access changed. Recheck permissions and reload the console to restore
          editing.
        </p>
      )}
      {catalog && (
        <>
          <p>
            Configuration v{catalog.version} · Named sign-in{" "}
            {catalog.enabled.runtime
              ? "enabled"
              : "disabled (policy is staged)"}{" "}
            · Management {catalog.enabled.management ? "enabled" : "read only"}.
          </p>
          <p>
            Configuration facts do not prove IdP reachability. Add providers or
            change issuer, client, redirects, secret references or endpoint
            trust through YAML and restart.
          </p>
          {catalog.base_mismatch && (
            <div role="alert">
              <p>
                Declared YAML changed. Review the current declarations before
                adopting. Named sign-in remains denied while the base differs.
              </p>
              <details>
                <summary>Review declared OIDC policies</summary>
                <pre>
                  {JSON.stringify(
                    catalog.items.map((p) => ({
                      id: p.id,
                      declared: p.declared,
                    })),
                    null,
                    2,
                  )}
                </pre>
              </details>
              <button
                className="identity-button"
                disabled={!writable || busy}
                onClick={() => {
                  if (
                    window.confirm(
                      "Adopt the reviewed named OIDC YAML base? Security changes invalidate affected sessions.",
                    )
                  )
                    void mutate("POST");
                }}
              >
                Adopt reviewed OIDC YAML
              </button>
            </div>
          )}
          {catalog.items.length === 0 && (
            <p>
              No named OIDC providers are declared. Add a provider to
              admin.oidc_providers in YAML and restart.
            </p>
          )}
          <div className="oidc-provider-list">
            {catalog.items.map((item) => (
              <article key={item.id}>
                <strong>{item.effective.label}</strong>
                <code>{item.id}</code>
                <span>
                  {item.source} · generation {item.generation} ·{" "}
                  {oidcVendorSignInState(item, catalog, config.features)}
                </span>
                <button
                  className="identity-button"
                  disabled={busy}
                  onClick={() => review(item)}
                >
                  Review OIDC {item.id}
                </button>
              </article>
            ))}
          </div>
        </>
      )}
      {draft && selected && catalog && (
        <Modal
          title="Named OIDC access policy"
          onClose={close}
          busy={busy}
          wide
        >
          {message && <p role="alert">{message}</p>}
          <form
            aria-label="Named OIDC access policy"
            onSubmit={(e) => {
              e.preventDefault();
              void mutate("PUT");
            }}
          >
            <div className="panel-head">
              <div className="heading-with-help">
                <h3>{selected.id} · Access policy</h3>
                <Help>
                  Label edits preserve identity. Changing session epoch, links,
                  group restrictions, requested scopes or enabled state
                  invalidates affected sessions through the provider generation.
                  Restoring an old value does not restore those sessions.
                </Help>
              </div>
              <button type="button" className="identity-button" onClick={close}>
                Close OIDC review
              </button>
            </div>
            {vendor && (
              <aside aria-label={`${vendor.name} OIDC setup`}>
                <div className="heading-with-help">
                  <h4>{vendor.name} web application setup</h4>
                  <Help>
                    Existing local users require explicit verified subject
                    links. Email and Microsoft object IDs are not substitutes
                    for the signed subject. Configuration does not prove
                    consent, credentials or successful vendor login.
                  </Help>
                </div>
                <p>
                  Named-provider admission:{" "}
                  {vendor.enabled ? "enabled" : "disabled"} ({vendor.flag}).{" "}
                  {oidcVendorSignInState(selected, catalog, config.features)}.
                  These switches apply to named providers; the legacy OIDC
                  profile is unchanged.
                </p>
                <dl>
                  <dt>Exact registered callback</dt>
                  <dd>
                    <code>{selected.trust.redirect_url}</code>
                  </dd>
                  <dt>Requested scopes</dt>
                  <dd>
                    <code>
                      {(selected.effective.scopes ?? ["openid"]).join(" ")}
                    </code>
                  </dd>
                  {vendor.tenant && (
                    <>
                      <dt>Single tenant</dt>
                      <dd>
                        <code>{vendor.tenant}</code>
                      </dd>
                    </>
                  )}
                </dl>
                <p>
                  {vendor.name === "Google"
                    ? "Register a Web application OAuth client and authorize the account through its consent configuration."
                    : "Register a single-tenant Web application. Keep implicit grants and public-client fallback disabled; Graph permissions are not required."}{" "}
                  Register the callback exactly as displayed. Configure trust
                  and the client-secret reference in YAML, then restart.
                </p>

                <a href={vendor.help} target="_blank" rel="noopener noreferrer">
                  {vendor.name} registration instructions
                </a>
              </aside>
            )}
            <details>
              <summary>Configured trust · YAML/restart required</summary>
              <dl>
                {Object.entries(selected.trust).map(([k, v]) => (
                  <div key={k}>
                    <dt>{k}</dt>
                    <dd>
                      <code>
                        {Array.isArray(v) ? v.join(", ") || "None" : String(v)}
                      </code>
                    </dd>
                  </div>
                ))}
              </dl>
            </details>

            <fieldset disabled={!writable || busy || catalog.base_mismatch}>
              <div className="oidc-policy-fields">
                <label>
                  Provider label
                  <input
                    value={draft.label}
                    onChange={(e) =>
                      setDraft({ ...draft, label: e.target.value })
                    }
                  />
                </label>
                <label>
                  Session epoch
                  <input
                    value={draft.session_epoch}
                    onChange={(e) =>
                      setDraft({ ...draft, session_epoch: e.target.value })
                    }
                  />
                </label>
              </div>
              <label className="oidc-policy-check">
                <input
                  type="checkbox"
                  checked={draft.disabled}
                  onChange={(e) =>
                    setDraft({ ...draft, disabled: e.target.checked })
                  }
                />
                Disable named sign-in
              </label>
              <label>
                Requested scopes · space separated
                <input
                  value={scopes}
                  placeholder="openid"
                  onChange={(e) => setScopes(e.target.value)}
                />
              </label>
              <p>
                Empty asks for openid alone. A provider such as Dex sends the
                groups claim only when groups is requested: openid profile email
                groups.
              </p>
              <h4>Immutable subject links</h4>
              <p>
                Use the exact issuer subject and an existing local usr_ ID.
                Email, name and global SCIM externalId never match
                automatically. Enabled providers need at least one explicit
                link.
              </p>
              <div className="oidc-subject-links">
                {links.map((row, i) => (
                  <div key={i}>
                    <label>
                      Immutable subject {i + 1}
                      <input
                        value={row.subject}
                        onChange={(e) =>
                          setLinks(
                            links.map((v, n) =>
                              n === i ? { ...v, subject: e.target.value } : v,
                            ),
                          )
                        }
                      />
                    </label>
                    <label>
                      Local user ID {i + 1}
                      <input
                        value={row.user}
                        onChange={(e) =>
                          setLinks(
                            links.map((v, n) =>
                              n === i ? { ...v, user: e.target.value } : v,
                            ),
                          )
                        }
                      />
                    </label>
                    <button
                      type="button"
                      className="identity-button"
                      onClick={() => setLinks(links.filter((_, n) => n !== i))}
                    >
                      Remove subject link {i + 1}
                    </button>
                  </div>
                ))}
              </div>
              <button
                type="button"
                className="identity-button"
                disabled={links.length >= catalog.limits.max_subject_users}
                onClick={() => setLinks([...links, { subject: "", user: "" }])}
              >
                Add OIDC subject link
              </button>
              <label className="oidc-policy-check">
                <input
                  type="checkbox"
                  checked={draft.group_policy !== null}
                  onChange={(e) =>
                    setDraft({
                      ...draft,
                      group_policy: e.target.checked
                        ? { claim: "groups", match: "any", required_groups: [] }
                        : null,
                    })
                  }
                />
                Require OIDC group claims
              </label>
              {draft.group_policy && (
                <div className="oidc-policy-fields">
                  <label>
                    Group claim
                    <input
                      value={draft.group_policy.claim}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          group_policy: {
                            ...draft.group_policy!,
                            claim: e.target.value,
                          },
                        })
                      }
                    />
                  </label>
                  <label>
                    Group match
                    <select
                      value={draft.group_policy.match}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          group_policy: {
                            ...draft.group_policy!,
                            match: e.target.value as "any" | "all",
                          },
                        })
                      }
                    >
                      <option value="any">Any required group</option>
                      <option value="all">All required groups</option>
                    </select>
                  </label>
                  <label>
                    Required groups · one per line
                    <textarea
                      value={draft.group_policy.required_groups.join("\n")}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          group_policy: {
                            ...draft.group_policy!,
                            required_groups: e.target.value
                              .split("\n")
                              .filter((x) => x.length),
                          },
                        })
                      }
                    />
                  </label>
                </div>
              )}
            </fieldset>
            {(!valid ||
              (groupRequired && !draft.disabled && !draft.group_policy)) && (
              <p role="status">
                {groupRequired && !draft.disabled && !draft.group_policy
                  ? "The active group-policy feature requires an explicit group restriction."
                  : oidcPolicyError(
                      {
                        ...draft,
                        subject_users: Object.fromEntries(
                          links.map((r) => [r.subject, r.user]),
                        ),
                        scopes: scopes.split(/\s+/).filter((x) => x.length),
                      },
                      catalog.limits,
                    ) ||
                    "Subject links must have unique nonempty immutable subjects."}
              </p>
            )}
            <div className="oidc-policy-actions">
              <button
                className="identity-button primary"
                type="submit"
                disabled={
                  !writable ||
                  busy ||
                  catalog.base_mismatch ||
                  !valid ||
                  (groupRequired && !draft.disabled && !draft.group_policy)
                }
              >
                Save OIDC access policy
              </button>
              <button
                type="button"
                className="identity-button"
                disabled={
                  !writable ||
                  busy ||
                  catalog.base_mismatch ||
                  selected.override === null
                }
                onClick={() => {
                  if (
                    window.confirm(
                      "Revert this provider access policy to the adopted YAML base? Security changes invalidate affected sessions.",
                    )
                  )
                    void mutate("DELETE");
                }}
              >
                Revert OIDC override
              </button>
            </div>
          </form>
        </Modal>
      )}
    </section>
  );
}
