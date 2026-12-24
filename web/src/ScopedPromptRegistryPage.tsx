import { useAccessColumns } from "./AccessListTools";
import { useTeamNames } from "./teamNames";
import { RowMenu } from "./RowMenu";
import { PageTitle } from "./PageTitle";
import { PromptEditor } from "./PromptEditor";
import {
  matchingParameterCatalog,
  configParameterCatalog,
} from "./parameterCatalog.ts";
import {
  promptAuthority,
  promptAuthorTeams,
  readPromptActions,
} from "./promptDelegations";
import { featureAvailable } from "./featureAccess";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { PromptHistory } from "./PromptHistory";
import { PromptImprove, improveAvailable } from "./PromptImprove";
import {
  PromptLabels,
  labelsAvailable,
  type PromptLabel,
} from "./PromptLabels";
import { PromptTraffic } from "./PromptTraffic";
import { promptFromHash } from "./promptTrafficModel";
import {
  promptPath,
  type PromptKey,
  newPrompt,
  promptGuard,
  promptMutationBody,
  type PromptDefinition,
  type PromptDetail,
  type PromptEntry,
  type PromptInventory,
  type PromptRevision,
  type PromptVersion,
} from "./promptRegistry";
import {
  isPromptInventory,
  isPromptDetail,
  isPromptHistory,
  isPromptVersion,
} from "./promptReadGuards";
import "./prompts.css";

