import { useEffect, useRef, useState } from "react";
import { Plus, RefreshCw } from "lucide-react";
import { api, can, type Config } from "./api";
import { skillAccessSignature } from "./skillAccess";
import { SkillEditor } from "./SkillEditor";
import { SkillInventory } from "./SkillInventory";
import { SkillDetailPanels } from "./SkillDetailPanels";
import { SkillMarketplacePanel } from "./SkillMarketplacePanel";
import { SkillSubmissionsPanel } from "./SkillSubmissionsPanel";
import {
  newSkill,
  skillPath,
  skillGuard,
  validSkillPage,
  validSkillDetail,
  validSkillHistory,
  validSkillVersion,
  type SkillDetail,
  type SkillPage,
  type SkillHistory,
  type SkillVersion,
  type SkillDefinition,
  type SkillGuard,
} from "./skillRegistry";
import "./skills.css";
export function SkillRegistryPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const enabled =
    !!config.features.skill_registry && can(config, "skills:read");
  const access = skillAccessSignature(config);
  return enabled ? (
    <SkillRegistryWorkspace key={access} config={config} csrf={csrf} />
  ) : (
    <section className="panel skill-notice">
      <h1>Skill registry</h1>
      <p>
        This registry is unavailable for the current session or configuration.
      </p>
    </section>
  );
}
function SkillRegistryWorkspace({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const writable =
    config.admin_role === "admin" &&
    !!config.features.skill_management &&
    can(config, "skills:manage");
  const scope = ["team_viewer", "team_admin", "user"].includes(
    config.admin_role,
  )
    ? config.viewer_team_ids
    : null;
  const [query, setQuery] = useState("");
  const [team, setTeam] = useState("");
  const [applied, setApplied] = useState({ search: "", team: "" });
  const [offset, setOffset] = useState(0);
  const [reload, setReload] = useState(0);
  const [inventory, setInventory] = useState<SkillPage | null>(null);
  const [selected, setSelected] = useState("");
  const [detail, setDetail] = useState<SkillDetail | null>(null);
  const [history, setHistory] = useState<SkillHistory | null>(null);
  const [inspected, setInspected] = useState<SkillVersion | null>(null);
  const [editing, setEditing] = useState<{
    skill: SkillDefinition;
    guard: SkillGuard;
    existing: boolean;
  } | null>(null);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [busy, setBusy] = useState(false);
  const generation = useRef(0);
  const inspection = useRef(0);
  const inspectionAbort = useRef<AbortController | null>(null);
  const lifetime = useRef<AbortController>(new AbortController());
  useEffect(
    () => () => {
      lifetime.current.abort();
      inspectionAbort.current?.abort();
      ++generation.current;
      ++inspection.current;
    },
    [],
  );
  useEffect(() => {
    const abort = new AbortController();
    let live = true;
    setInventory(null);
    setError("");
    setLoading(true);
    const params = new URLSearchParams({ limit: "50", offset: String(offset) });
    if (applied.search) params.set("search", applied.search);
    if (applied.team) params.set("team", applied.team);
    void api<SkillPage>(`/skills?${params}`, { signal: abort.signal })
      .then((value) => {
        if (!validSkillPage(value, 50, offset))
          throw new Error("Invalid skill inventory response");
        if (live) setInventory(value);
      })
      .catch((cause) => {
        if (live) {
          setInventory(null);
          setDetail(null);
          setHistory(null);
          setInspected(null);
          setSelected("");
          setEditing(null);
          ++generation.current;
          inspectionAbort.current?.abort();
          setError(cause.message);
        }
      })
      .finally(() => {
        if (live) setLoading(false);
      });
    return () => {
      live = false;
      abort.abort();
    };
  }, [offset, applied, reload, config.version]);
  useEffect(() => {
    const current = ++generation.current;
    const abort = new AbortController();
    inspectionAbort.current?.abort();
    ++inspection.current;
    setDetail(null);
    setHistory(null);
    setInspected(null);
    if (!selected) return () => abort.abort();
    setLoading(true);
    setError("");
    void Promise.all([
      api<SkillDetail>(skillPath(selected), { signal: abort.signal }),
      api<SkillHistory>(`${skillPath(selected)}/versions`, {
        signal: abort.signal,
      }),
    ])
      .then(([value, versions]) => {
        if (
          !validSkillDetail(value, selected, scope) ||
          !validSkillHistory(versions, selected) ||
          versions.entry.team !== value.entry.team ||
          versions.entry.version !== value.entry.version ||
          (scope !== null &&
            (versions.items.length !== 1 ||
              versions.items[0].revision !== value.entry.published_revision))
        )
          throw new Error(
            "Skill content or history is unavailable for this access context",
          );
        if (!abort.signal.aborted && generation.current === current) {
          setDetail(value);
          setHistory(versions);
        }
      })
      .catch((cause) => {
        if (!abort.signal.aborted && generation.current === current) {
          setDetail(null);
          setHistory(null);
          setInspected(null);
          setInventory(null);
          setEditing(null);
          setError(cause.message);
        }
      })
      .finally(() => {
        if (!abort.signal.aborted && generation.current === current)
          setLoading(false);
      });
    return () => abort.abort();
  }, [selected, reload, config.version]);
  async function mutate(method: string, path: string, body: unknown) {
    if (!writable) throw new Error("Skill management is unavailable");
    const current = generation.current;
    setBusy(true);
    setError("");
    try {
      await api(
        path,
        { method, body: JSON.stringify(body), signal: lifetime.current.signal },
        csrf,
      );
      if (!lifetime.current.signal.aborted && generation.current === current) {
        setEditing(null);
        setInspected(null);
        setReload((v) => v + 1);
      }
    } catch (cause) {
      if (!lifetime.current.signal.aborted && generation.current === current)
        setError((cause as Error).message);
      throw cause;
    } finally {
      if (!lifetime.current.signal.aborted) setBusy(false);
    }
  }
  async function inspect(revision: number) {
    if (!detail) return;
    const id = detail.entry.id,
      owner = detail.entry.team,
      current = generation.current,
      token = ++inspection.current;
    inspectionAbort.current?.abort();
    const abort = new AbortController();
    inspectionAbort.current = abort;
    setInspected(null);
    setError("");
    try {
      const value = await api<SkillVersion>(
        `${skillPath(id)}/versions/${revision}`,
        { signal: abort.signal },
      );
      if (!validSkillVersion(value, id, owner, revision, scope))
        throw new Error("Invalid skill revision response");
      if (
        !abort.signal.aborted &&
        generation.current === current &&
        inspection.current === token
      )
        setInspected(value);
    } catch (cause) {
      if (
        !abort.signal.aborted &&
        generation.current === current &&
        inspection.current === token
      ) {
        setInspected(null);
        setDetail(null);
        setHistory(null);
        setInventory(null);
        setEditing(null);
        setError((cause as Error).message);
      }
    }
  }
  async function download() {
    if (!detail) return;
    const id = detail.entry.id,
      current = generation.current;
    setBusy(true);
    setError("");
    try {
      const value = await api<SkillDetail>(`${skillPath(id)}/bundle`, {
        signal: lifetime.current.signal,
      });
      if (!validSkillDetail(value, id, scope))
        throw new Error("Invalid skill bundle response");
      if (lifetime.current.signal.aborted || generation.current !== current)
        return;
      const url = URL.createObjectURL(
        new Blob([JSON.stringify(value, null, 2)], {
          type: "application/json",
        }),
      );
      const link = document.createElement("a");
      link.href = url;
      link.download = `${id}.skill.json`;
      link.click();
      window.setTimeout(() => URL.revokeObjectURL(url), 1000);
    } catch (cause) {
      if (!lifetime.current.signal.aborted && generation.current === current) {
        setDetail(null);
        setHistory(null);
        setInventory(null);
        setEditing(null);
        setError((cause as Error).message);
      }
    } finally {
      if (!lifetime.current.signal.aborted) setBusy(false);
    }
  }
  function select(id: string) {
    ++generation.current;
    ++inspection.current;
    inspectionAbort.current?.abort();
    setDetail(null);
    setHistory(null);
    setInspected(null);
    setEditing(null);
    setSelected(id);
    setError("");
  }
  return (
    <div className="skills-page">
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">
            GOVERNANCE / REUSABLE INSTRUCTIONS
          </div>
          <h1>Skill registry</h1>
          <p>
            Review, version and share bounded text bundles. Publishing grants
            reading to explicit teams; nothing runs automatically.
          </p>
        </div>
        {writable && (
          <button
            className="primary"
            disabled={busy}
            onClick={() => {
              setSelected("");
              setDetail(null);
              setHistory(null);
              setInspected(null);
              setEditing({
                skill: newSkill(),
                guard: { version: 0, base_fingerprint: "" },
                existing: false,
              });
            }}
          >
            <Plus size={16} />
            New skill
          </button>
        )}
      </div>
      <form
        className="panel skill-toolbar"
        onSubmit={(e) => {
          e.preventDefault();
          setOffset(0);
          setApplied({ search: query, team });
        }}
      >
        <label>
          Search metadata
          <input
            aria-label="Search skills"
            type="search"
            value={query}
            maxLength={128}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Name or ID"
          />
        </label>
        <label>
          Owner team ID
          <input
            aria-label="Filter skill owner team"
            value={team}
            maxLength={64}
            onChange={(e) => setTeam(e.target.value)}
            placeholder="Any authorized owner"
          />
        </label>
        <button className="primary" type="submit">
          Apply skill filters
        </button>
        <button
          className="identity-button"
          type="button"
          onClick={() => {
            setQuery("");
            setTeam("");
            setApplied({ search: "", team: "" });
            setOffset(0);
          }}
        >
          Clear skill filters
        </button>
        <button
          className="identity-button"
          type="button"
          disabled={loading || busy}
          onClick={() => setReload((v) => v + 1)}
        >
          <RefreshCw size={15} />
          Refresh skills
        </button>
      </form>
      {error && (
        <p className="error-banner" role="alert">
          {error}
        </p>
      )}
      <SkillInventory
        inventory={inventory}
        scoped={scope !== null}
        entitlementCeiling={!!config.features.skill_entitlements}
        loading={loading}
        busy={busy}
        selected={selected}
        onSelect={select}
        offset={offset}
        onOffset={setOffset}
      />
      {editing && writable ? (
        <SkillEditor
          key={`${editing.skill.id}:${editing.guard.version}:${editing.existing}`}
          initial={editing.skill}
          existing={editing.existing}
          busy={busy}
          onCancel={() => setEditing(null)}
          onSave={async (skill) => {
            await mutate("PUT", skillPath(skill.id), {
              ...editing.guard,
              skill: { ...skill, published: false },
            });
            setSelected(skill.id);
          }}
        />
      ) : (
        detail && (
          <SkillDetailPanels
            detail={detail}
            history={history}
            inspected={inspected}
            writable={writable}
            busy={busy}
            scoped={scope !== null}
            onEdit={() =>
              setEditing({
                skill: structuredClone(detail.skill),
                guard: skillGuard(detail.entry),
                existing: true,
              })
            }
            onDownload={download}
            onInspect={inspect}
            onMutate={mutate}
          />
        )
      )}
      {config.features.skill_submissions &&
        config.features.skill_management && (
          <SkillSubmissionsPanel
            config={config}
            csrf={csrf}
            onPublished={() => setReload((v) => v + 1)}
          />
        )}
      {config.features.skill_marketplace && <SkillMarketplacePanel />}
      <div className="info-strip">
        Text-only product inventory · no MCP execution, provider Skills API,
        archive extraction or remote fetch. Feature flags do not grant
        permissions.
      </div>
    </div>
  );
}
