import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { keyPolicyViewAvailable } from "./keyPolicyState";
import { api, type Config, type ManagedKey } from "./api";
import {
  keyManagementAuthority,
  keyTagsDraft,
  parseKeyTagsDraft,
  readKeyTags,
  type KeyTagsState,
} from "./keyMetadata";
import "./keyPolicy.css";
const denied = new WeakSet<Config>();
export function KeyTagsPanel({
  identity,
  config,
  csrf,
  onClose,
  onChanged,
}: {
  identity: ManagedKey;
  config: Config;
  csrf: string;
  onClose: () => void;
  onChanged: () => Promise<void>;
}) {
  const [state, setState] = useState<KeyTagsState | null>(null),
    [draft, setDraft] = useState(""),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  const signature = keyManagementAuthority(config, csrf) + identity.id;
  const turn = useRef(0),
    abort = useRef<AbortController | null>(null);
  const loadedScope = useRef("");
  const current = useRef(signature);
  current.current = signature;
  const path = `/keys/${encodeURIComponent(identity.id)}/tags`;
  const writable =
    keyPolicyViewAvailable(config.key_policy_view) &&
    loadedScope.current === signature &&
    state?.access.write &&
    config.features.key_metadata_tags &&
    !denied.has(config);
  useEffect(() => {
    const n = ++turn.current,
      c = new AbortController();
    abort.current?.abort();
    abort.current = c;
    setState(null);
    setDraft("");
    setError("");
    setBusy(true);
    api<unknown>(path, { signal: c.signal })
      .then((raw) => {
        if (n !== turn.current) return;
        const parsed = readKeyTags(raw, identity.id);
        if (!parsed)
          throw new Error("Key tag response is unavailable or inconsistent");
        loadedScope.current = signature;
        setState(parsed);
        setDraft(keyTagsDraft(parsed.tags));
      })
      .catch((e) => {
        if (n !== turn.current || c.signal.aborted) return;
        if ([401, 403, 404].includes(e.status)) denied.add(config);
        setError(e.message);
      })
      .finally(() => {
        if (n === turn.current) setBusy(false);
      });
    return () => {
      turn.current++;
      c.abort();
    };
  }, [signature]);
  async function save() {
    const tags = parseKeyTagsDraft(draft);
    if (!state || !writable || tags === null) return;
    const n = ++turn.current,
      s = signature,
      c = new AbortController();
    abort.current?.abort();
    abort.current = c;
    setBusy(true);
    setError("");
    try {
      const raw = await api<unknown>(
        path,
        {
          method: "PUT",
          body: JSON.stringify({ version: state.version, tags }),
          signal: c.signal,
        },
        csrf,
      );
      if (n !== turn.current || current.current !== s) return;
      const parsed = readKeyTags(raw, identity.id);
      if (!parsed)
        throw new Error(
          "Updated key tags could not be verified; reload the console",
        );
      loadedScope.current = signature;
      setState(parsed);
      setDraft(keyTagsDraft(parsed.tags));
      await onChanged();
    } catch (e) {
      if (n !== turn.current || c.signal.aborted) return;
      const x = e as Error & { status?: number };
      if ([401, 403, 404].includes(x.status || 0)) {
        denied.add(config);
        setState(null);
        setDraft("");
      }
      setError(x.message);
    } finally {
      if (n === turn.current) setBusy(false);
    }
  }
  return (
    <section className="panel identity-form" aria-label="Key metadata tags">
      <div className="panel-head">
        <h3 aria-label={`Metadata tags · ${identity.alias || identity.id}`}>
          Metadata tags · {identity.alias || identity.id}
          <Help>
            Static key metadata only. These tags are not request tags, routing
            conditions or permissions.
          </Help>
        </h3>
        <button className="identity-button" onClick={onClose}>
          Close metadata tags
        </button>
      </div>

      {error && <p role="alert">{error}</p>}
      {denied.has(config) && (
        <p>
          Access changed. Recheck permissions and reload the console to restore
          editing.
        </p>
      )}
      {state && (
        <>
          <fieldset className="key-policy-fields">
            <div className="field-with-help">
              <label>
                Key metadata tags
                <textarea
                  disabled={busy || !writable}
                  aria-label="Key metadata tags"
                  value={draft}
                  onChange={(e) => setDraft(e.target.value)}
                  rows={5}
                />
              </label>
              <Help>
                One name=value per line, up to 16 slug pairs. Empty clears tags
                when authorized.
              </Help>
            </div>
          </fieldset>
          <div className="key-policy-actions">
            <small>tags version {state.version}</small>
            <button
              className="identity-button primary"
              disabled={busy || !writable || parseKeyTagsDraft(draft) === null}
              onClick={() => void save()}
            >
              Save metadata tags
            </button>
            {!writable && <span>Read only</span>}
          </div>
        </>
      )}
      {!state && !error && <p role="status">Loading metadata…</p>}
    </section>
  );
}
