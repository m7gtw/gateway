import { Help } from "./Help";
import { useEffect, useState, useRef } from "react";
import { api, can, type Config } from "./api";
import "./CostAdjustmentsEditor.css";

import {
  costRows as toRows,
  costPayload,
  readCostSnapshot,
  type CostSnapshot as Snapshot,
  type CostRow as Row,
} from "./costAdjustments";
const sourceLabel = {
  default: "Default (none)",
  yaml: "YAML",
  console: "Console override",
};

// Provider discounts and margins applied to valued usage. The
// YAML is the base; a saved edit is a versioned, audited override that
// replaces the whole block until it is reverted.
export function CostAdjustmentsEditor({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [snapshot, setSnapshot] = useState<Snapshot | null>(null);
  const [rows, setRows] = useState<Row[] | null>(null);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const generation = useRef(0),
    denied = useRef(false);
  const enabled =
    config.features.cost_adjustments === true && can(config, "prices:read");
  const writeRight = can(config, "prices:manage");
  const manage = writeRight && snapshot?.editable === true;
  const providers = config.providers.map((p) => p.id);
  const parsed = async () => {
    const data = await api<unknown>("/cost-adjustments");
    const next = readCostSnapshot(data, providers);
    if (!next)
      throw new Error("Cost adjustments unavailable: invalid response.");
    return next;
  };
  const clear = () => {
    generation.current++;
    denied.current = true;
    setSnapshot(null);
    setRows(null);
    setBusy(false);
    setMessage(
      "Cost adjustment access unavailable. Reload after access is restored.",
    );
  };
  const isDenied = (e: unknown) =>
    [401, 403, 404].includes((e as { status?: number })?.status || 0);
  async function load(reauthorize = false) {
    if (!enabled || (denied.current && !reauthorize)) return;
    const id = ++generation.current;
    setBusy(true);
    setMessage("");
    try {
      const next = await parsed();
      if (id !== generation.current) return;
      denied.current = false;
      setSnapshot(next);
      setRows(null);
    } catch (e) {
      if (id !== generation.current) return;
      if (isDenied(e)) {
        clear();
        return;
      }
      setSnapshot(null);
      setRows(null);
      setMessage((e as Error).message);
    } finally {
      if (id === generation.current) setBusy(false);
    }
  }
  useEffect(() => {
    generation.current++;
    setSnapshot(null);
    setRows(null);
    setBusy(false);
    if (enabled) void load();
    return () => {
      generation.current++;
    };
  }, [enabled, writeRight, config.admin_user_id, config.admin_role]);
  async function write(method: "PUT" | "DELETE") {
    if (!snapshot || !manage || busy || denied.current) return;
    let payload: unknown;
    try {
      payload =
        method === "PUT"
          ? {
              version: snapshot.version,
              cost_adjustments: costPayload(rows || [], providers),
            }
          : { version: snapshot.version };
    } catch (e) {
      setMessage((e as Error).message);
      return;
    }
    const id = ++generation.current;
    setBusy(true);
    setMessage("");
    try {
      await api(
        "/cost-adjustments",
        { method, body: JSON.stringify(payload) },
        csrf,
      );
      if (id !== generation.current) return;
      const next = await parsed();
      if (id !== generation.current) return;
      setSnapshot(next);
      setRows(null);
      setMessage(
        method === "PUT"
          ? "Adjustments saved for future valuations."
          : "YAML restored for future valuations.",
      );
    } catch (e) {
      if (id !== generation.current) return;
      if (isDenied(e)) {
        clear();
        return;
      }
      setMessage((e as Error).message);
    } finally {
      if (id === generation.current) setBusy(false);
    }
  }
  if (!enabled) return null;
  const editing = rows !== null;
  const shown = rows ?? (snapshot ? toRows(snapshot.cost_adjustments) : []);
  const choices = ["global", ...providers];
  const update = (i: number, next: Partial<Row>) =>
    setRows(shown.map((row, n) => (n === i ? { ...row, ...next } : row)));
  return (
    <section
      className="panel settings-panel cost-adjustments"
      aria-label="Discounts and margins"
    >
      <div className="panel-head">
        <h3 aria-label="Discounts and margins">
          Discounts and margins
          <Help>
            A negotiated discount lowers what a provider costs; a margin (a
            percentage, a fixed fee per request, or both) is added for internal
            billing. A provider row replaces the global one. Each valued request
            keeps the adjustments in force when it was valued.
          </Help>
        </h3>
        {snapshot && (
          <span className="badge">{sourceLabel[snapshot.source]}</span>
        )}
      </div>

      {message && (
        <p className="feature-help" role="status">
          {message}
        </p>
      )}
      {!snapshot && (
        <div className="identity-actions">
          <button
            type="button"
            className="identity-button"
            disabled={busy}
            onClick={() => void load(true)}
          >
            Reload adjustment access
          </button>
        </div>
      )}
      {snapshot?.override_ignored && (
        <p className="feature-help" role="alert">
          Saved override needs attention: {snapshot.override_ignored}. Inspect
          the effective values, then save corrected values or revert it.
        </p>
      )}
      {snapshot && (
        <div className="table-scroll">
          <table className="data-table cost-adjustments-table">
            <thead>
              <tr>
                <th>Provider</th>
                <th>Discount %</th>
                <th>Margin %</th>
                <th>Fixed fee (US$ per request)</th>
                {editing && <th>Remove</th>}
              </tr>
            </thead>
            <tbody>
              {!shown.length && (
                <tr>
                  <td colSpan={editing ? 5 : 4}>No adjustment applies.</td>
                </tr>
              )}
              {shown.map((row, i) =>
                editing ? (
                  <tr key={i}>
                    <td data-label="Provider">
                      <select
                        aria-label={`Provider of row ${i + 1}`}
                        value={row.provider}
                        onChange={(e) =>
                          update(i, { provider: e.target.value })
                        }
                      >
                        {choices.map((id) => (
                          <option key={id} value={id}>
                            {id === "global" ? "Every provider (global)" : id}
                          </option>
                        ))}
                      </select>
                    </td>
                    <td data-label="Discount %">
                      <input
                        aria-label={`Discount % of row ${i + 1}`}
                        type="number"
                        min={0}
                        max={100}
                        step="any"
                        value={row.discount}
                        onChange={(e) =>
                          update(i, { discount: e.target.value })
                        }
                      />
                    </td>
                    <td data-label="Margin %">
                      <input
                        aria-label={`Margin % of row ${i + 1}`}
                        type="number"
                        min={0}
                        max={1000}
                        step="any"
                        value={row.margin}
                        onChange={(e) => update(i, { margin: e.target.value })}
                      />
                    </td>
                    <td data-label="Fixed fee (US$ per request)">
                      <input
                        aria-label={`Fixed fee of row ${i + 1}`}
                        type="number"
                        min={0}
                        max={10}
                        step="any"
                        value={row.fixed}
                        onChange={(e) => update(i, { fixed: e.target.value })}
                      />
                    </td>
                    <td data-label="Remove">
                      <button
                        type="button"
                        className="identity-link"
                        onClick={() => setRows(shown.filter((_, n) => n !== i))}
                      >
                        Remove
                      </button>
                    </td>
                  </tr>
                ) : (
                  <tr key={i}>
                    <td data-label="Provider">
                      {row.provider === "global"
                        ? "Every provider (global)"
                        : row.provider}
                    </td>
                    <td data-label="Discount %">{row.discount || "—"}</td>
                    <td data-label="Margin %">{row.margin || "—"}</td>
                    <td data-label="Fixed fee (US$ per request)">
                      {row.fixed || "—"}
                    </td>
                  </tr>
                ),
              )}
            </tbody>
          </table>
        </div>
      )}
      {snapshot && manage && (
        <div className="identity-actions cost-adjustments-actions">
          {!editing && (
            <button
              type="button"
              className="identity-button"
              onClick={() => setRows(shown)}
            >
              Edit
            </button>
          )}
          {editing && (
            <>
              <button
                type="button"
                className="identity-button"
                onClick={() =>
                  setRows([
                    ...shown,
                    {
                      provider: shown.some((r) => r.provider === "global")
                        ? config.providers[0]?.id || "global"
                        : "global",
                      discount: "",
                      margin: "",
                      fixed: "",
                    },
                  ])
                }
              >
                Add row
              </button>
              <button
                type="button"
                className="identity-button"
                onClick={() => setRows(null)}
              >
                Cancel
              </button>
              <button
                type="button"
                className="identity-button primary"
                disabled={busy}
                onClick={() => void write("PUT")}
              >
                Save adjustments
              </button>
            </>
          )}
          {!editing &&
            (snapshot.source === "console" || snapshot.override_ignored) && (
              <button
                type="button"
                className="identity-button"
                disabled={busy}
                onClick={() => void write("DELETE")}
              >
                Revert to YAML
              </button>
            )}
        </div>
      )}
    </section>
  );
}
