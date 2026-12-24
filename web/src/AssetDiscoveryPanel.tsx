import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { validInferenceCredential } from "./inferenceCredential.ts";
import "./mcpExecution.css";

// Private asset discovery: what an inference key may use, across
// aliases, MCP servers, OpenAPI sources, tools and skills. The gateway
// filters every registry before search, counts and pages; the key stays in
// this page's memory and a result grants nothing.

type Asset = {
  kind: "model" | "mcp_server" | "api" | "tool" | "skill";
  id: string;
  name: string;
  description?: string;
  owner: string;
  source: string;
  version?: string;
  lifecycle: string;
  ref: string;
};
type Reply = {
  data: Asset[];
  total: number;
  counts: Record<string, number>;
  next_cursor?: string;
};
const kindLabel: Record<Asset["kind"], string> = {
  model: "Model alias",
  mcp_server: "MCP server",
  api: "API source",
  tool: "Tool",
  skill: "Skill",
};
const failures: Record<number, string> = {
  400: "Review the search text.",
  401: "This gateway key is invalid.",
  403: "This key or its plan cannot use asset discovery.",
  404: "Asset discovery is disabled.",
};

export function AssetDiscoveryPanel({ enabled }: { enabled: boolean }) {
  const [key, setKey] = useState("");
  const [query, setQuery] = useState("");
  const [kind, setKind] = useState("");
  const [reply, setReply] = useState<Reply | null>(null);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  // The cursor is bound to the first page's search: later pages reuse it.
  const [shown, setShown] = useState({ q: "", kind: "" });
  const active = useRef<AbortController | null>(null);
  useEffect(() => () => active.current?.abort(), []);
  if (!enabled) return null;
  async function load(cursor?: string) {
    if (busy || !validInferenceCredential(key) || query.length > 256) return;
    active.current?.abort();
    const controller = new AbortController();
    active.current = controller;
    setBusy(true);
    setMessage("");
    const search = cursor ? shown : { q: query.trim(), kind };
    const params = new URLSearchParams();
    if (search.q) params.set("q", search.q);
    if (search.kind) params.set("kind", search.kind);
    if (cursor) params.set("cursor", cursor);
    try {
      const response = await fetch(`/v1/assets?${params}`, {
        credentials: "omit",
        cache: "no-store",
        redirect: "error",
        referrerPolicy: "no-referrer",
        signal: controller.signal,
        headers: {
          Authorization: `Bearer ${key}`,
          "X-Request-Id": crypto.randomUUID(),
        },
      });
      if (!response.ok) {
        await response.body?.cancel();
        setReply(null);
        setMessage(
          failures[response.status] || "Asset discovery is unavailable.",
        );
        return;
      }
      const data = (await response.json()) as Reply;
      if (!Array.isArray(data.data) || data.data.length > 100)
        throw new Error("invalid");
      if (active.current !== controller) return;
      setShown(search);
      setReply((prev) =>
        cursor && prev ? { ...data, data: [...prev.data, ...data.data] } : data,
      );
      if (!data.total) setMessage("Nothing this key may use matches.");
    } catch {
      if (active.current === controller)
        setMessage(
          controller.signal.aborted
            ? "Search cancelled."
            : "Asset discovery returned an unsupported response.",
        );
    } finally {
      if (active.current === controller) {
        active.current = null;
        setBusy(false);
      }
    }
  }
  return (
    <section
      className="panel mcp-execution"
      aria-label="Private asset discovery"
    >
      <div className="mcp-execution-heading">
        <div>
          <div className="eyebrow violet">DISCOVERY / PRIVATE</div>
          <h2 aria-label="Discover assets">
            Discover assets
            <Help>
              <span className="help-paragraph">
                Model aliases, MCP servers, API sources, tools and skills this
                inference key may use, each checked by its own registry first.
              </span>
              <span className="help-paragraph">
                Key kept only in this page’s memory. Discovery grants nothing:
                each asset is used through its own route, which checks access
                again.
              </span>
            </Help>
          </h2>
        </div>
      </div>
      <div className="mcp-execution-grid">
        <label>
          Discovery inference key
          <input
            type="password"
            autoComplete="off"
            spellCheck={false}
            maxLength={16384}
            value={key}
            onChange={(e) => {
              setKey(e.target.value);
              setReply(null);
            }}
          />
        </label>
        <label>
          Asset search
          <input
            value={query}
            maxLength={256}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") void load();
            }}
          />
        </label>
        <label>
          Asset kind
          <select value={kind} onChange={(e) => setKind(e.target.value)}>
            <option value="">All kinds</option>
            {Object.entries(kindLabel).map(([value, label]) => (
              <option key={value} value={value}>
                {label}
              </option>
            ))}
          </select>
        </label>
      </div>
      <div className="identity-actions">
        <button
          type="button"
          className="identity-button"
          disabled={busy || key.length < 16}
          onClick={() => void load()}
        >
          Discover assets
        </button>
      </div>
      {message && (
        <div className="identity-message" role="status">
          {message}
        </div>
      )}
      {reply && reply.total > 0 && (
        <>
          <p className="mcp-execution-note">
            {reply.total} result{reply.total === 1 ? "" : "s"} ·{" "}
            {Object.entries(reply.counts)
              .filter(([, n]) => n > 0)
              .map(([k, n]) => `${kindLabel[k as Asset["kind"]] || k}: ${n}`)
              .join(" · ")}
          </p>
          <div className="mcp-search-results">
            <table className="data-table" aria-label="Asset discovery results">
              <thead>
                <tr>
                  <th>Asset</th>
                  <th>Kind</th>
                  <th>Source</th>
                  <th>Use at</th>
                </tr>
              </thead>
              <tbody>
                {reply.data.map((a) => (
                  <tr key={a.kind + ":" + a.id + ":" + a.source}>
                    <td>
                      <code>{a.id}</code>
                      {a.description && <div>{a.description}</div>}
                    </td>
                    <td>
                      {kindLabel[a.kind] || a.kind} · {a.lifecycle}
                    </td>
                    <td>
                      {a.source} · {a.owner}
                      {a.version ? ` · ${a.version}` : ""}
                    </td>
                    <td>
                      <code>{a.ref}</code>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          {reply.next_cursor && (
            <button
              type="button"
              className="identity-button"
              disabled={busy}
              onClick={() => void load(reply.next_cursor)}
            >
              More results
            </button>
          )}
        </>
      )}
    </section>
  );
}
