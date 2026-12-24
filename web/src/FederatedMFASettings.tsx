import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import {
  cloneMFAPolicies,
  proofLines,
  mfaAuthority,
  mfaPoliciesError,
  readMFACatalog,
  type MFACatalog,
  type MFARequirement,
} from "./federatedMFA";
import "./federatedMFA.css";
const denied = new WeakSet<Config>();
export function FederatedMFASettings({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const allowed =
    config.admin_role === "admin" && can(config, "federated_mfa:manage");
  const signature = mfaAuthority(config, csrf),
    current = useRef(signature),
    loaded = useRef("");
  const generation = useRef(0),
    abort = useRef<AbortController | null>(null);
  const [catalog, setCatalog] = useState<MFACatalog | null>(null),
    [draft, setDraft] = useState<MFARequirement[] | null>(null),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  if (current.current !== signature) {
    current.current = signature;
    generation.current++;
    abort.current?.abort();
  }
  const writable =
    allowed &&
    loaded.current === signature &&
    catalog?.access.write === true &&
    !denied.has(config);
  function cancel() {
    generation.current++;
    abort.current?.abort();
    setDraft(null);
    setBusy(false);
  }
  function fail(e: unknown) {
    const cause = e as Error & { status?: number };
    if ([401, 403, 404].includes(cause.status ?? 0)) {
      denied.add(config);
      setCatalog(null);
      cancel();
    }
    setError(cause.message || "Federated MFA policy unavailable.");
  }
  async function load() {
    const turn = ++generation.current,
      controller = new AbortController();
    abort.current?.abort();
    abort.current = controller;
    setDraft(null);
    setCatalog(null);
    setBusy(true);
    setError("");
    try {
      const raw = await api<unknown>("/security/federated-mfa", {
        signal: controller.signal,
      });
      if (
        controller.signal.aborted ||
        turn !== generation.current ||
        current.current !== signature
      )
        return;
      const value = readMFACatalog(raw);
      if (!value)
        throw Error("Federated MFA policy is unavailable or incompatible.");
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
    if (allowed) void load();
    return () => {
      generation.current++;
      abort.current?.abort();
    };
  }, [signature, allowed]);
  async function mutate(method: "PUT" | "DELETE" | "POST") {
    if (!catalog || !writable || busy) return;
    if (
      method === "PUT" &&
      (!draft ||
        catalog.base_mismatch ||
        mfaPoliciesError(draft, catalog.limits, catalog.providers))
    )
      return;
    const turn = ++generation.current,
      controller = new AbortController();
    abort.current?.abort();
    abort.current = controller;
    setBusy(true);
    setError("");
    try {
      await api<void>(
        "/security/federated-mfa" + (method === "POST" ? "/adopt-base" : ""),
        {
          method,
          signal: controller.signal,
          body: JSON.stringify({
            version: catalog.version,
            expected_base_fingerprint: catalog.base_fingerprint,
            ...(method === "PUT" ? { federated_mfa: draft } : {}),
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
      await load();
    } catch (e) {
      if (!controller.signal.aborted && turn === generation.current) fail(e);
    } finally {
      if (turn === generation.current) setBusy(false);
    }
  }
  function update(index: number, value: MFARequirement) {
    setDraft(
      (rows) => rows?.map((row, i) => (i === index ? value : row)) ?? null,
    );
  }
  if (!allowed) return null;
  const invalid =
    draft && catalog
      ? mfaPoliciesError(draft, catalog.limits, catalog.providers)
      : "";
  return (
    <section
      className="panel federated-mfa-settings"
      aria-label="Federated MFA proof"
    >
      <header className="panel-head">
        <div>
          <h2 aria-label="Federated MFA proof">
            Federated MFA proof
            <Help>
              Require explicit signed assurance from a trusted identity
              provider. Context names alone do not certify factor strength.
            </Help>
          </h2>
        </div>
        <button
          className="identity-button"
          disabled={busy}
          onClick={() => void load()}
        >
          Reload MFA policy
        </button>
      </header>
      {error && <p role="alert">{error}</p>}
      {denied.has(config) && (
        <p role="alert">
          Access changed. Recheck permissions and reload the console to restore
          editing.
        </p>
      )}
      {catalog && (
        <>
          <p>
            Configuration v{catalog.version} · Source {catalog.source} ·
            Enforcement {catalog.enabled ? "enabled" : "disabled"} · Changes
            apply to new sign-ins and invalidate affected federated sessions.
          </p>
          {!catalog.enabled && (
            <p role="alert">
              Enforcement is disabled. A provider with a configured requirement
              cannot sign in; requirements are not silently ignored. Authorized
              policy staging and recovery remain available.
            </p>
          )}
          <p>
            No requirement is the default. Authentication age is checked at
            callback using signed auth_time or AuthnInstant and{" "}
            {catalog.defaults.clock_skew_seconds} seconds of clock skew; it is
            not the console session lifetime.
          </p>
          {catalog.base_mismatch && (
            <div role="alert">
              <p>
                The declared YAML base changed. Review declarations before
                adoption; affected authentication fails closed.
              </p>
              <details>
                <summary>Review declared MFA requirements</summary>
                <pre>{JSON.stringify(catalog.declared, null, 2)}</pre>
              </details>
              <button
                className="identity-button"
                disabled={!writable || busy}
                onClick={() => {
                  if (
                    window.confirm(
                      "Adopt the reviewed MFA YAML base? Affected federated sessions will be invalidated.",
                    )
                  )
                    void mutate("POST");
                }}
              >
                Adopt reviewed MFA YAML
              </button>
            </div>
          )}
          <div className="federated-mfa-inventory">
            {catalog.providers.map((p) => {
              const requirement = catalog.effective.find(
                (r) => r.provider_id === p.id,
              );
              return (
                <article key={p.id}>
                  <strong>{p.label}</strong>
                  <code>{p.id}</code>
                  <span>
                    {p.protocol.toUpperCase()} ·{" "}
                    {requirement
                      ? catalog.enabled
                        ? "signed proof required"
                        : "sign-in blocked (enforcement disabled)"
                      : "no MFA requirement"}{" "}
                    ·{" "}
                    {Object.hasOwn(catalog.epochs, p.id)
                      ? `epoch ${catalog.epochs[p.id]}`
                      : "no MFA epoch recorded"}
                  </span>
                </article>
              );
            })}
          </div>
          {catalog.providers.length === 0 && (
            <p>
              No federation provider is configured. Configure OIDC or SAML trust
              before adding a requirement.
            </p>
          )}
          {!draft ? (
            <button
              className="identity-button"
              disabled={!writable || busy || catalog.base_mismatch}
              onClick={() => {
                setDraft(cloneMFAPolicies(catalog.effective));
                setError("");
              }}
            >
              Review MFA requirements
            </button>
          ) : (
            <form
              aria-label="Federated MFA policy editor"
              onSubmit={(e) => {
                e.preventDefault();
                void mutate("PUT");
              }}
            >
              <div className="panel-head">
                <h3>MFA requirements</h3>
                <button
                  type="button"
                  className="identity-button"
                  onClick={cancel}
                >
                  Close MFA review
                </button>
              </div>
              <fieldset disabled={!writable || busy || catalog.base_mismatch}>
                {draft.map((row, index) => {
                  const provider = catalog.providers.find(
                    (p) => p.id === row.provider_id,
                  );
                  const proof = row.oidc ?? row.saml;
                  return (
                    <section
                      className="federated-mfa-requirement"
                      key={row.provider_id}
                      aria-label={`MFA requirement ${row.provider_id}`}
                    >
                      <h4>
                        {provider?.label ?? row.provider_id} ·{" "}
                        <code>{row.provider_id}</code>
                      </h4>
                      {row.oidc ? (
                        <>
                          <label>
                            Signed context claim
                            <select
                              value={row.oidc.context_claim}
                              onChange={(e) =>
                                update(index, {
                                  provider_id: row.provider_id,
                                  oidc: {
                                    ...row.oidc!,
                                    context_claim: e.target.value as
                                      "acr" | "acrs",
                                  },
                                })
                              }
                            >
                              <option value="acr">
                                acr (one signed context)
                              </option>
                              <option value="acrs">
                                acrs (signed context list)
                              </option>
                            </select>
                          </label>
                          <div className="federated-mfa-grid">
                            <label>
                              Accepted OIDC contexts (any exact value)
                              <textarea
                                value={row.oidc.allowed_acr.join("\n")}
                                onChange={(e) =>
                                  update(index, {
                                    provider_id: row.provider_id,
                                    oidc: {
                                      ...row.oidc!,
                                      allowed_acr: proofLines(e.target.value),
                                    },
                                  })
                                }
                              />
                            </label>
                            <label>
                              Required AMR methods (all exact values)
                              <textarea
                                value={row.oidc.required_amr.join("\n")}
                                onChange={(e) =>
                                  update(index, {
                                    provider_id: row.provider_id,
                                    oidc: {
                                      ...row.oidc!,
                                      required_amr: proofLines(e.target.value),
                                    },
                                  })
                                }
                              />
                            </label>
                          </div>
                          <p>
                            One value per line. Configured context and method
                            requirements both apply. For Microsoft Entra, a
                            context must be bound to an enforced Conditional
                            Access MFA/authentication-strength policy; an acrs
                            value by itself is not certification.
                          </p>
                        </>
                      ) : (
                        <label>
                          Accepted SAML contexts (any exact class reference)
                          <textarea
                            value={row.saml.allowed_authn_contexts.join("\n")}
                            onChange={(e) =>
                              update(index, {
                                provider_id: row.provider_id,
                                saml: {
                                  ...row.saml,
                                  allowed_authn_contexts: proofLines(
                                    e.target.value,
                                  ),
                                },
                              })
                            }
                          />
                        </label>
                      )}
                      <label>
                        Maximum authentication age (seconds; blank means no age
                        requirement)
                        <input
                          type="number"
                          min={0}
                          max={catalog.limits.max_auth_age_seconds}
                          step={1}
                          value={proof.max_auth_age_seconds ?? ""}
                          onChange={(e) => {
                            const age =
                              e.target.value === ""
                                ? null
                                : Number(e.target.value);
                            update(
                              index,
                              row.oidc
                                ? {
                                    provider_id: row.provider_id,
                                    oidc: {
                                      ...row.oidc,
                                      max_auth_age_seconds: age,
                                    },
                                  }
                                : {
                                    provider_id: row.provider_id,
                                    saml: {
                                      ...row.saml,
                                      max_auth_age_seconds: age,
                                    },
                                  },
                            );
                          }}
                        />
                      </label>
                      <p>
                        Zero requests fresh authentication. No age requirement
                        leaves assurance checks active. This does not set a
                        local session timeout.
                      </p>
                      <button
                        type="button"
                        className="identity-button"
                        onClick={() =>
                          setDraft(
                            (rows) =>
                              rows?.filter((_, i) => i !== index) ?? null,
                          )
                        }
                      >
                        Remove requirement for {row.provider_id}
                      </button>
                    </section>
                  );
                })}
                <label>
                  Add requirement for configured provider
                  <select
                    value=""
                    aria-label="Add MFA provider"
                    disabled={draft.length >= catalog.limits.max_policies}
                    onChange={(e) => {
                      const provider = catalog.providers.find(
                        (p) => p.id === e.target.value,
                      );
                      if (!provider) return;
                      const requirement: MFARequirement =
                        provider.protocol === "oidc"
                          ? {
                              provider_id: provider.id,
                              oidc: {
                                context_claim:
                                  catalog.defaults.oidc_context_claim,
                                allowed_acr: [],
                                required_amr: [],
                                max_auth_age_seconds:
                                  catalog.defaults.max_auth_age_seconds,
                              },
                            }
                          : {
                              provider_id: provider.id,
                              saml: {
                                allowed_authn_contexts: [],
                                max_auth_age_seconds:
                                  catalog.defaults.max_auth_age_seconds,
                              },
                            };
                      setDraft((rows) => [...rows!, requirement]);
                    }}
                  >
                    <option value="">Choose a provider</option>
                    {catalog.providers
                      .filter((p) => !draft.some((r) => r.provider_id === p.id))
                      .map((p) => (
                        <option key={p.id} value={p.id}>
                          {p.label} ({p.id})
                        </option>
                      ))}
                  </select>
                </label>
                {invalid && <p role="alert">{invalid}</p>}
                <p>
                  {draft.length === 0
                    ? "Saving an empty list explicitly removes all effective MFA requirements. Existing identity and authorization checks still apply."
                    : "Saving changes invalidates affected federated sessions. Review exact proof values against the IdP configuration."}
                </p>
                <div className="federated-mfa-actions">
                  <button
                    className="identity-button"
                    type="submit"
                    disabled={!!invalid}
                  >
                    Save MFA requirements
                  </button>
                  <button
                    type="button"
                    className="identity-button"
                    disabled={catalog.override === null}
                    onClick={() => {
                      if (
                        window.confirm(
                          "Revert MFA overrides to YAML? Affected sessions will be invalidated.",
                        )
                      )
                        void mutate("DELETE");
                    }}
                  >
                    Revert MFA to YAML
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
