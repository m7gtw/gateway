import { Help } from "./Help";
import type { AutoRoute } from "./api";

type Trajectory = NonNullable<AutoRoute["trajectory"]>;
type Hold = NonNullable<Trajectory["hold"]>;
type Classes = NonNullable<Trajectory["tool_classes"]>;

// One entry per tool_classes list: how to read it and how to replace it.
const classLabels: {
  key: keyof Classes;
  label: string;
  hint: string;
  read: (c: Classes) => string[];
  write: (c: Classes, names: string[]) => Classes;
}[] = [
  {
    key: "observe",
    label: "Tools that read",
    hint: "search, list, fetch",
    read: (c) => c.observe || [],
    write: (c, names) => ({ ...c, observe: names }),
  },
  {
    key: "mutate",
    label: "Tools that write",
    hint: "create, update, delete",
    read: (c) => c.mutate || [],
    write: (c, names) => ({ ...c, mutate: names }),
  },
  {
    key: "plan",
    label: "Tools that plan",
    hint: "task lists, notes",
    read: (c) => c.plan || [],
    write: (c, names) => ({ ...c, plan: names }),
  },
  {
    key: "neutral",
    label: "Tools to ignore",
    hint: "also silences a built-in name",
    read: (c) => c.neutral || [],
    write: (c, names) => ({ ...c, neutral: names }),
  },
];

// Leaves out what is empty or the default, so the stored policy holds only
// what the operator set and the server applies its defaults to the rest.
function prune(t: Trajectory): Trajectory | undefined {
  const next: Trajectory = { ...t };
  if (!next.window) delete next.window;
  if (!next.confidence_threshold) delete next.confidence_threshold;
  if (next.overrides) {
    const o = { ...next.overrides };
    if (o.repeated_failure !== false) delete o.repeated_failure;
    if (o.critical_error !== false) delete o.critical_error;
    if (!o.compaction_markers?.length) delete o.compaction_markers;
    next.overrides = Object.keys(o).length ? o : undefined;
  }
  if (next.tool_classes) {
    const c = { ...next.tool_classes };
    for (const { key } of classLabels) if (!c[key]?.length) delete c[key];
    next.tool_classes = Object.keys(c).length ? c : undefined;
  }
  if (next.hold) {
    const h = { ...next.hold };
    if (h.escalation_turns === undefined || Number.isNaN(h.escalation_turns))
      delete h.escalation_turns;
    if (!h.min_cheaper_turns) delete h.min_cheaper_turns;
    if (!h.header) delete h.header;
    if (!h.ttl) delete h.ttl;
    if (!h.max_entries) delete h.max_entries;
    next.hold = Object.keys(h).length ? h : undefined;
  }
  for (const key of ["overrides", "tool_classes", "hold"] as const)
    if (!next[key]) delete next[key];
  return Object.keys(next).length ? next : undefined;
}

const optionalInt = (value: string) =>
  value === "" ? undefined : Math.trunc(Number(value));

/**
 * Settings of the trajectory strategy (tool_aware_routing): how many
 * tool results are read, when the tier moves, which tools count as what and
 * how long a session is held on a tier.
 */
