import { PromptDelegationsPanel } from "./PromptDelegationsPanel";
import { promptAuthority } from "./promptDelegations";
import { configParameterCatalog } from "./parameterCatalog.ts";
import { promptMutationBody } from "./promptRegistry";
import { matchingParameterCatalog } from "./parameterCatalog.ts";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { ScopedPromptRegistryPage } from "./ScopedPromptRegistryPage";
import { PromptEditor } from "./PromptEditor";
import { PromptHistory } from "./PromptHistory";
import { CommentThread } from "./CommentThread";
import { PromptRenderer } from "./PromptRenderer";
import { PromptTraffic } from "./PromptTraffic";
import { promptFromHash } from "./promptTrafficModel";
import {
  newPrompt,
  promptGuard,
  promptPath,
  samePrompt,
  type PromptKey,
  type PromptDetail,
  type PromptDefinition,
  type PromptInventory,
  type PromptRevision,
  type PromptVersion,
} from "./promptRegistry";
import { PromptImprove, improveAvailable } from "./PromptImprove";
import {
  PromptLabels,
  labelsAvailable,
  type PromptLabel,
} from "./PromptLabels";
import "./prompts.css";

function AdminPromptRegistryPage({
  config,
  csrf,
}: {
  config: Config | null;
  csrf: string;
}) {
  const [inventory, setInventory] = useState<PromptInventory | null>(null);
  const [offset, setOffset] = useState(0);
  // #/prompts?id=…&revision=… (a trace's prompt chip) opens one.
  const [linked] = useState(() => promptFromHash(window.location.hash));
  const [selected, setSelected] = useState<PromptKey | null>(
    linked ? { id: linked.id, team: linked.team } : null,
  );
  const [creating, setCreating] = useState(false);
  const [detail, setDetail] = useState<PromptDetail | null>(null);
  const [versions, setVersions] = useState<PromptRevision[]>([]);
  const [inspected, setInspected] = useState<PromptVersion | null>(null);
  const [labels, setLabels] = useState<PromptLabel[]>([]);
  const [reload, setReload] = useState(0);
  const [loading, setLoading] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const inspection = useRef(0);
  const inspectionRequest = useRef<AbortController | null>(null);
  const fence = useRef(0);
  const active = useRef<AbortController | null>(null);
  const enabled =
    config?.admin_role === "admin" &&
    !!config.features.prompt_registry &&
    can(config, "prompts:read");
  const schemaValid = matchingParameterCatalog(configParameterCatalog(config));
  const schemaAuthority = useRef({ valid: schemaValid, generation: 0 });
  if (schemaAuthority.current.valid !== schemaValid)
    schemaAuthority.current = {
      valid: schemaValid,
      generation: schemaAuthority.current.generation + 1,
    };
  useEffect(() => {
    if (!schemaValid) setCreating(false);
  }, [schemaValid]);
  const writable =
    schemaValid &&
    enabled &&
    !!config?.features.prompt_management &&
    can(config, "prompts:manage");
  useEffect(() => {
    if (!enabled) {
      setInventory(null);
      setDetail(null);
      setVersions([]);
      setInspected(null);
      return;
    }
    const controller = new AbortController();
    let live = true;
    setLoading(true);
    setError("");
    void api<PromptInventory>(`/prompts?offset=${offset}`, {
      signal: controller.signal,
    })
      .then((value) => {
        if (live) setInventory(value);
      })
      .catch((cause) => {
        if (live) {
          setInventory(null);
          setError(cause.message);
        }
      })
      .finally(() => {
        if (live) setLoading(false);
      });
    return () => {
      live = false;
      controller.abort();
    };
  }, [enabled, offset, reload, config?.version]);
  useEffect(() => {
    const generation = ++fence.current;
    ++inspection.current;
    inspectionRequest.current?.abort();
    active.current?.abort();
    const controller = new AbortController();
    active.current = controller;
    setDetail(null);
    setVersions([]);
    setLabels([]);
    setInspected(null);
    if (!enabled || !selected || creating) return () => controller.abort();
    setLoading(true);
    setError("");
    void Promise.all([
      api<PromptDetail>(promptPath(selected.id, selected.team), {
        signal: controller.signal,
      }),
      api<{ items: PromptRevision[] }>(
        promptPath(selected.id, selected.team, "/versions"),
        {
          signal: controller.signal,
        },
      ),
    ])
      .then(([value, history]) => {
        if (fence.current === generation && !controller.signal.aborted) {
          setDetail(value);
          setVersions(history.items);
        }
      })
      .catch((cause) => {
        if (fence.current === generation && !controller.signal.aborted)
          setError(cause.message);
      })
      .finally(() => {
        if (fence.current === generation && !controller.signal.aborted)
          setLoading(false);
      });
    return () => controller.abort();
  }, [enabled, selected, creating, reload, config?.version]);
  useEffect(
    () => () => {
      ++fence.current;
      ++inspection.current;
      inspectionRequest.current?.abort();
      active.current?.abort();
    },
    [],
  );
  async function mutate(
    path: string,
    method: string,
    body: unknown,
    raw = false,
  ) {
    if (!writable)
      throw new Error("Prompt constraints or write access unavailable");
    const schemaGeneration = schemaAuthority.current.generation;
    const generation = fence.current;
    setBusy(true);
    setError("");
    try {
      await api(
        path,
        {
          method,
          body: raw ? String(body) : JSON.stringify(body),
          signal: active.current?.signal,
        },
        csrf,
      );
      if (
        !schemaAuthority.current.valid ||
        schemaAuthority.current.generation !== schemaGeneration
      )
        throw new Error("Prompt constraints unavailable");
      if (generation === fence.current) {
        setReload((value) => value + 1);
        setInspected(null);
      }
    } catch (cause) {
      if (generation === fence.current) setError((cause as Error).message);
      throw cause;
    } finally {
      if (generation === fence.current) setBusy(false);
    }
  }
  async function save(prompt: PromptDefinition, schemaJSON?: string) {
    const id = prompt.id;
    if (!/^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/.test(id))
      throw new Error(
        "Use a valid prompt ID with letters, numbers, dots, underscores or hyphens.",
      );
    await mutate(
      promptPath(id, prompt.team),
      "PUT",
      promptMutationBody(
        prompt,
        {
          ...(detail
            ? promptGuard(detail.entry)
            : { version: 0, expected_base_fingerprint: "" }),
        },
        schemaJSON,
      ),
      true,
    );
    setCreating(false);
    setSelected({ id, team: prompt.team });
  }
  function publish(revision: number) {
    if (detail)
      void mutate(
        promptPath(detail.entry.id, detail.entry.team, "/publish"),
        "POST",
        {
          ...promptGuard(detail.entry),
          revision,
        },
      ).catch(() => {});
  }
  function inspect(revision: number) {
    const generation = fence.current;
    const selection = ++inspection.current;
    inspectionRequest.current?.abort();
    const controller = new AbortController();
    inspectionRequest.current = controller;
    setInspected(null);
    setError("");
    void api<PromptVersion>(
      promptPath(selected!.id, selected!.team, `/versions/${revision}`),
      {
        signal: controller.signal,
      },
    )
      .then((value) => {
        if (
          generation === fence.current &&
          selection === inspection.current &&
          !controller.signal.aborted
        )
          setInspected(value);
      })
      .catch((cause) => {
        if (
          generation === fence.current &&
          selection === inspection.current &&
          !controller.signal.aborted
        )
          setError(cause.message);
      });
  }
  return (
    <div className="prompts-page">
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">GOVERNANCE / CONFIGURED TEXT</div>
          <h1>Prompt registry</h1>
          <p>
            Review, version and publish reusable text independently from
            inference traffic.
          </p>
        </div>
        {writable && (
          <button
            className="primary"
            disabled={busy}
            onClick={() => {
              setCreating(true);
              setSelected(null);
              setError("");
            }}
          >
            New prompt
          </button>
        )}
      </div>
      {!enabled ? (
        <section className="panel prompt-notice">
          <h2>
            {config?.features.prompt_registry
              ? "Global administrator access required"
              : "Prompt registry is disabled"}
          </h2>
          <p>
            Prompt content is available only to global administrators.
            Operational flags do not grant access.
          </p>
        </section>
      ) : (
        <>
          <section
            className="panel prompt-inventory"
            aria-label="Prompt inventory"
          >
            <header>
              <div>
                <h2>Configured templates</h2>
                <p>
                  Metadata only · up to 50 per page · 1,000 retained IDs maximum
                </p>
              </div>
              <button
                className="identity-button"
                disabled={loading || busy}
                onClick={() => setReload((value) => value + 1)}
              >
                Refresh prompts
              </button>
            </header>
            {config &&
              (config.features.prompt_delegation_management ||
                config.features.prompt_scoped_write ||
                config.features.prompt_scoped_publish) && (
                <PromptDelegationsPanel config={config} csrf={csrf} />
              )}
            {!inventory?.items.length ? (
              <p>
                {loading
                  ? "Loading templates…"
                  : "No templates on this page. Create a draft or declare prompts in YAML."}
              </p>
            ) : (
              <ul>
                {inventory.items.map((entry) => (
                  <li key={`${entry.team}/${entry.id}`}>
                    <button
                      className={`prompt-select ${samePrompt(selected, entry) && !creating ? "is-selected" : ""}`}
                      disabled={busy}
                      onClick={() => {
                        setSelected({ id: entry.id, team: entry.team });
                        setCreating(false);
                      }}
                    >
                      <strong>{entry.name || entry.id}</strong>
                      <code>{entry.id}</code>
                      <span>
                        {entry.source} · resource v{entry.version} · draft{" "}
                        {entry.current_revision || "YAML"} · published{" "}
                        {entry.published_revision ?? "none"}
                      </span>
                      <small>
                        Owner: {entry.team} ·{" "}
                        {entry.owner_active ? "active" : "inactive"}
                        {entry.deleted
                          ? " · deleted"
                          : entry.disabled
                            ? " · disabled"
                            : ""}
                        {entry.base_changed ? " · YAML base changed" : ""}
                        {entry.requests_7d !== undefined &&
                          ` · ${entry.requests_7d} requests in 7 days`}
                      </small>
                    </button>
                  </li>
                ))}
              </ul>
            )}
            <footer>
              <span>Page {Math.floor(offset / 50) + 1}</span>
              <div>
                <button
                  className="identity-button"
                  disabled={offset === 0 || loading || busy}
                  onClick={() => setOffset(Math.max(0, offset - 50))}
                >
                  Previous prompts
                </button>
                <button
                  className="identity-button"
                  disabled={!inventory?.has_more || loading || busy}
                  onClick={() => setOffset(inventory!.next_offset)}
                >
                  Next prompts
                </button>
              </div>
            </footer>
          </section>
          {error && (
            <p role="alert" className="insight-error">
              Prompt operation unavailable: {error}
            </p>
          )}
          {creating ? (
            <PromptEditor
              key={`new:${!!config?.features.prompt_json_schema}:${writable}`}
              prompt={newPrompt()}
              existing={false}
              writable={writable}
              busy={busy}
              onSave={save}
              typedEnabled={!!config?.features.prompt_json_schema}
              rolesEnabled={!!config?.features.prompt_tracking}
            />
          ) : detail ? (
            <>
              <section className="panel prompt-lifecycle">
                <h2>{detail.entry.name} · publication</h2>
                <p>
                  Resource v{detail.entry.version} · current draft{" "}
                  {detail.entry.current_revision || "YAML"} · published{" "}
                  {detail.entry.published_revision ?? "none"}. Owner cannot be
                  changed.
                </p>
                {detail.entry.base_changed && (
                  <p className="insight-error">
                    YAML changed. Review and save the current definition or
                    revert to the current YAML draft before publishing.
                  </p>
                )}
                <div>
                  {writable && (
                    <>
                      <button
                        className="primary"
                        disabled={
                          busy ||
                          !detail.entry.owner_active ||
                          (detail.prompt.schema_profile === "json_schema_v1" &&
                            !config?.features.prompt_json_schema) ||
                          detail.entry.disabled ||
                          detail.entry.deleted ||
                          detail.entry.base_changed
                        }
                        onClick={() => publish(detail.entry.current_revision)}
                      >
                        Publish current draft
                      </button>
                      <button
                        className="identity-button"
                        disabled={busy || !detail.entry.owner_active}
                        onClick={() => {
                          if (
                            window.confirm(
                              detail.entry.declared
                                ? "Replace the current draft with reviewed YAML and unpublish? History is retained."
                                : "Unpublish and delete this console entry? Its owner and revision history are retained.",
                            )
                          )
                            void mutate(
                              promptPath(detail.entry.id, detail.entry.team),
                              "DELETE",
                              promptGuard(detail.entry),
                            ).catch(() => {});
                        }}
                      >
                        {detail.entry.declared
                          ? "Revert to YAML draft"
                          : "Delete console prompt"}
                      </button>
                    </>
                  )}
                </div>
              </section>
              <div className="prompt-workspace">
                <PromptEditor
                  key={`${detail.entry.team}/${detail.entry.id}:${detail.entry.version}:${reload}:${schemaValid}:${!!config?.features.prompt_json_schema}:${writable}`}
                  prompt={detail.prompt}
                  existing
                  writable={writable && detail.entry.owner_active}
                  busy={busy}
                  onSave={save}
                  typedEnabled={!!config?.features.prompt_json_schema}
                  rolesEnabled={!!config?.features.prompt_tracking}
                />
                <div className="prompt-side">
                  <PromptHistory
                    entry={detail.entry}
                    versions={versions}
                    inspected={inspected}
                    writable={
                      writable &&
                      (inspected?.prompt.schema_profile !== "json_schema_v1" ||
                        !!config?.features.prompt_json_schema)
                    }
                    busy={busy}
                    onInspect={inspect}
                    onPublish={publish}
                    labels={labelsAvailable(config) ? labels : []}
                  />
                  {config && labelsAvailable(config) && (
                    <PromptLabels
                      key={`${detail.entry.team}/${detail.entry.id}`}
                      csrf={csrf}
                      entry={detail.entry}
                      versions={versions}
                      busy={busy}
                      onLabels={setLabels}
                    />
                  )}
                  <PromptRenderer
                    key={`${detail.entry.team}/${detail.entry.id}:${detail.entry.version}:${reload}:${schemaValid}:${!!config?.features.prompt_json_schema}:${writable}`}
                    entry={detail.entry}
                    typedEnabled={!!config?.features.prompt_json_schema}
                    csrf={csrf}
                    enabled={
                      !!config?.features.prompt_render &&
                      can(config, "prompts:render")
                    }
                  />
                  {config && improveAvailable(config) && (
                    <PromptImprove
                      config={config}
                      csrf={csrf}
                      entry={detail.entry}
                      prompt={detail.prompt}
                      writable={writable && detail.entry.owner_active}
                      busy={busy}
                      onAccept={(next) => save(next)}
                    />
                  )}
                  {config?.features.evals &&
                    can(config, "evals:read") &&
                    detail.entry.team && (
                      <CommentThread
                        teamId={detail.entry.team}
                        targetType="prompt"
                        targetId={detail.entry.id}
                        canWrite={can(config, "evals:manage")}
                        csrf={csrf}
                      />
                    )}
                </div>
              </div>
              {config?.features.prompt_tracking &&
                config.features.usage_analytics &&
                can(config, "analytics:read") &&
                detail.entry.team && (
                  <PromptTraffic
                    config={config}
                    promptID={detail.entry.id}
                    team={detail.entry.team}
                    versions={versions}
                    focus={
                      linked?.id === detail.entry.id &&
                      (!linked.team || linked.team === detail.entry.team)
                        ? linked.revision
                        : undefined
                    }
                  />
                )}
            </>
          ) : (
            <section className="panel prompt-notice">
              <h2>
                {loading ? "Loading reviewed content…" : "Select a template"}
              </h2>
              <p>
                Selecting a template explicitly loads its configured content.
                Runtime preview values stay only in the current page.
              </p>
            </section>
          )}
        </>
      )}
    </div>
  );
}

export function PromptRegistryPage(props: {
  config: Config | null;
  csrf: string;
}) {
  const c = props.config;
  const context = c ? promptAuthority(c, props.csrf) : "unavailable";
  if (c?.admin_role === "admin")
    return <AdminPromptRegistryPage key={context} {...props} />;
  const scoped = ["user", "team_viewer", "team_admin"].includes(
    c?.admin_role ?? "",
  );
  if (
    scoped &&
    c?.features.prompt_registry &&
    c.features.prompt_scoped_read &&
    can(c, "prompts:read")
  )
    return (
      <ScopedPromptRegistryPage key={context} config={c} csrf={props.csrf} />
    );
  return (
    <section className="prompt-registry">
      <h1>Prompt registry</h1>
      <p>
        Prompt reading is unavailable for this access context. Console editing
        requires prompts:read and the applicable content access; a delegated
        write or publication action does not grant that access.
      </p>
    </section>
  );
}
