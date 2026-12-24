import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { ProposalCard, type Proposal } from "./AskAI";
import "./mcpExecution.css";

// Management MCP (management_mcp): the admin API as tools of the gateway's
// own MCP server. The settings form edits the runtime policy with the source
// of each value; the pending changes list the proposals the signed-in
// user's keys made, to confirm or cancel here.

type Policy = {
  tools: string[];
  writes: "off" | "propose";
  max_result_bytes: number;
  calls_per_minute: number;
  proposal_ttl_seconds: number;
};
type Settings = {
  version: number;
  management_mcp: Policy;
  override: Policy | null;
  sources: Record<string, string>;
  tools: { name: string; group: string; offered: boolean }[];
  endpoint: string;
};

// One number field of the policy, with its source and bounds.
function NumberField({
  label,
  source,
  min,
  max,
  value,
  set,
}: {
  label: string;
  source?: string;
  min: number;
  max: number;
  value: number;
  set: (n: number) => void;
}) {
  return (
    <label>
      {label}
      <small className="mcp-execution-note"> ({source})</small>
      <input
        type="number"
        min={min}
        max={max}
        value={value}
        onChange={(e) => set(Number(e.target.value))}
      />
    </label>
  );
}

export function ManagementMCPPanel({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [settings, setSettings] = useState<Settings | null>(null);
  const [draft, setDraft] = useState<Policy | null>(null);
  const [tools, setTools] = useState("");
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const [reload, setReload] = useState(0);
  const editable = can(config, "features:manage");
  useEffect(() => {
    const controller = new AbortController();
    api<Settings>("/management-mcp/settings", { signal: controller.signal })
      .then((s) => {
        setSettings(s);
        setDraft(structuredClone(s.management_mcp));
        setTools(s.management_mcp.tools.join(", "));
      })
      .catch((e: Error) => {
        if (!controller.signal.aborted) setMessage(e.message);
      });
    return () => controller.abort();
  }, [reload]);
  if (!settings || !draft)
    return message ? (
      <p className="error-banner" role="alert">
        {message}
      </p>
    ) : null;
  const endpoint = settings.endpoint.startsWith("/")
    ? window.location.origin + settings.endpoint
    : settings.endpoint;
  const save = (revert: boolean) => {
    setBusy(true);
    setMessage("");
    const policy = {
      ...draft,
      tools: tools
        .split(/[\s,]+/)
        .map((t) => t.trim())
        .filter(Boolean),
    };
    api<void>(
      "/management-mcp/settings",
      {
        method: revert ? "DELETE" : "PUT",
        body: JSON.stringify(
          revert
            ? { version: settings.version }
            : { version: settings.version, management_mcp: policy },
        ),
      },
      csrf,
    )
      .then(() => {
        setMessage(
          revert
            ? "Reverted to YAML."
            : "Saved; applies from the next request.",
        );
        setReload((n) => n + 1);
      })
      .catch((e: Error & { status?: number }) => {
        if (e.status !== 409) return setMessage(e.message);
        setMessage(
          "Changed elsewhere; the current settings are loaded. Save again.",
        );
        setReload((n) => n + 1);
      })
      .finally(() => setBusy(false));
  };
  return (
    <form
      className="panel mcp-apps-policy"
      aria-label="Management MCP"
      onSubmit={(e) => {
        e.preventDefault();
        save(false);
      }}
    >
      <fieldset disabled={!editable || busy}>
        <legend>
          Management MCP{" "}
          <small>
            (
            {settings.override
              ? "console override"
              : "YAML management_mcp block"}
            ; applies from the next request)
          </small>
        </legend>
        <p className="mcp-execution-note">
          A key with an owner and the scope mcp:management connects an MCP
          client to <code>{endpoint}</code>; each tool runs as its owner.
        </p>
        <pre className="mcp-execution-note">
          {`claude mcp add --transport http m7gtw ${endpoint} --header "Authorization: Bearer $M7GTW_KEY"`}
        </pre>
        <label>
          Tools: groups (read, propose) or names
          <small className="mcp-execution-note">
            {" "}
            ({settings.sources.tools})
          </small>
          <input value={tools} onChange={(e) => setTools(e.target.value)} />
        </label>
        <label>
          Writes
          <small className="mcp-execution-note">
            {" "}
            ({settings.sources.writes})
          </small>
          <select
            value={draft.writes}
            onChange={(e) =>
              setDraft({ ...draft, writes: e.target.value as Policy["writes"] })
            }
          >
            <option value="off">off</option>
            <option value="propose">
              propose (you confirm each change here)
            </option>
          </select>
        </label>
        <NumberField
          label="Largest result (bytes)"
          source={settings.sources.max_result_bytes}
          min={4096}
          max={1048576}
          value={draft.max_result_bytes}
          set={(n) => setDraft({ ...draft, max_result_bytes: n })}
        />
        <NumberField
          label="Calls per key per minute"
          source={settings.sources.calls_per_minute}
          min={1}
          max={10000}
          value={draft.calls_per_minute}
          set={(n) => setDraft({ ...draft, calls_per_minute: n })}
        />
        <NumberField
          label="Proposal lifetime (seconds)"
          source={settings.sources.proposal_ttl_seconds}
          min={60}
          max={86400}
          value={draft.proposal_ttl_seconds}
          set={(n) => setDraft({ ...draft, proposal_ttl_seconds: n })}
        />
        <p className="mcp-execution-note">
          Offered:{" "}
          {settings.tools
            .filter((t) => t.offered)
            .map((t) => t.name)
            .join(", ") || "none"}
        </p>
        <button type="submit">Save</button>
        {settings.override && (
          <button
            type="button"
            className="secondary"
            onClick={() => save(true)}
          >
            Revert to YAML
          </button>
        )}
      </fieldset>
      {!editable && (
        <p className="mcp-execution-note">Changing it needs features:manage.</p>
      )}
      {message && (
        <p className="mcp-execution-note" role="status">
          {message}
        </p>
      )}
    </form>
  );
}

// PendingAgentChanges lists the changes the user's management MCP keys
// proposed (console users only: a token session owns no keys); #proposal=<id> (the link a tool returns) brings it into view.
export function proposalIDFromHash() {
  return /^#proposal=(askp_[0-9a-f]{32})$/.exec(window.location.hash)?.[1];
}

export function PendingAgentChanges({ csrf }: { csrf: string }) {
  const [items, setItems] = useState<Proposal[]>([]);
  useEffect(() => {
    const controller = new AbortController();
    const load = () =>
      api<{ data: Proposal[] }>("/management-mcp/proposals", {
        signal: controller.signal,
      })
        .then((r) => setItems(r.data ?? []))
        .catch(() => setItems([]));
    void load();
    window.addEventListener("hashchange", load);
    return () => {
      controller.abort();
      window.removeEventListener("hashchange", load);
    };
  }, []);
  const fold = useRef<HTMLDetailsElement>(null);
  const linked = proposalIDFromHash();
  useEffect(() => {
    const target = linked && document.getElementById(linked);
    if (!target || !fold.current) return;
    fold.current.open = true;
    target.scrollIntoView();
  }, [linked, items]);
  if (!items.length) return null;
  return (
    <details
      ref={fold}
      className="feature-group"
      aria-label="Pending agent changes"
    >
      <summary>Changes your agents proposed</summary>
      {items.map((p) => (
        <div key={p.id} id={p.id}>
          <ProposalCard
            proposal={p}
            csrf={csrf}
            route="/management-mcp/proposals"
          />
        </div>
      ))}
    </details>
  );
}
