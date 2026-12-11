// Argument conditions of one tool grant (mcp_argument_conditions): each
// restricts one named top-level argument of a call to a list of exact
// values or to a numeric ceiling. The rows are sent as they are: the
// gateway validates them and refuses an incomplete one, so a condition the
// reviewer started is never dropped into a wider grant.

export type ArgumentCondition = {
  name: string;
  allowed_values?: string[];
  max?: number;
};

export function MCPArgumentConditions({
  tool,
  enabled,
  conditions,
  onChange,
}: {
  tool: string;
  enabled: boolean;
  conditions: ArgumentCondition[];
  onChange: (next: ArgumentCondition[]) => void;
}) {
  const set = (index: number, next: ArgumentCondition) =>
    onChange(conditions.map((c, i) => (i === index ? next : c)));
  return (
    <div aria-label={`Argument conditions for ${tool}`}>
      <small>
        Argument conditions{" "}
        {enabled
          ? "(a call must send each named argument inside its list or ceiling, or it is refused with mcp_argument_denied; a row left incomplete is refused when you approve)"
          : "(disabled: mcp_argument_conditions; conditions already approved stay enforced, and approving again needs them removed)"}
      </small>
      {conditions.map((c, i) => (
        // Keyed by the list's length too: removing a row remounts the rest,
        // so no box keeps the text of the row that was above it.
        <div key={`${i}/${conditions.length}`}>
          <input
            aria-label={`Argument name ${i + 1} of ${tool}`}
            placeholder="argument"
            maxLength={128}
            value={c.name}
            onChange={(e) => set(i, { ...c, name: e.target.value })}
          />
          <select
            aria-label={`Condition kind ${i + 1} of ${tool}`}
            value={c.max !== undefined ? "max" : "allowed_values"}
            onChange={(e) =>
              set(
                i,
                e.target.value === "max"
                  ? { name: c.name, max: 0 }
                  : { name: c.name, allowed_values: [] },
              )
            }
          >
            <option value="allowed_values">is one of</option>
            <option value="max">is at most</option>
          </select>
          {c.max !== undefined ? (
            <input
              type="number"
              aria-label={`Ceiling ${i + 1} of ${tool}`}
              value={c.max}
              onChange={(e) =>
                set(i, { name: c.name, max: Number(e.target.value) })
              }
            />
          ) : (
            <textarea
              rows={2}
              aria-label={`Allowed values ${i + 1} of ${tool}`}
              placeholder="one exact value per line (up to 32)"
              defaultValue={(c.allowed_values || []).join("\n")}
              onChange={(e) =>
                set(i, {
                  name: c.name,
                  // Exact values: a line is kept as typed, only empty
                  // lines are left out.
                  allowed_values: e.target.value
                    .split("\n")
                    .filter((v) => v !== ""),
                })
              }
            />
          )}
          <button
            type="button"
            className="secondary"
            aria-label={`Remove condition ${i + 1} of ${tool}`}
            onClick={() => onChange(conditions.filter((_, j) => j !== i))}
          >
            Remove
          </button>
        </div>
      ))}
      {enabled && conditions.length < 8 && (
        <button
          type="button"
          className="secondary"
          onClick={() =>
            onChange([...conditions, { name: "", allowed_values: [] }])
          }
        >
          + Add argument condition
        </button>
      )}
    </div>
  );
}
