import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config, type ManagedKey } from "./api";
import {
  parseSourceCIDRDraft,
  readKeySourcePolicy,
  type KeySourcePolicy,
} from "./keySourcePolicy";
import "./KeySourceCIDRPanel.css";

// A safe GET or remount cannot renew a known-denied management grant.
const deniedSourceSnapshots = new WeakSet<Config>();
const deniedSourceMessage =
  "Editing stays disabled after denied access. Reload the console to recheck permissions; previous drafts were discarded.";

export function SourceCIDRField({
  value,
  onChange,
  disabled = false,
  id = "source-cidrs",
}: {
  value: string;
  onChange: (v: string) => void;
  disabled?: boolean;
  id?: string;
}) {
  return (
    <div className="key-source-field">
      <div>
        <label htmlFor={id}>Allowed source CIDRs</label>
        <Help>
          <span id={`${id}-help`}>
            One IPv4 or IPv6 CIDR per line, up to 64. Host bits are masked;
            equivalent duplicates are refused. Empty means no source
            restriction. Models, routes and team ceilings still apply.
          </span>
        </Help>
      </div>
      <textarea
        id={id}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        disabled={disabled}
        rows={4}
        spellCheck={false}
        aria-describedby={`${id}-help`}
      />
      {parseSourceCIDRDraft(value) === null && (
        <p role="alert">
          Enter up to 64 unique literal CIDRs. Addresses without a prefix, DNS,
          ports, zones and mapped IPv6 are refused.
        </p>
      )}
    </div>
  );
}

