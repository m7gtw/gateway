import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { Copy, X } from "lucide-react";
import {
  api,
  time,
  type KeyCredentialHistory,
  type KeyRotation,
  type ManagedKey,
  type Config,
} from "./api";
import { KeyExpiryFields } from "./KeyExpiryFields";
import { keyExpiryInput, neverKeyExpiry } from "./keyExpiry";
import { keyPolicyViewAvailable } from "./keyPolicyState";
import { keyManagementAuthority } from "./keyMetadata";
import { KeyRotationSchedulePanel } from "./KeyRotationSchedulePanel";

const deniedRotationSnapshots = new WeakSet<Config>();
export function KeyRotationPanel({
  identity,
  config,
  csrf,
  canManage,
  onClose,
  onChanged,
}: {
  identity: ManagedKey;
  config: Config;
  csrf: string;
  canManage: boolean;
  onClose: () => void;
  onChanged: () => Promise<void>;
}) {
  const policyViewValid = keyPolicyViewAvailable(config.key_policy_view);
  const canRotate = canManage && !deniedRotationSnapshots.has(config);
  const [history, setHistory] = useState<KeyCredentialHistory | null>(null);
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");
  const [secret, setSecret] = useState("");
  const [overlap, setOverlap] = useState(900);
  const [expiry, setExpiry] = useState(neverKeyExpiry);
  const path = "/keys/" + encodeURIComponent(identity.id);
  const signature =
    keyManagementAuthority(config, csrf) + identity.id + canRotate;
  const current = useRef(signature);
  current.current = signature;
  const loadedScope = useRef("");
  const turn = useRef(0),
    abort = useRef<AbortController | null>(null);

  const active = history?.items.some(
    (c) => c.version === history.version && c.status === "active",
  );
  const pending = history?.items.some(
    (c) =>
      c.version !== history.version &&
      ["active", "retiring"].includes(c.status),
  );
  async function load(append = false, n = turn.current, signal?: AbortSignal) {
    const query =
      append && history?.next_before_version !== undefined
        ? "?before_version=" + history.next_before_version
        : "";
    const result = await api<KeyCredentialHistory>(
      path + "/credentials" + query,
      { signal },
    );
    if (n !== turn.current) return;
    loadedScope.current = signature;
    setHistory((previous) =>
      append && previous?.version === result.version
        ? { ...result, items: [...previous.items, ...result.items] }
        : result,
    );
  }
  useEffect(() => {
    const n = ++turn.current,
      c = new AbortController();
    abort.current?.abort();
    abort.current = c;
    setHistory(null);
    setSecret("");
    setMessage("");
    setExpiry(neverKeyExpiry());
    void load(false, n, c.signal).catch((error) => {
      if (n === turn.current && !c.signal.aborted) {
        if ([401, 403, 404].includes(error.status)) {
          deniedRotationSnapshots.add(config);
          setHistory(null);
          setSecret("");
        }
        setMessage(error.message);
      }
    });
    return () => {
      turn.current++;
      c.abort();
    };
  }, [signature]);
  async function rotate() {
    if (
      !history ||
      loadedScope.current !== signature ||
      !canRotate ||
      keyExpiryInput(expiry) === null ||
      (!policyViewValid && expiry.mode !== "never")
    )
      return;
    const n = ++turn.current,
      scope = signature,
      c = new AbortController();
    abort.current?.abort();
    abort.current = c;
    setBusy(true);
    setMessage("");
    setSecret("");
    try {
      const result = await api<{ rotation: KeyRotation; secret: string }>(
        path + "/rotate",
        {
          method: "POST",
          signal: c.signal,
          body: JSON.stringify({
            version: history.version,
            overlap_seconds: overlap,
            ...keyExpiryInput(expiry),
          }),
        },
        csrf,
      );
      if (n !== turn.current || current.current !== scope) return;
      setSecret(result.secret);
      await load(false, n, c.signal);
      await onChanged();
    } catch (error) {
      if (n !== turn.current || c.signal.aborted) return;
      if (
        [401, 403, 404].includes(
          (error as Error & { status?: number }).status || 0,
        )
      ) {
        deniedRotationSnapshots.add(config);
        setHistory(null);
      }
      setSecret("");
      setMessage((error as Error).message);
      await load(false, n, c.signal).catch(() => {});
    } finally {
      if (n === turn.current) setBusy(false);
    }
  }
  async function retire(credentialID: string) {
    if (
      !history ||
      loadedScope.current !== signature ||
      !canRotate ||
      !window.confirm(
        "Retire this previous credential now? Its requests will be denied immediately.",
      )
    )
      return;
    const n = ++turn.current,
      scope = signature,
      c = new AbortController();
    abort.current?.abort();
    abort.current = c;
    setBusy(true);
    setMessage("");
    try {
      await api(
        path + "/credentials/" + encodeURIComponent(credentialID) + "/retire",
        {
          method: "POST",
          body: JSON.stringify({ version: history.version }),
          signal: c.signal,
        },
        csrf,
      );
      if (n !== turn.current || current.current !== scope) return;
      await load(false, n, c.signal);
    } catch (error) {
      if (n !== turn.current || c.signal.aborted) return;
      if (
        [401, 403, 404].includes(
          (error as Error & { status?: number }).status || 0,
        )
      ) {
        deniedRotationSnapshots.add(config);
        setHistory(null);
        setSecret("");
      }
      setMessage((error as Error).message);
    } finally {
      if (n === turn.current) setBusy(false);
    }
  }
  return (
    <section className="panel identity-form" aria-label="Credential rotation">
      <div className="panel-head">
        <div>
          <h2 aria-label={`Credentials · ${identity.alias || identity.id}`}>
            Credentials · {identity.alias || identity.id}
            <Help>
              Stable key identity, scopes and team. Secrets are returned once;
              history contains metadata only.
            </Help>
          </h2>
        </div>
        <button
          className="icon-button"
          aria-label="Close credentials"
          onClick={onClose}
        >
          <X size={17} />
        </button>
      </div>
      {deniedRotationSnapshots.has(config) && (
        <p>
          Access changed. Recheck permissions and reload the console to restore
          editing.
        </p>
      )}
      {message && (
        <div className="identity-message" role="alert">
          {message}
        </div>
      )}
      {secret && (
        <div className="panel secret-once" role="alert">
          <strong>Copy the rotated credential now</strong>
          <p>
            The previous credential stops at its retirement deadline or its
            earlier expiry. Update your application during the overlap.
          </p>
          <code>{secret}</code>
          <button
            className="identity-button"
            onClick={() => void navigator.clipboard.writeText(secret)}
          >
            <Copy size={15} /> Copy rotated key
          </button>
        </div>
      )}
      {history && canRotate && (
        <>
          <div className="identity-grid">
            <label>
              Overlap with previous credential
              <select
                value={overlap}
                onChange={(event) => setOverlap(Number(event.target.value))}
              >
                <option value={0}>None · retire immediately</option>
                <option value={300}>5 minutes</option>
                <option value={900}>15 minutes</option>
                <option value={3600}>1 hour</option>
                <option value={86400}>24 hours</option>
              </select>
            </label>
            <KeyExpiryFields
              value={expiry}
              onChange={setExpiry}
              disabled={busy}
              extendedAvailable={policyViewValid}
              prefix="New credential"
            />
          </div>
          {pending && (
            <p role="status">
              A previous credential is still active. Retire it or wait for its
              overlap to end before rotating again.
            </p>
          )}
          <button
            className="identity-button primary"
            disabled={
              busy ||
              loadedScope.current !== signature ||
              !active ||
              pending ||
              keyExpiryInput(expiry) === null
            }
            onClick={() => void rotate()}
          >
            {busy ? "Working…" : "Rotate credential"}
          </button>
        </>
      )}
      {!history && !message && <p role="status">Loading credential history…</p>}
      {config.key_policy_view && (
        <KeyRotationSchedulePanel
          identity={identity}
          config={config}
          csrf={csrf}
          onChanged={onChanged}
        />
      )}
      {history && (
        <>
          <p className="muted">
            Current generation: {history.version}
            <Help>
              Expiry and retirement use the database clock. Revoking or deleting
              the key disables all generations.
            </Help>
          </p>
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>Generation / ID</th>
                  <th>Status</th>
                  <th>Created</th>
                  <th>Expires</th>
                  <th>Retires</th>
                  <th>Replaces</th>
                  {canRotate && <th>Action</th>}
                </tr>
              </thead>
              <tbody>
                {history.items.map((credential) => (
                  <tr key={credential.id}>
                    <td>
                      {credential.version}
                      <small>{credential.id}</small>
                    </td>
                    <td>{credential.status}</td>
                    <td>
                      {time(credential.created_at)}
                      <small>
                        {credential.request_id || "Initial credential"}
                      </small>
                    </td>
                    <td>
                      {credential.expires_at
                        ? time(credential.expires_at)
                        : "No expiry"}
                    </td>
                    <td>
                      {credential.retire_at ? time(credential.retire_at) : "—"}
                    </td>
                    <td>{credential.replaces_id || "Initial credential"}</td>
                    {canRotate && (
                      <td>
                        {credential.version !== history.version &&
                          ["active", "retiring"].includes(
                            credential.status,
                          ) && (
                            <button
                              className="identity-link"
                              disabled={busy}
                              onClick={() => void retire(credential.id)}
                            >
                              Retire now
                            </button>
                          )}
                      </td>
                    )}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          {history.has_more && (
            <button
              className="identity-button"
              disabled={busy}
              onClick={() =>
                void load(true).catch((error) => setMessage(error.message))
              }
            >
              Older credentials
            </button>
          )}
        </>
      )}
    </section>
  );
}
