import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import type { MCPExecutionView } from "./api.ts";
import { validInferenceCredential } from "./inferenceCredential.ts";
import "./mcpExecution.css";

// Authorized MCP tool search. The gateway filters grants before
// ranking; the console only sends the query with an in-memory inference key
// and shows what comes back. A result is not a call: tools still run only
// through the explicit execution panel.

type Hit = {
  server_id: string;
  server_name: string;
  tool: string;
  description: string;
  source: "boot" | "managed";
  approved_snapshot_id?: number;
  score: number;
  embedded: boolean;
};
type Ranking = {
  method: string;
  candidates: number;
  embedded_inputs: number;
  cached_vectors: number;
  unembedded_candidates: number;
};

const failures: Record<number, string> = {
  400: "Review the query length and result limit.",
  401: "This gateway key is invalid.",
  403: "This key lacks mcp:read + mcp:execute, or cannot use the embeddings alias.",
  404: "Tool search is disabled.",
  429: "The embeddings call of this key was refused by its limits or budget.",
};

export function MCPToolSearchPanel({
  enabled,
  mcp_execution,
}: {
  enabled: boolean;
  mcp_execution?: MCPExecutionView;
}) {
  // The mcp_execution.tool_search boot block, effective and read-only.
  const tool_search = mcp_execution?.tool_search;
  const [key, setKey] = useState("");
  const [query, setQuery] = useState("");
  const [hits, setHits] = useState<Hit[]>([]);
  const [ranking, setRanking] = useState<Ranking | null>(null);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const active = useRef<AbortController | null>(null);
  useEffect(() => () => active.current?.abort(), []);
  useEffect(() => {
    active.current?.abort();
    setHits([]);
    setRanking(null);
  }, [enabled]);
  if (!enabled) return null;
  const max = tool_search?.max_query_chars || 512;
  async function search() {
    const text = query.trim();
    if (busy || !text || text.length > max || !validInferenceCredential(key))
      return;
    active.current?.abort();
    const controller = new AbortController();
    active.current = controller;
    setBusy(true);
    setMessage("");
    setHits([]);
    setRanking(null);
    const timer = setTimeout(() => controller.abort(), 25000);
    try {
      const response = await fetch("/v1/mcp/tools/search", {
        method: "POST",
        credentials: "omit",
        cache: "no-store",
        redirect: "error",
        referrerPolicy: "no-referrer",
        signal: controller.signal,
        headers: {
          Authorization: `Bearer ${key}`,
          "Content-Type": "application/json",
          "X-Request-Id": crypto.randomUUID(),
        },
        body: JSON.stringify({ query: text }),
      });
      if (!response.ok) {
        await response.body?.cancel();
        setMessage(
          failures[response.status] ||
            "Tool search is unavailable; nothing was ranked.",
        );
        return;
      }
      const data = (await response.json()) as {
        data?: Hit[];
        ranking?: Ranking;
      };
      if (!Array.isArray(data.data) || data.data.length > 50 || !data.ranking)
        throw new Error("invalid");
      if (active.current !== controller) return;
      setHits(data.data);
      setRanking(data.ranking);
      if (!data.data.length)
        setMessage("No tool this key may run matches the query.");
    } catch {
      if (active.current === controller)
        setMessage(
          controller.signal.aborted
            ? "Search cancelled."
            : "Tool search returned an unsupported response.",
        );
    } finally {
      clearTimeout(timer);
      if (active.current === controller) {
        active.current = null;
        setBusy(false);
      }
    }
  }
  return (
    <section className="panel mcp-execution" aria-label="MCP tool search">
      <div className="mcp-execution-heading">
        <div>
          <div className="eyebrow violet">TOOLS / AUTHORIZED SEARCH</div>
          <h2 aria-label="Search tools">
            Search tools
            <Help>
              <span className="help-paragraph">
                Ranks only the tools your inference key may run. Up to{" "}
                {tool_search?.max_results || 10} results (boot setting). Query
                up to {max} characters; vector cache of{" "}
                {tool_search?.cache_entries ?? 4096} entries
                (mcp_execution.tool_search, restart required to change).
              </span>
              <span className="help-paragraph">
                Key kept only in this page’s memory. A result grants nothing:
                run a tool through the explicit execution panel, which checks
                its grants again.
              </span>
            </Help>
          </h2>
          {tool_search?.mode === "embedding" && (
            <p>
              Embeddings alias {tool_search.embedding_model}, charged to this
              key; at most {tool_search.max_embedding_inputs} texts per search.
            </p>
          )}
        </div>
      </div>
      <div className="mcp-execution-grid">
        <label>
          Search inference key
          <input
            type="password"
            autoComplete="off"
            spellCheck={false}
            maxLength={16384}
            value={key}
            onChange={(e) => setKey(e.target.value)}
            placeholder="Key with mcp:read + mcp:execute"
          />
        </label>
        <label>
          Tool search query
          <input
            value={query}
            maxLength={max}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") void search();
            }}
            placeholder="What should the tool do?"
          />
        </label>
      </div>
      <div className="identity-actions">
        <button
          type="button"
          className="identity-button"
          disabled={busy || !query.trim() || key.length < 16}
          onClick={() => void search()}
        >
          Search authorized tools
        </button>
      </div>
      {message && (
        <div className="identity-message" role="status">
          {message}
        </div>
      )}
      {ranking && (
        <p className="mcp-execution-note">
          {ranking.candidates} runnable candidates · {ranking.method}
          {ranking.method === "embedding" &&
            ` · ${ranking.embedded_inputs} embedded now, ${ranking.cached_vectors} cached, ${ranking.unembedded_candidates} not embedded (budget)`}
        </p>
      )}
      {hits.length > 0 && (
        <div className="mcp-search-results">
          <table className="data-table" aria-label="Tool search results">
            <thead>
              <tr>
                <th>Tool</th>
                <th>Server</th>
                <th>Provenance</th>
                <th>Score</th>
              </tr>
            </thead>
            <tbody>
              {hits.map((h) => (
                <tr key={h.server_id + "/" + h.tool}>
                  <td>
                    <code>{h.tool}</code>
                    {h.description && <div>{h.description}</div>}
                  </td>
                  <td>
                    {h.server_name} · {h.server_id}
                  </td>
                  <td>
                    {h.source === "boot"
                      ? "Boot grant"
                      : `Approved snapshot ${h.approved_snapshot_id}`}
                  </td>
                  <td>
                    {h.score.toFixed(3)}
                    {!h.embedded && ranking?.method === "embedding"
                      ? " (lexical)"
                      : ""}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}
