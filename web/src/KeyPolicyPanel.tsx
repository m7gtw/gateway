import { configParameterCatalog } from "./parameterCatalog.ts";
import { useEffect, useRef, useState } from "react";
import { api, type Config } from "./api";
import { keyManagementAuthority } from "./keyMetadata";
import {
  keyPolicyDefinitions,
  keyPolicyViewAvailable,
  keySecurityError,
  readKeyPolicyState,
  type KeyPolicyState,
  type KeySecurity,
} from "./keyPolicyState";
import "./keyPolicy.css";
const denied = new WeakSet<Config>();
export function KeyPolicyPanel({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [state, setState] = useState<KeyPolicyState | null>(null),
    [draft, setDraft] = useState<KeySecurity | null>(null),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  const loadedScope = useRef("");
  const scope = keyManagementAuthority(config, csrf),
    current = useRef(scope),
    turn = useRef(0),
    abort = useRef<AbortController | null>(null);
  current.current = scope;
  const catalog = configParameterCatalog(config),
    d = keyPolicyDefinitions(catalog),
    allowed =
      keyPolicyViewAvailable(config.key_policy_view) &&
      config.admin_role === "admin" &&
      config.permissions?.includes("features:manage") &&
      !denied.has(config);
  async function load() {
    const n = ++turn.current,
      c = new AbortController();
    abort.current?.abort();
    abort.current = c;
    setBusy(true);
    setError("");
    try {
      const raw = await api<unknown>("/security/key-policy", {
        signal: c.signal,
      });
      if (n !== turn.current) return;
      const parsed = readKeyPolicyState(raw, catalog);
      if (!parsed)
        throw new Error(
          "Key policy metadata or response is unavailable; editor remains read only.",
        );
      loadedScope.current = scope;
      setState(parsed);
      setDraft(structuredClone(parsed.effective));
    } catch (e) {
      if (n !== turn.current || c.signal.aborted) return;
      const x = e as Error & { status?: number };
      if ([401, 403, 404].includes(x.status || 0)) {
        denied.add(config);
        setState(null);
        setDraft(null);
      }
      setError(x.message);
    } finally {
      if (n === turn.current) setBusy(false);
    }
  }
  useEffect(() => {
    setState(null);
    setDraft(null);
    void load();
    return () => {
      turn.current++;
      abort.current?.abort();
    };
  }, [scope]);
  function update(patch: Partial<KeySecurity>) {
    setDraft((old) => (old ? { ...old, ...patch } : null));
  }
  async function save(revert = false) {
    if (
      !state ||
      loadedScope.current !== scope ||
      !draft ||
      !allowed ||
      !state.access.write ||
      keySecurityError(draft, d)
    )
      return;
    const n = ++turn.current,
      s = scope,
      c = new AbortController();
    abort.current?.abort();
    abort.current = c;
    setBusy(true);
    setError("");
    try {
      await api(
        "/security/key-policy",
        {
          method: revert ? "DELETE" : "PUT",
          body: JSON.stringify({
            version: state.version,
            expected_base_fingerprint: state.base_fingerprint,
            ...(revert ? {} : draft),
          }),
          signal: c.signal,
        },
        csrf,
      );
      if (n !== turn.current || current.current !== s) return;
      await load();
    } catch (e) {
      if (n !== turn.current || c.signal.aborted) return;
      const x = e as Error & { status?: number };
      if ([401, 403, 404].includes(x.status || 0)) {
        denied.add(config);
        setDraft(null);
        setState(null);
      }
      setError(
        x.status === 409
          ? "Configuration changed. Your reviewed draft is preserved; reload policy to review the latest version before saving."
          : x.message,
      );
    } finally {
      if (n === turn.current) setBusy(false);
    }
  }
  const ro = loadedScope.current !== scope || !allowed || !state?.access.write;
  return (
    <section className="panel identity-form" aria-label="Managed key policy">
      <div className="panel-head">
        <h3>Managed key policy and lifecycle</h3>
        <button
          className="identity-button"
          disabled={busy}
          onClick={() => void load()}
        >
          Reload key policy
        </button>
      </div>
      <p>
        Prospective rules for managed creation, rotation and metadata repairs.
        Never remains available: the optional maximum applies only when an
        expiration was explicitly chosen. Existing traffic is not revoked by
        policy changes.
      </p>
      {error && <p role="alert">{error}</p>}
      {denied.has(config) && (
        <p>
          Access changed. Recheck permissions and reload the console to restore
          editing.
        </p>
      )}
      {state && (
        <p>
          Source: {state.source} · configuration version {state.version} · key
          policies{" "}
          {state.enabled.key_policies ? "enabled" : "disabled (staged)"} ·
          expiry warnings{" "}
          {state.enabled.key_expiry_warnings ? "enabled" : "disabled"}.{" "}
          {state.base_mismatch
            ? "YAML base changed; review and save explicitly before applying this override."
            : ""}
        </p>
      )}
      {draft && d && (
        <>
          <div className="key-policy-grid">
            <fieldset className="key-policy-fields" disabled={busy || ro}>
              <legend>Prospective issuance policy</legend>
              <label>
                Maximum lifetime for explicitly expiring credentials
                <input
                  aria-label="Maximum expiring key lifetime"
                  value={draft.key_policy.max_expiring_lifetime}
                  onChange={(e) =>
                    update({
                      key_policy: {
                        ...draft.key_policy,
                        max_expiring_lifetime: e.target.value,
                      },
                    })
                  }
                />
                <small>
                  Default {d.policy.default.max_expiring_lifetime}: no maximum.
                  Never does not become an expiry.
                </small>
              </label>
              <label className="checkbox-label">
                <input
                  type="checkbox"
                  checked={draft.key_policy.require_owner}
                  onChange={(e) =>
                    update({
                      key_policy: {
                        ...draft.key_policy,
                        require_owner: e.target.checked,
                      },
                    })
                  }
                />
                Require a key owner for new issuance
              </label>
              <label>
                Required static metadata tag names
                <input
                  aria-label="Required key metadata tags"
                  value={draft.key_policy.required_tags.join(",")}
                  onChange={(e) =>
                    update({
                      key_policy: {
                        ...draft.key_policy,
                        required_tags: e.target.value
                          ? e.target.value.split(",").map((x) => x.trim())
                          : [],
                      },
                    })
                  }
                />
                <small>
                  Comma-separated names. These are not request tags or routing
                  labels.
                </small>
              </label>
            </fieldset>
            <fieldset className="key-policy-fields" disabled={busy || ro}>
              <legend>Lifecycle worker</legend>
              <label>
                Worker interval
                <input
                  aria-label="Key lifecycle interval"
                  value={draft.key_lifecycle.interval}
                  onChange={(e) =>
                    update({
                      key_lifecycle: {
                        ...draft.key_lifecycle,
                        interval: e.target.value,
                      },
                    })
                  }
                />
                <small>
                  Default {d.lifecycle.interval.default};{" "}
                  {d.lifecycle.interval.minimum}–{d.lifecycle.interval.maximum}.
                </small>
              </label>
              <label>
                State operation timeout
                <input
                  aria-label="Key lifecycle state timeout"
                  value={draft.key_lifecycle.state_timeout}
                  onChange={(e) =>
                    update({
                      key_lifecycle: {
                        ...draft.key_lifecycle,
                        state_timeout: e.target.value,
                      },
                    })
                  }
                />
                <small>
                  Default {d.lifecycle.state_timeout.default};{" "}
                  {d.lifecycle.state_timeout.minimum}–
                  {d.lifecycle.state_timeout.maximum}.
                </small>
              </label>
              <label>
                Worker batch size
                <input
                  type="number"
                  aria-label="Key lifecycle batch size"
                  min={d.lifecycle.batch_size.minimum}
                  max={d.lifecycle.batch_size.maximum}
                  value={draft.key_lifecycle.batch_size}
                  onChange={(e) =>
                    update({
                      key_lifecycle: {
                        ...draft.key_lifecycle,
                        batch_size: Number(e.target.value),
                      },
                    })
                  }
                />
              </label>
              <label>
                Expiry warning thresholds
                <input
                  aria-label="Key expiry warning thresholds"
                  value={draft.key_lifecycle.warning_before.join(",")}
                  onChange={(e) =>
                    update({
                      key_lifecycle: {
                        ...draft.key_lifecycle,
                        warning_before: e.target.value
                          ? e.target.value.split(",").map((x) => x.trim())
                          : [],
                      },
                    })
                  }
                />
                <small>
                  Up to {d.lifecycle.warning_before.maximum_items} durations; 0s
                  means an expired notice. No key secret is delivered.
                </small>
              </label>
            </fieldset>
          </div>
          {keySecurityError(draft, d) && (
            <p role="status">{keySecurityError(draft, d)}</p>
          )}
          <div className="key-policy-actions">
            <button
              className="identity-button primary"
              disabled={busy || ro || !!keySecurityError(draft, d)}
              onClick={() => void save()}
            >
              Save key policy
            </button>
            <button
              className="identity-button"
              disabled={busy || ro || !state?.override}
              onClick={() => void save(true)}
            >
              Revert key policy to YAML
            </button>
            {ro && <span>Read only</span>}
          </div>
        </>
      )}
      {!draft && !error && <p role="status">Loading key policy…</p>}
    </section>
  );
}