export function KeySourceCIDRPanel({
  identity,
  config,
  csrf,
  onChanged,
  onClose,
}: {
  identity: ManagedKey;
  config: Config;
  csrf: string;
  onChanged: () => Promise<void>;
  onClose: () => void;
}) {
  const read =
    config.features.identity_management === true && can(config, "keys:read");
  const manage =
    read &&
    config.can_manage_keys &&
    can(config, "keys:manage") &&
    (config.admin_role === "admin" ||
      (config.admin_role === "team_admin" &&
        (!config.admin_team_ids ||
          config.admin_team_ids.includes(identity.team))));
  // WHATWG URLs normalize dot-only path segments before sending a request.
  // These existing declarative IDs use only the already-authorized startup view.
  const snapshotOnly =
    identity.source === "yaml" && (identity.id === "." || identity.id === "..");
  const declaration = snapshotOnly
    ? config.keys.find((key) => key.id === identity.id)
    : undefined;
  const snapshot =
    snapshotOnly && declaration
      ? readKeySourcePolicy({
          id: declaration.id,
          source: "yaml",
          allowed_source_cidrs: declaration.allowed_source_cidrs,
          version: 0,
          enabled: config.features.source_ip_controls === true,
        })
      : null;
  const access = JSON.stringify([
    identity.id,
    identity.team,
    snapshotOnly,
    snapshot,
    config.admin_user_id,
    config.admin_role,
    [...config.permissions].sort(),
    [...(config.viewer_team_ids || [])].sort(),
    [...(config.admin_team_ids || [])].sort(),
    config.features.identity_management,
    config.features.source_ip_controls,
    csrf,
    read,
    manage,
  ]);
  const latest = useRef(access);
  latest.current = access;
  const generation = useRef(0),
    active = useRef<AbortController | null>(null);
  const [loaded, setLoaded] = useState<{
      access: string;
      value: KeySourcePolicy;
    } | null>(null),
    [draft, setDraft] = useState<{
      access: string;
      value: string;
      version: number;
    } | null>(null),
    [busy, setBusy] = useState(false),
    [error, setError] = useState(""),
    [reload, setReload] = useState(0),
    [conflict, setConflict] = useState(false),
    [conflictReload, setConflictReload] = useState(-1),
    [denied, setDenied] = useState<Config | null>(null);
  const data = read && loaded?.access === access ? loaded.value : null,
    current = draft?.access === access ? draft : null,
    editable =
      manage &&
      denied !== config &&
      !deniedSourceSnapshots.has(config) &&
      data?.source === "console";
  const stale = !!data && !!current && data.version !== current.version;
  const path = `/keys/${encodeURIComponent(identity.id)}/source-cidrs`;
  useEffect(() => {
    const id = ++generation.current,
      controller = new AbortController();
    active.current?.abort();
    active.current = controller;
    setLoaded(null);
    setError("");
    setDraft((d) => (d?.access === access && manage ? d : null));
    setBusy(read);
    const valid = () =>
      !controller.signal.aborted &&
      generation.current === id &&
      latest.current === access;
    if (read && snapshotOnly) {
      if (snapshot) setLoaded({ access, value: snapshot });
      else
        setError(
          "Declared source policy is unavailable in this console snapshot.",
        );
      setDraft(null);
      setBusy(false);
    } else if (read)
      void api<unknown>(path, { signal: controller.signal })
        .then((raw) => {
          const v = readKeySourcePolicy(raw);
          if (!v || v.id !== identity.id) throw Error();
          if (valid()) {
            setLoaded({ access, value: v });
            if (!current) setConflict(false);
          }
        })
        .catch((e: unknown) => {
          if (!valid()) return;
          if (
            [401, 403, 404].includes((e as { status?: number })?.status || 0)
          ) {
            setDraft(null);
            deniedSourceSnapshots.add(config);
            setDenied(config);
          }
          setError(
            deniedSourceSnapshots.has(config)
              ? deniedSourceMessage
              : "Source policy is unavailable. Reload after service recovery.",
          );
        })
        .finally(() => {
          if (valid()) setBusy(false);
        });
    return () => {
      generation.current++;
      controller.abort();
    };
  }, [access, reload, path, read, manage, snapshotOnly]);
  async function save() {
    if (!editable || !data || busy || stale || conflict) return;
    const text = current?.value ?? data.allowed_source_cidrs.join("\n"),
      values = parseSourceCIDRDraft(text);
    if (!values) return;
    const id = ++generation.current,
      controller = new AbortController();
    active.current?.abort();
    active.current = controller;
    const valid = () =>
      !controller.signal.aborted &&
      generation.current === id &&
      latest.current === access;
    setBusy(true);
    setError("");
    setDraft(current ?? { access, value: text, version: data.version });
    try {
      const raw = await api<unknown>(
        path,
        {
          method: "PUT",
          signal: controller.signal,
          body: JSON.stringify({
            version: current?.version ?? data.version,
            allowed_source_cidrs: values,
          }),
        },
        csrf,
      );
      const v = readKeySourcePolicy(raw);
      if (!v || v.id !== identity.id || v.source !== "console") throw Error();
      if (!valid()) return;
      setLoaded({ access, value: v });
      setDraft(null);
      await onChanged();
    } catch (e: unknown) {
      if (!valid()) return;
      const status = (e as { status?: number })?.status;
      if (status === 409) {
        setConflict(true);
        setConflictReload(reload);
        setError(
          "Source policy changed. Your draft and original version are preserved. Reload and explicitly review before saving.",
        );
      } else {
        if ([401, 403, 404].includes(status || 0)) {
          setDraft(null);
          deniedSourceSnapshots.add(config);
          setDenied(config);
        }
        setLoaded(null);
        setError(
          deniedSourceSnapshots.has(config)
            ? deniedSourceMessage
            : "Update outcome unavailable. Reload the current policy before trying again.",
        );
      }
    } finally {
      if (valid()) setBusy(false);
    }
  }
  if (!read) return null;
  return (
    <section
      className="panel key-source-panel"
      aria-label="Key source restrictions"
    >
      <div className="panel-head">
        <div>
          <h2
            aria-label={`Source restrictions · ${identity.alias || identity.id}`}
          >
            {`Source restrictions · ${identity.alias || identity.id}`}
            <Help>
              This policy limits the key only. It does not define a team
              perimeter or grant another permission.
            </Help>
          </h2>
        </div>
        <div className="key-source-panel__actions">
          {!snapshotOnly && (
            <button
              type="button"
              className="identity-button"
              disabled={busy}
              onClick={() => setReload((n) => n + 1)}
            >
              Reload source restrictions
            </button>
          )}
          <button type="button" className="identity-button" onClick={onClose}>
            Close source restrictions
          </button>
        </div>
      </div>
      {error && <p role="alert">{error}</p>}
      {!error && deniedSourceSnapshots.has(config) && (
        <p role="status">{deniedSourceMessage}</p>
      )}
      {snapshotOnly && (
        <p>
          Declared startup snapshot. Reload the console after a rollout to
          refresh it.
        </p>
      )}
      {data && (
        <>
          <p>
            {`${data.enabled ? "Enforcement enabled" : "Enforcement disabled; policy is staged"} · ${data.source} · version ${data.version}`}
          </p>
          {editable ? (
            <>
              <SourceCIDRField
                value={current?.value ?? data.allowed_source_cidrs.join("\n")}
                disabled={busy}
                id="edit-key-source-cidrs"
                onChange={(value) =>
                  setDraft({
                    access,
                    value,
                    version: current?.version ?? data.version,
                  })
                }
              />
              {stale && (
                <p role="status">
                  {`Draft version ${current!.version}; current version ${data.version}. Review before keeping this draft.`}
                </p>
              )}
              <div className="key-source-panel__actions">
                <button
                  className="identity-button primary"
                  disabled={
                    busy ||
                    stale ||
                    conflict ||
                    parseSourceCIDRDraft(
                      current?.value ?? data.allowed_source_cidrs.join("\n"),
                    ) === null
                  }
                  onClick={() => void save()}
                >
                  Save source restrictions
                </button>
                {(stale || (conflict && reload > conflictReload)) && (
                  <button
                    className="identity-button"
                    onClick={() => {
                      setDraft({
                        access,
                        value:
                          current?.value ??
                          data.allowed_source_cidrs.join("\n"),
                        version: data.version,
                      });
                      setConflict(false);
                      setError("");
                    }}
                  >
                    Keep draft with reviewed source version
                  </button>
                )}
              </div>
            </>
          ) : (
            <p>
              {data.allowed_source_cidrs.length
                ? data.allowed_source_cidrs.join(", ")
                : "No source restriction"}
              {data.source === "yaml" ? " ·managed in YAML" : " ·read only"}
            </p>
          )}
        </>
      )}
    </section>
  );
}
