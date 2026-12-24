import { Modal } from "./Modal";
import { PageTitle } from "./PageTitle";
import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import {
  validUsageTagSnapshot,
  type UsageTagSnapshot,
  type UsageTagPolicy,
} from "./usageTags";
import "./usageTags.css";
export function UsageTagsPage({
  config,
  csrf,
}: {
  config: Config | null;
  csrf: string;
}) {
  const [snapshot, setSnapshot] = useState<UsageTagSnapshot | null>(null);
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [reload, setReload] = useState(0);
  const active = useRef<AbortController | null>(null);
  const enabled =
    config?.admin_role === "admin" &&
    !!config.features.usage_tags &&
    can(config, "usage_tags:manage");
  const writable = enabled && !!config?.features.usage_tag_management;
  useEffect(() => {
    active.current?.abort();
    const controller = new AbortController();
    active.current = controller;
    setSnapshot(null);
    setError("");
    if (!enabled) return () => controller.abort();
    setBusy(true);
    void api<UsageTagSnapshot>("/usage-tags", { signal: controller.signal })
      .then((value) => {
        if (!validUsageTagSnapshot(value))
          throw new Error("Invalid tag policy response");
        if (!controller.signal.aborted) {
          setSnapshot(value);
          setDraft(JSON.stringify(value.effective, null, 2));
        }
      })
      .catch((cause) => {
        if (!controller.signal.aborted) setError(cause.message);
      })
      .finally(() => {
        if (!controller.signal.aborted) setBusy(false);
      });
    return () => controller.abort();
  }, [enabled, reload, config?.version]);
  async function save(revert = false) {
    if (!snapshot) return;
    setError("");
    let policy: UsageTagPolicy | undefined;
    if (!revert)
      try {
        policy = JSON.parse(draft);
        if (
          !policy ||
          typeof policy !== "object" ||
          !policy.allowed_values ||
          typeof policy.allowed_values !== "object" ||
          Array.isArray(policy.allowed_values)
        )
          throw new Error();
      } catch {
        setError(
          "Policy requires a JSON object with an allowed_values object.",
        );
        return;
      }
    const controller = active.current!;
    setBusy(true);
    try {
      const value = await api<UsageTagSnapshot>(
        "/usage-tags",
        {
          method: revert ? "DELETE" : "PUT",
          signal: controller.signal,
          body: revert
            ? JSON.stringify({
                version: snapshot.version,
                expected_base_fingerprint: snapshot.base_fingerprint,
              })
            : `${JSON.stringify({ version: snapshot.version, expected_base_fingerprint: snapshot.base_fingerprint }).slice(0, -1)},"policy":${draft}}`,
        },
        csrf,
      );
      if (!validUsageTagSnapshot(value))
        throw new Error("Invalid tag policy response");
      if (!controller.signal.aborted) {
        setSnapshot(value);
        setEditing(false);
        setDraft(JSON.stringify(value.effective, null, 2));
      }
    } catch (cause) {
      if (!controller.signal.aborted) setError((cause as Error).message);
    } finally {
      if (!controller.signal.aborted) setBusy(false);
    }
  }
  function editPolicy() {
    if (!snapshot) return;
    setDraft(JSON.stringify(snapshot.effective, null, 2));
    setEditing(true);
  }

  return (
    <div className="usage-tags-page usage-tag-admin">
      <div className="page-heading">
        <PageTitle title="Usage tags">
          Define the labels clients can use for request attribution. Labels are
          client declarations and must never carry secrets or drive billing or
          access decisions.
        </PageTitle>
        {enabled && !snapshot && !busy && error && (
          <button className="primary" onClick={() => setReload((v) => v + 1)}>
            Refresh tag policy
          </button>
        )}
        {writable && snapshot && (
          <button className="primary" onClick={editPolicy} disabled={busy}>
            Edit tag policy
          </button>
        )}
      </div>
      {!enabled && (
        <p>
          {config?.features.usage_tags
            ? "Global administrator access required"
            : "Usage tags are disabled"}
        </p>
      )}
      {!(enabled && snapshot && writable && editing) && error && (
        <p role="alert" className="insight-error">
          Tag policy unavailable: {error}
        </p>
      )}
      {enabled && !snapshot && busy && (
        <p role="status">Loading tag taxonomy…</p>
      )}
      {enabled && snapshot && (
        <>
          {writable && editing && (
            <Modal
              title="Edit tag policy"
              onClose={() => setEditing(false)}
              busy={busy}
            >
              {error && (
                <p role="alert" className="identity-message">
                  {error}
                </p>
              )}
              <section className="usage-tag-policy">
                <form
                  onSubmit={(e) => {
                    e.preventDefault();
                    void save();
                  }}
                >
                  <div className="field-with-help">
                    <label>
                      Allowed values policy JSON
                      <textarea
                        aria-label="Allowed values policy JSON"
                        rows={8}
                        autoFocus
                        value={draft}
                        onChange={(e) => setDraft(e.target.value)}
                        disabled={!writable || busy}
                        spellCheck={false}
                      />
                    </label>
                    <Help>
                      Up to 16 names, 32 unique values each, 1–64 ASCII slug
                      characters; policy JSON up to 16 KiB. An empty
                      allowed_values object accepts no nonempty request tags.
                      Optional defaults_by_team, defaults_by_model and
                      defaults_by_key map IDs to 1–8 permitted labels per scope.
                      Values apply in team, model, key, then client order.
                      Scoped defaults require usage_tag_scoped_defaults. The
                      usage_tag_defaults flag controls application, while
                      disabled defaults stay editable. An empty request object
                      keeps defaults. For example:
                      <code>
                        {
                          '{"allowed_values":{"environment":["production"]},"defaults_by_team":{"team_id":{"environment":"production"}}}'
                        }
                      </code>
                    </Help>
                  </div>

                  <div className="usage-tag-actions">
                    <button
                      type="button"
                      className="identity-button"
                      onClick={() => setEditing(false)}
                      disabled={busy}
                    >
                      Cancel
                    </button>
                    <button className="primary" disabled={busy} type="submit">
                      Save tag policy
                    </button>
                    <button
                      className="identity-button"
                      disabled={busy || snapshot.source !== "console"}
                      type="button"
                      onClick={() => {
                        if (
                          window.confirm(
                            "Restore the YAML tag taxonomy? Historical events stay unchanged.",
                          )
                        )
                          void save(true);
                      }}
                    >
                      Revert tag policy to YAML
                    </button>
                  </div>
                </form>
              </section>
            </Modal>
          )}
          <section
            className="panel usage-tag-policy"
            data-records
            aria-label="Allowed request labels"
          >
            <h2>Allowed request labels</h2>
            {Object.keys(snapshot.effective.allowed_values).length ? (
              <div className="usage-tag-table">
                <table>
                  <thead>
                    <tr>
                      <th scope="col">Tag</th>
                      <th scope="col">Allowed values</th>
                      <th scope="col">Status</th>
                    </tr>
                  </thead>
                  <tbody>
                    {Object.entries(snapshot.effective.allowed_values).map(
                      ([name, values]) => (
                        <tr key={name}>
                          <td>
                            <strong>{name}</strong>
                            <small>{values.length} values</small>
                          </td>
                          <td>
                            {values.length <= 3 ? (
                              values.join(", ")
                            ) : (
                              <details className="feature-group">
                                <summary>
                                  {values.slice(0, 2).join(", ")} +
                                  {values.length - 2} more
                                </summary>
                                <p>{values.join(", ")}</p>
                              </details>
                            )}
                          </td>
                          <td>
                            <span className="status-on">Allowed</span>
                          </td>
                        </tr>
                      ),
                    )}
                  </tbody>
                </table>
              </div>
            ) : (
              <p>No request labels are configured.</p>
            )}
          </section>
          <details className="feature-group panel usage-tag-policy">
            <summary>Tag policy and request metadata</summary>
            <div className="usage-tag-facts">
              <span>Source: {snapshot.source}</span>
              <span>Global configuration v{snapshot.version}</span>
              <span>
                Team defaults:{" "}
                {config?.features.usage_tag_defaults ? "Enabled" : "Disabled"}
              </span>
              <span>
                {Object.keys(snapshot.effective.defaults_by_team ?? {}).length}{" "}
                / 128 team defaults
              </span>
              <span>
                Model and key defaults:{" "}
                {config?.features.usage_tag_scoped_defaults
                  ? "Enabled"
                  : "Disabled"}{" "}
                ·{" "}
                {Object.keys(snapshot.effective.defaults_by_model ?? {}).length}{" "}
                / 128 models ·{" "}
                {Object.keys(snapshot.effective.defaults_by_key ?? {}).length} /
                256 keys
              </span>
              <span>
                {Object.keys(snapshot.effective.allowed_values).length} / 16
                names
              </span>
            </div>
            <button
              className="identity-button"
              disabled={busy}
              onClick={() => setReload((v) => v + 1)}
            >
              Refresh tag policy
            </button>
            <details className="feature-group">
              <summary>Effective policy JSON</summary>
              <pre aria-label="Effective tag policy JSON">
                {JSON.stringify(snapshot.effective, null, 2)}
              </pre>
            </details>
            {!writable && <p>The usage_tag_management feature is disabled.</p>}
            <h3 aria-label="Explicit request metadata">
              Explicit request metadata
              <Help>
                <span className="help-paragraph">
                  One header, up to eight pairs and 2 KiB. Unknown labels are
                  rejected after authentication and admission. The gateway never
                  forwards this header to a provider or includes it in trace
                  attributes, metric labels or cache identity.
                </span>
                <span className="help-paragraph">
                  Historical tags remain stored when capture is disabled, while
                  API/UI/CSV projections hide them. Exact filters can query
                  retired permitted values while the feature is active.
                </span>
              </Help>
            </h3>
            <pre>{'X-Gateway-Tags: {"environment":"production"}'}</pre>
          </details>
        </>
      )}
    </div>
  );
}
