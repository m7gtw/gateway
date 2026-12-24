import { useAccessColumns } from "./AccessListTools";
import { useTeamNames } from "./teamNames";
import { RowMenu } from "./RowMenu";
import { PageTitle } from "./PageTitle";
import { Help } from "./Help";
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
  const [editing, setEditing] = useState<PromptKey | null>(null);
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
          ...(detail && !creating
            ? promptGuard(detail.entry)
            : { version: 0, expected_base_fingerprint: "" }),
        },
        schemaJSON,
      ),
      true,
    );
    setCreating(false);
    setEditing(null);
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
  const columns = useAccessColumns(config?.admin_user_id || "", "prompts", [
    "Owner",
    "Usage and YAML",
  ]);
  const teams = useTeamNames();
  return (
    <div className="prompts-page">
      <div className="page-heading">
        <div>
          <PageTitle title="Prompt registry">
            Review, version and publish reusable text independently from
            inference traffic.
          </PageTitle>
        </div>
        {writable && (
          <button
            className="primary"
            disabled={busy}
            onClick={() => {
              setCreating(true);
              setEditing(null);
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
          {creating && (
            <PromptEditor
              key={`new:${!!config?.features.prompt_json_schema}:${writable}`}
              prompt={newPrompt()}
              existing={false}
              writable={writable}
              busy={busy}
              onSave={save}
              onCancel={() => setCreating(false)}
              typedEnabled={!!config?.features.prompt_json_schema}
              rolesEnabled={!!config?.features.prompt_tracking}
            />
          )}
          <section
            className="panel prompt-inventory"
            aria-label="Prompt inventory"
            data-records
          >
            <header>
              <div>
                <h2 aria-label="Configured templates">
                  Configured templates
                  <Help>
                    Metadata only · up to 50 per page · 1,000 retained IDs
                    maximum
                  </Help>
                </h2>
              </div>
              <button
                className="identity-button"
                disabled={loading || busy}
                onClick={() => setReload((value) => value + 1)}
              >
                Refresh prompts
              </button>
              {inventory?.items.length ? columns.menu : null}
            </header>
            {!inventory?.items.length ? (
              <p>
                {loading
                  ? "Loading templates…"
                  : "No templates on this page. Create a draft or declare prompts in YAML."}
              </p>
            ) : (
              <div className="identity-list prompt-rows">
                {inventory.items.map((entry) => {
                  const open = () => {
                    setSelected({ id: entry.id, team: entry.team });
                    setCreating(false);
                    setEditing(null);
                  };
                  return (
                    <div
                      className="identity-row"
                      key={`${entry.team}/${entry.id}`}
                    >
                      <div>
                        <button
                          className="identity-link"
                          title={entry.id}
                          aria-current={
                            (samePrompt(selected, entry) && !creating) ||
                            undefined
                          }
                          disabled={busy}
                          onClick={open}
                        >
                          {entry.name || entry.id}
                        </button>
                        <small>
                          {entry.source} · resource v{entry.version} · draft{" "}
                          {entry.current_revision || "YAML"}
                        </small>
                      </div>
                      <span title={entry.team} hidden={columns.hide(0)}>
                        {teams[entry.team] || entry.team}
                        {!entry.owner_active && " · inactive"}
                      </span>
                      <span hidden={columns.hide(1)}>
                        {entry.requests_7d !== undefined &&
                          `${entry.requests_7d} requests in 7 days`}
                        {entry.base_changed && <small>YAML base changed</small>}
                      </span>
                      <span
                        className={
                          entry.deleted ||
                          entry.disabled ||
                          entry.published_revision == null
                            ? "status-off"
                            : "status-on"
                        }
                      >
                        {entry.deleted
                          ? "Deleted"
                          : entry.disabled
                            ? "Disabled"
                            : entry.published_revision == null
                              ? "Unpublished"
                              : `Published ${entry.published_revision}`}
                      </span>
                      <RowMenu label={`Manage ${entry.name || entry.id}`}>
                        <button
                          className="identity-link"
                          disabled={busy}
                          onClick={open}
                        >
                          Open prompt
                        </button>
                      </RowMenu>
                    </div>
                  );
                })}
              </div>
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
          {detail && (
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
                  <button
                    className="identity-button"
                    disabled={busy}
                    onClick={() =>
                      setEditing({
                        id: detail.entry.id,
                        team: detail.entry.team,
                      })
                    }
                  >
                    {writable && detail.entry.owner_active
                      ? "Edit prompt draft"
                      : "View prompt draft"}
                  </button>
                </div>
              </section>
              <div className="prompt-workspace">
                {editing?.id === detail.entry.id &&
                  editing.team === detail.entry.team && (
                    <PromptEditor
                      key={`${detail.entry.team}/${detail.entry.id}:${detail.entry.version}:${reload}:${schemaValid}:${!!config?.features.prompt_json_schema}:${writable}`}
                      prompt={detail.prompt}
                      existing
                      writable={writable && detail.entry.owner_active}
                      busy={busy}
                      onSave={save}
                      onCancel={() => setEditing(null)}
                      typedEnabled={!!config?.features.prompt_json_schema}
                      rolesEnabled={!!config?.features.prompt_tracking}
                    />
                  )}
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
          )}
          {config &&
            (config.features.prompt_delegation_management ||
              config.features.prompt_scoped_write ||
              config.features.prompt_scoped_publish) && (
              <details className="feature-group">
                <summary>Prompt delegations</summary>
                <PromptDelegationsPanel config={config} csrf={csrf} />
              </details>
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
      <PageTitle title="Prompt registry">
        Console editing requires prompts:read and content access. A delegated
        write or publication action does not grant read access.
      </PageTitle>
      <p className="table-note">Prompt registry access is unavailable.</p>
    </section>
  );
}