export function ModelTrajectoryFields({
  auto,
  enabled,
  lineBox,
  onChange,
}: {
  auto: AutoRoute;
  enabled: boolean;
  lineBox: (
    key: string,
    list: string[],
    set: (next: string[]) => void,
  ) => {
    value: string;
    onChange: (e: React.ChangeEvent<HTMLTextAreaElement>) => void;
  };
  onChange: (trajectory: Trajectory | undefined) => void;
}) {
  const t = auto.trajectory || {};
  const set = (patch: Partial<Trajectory>) =>
    onChange(prune({ ...t, ...patch }));
  const hold = (patch: Partial<Hold>) => set({ hold: { ...t.hold, ...patch } });
  return (
    <fieldset
      className="auto-route-trajectory"
      aria-label="Trajectory settings"
    >
      <legend>Trajectory</legend>
      <small>
        {enabled
          ? "Tool-aware routing enabled"
          : "Tool-aware routing disabled (tool_aware_routing); this strategy cannot be saved"}
      </small>
      <label>
        Tool results read <small>(newest first, default 3, up to 20)</small>
        <input
          type="number"
          min={0}
          max={20}
          step={1}
          placeholder="3"
          value={t.window ?? ""}
          onChange={(e) => set({ window: optionalInt(e.target.value) })}
        />
      </label>
      <label>
        Confidence needed to move a tier{" "}
        <small>(above 0 up to 1, default 0.5)</small>
        <input
          type="number"
          min={0}
          max={1}
          step="any"
          placeholder="0.5"
          value={t.confidence_threshold ?? ""}
          onChange={(e) =>
            set({
              confidence_threshold:
                e.target.value === "" ? undefined : Number(e.target.value),
            })
          }
        />
      </label>
      <label>
        <input
          type="checkbox"
          checked={t.overrides?.repeated_failure !== false}
          onChange={(e) =>
            set({
              overrides: {
                ...t.overrides,
                repeated_failure: e.target.checked ? undefined : false,
              },
            })
          }
        />
        Move up when the newest failure repeats
      </label>
      <label>
        <input
          type="checkbox"
          checked={t.overrides?.critical_error !== false}
          onChange={(e) =>
            set({
              overrides: {
                ...t.overrides,
                critical_error: e.target.checked ? undefined : false,
              },
            })
          }
        />
        Move up on a critical error{" "}
        <small>(panic, out of memory, segmentation fault)</small>
      </label>
      <div className="field-with-help">
        <label>
          Compaction markers{" "}
          <textarea
            rows={2}
            {...lineBox(
              "compaction-markers",
              t.overrides?.compaction_markers || [],
              (compaction_markers) =>
                set({ overrides: { ...t.overrides, compaction_markers } }),
            )}
          />
        </label>
        <Help>
          (one per line, 8 to 200 characters; text a client writes when it
          replaces the conversation with a summary; empty turns this off)
        </Help>
      </div>
      <fieldset className="auto-route-keywords">
        <legend>
          Your tools{" "}
          <small>
            (added to the built-in coding tools; exact name, any case, with or
            without an mcp__server__ prefix; one per line)
          </small>
        </legend>
        {classLabels.map(({ key, label, hint, read, write }) => (
          <label key={key}>
            {label} <small>({hint})</small>
            <textarea
              rows={2}
              {...lineBox(
                `tool-class-${key}`,
                read(t.tool_classes || {}),
                (names) =>
                  set({ tool_classes: write(t.tool_classes || {}, names) }),
              )}
            />
          </label>
        ))}
      </fieldset>
      <fieldset className="auto-route-boundaries">
        <legend>
          Holds{" "}
          <small>
            (per session; a request without the session header is judged on its
            own and never held)
          </small>
        </legend>
        <label>
          Turns held after moving up{" "}
          <small>(default 2, 0 to 50; 0 = off)</small>
          <input
            type="number"
            min={0}
            max={50}
            step={1}
            placeholder="2"
            value={t.hold?.escalation_turns ?? ""}
            onChange={(e) =>
              hold({ escalation_turns: optionalInt(e.target.value) })
            }
          />
        </label>
        <label>
          Turns on a cheaper tier before moving up again{" "}
          <small>(default 0, up to 50)</small>
          <input
            type="number"
            min={0}
            max={50}
            step={1}
            placeholder="0"
            value={t.hold?.min_cheaper_turns ?? ""}
            onChange={(e) =>
              hold({ min_cheaper_turns: optionalInt(e.target.value) })
            }
          />
        </label>
        <label>
          Session header
          <input
            placeholder="X-Gateway-Session-Id"
            value={t.hold?.header || ""}
            onChange={(e) => hold({ header: e.target.value })}
          />
        </label>
        <label>
          Session state lifetime after the last turn{" "}
          <small>(1m to 24h, default 1h)</small>
          <input
            placeholder="1h"
            value={t.hold?.ttl || ""}
            onChange={(e) => hold({ ttl: e.target.value })}
          />
        </label>
        <label>
          Sessions tracked per replica{" "}
          <small>(100 to 100000, default 10000)</small>
          <input
            type="number"
            min={0}
            max={100000}
            step={1}
            placeholder="10000"
            value={t.hold?.max_entries ?? ""}
            onChange={(e) => hold({ max_entries: optionalInt(e.target.value) })}
          />
        </label>
      </fieldset>
    </fieldset>
  );
}
