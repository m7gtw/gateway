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
        setDraft(JSON.stringify(value.effective, null, 2));
      }
    } catch (cause) {
      if (!controller.signal.aborted) setError((cause as Error).message);
    } finally {
      if (!controller.signal.aborted) setBusy(false);
    }
  }
  return (
    <div className="usage-tags-page">
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">GOVERNANCE / USAGE METADATA</div>
          <h1>Usage tags</h1>
          <p>
            Define a finite taxonomy for request attribution, with no change to
            authorization or provider payloads.
          </p>
        </div>
      </div>
      {!enabled ? (
        <section className="panel">
          <h2>
            {config?.features.usage_tags
              ? "Global administrator access required"
              : "Usage tags are disabled"}
          </h2>
          <p>
            Taxonomy management is separate from authorized historical usage
            filters.
          </p>
        </section>
      ) : (
        <section className="panel usage-tag-policy">
          <header>
            <h2>Allowed request labels</h2>
            <button
              className="identity-button"
              disabled={busy}
              onClick={() => setReload((v) => v + 1)}
            >
              Refresh tag policy
            </button>
          </header>
          <p>
            Clients may declare permitted values; tags do not prove their
            origin. Never use these labels for billing, access decisions, or
            secrets.
          </p>
          {snapshot && (
            <>
              <div className="usage-tag-facts">
                <span>Source: {snapshot.source}</span>
                <span>Global configuration v{snapshot.version}</span>
                <span>
                  Team defaults:{" "}
                  {config?.features.usage_tag_defaults ? "Enabled" : "Disabled"}
                </span>
                <span>
                  {
                    Object.keys(snapshot.effective.defaults_by_team ?? {})
                      .length
                  }{" "}
                  / 128 team defaults
                </span>
                <span>
                  Model and key defaults:{" "}
                  {config?.features.usage_tag_scoped_defaults
                    ? "Enabled"
                    : "Disabled"}{" "}
                  ·{" "}
                  {
                    Object.keys(snapshot.effective.defaults_by_model ?? {})
                      .length
                  }{" "}
                  / 128 models ·{" "}
                  {Object.keys(snapshot.effective.defaults_by_key ?? {}).length}{" "}
                  / 256 keys
                </span>
                <span>
                  {Object.keys(snapshot.effective.allowed_values).length} / 16
                  names
                </span>
              </div>
              <form
                onSubmit={(e) => {
                  e.preventDefault();
                  void save();
                }}
              >
                <label>
                  Allowed values policy JSON
                  <textarea
                    aria-label="Allowed values policy JSON"
                    rows={12}
                    value={draft}
                    onChange={(e) => setDraft(e.target.value)}
                    disabled={!writable || busy}
                    spellCheck={false}
                  />
                </label>
                <p>
                  Up to 16 names, 32 unique values each, 1–64 ASCII slug
                  characters; policy JSON up to 16 KiB. An empty allowed_values
                  object accepts no nonempty request tags.
                </p>
                <p>
                  Optional defaults_by_team maps authenticated team IDs to 1–8
                  permitted labels each (up to 128 teams within the same 16 KiB
                  policy). Names are not IDs. References may remain latent until
                  that team exists; they never grant access. Explicit client
                  values override defaults; an empty object does not clear them.
                </p>
                <pre>
                  {
                    '{"allowed_values":{"environment":["production","staging"]},"defaults_by_team":{"team_generated_id":{"environment":"production"}}}'
                  }
                </pre>
                <p>
                  Optional defaults_by_model (model alias IDs, up to 128) and
                  defaults_by_key (key IDs, up to 256) add 1–8 permitted labels
                  each on top of the team defaults. Precedence, lowest first:
                  team, model, key, then the request&apos;s X-Gateway-Tags
                  header. They need the usage_tag_scoped_defaults flag; with it
                  off the server refuses to save them.
                </p>
                <p>
                  The usage_tag_defaults flag controls application. Disabled
                  defaults stay validated and editable without changing
                  historical requests. Defaults are labels, not verified billing
                  attribution.
                </p>
                <div className="usage-tag-actions">
                  {writable && (
                    <>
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
                    </>
                  )}
                  {!writable && (
                    <p>The usage_tag_management feature is disabled.</p>
                  )}
                </div>
              </form>
              <h3>Explicit request metadata</h3>
              <pre>{'X-Gateway-Tags: {"environment":"production"}'}</pre>
              <p>
                One header, up to eight pairs and 2 KiB. Unknown labels are
                rejected after authentication and admission. The gateway never
                forwards this header to a provider or includes it in trace
                attributes, metric labels or cache identity.
              </p>
              <p>
                Historical tags remain stored when capture is disabled, while
                API/UI/CSV projections hide them. Exact filters can query
                retired permitted values while the feature is active.
              </p>
            </>
          )}
          {error && (
            <p role="alert" className="insight-error">
              Tag policy unavailable: {error}
            </p>
          )}
          {busy && !snapshot && <p>Loading tag taxonomy…</p>}
        </section>
      )}
    </div>
  );
}