// Rendering stays global-admin-only. A scoped editor requires explicit current
// owner-team actions in addition to the existing authorized content reader.
const deniedPromptWriters = new WeakSet<Config>();
export function ScopedPromptRegistryPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const permitted = (entry: PromptEntry) =>
    !!config.viewer_team_ids?.includes(entry.team) &&
    entry.owner_active &&
    !entry.disabled &&
    !entry.deleted &&
    !entry.base_changed;
  const [inventory, setInventory] = useState<PromptInventory | null>(null);
  const [offset, setOffset] = useState(0);
  // #/prompts?id=…&revision=… (a trace's prompt chip) opens one.
  const [linked] = useState(() => promptFromHash(window.location.hash));
  const [selected, setSelected] = useState<PromptKey | null>(
    linked ? { id: linked.id, team: linked.team } : null,
  );
  const [detail, setDetail] = useState<PromptDetail | null>(null);
  const [versions, setVersions] = useState<PromptRevision[]>([]);
  const [inspected, setInspected] = useState<PromptVersion | null>(null);
  const [labels, setLabels] = useState<PromptLabel[]>([]);
  const [error, setError] = useState("");
  const [reload, setReload] = useState(0);
  const [editing, setEditing] = useState<PromptDefinition | null>(null);
  const [creating, setCreating] = useState(false);
  const [busy, setBusy] = useState(false);
  const mutation = useRef(0),
    writeRequest = useRef<AbortController | null>(null);
  const signature = promptAuthority(config, csrf),
    currentAuthority = useRef(signature);
  currentAuthority.current = signature;
  const authorTeams = promptAuthorTeams(config);
  const enabledWriter =
    matchingParameterCatalog(configParameterCatalog(config)) &&
    !!config.features.prompt_management &&
    !!config.features.prompt_scoped_write &&
    !deniedPromptWriters.has(config) &&
    ["user", "team_admin"].includes(config.admin_role);
  const actions = readPromptActions(detail?.entry.actions);
  const canCreate =
    enabledWriter &&
    (!config.custom_role_id || config.permissions.includes("prompts:write")) &&
    authorTeams.length > 0;
  const canWrite = enabledWriter && !!actions?.write;
  const canPublish =
    enabledWriter &&
    !!config.features.prompt_scoped_publish &&
    !!actions?.publish;
  const canDelete = enabledWriter && !!actions?.delete;
  function closeEditor() {
    mutation.current++;
    writeRequest.current?.abort();
    setEditing(null);
    setCreating(false);
    setBusy(false);
  }
  function denyWriter(cause: unknown) {
    const status = (cause as Error & { status?: number }).status;
    if ([401, 403, 404].includes(status || 0)) {
      // Only a session that could edit loses editing; a reader is told once
      // that its data is unavailable, not asked to restore editing it never had.
      if (enabledWriter) deniedPromptWriters.add(config);
      closeEditor();
      clearContent();
    }
  }
  async function mutatePrompt(path: string, method: string, body: string) {
    const generation = ++mutation.current,
      controller = new AbortController();
    writeRequest.current?.abort();
    writeRequest.current = controller;
    setBusy(true);
    setError("");
    try {
      await api(path, { method, body, signal: controller.signal }, csrf);
      if (
        generation !== mutation.current ||
        signature !== currentAuthority.current
      )
        return;
      setEditing(null);
      setCreating(false);
      setReload((n) => n + 1);
    } catch (cause) {
      if (
        generation !== mutation.current ||
        controller.signal.aborted ||
        signature !== currentAuthority.current
      )
        return;
      denyWriter(cause);
      setError((cause as Error).message);
      throw cause;
    } finally {
      if (generation === mutation.current) setBusy(false);
    }
  }
  async function saveDraft(next: PromptDefinition, schemaJSON?: string) {
    if (
      !(creating ? canCreate : canWrite) ||
      !editing ||
      next.disabled ||
      (next.id !== editing.id && !creating) ||
      next.team !== (creating ? next.team : detail?.entry.team) ||
      (creating && !authorTeams.includes(next.team))
    )
      throw Error("Current owner-team draft authority is required");
    await mutatePrompt(
      promptPath(next.id, next.team),
      "PUT",
      promptMutationBody(
        next,
        creating
          ? { version: 0, expected_base_fingerprint: "" }
          : promptGuard(detail!.entry),
        schemaJSON,
      ),
    );
  }
  function publish(revision: number) {
    if (!canPublish || !detail || revision < 1) return;
    void mutatePrompt(
      promptPath(detail.entry.id, detail.entry.team, "/publish"),
      "POST",
      JSON.stringify({ ...promptGuard(detail.entry), revision }),
    ).catch(() => {});
  }
  function remove() {
    if (!canDelete || !detail) return;
    if (
      window.confirm(
        detail.entry.declared
          ? "Revert this prompt to YAML and withdraw its publication? History remains."
          : "Delete this owned prompt and withdraw its publication? History remains.",
      )
    )
      void mutatePrompt(
        promptPath(detail.entry.id, detail.entry.team),
        "DELETE",
        JSON.stringify(promptGuard(detail.entry)),
      ).catch(() => {});
  }

  const inspection = useRef(0);
  const inspectionRequest = useRef<AbortController | null>(null);
  const detailRequest = useRef<AbortController | null>(null);
  function clearContent() {
    setDetail(null);
    setVersions([]);
    setLabels([]);
    setInspected(null);
    ++inspection.current;
    inspectionRequest.current?.abort();
  }
  useEffect(() => {
    const controller = new AbortController();
    let live = true;
    setInventory(null);
    setError("");
    clearContent();
    setSelected(null);
    void api<PromptInventory>(`/prompts?offset=${offset}`, {
      signal: controller.signal,
    })
      .then((value) => {
        if (!isPromptInventory(value) || !value.items.every(permitted))
          throw new Error("Prompt inventory unavailable");
        if (live) setInventory(value);
      })
      .catch((cause) => {
        if (live) {
          denyWriter(cause);
          setInventory(null);
          detailRequest.current?.abort();
          setSelected(null);
          clearContent();
          setError(
            "Prompt data is unavailable. Refresh your access context and try again.",
          );
        }
      });
    return () => {
      live = false;
      controller.abort();
    };
  }, [offset, reload, config.version]);
  useEffect(() => {
    clearContent();
    detailRequest.current?.abort();
    const controller = new AbortController();
    detailRequest.current = controller;
    let live = true;
    if (!selected) return () => controller.abort();
    void Promise.all([
      api<PromptDetail>(promptPath(selected.id, selected.team), {
        signal: controller.signal,
      }),
      api<{ items: PromptRevision[] }>(
        promptPath(selected.id, selected.team, "/versions"),
        { signal: controller.signal },
      ),
    ])
      .then(([value, history]) => {
        if (
          !isPromptDetail(value, selected.id) ||
          (selected.team !== "" && value.entry.team !== selected.team) ||
          (value.prompt.schema_profile === "json_schema_v1" &&
            !config.features.prompt_json_schema) ||
          !permitted(value.entry) ||
          !isPromptHistory(history, selected.id, value.entry.team) ||
          !permitted(history.entry)
        )
          throw new Error("Prompt content unavailable");
        if (live) {
          setDetail(value);
          setVersions(history.items);
          setError("");
        }
      })
      .catch((cause) => {
        if (live) {
          denyWriter(cause);
          clearContent();
          setInventory(null);
          setError(
            "Prompt data is unavailable. Refresh your access context and try again.",
          );
        }
      });
    return () => {
      live = false;
      controller.abort();
      inspectionRequest.current?.abort();
      ++inspection.current;
    };
  }, [selected, reload, config.version]);
  useEffect(
    () => () => {
      inspectionRequest.current?.abort();
      detailRequest.current?.abort();
      ++inspection.current;
    },
    [],
  );
  async function inspect(revision: number) {
    if (!selected) return;
    const generation = ++inspection.current;
    inspectionRequest.current?.abort();
    const controller = new AbortController();
    inspectionRequest.current = controller;
    setInspected(null);
    try {
      const value = await api<PromptVersion>(
        promptPath(selected.id, selected.team, `/versions/${revision}`),
        { signal: controller.signal },
      );
      if (generation === inspection.current && !controller.signal.aborted) {
        if (
          !detail ||
          !isPromptVersion(value, selected.id, detail.entry.team, revision) ||
          (value.prompt.schema_profile === "json_schema_v1" &&
            !config.features.prompt_json_schema)
        )
          throw new Error("Prompt revision unavailable");
        setInspected(value);
      }
    } catch {
      if (generation === inspection.current && !controller.signal.aborted) {
        clearContent();
        setInventory(null);
        setError(
          "Prompt revision is unavailable. Refresh your access context and try again.",
        );
      }
    }
  }
  const teamNames = useTeamNames();
  const columns = useAccessColumns(config.admin_user_id || "", "team-prompts", [
    "Owner",
    "Usage",
  ]);
  return (
    <div className="prompts-page scoped-prompts">
      <header className="page-heading">
        <div>
          <PageTitle title="Prompt registry">
            {config.features.prompt_scoped_write
              ? "Templates owned by your active teams. Only explicitly delegated actions are available. Rendering and changes to delegation policy require a global administrator."
              : "Read-only templates owned by your active teams. Rendering and management require a global administrator."}
            {config.features.prompt_entitlements &&
              " Reading also requires the owning team's prompt plan right."}
          </PageTitle>
        </div>
        {canCreate && (
          <button
            className="identity-button primary"
            onClick={() => {
              closeEditor();
              setCreating(true);
              setEditing(newPrompt());
            }}
          >
            Create owned prompt draft
          </button>
        )}
      </header>
      {error && (
        <p role="alert" className="prompt-error">
          {error}
        </p>
      )}
      {deniedPromptWriters.has(config) && (
        <p role="alert">
          Access changed. Recheck permissions and reload the console to restore
          editing.
        </p>
      )}
      {editing && (
        <PromptEditor
          key={
            creating
              ? "new-owned-draft"
              : `${editing.id}:${detail?.entry.version}:${signature}`
          }
          prompt={editing}
          existing={!creating}
          ownerTeams={authorTeams}
          draftOnly
          busy={busy}
          writable={creating ? canCreate : canWrite}
          typedEnabled={featureAvailable(config, "prompt_json_schema")}
          onSave={saveDraft}
          onCancel={closeEditor}
        />
      )}
      <section
        className="panel prompt-inventory"
        aria-label="Prompt inventory"
        data-records
      >
        <header>
          <h2>Team templates</h2>
          <button
            className="identity-button"
            onClick={() => setReload((value) => value + 1)}
          >
            Refresh prompts
          </button>
          {inventory?.items.length ? columns.menu : null}
        </header>
        {inventory?.items.length === 0 && (
          <p>No active templates available to your teams.</p>
        )}
        <div className="identity-list prompt-rows">
          {inventory?.items.map((entry) => {
            const open = () => {
              closeEditor();
              setSelected({ id: entry.id, team: entry.team });
            };
            return (
              <div className="identity-row" key={`${entry.team}/${entry.id}`}>
                <div>
                  <button
                    className="identity-link"
                    title={entry.id}
                    onClick={open}
                  >
                    {entry.name}
                  </button>
                  <small>{entry.id}</small>
                </div>
                <span title={entry.team} hidden={columns.hide(0)}>
                  {teamNames[entry.team] || entry.team}
                </span>
                <span hidden={columns.hide(1)}>
                  {entry.requests_7d !== undefined &&
                    `${entry.requests_7d} requests in 7 days`}
                </span>
                <span className="status-on">Active</span>
                <RowMenu label={`Manage ${entry.name}`}>
                  <button className="identity-link" onClick={open}>
                    Open prompt
                  </button>
                </RowMenu>
              </div>
            );
          })}
        </div>
        <div className="prompt-actions">
          <button
            className="identity-button"
            disabled={offset === 0}
            onClick={() => setOffset(Math.max(0, offset - 50))}
          >
            Previous templates
          </button>
          <button
            className="identity-button"
            disabled={!inventory?.has_more}
            onClick={() => setOffset(inventory?.next_offset ?? 0)}
          >
            Next templates
          </button>
        </div>
      </section>
      {detail && (
        <>
          <div className="prompt-actions">
            {canWrite && (
              <button
                className="identity-button"
                disabled={busy}
                onClick={() => {
                  setCreating(false);
                  setEditing(detail.prompt);
                }}
              >
                Edit owned draft
              </button>
            )}
            {canPublish && detail.entry.current_revision >= 1 && (
              <button
                className="identity-button"
                disabled={busy}
                onClick={() => publish(detail.entry.current_revision)}
              >
                Publish current owned draft
              </button>
            )}
            {canDelete && (
              <button
                className="identity-button danger"
                disabled={busy}
                onClick={remove}
              >
                {detail.entry.declared
                  ? "Revert owned prompt to YAML"
                  : "Delete owned prompt"}
              </button>
            )}
          </div>
          <section
            className="panel prompt-inspected"
            aria-label="Read-only prompt"
          >
            <h2>{detail.prompt.name}</h2>
            <p>{detail.prompt.description}</p>
            <p>
              Owner: <code>{detail.prompt.team}</code> · {detail.entry.source} ·
              revision {detail.entry.current_revision || "YAML draft"}
            </p>
            <h3>Messages</h3>
            {detail.prompt.messages.map((message, index) => (
              <div key={index}>
                <strong>{message.role}</strong>
                <pre>{message.content}</pre>
              </div>
            ))}
            <h3>Variable schema</h3>
            <pre>
              {JSON.stringify(
                detail.prompt.schema_profile === "json_schema_v1"
                  ? detail.prompt.input_schema
                  : detail.prompt.variables,
                null,
                2,
              )}
            </pre>
          </section>
          <PromptHistory
            entry={detail.entry}
            versions={versions}
            inspected={inspected}
            writable={canPublish}
            delegatedPublication={!!config.features.prompt_scoped_write}
            busy={busy}
            onInspect={(revision) => void inspect(revision)}
            onPublish={publish}
            labels={labelsAvailable(config) ? labels : []}
          />
          {labelsAvailable(config) && (
            <PromptLabels
              key={detail.entry.id}
              csrf={csrf}
              entry={detail.entry}
              versions={versions}
              busy={busy}
              onLabels={setLabels}
            />
          )}
          {improveAvailable(config) && (
            <PromptImprove
              config={config}
              csrf={csrf}
              entry={detail.entry}
              prompt={detail.prompt}
              writable={canWrite}
              busy={busy}
              onAccept={async (next) => {
                // The suggestion becomes a new draft of this owned prompt
                // through the ordinary delegated save; it never publishes.
                if (!canWrite || next.id !== detail.entry.id)
                  throw Error("Current owner-team draft authority is required");
                await mutatePrompt(
                  promptPath(next.id, detail.entry.team),
                  "PUT",
                  promptMutationBody(next, promptGuard(detail.entry)),
                );
              }}
            />
          )}
          {config.features.prompt_tracking &&
            config.features.usage_analytics &&
            can(config, "analytics:read") && (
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
    </div>
  );
}
