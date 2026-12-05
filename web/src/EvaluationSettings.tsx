import { useEffect, useState } from "react";
import { api } from "./api";
import "./evaluationSettings.css";
import {
  declaredEvaluatorLine,
  type DeclaredEvaluator,
} from "./evaluatorLibrary";

// The effective `evaluation` block of the configuration file, read from
// GET /evaluation/settings: the evaluator runtime of evaluators,
// the label bounds of the evaluation series and the monitor
// scheduler's settings, each marked default or configured, and
// the monitors declared in YAML. The block is read at startup: it is set
// in the configuration and the console shows it under the same names. One
// view serves the three places that show a part of it.
type DeclaredMonitor = {
  id: string;
  name: string;
  team_id: string;
  type: string;
  evaluation?: string;
  evaluator_id?: string;
  assessment?: string;
  value?: string;
  query?: string;
  comparison?: string;
  threshold: number;
  warning_threshold?: number;
  window?: string;
  every?: string;
  min_count?: number;
  no_data?: string;
  renotify?: string;
  severity?: string;
  channels?: string[];
  disabled?: boolean;
};

export type EvaluationSettingsView = {
  evaluation: {
    trace_idle?: string;
    session_idle?: string;
    span_delay?: string;
    worker_concurrency?: number;
    test_max_targets?: number;
    max_variable_bytes?: number;
    job_retention_days?: number;
    max_run_targets?: number;
    code?: Record<string, number>;
    evaluators?: DeclaredEvaluator[];
    metrics?: {
      max_evaluations: number;
      max_value_labels: number;
      team_label: boolean;
      max_teams: number;
    };
    // (remote_experiments).
    remote_experiments?: {
      timeout_ms: number;
      max_timeout_ms: number;
      max_retries: number;
      max_concurrency: number;
      max_batch_items: number;
      callback_wait: string;
      allowed_private_cidrs: string[];
      allow_loopback_http: boolean;
    };
    monitors?: {
      tick: string;
      max_per_team: number;
      backtest_days: number;
      console_url: string;
      items: DeclaredMonitor[];
    };
  };
  seconds?: { trace_idle?: number; session_idle?: number; span_delay?: number };
  sources: Record<string, string>;
  features?: Record<string, boolean>;
  applies?: string;
};

export type EvaluationSettingsPart =
  | "evaluators"
  | "metrics"
  | "monitors"
  | "remote";

// useEvaluationSettings reads the block once; null while loading or when
// the gateway does not answer it.
export function useEvaluationSettings(): EvaluationSettingsView | null {
  const [settings, setSettings] = useState<EvaluationSettingsView | null>(null);
  useEffect(() => {
    const controller = new AbortController();
    api<EvaluationSettingsView>("/evaluation/settings", {
      signal: controller.signal,
    })
      .then((r) => {
        if (r?.evaluation && r.sources) setSettings(r);
      })
      .catch(() => undefined);
    return () => controller.abort();
  }, []);
  return settings;
}

// declaredLine writes a YAML monitor's own fields, as declared.
function declaredLine(m: DeclaredMonitor): string {
  const parts = [`type ${m.type}`];
  if (m.evaluation) parts.push(`evaluation ${m.evaluation}`);
  if (m.evaluator_id) parts.push(`evaluator_id ${m.evaluator_id}`);
  if (m.assessment) parts.push(`assessment ${m.assessment}`);
  if (m.value) parts.push(`value ${m.value}`);
  if (m.query) parts.push(`query ${m.query}`);
  if (m.comparison) parts.push(`comparison ${m.comparison}`);
  if (m.type !== "evaluator_health") parts.push(`threshold ${m.threshold}`);
  if (m.warning_threshold !== undefined)
    parts.push(`warning_threshold ${m.warning_threshold}`);
  if (m.window) parts.push(`window ${m.window}`);
  if (m.every) parts.push(`every ${m.every}`);
  if (m.min_count) parts.push(`min_count ${m.min_count}`);
  if (m.no_data) parts.push(`no_data ${m.no_data}`);
  if (m.renotify) parts.push(`renotify ${m.renotify}`);
  if (m.severity) parts.push(`severity ${m.severity}`);
  if (m.channels?.length) parts.push(`channels ${m.channels.join(", ")}`);
  if (m.disabled) parts.push("disabled");
  return parts.join(" · ");
}

// A row: the YAML name, the value in effect, the key of its source and,
// for the evaluator runtime, what the setting does.
type Row = [name: string, value: string, source: string, help?: string];

// settingRows are the part's keys under their YAML names; null when the
// gateway did not answer that part.
export function settingRows(
  settings: EvaluationSettingsView,
  part: EvaluationSettingsPart,
): Row[] | null {
  const e = settings.evaluation;
  if (part === "evaluators") {
    if (e.trace_idle === undefined) return null;
    const row = (
      key: string,
      value: string | number | undefined,
      help: string,
    ): Row => [`evaluation.${key}`, String(value ?? ""), key, help];
    return [
      row(
        "trace_idle",
        e.trace_idle,
        "How long a trace must receive no new span before a trace evaluator judges it",
      ),
      row(
        "session_idle",
        e.session_idle,
        "How long a session must be idle before a session evaluator judges it",
      ),
      row(
        "span_delay",
        e.span_delay,
        "How long a span evaluator waits after the span ends, so late spans and captured content are stored",
      ),
      row(
        "worker_concurrency",
        e.worker_concurrency,
        "Evaluator runs one gateway process executes at once",
      ),
      row(
        "test_max_targets",
        e.test_max_targets,
        "The most targets one automatic test of the editor judges",
      ),
      row(
        "max_variable_bytes",
        e.max_variable_bytes,
        "The most bytes one resolved variable carries into a judge prompt",
      ),
      row(
        "job_retention_days",
        e.job_retention_days,
        "How many days finished runs stay in the execution log",
      ),
      ...(e.max_run_targets !== undefined
        ? [
            row(
              "max_run_targets",
              e.max_run_targets,
              "The most targets one run on chosen traffic takes",
            ),
          ]
        : []),
      ...Object.entries(e.code ?? {}).map(
        ([key, value]): Row => [
          `evaluation.code.${key}`,
          String(value),
          `code.${key}`,
          "A limit of one run of a code evaluator",
        ],
      ),
    ];
  }
  if (part === "metrics") {
    const m = e.metrics;
    if (!m) return null;
    return [
      [
        "evaluation.metrics.max_evaluations",
        String(m.max_evaluations),
        "max_evaluations",
      ],
      [
        "evaluation.metrics.max_value_labels",
        String(m.max_value_labels),
        "max_value_labels",
      ],
      ["evaluation.metrics.team_label", String(m.team_label), "team_label"],
      ["evaluation.metrics.max_teams", String(m.max_teams), "max_teams"],
    ];
  }
  if (part === "remote") {
    const remote = e.remote_experiments;
    if (!remote) return null;
    return [
      [
        "evaluation.remote_experiments.timeout_ms",
        String(remote.timeout_ms),
        "timeout_ms",
      ],
      [
        "evaluation.remote_experiments.max_timeout_ms",
        String(remote.max_timeout_ms),
        "max_timeout_ms",
      ],
      [
        "evaluation.remote_experiments.max_retries",
        String(remote.max_retries),
        "max_retries",
      ],
      [
        "evaluation.remote_experiments.max_concurrency",
        String(remote.max_concurrency),
        "max_concurrency",
      ],
      [
        "evaluation.remote_experiments.max_batch_items",
        String(remote.max_batch_items),
        "max_batch_items",
      ],
      [
        "evaluation.remote_experiments.callback_wait",
        remote.callback_wait,
        "callback_wait",
      ],
      [
        "evaluation.remote_experiments.allowed_private_cidrs",
        remote.allowed_private_cidrs.join(", ") || "none",
        "allowed_private_cidrs",
      ],
      [
        "evaluation.remote_experiments.allow_loopback_http",
        String(remote.allow_loopback_http),
        "allow_loopback_http",
      ],
    ];
  }
  const mon = e.monitors;
  if (!mon) return null;
  return [
    ["evaluation.monitors.tick", mon.tick, "tick"],
    [
      "evaluation.monitors.max_per_team",
      String(mon.max_per_team),
      "max_per_team",
    ],
    [
      "evaluation.monitors.backtest_days",
      String(mon.backtest_days),
      "backtest_days",
    ],
    [
      "evaluation.monitors.console_url",
      mon.console_url || "not set: alert links are console paths",
      "console_url",
    ],
  ];
}

const partSummary: Record<EvaluationSettingsPart, string> = {
  evaluators: "idle windows, worker and test bounds of the evaluators",
  metrics: "label bounds of the evaluation series on /metrics",
  monitors: "scheduler, limits and monitors declared in YAML",
  remote: "bounds and outbound policy of remote experiments",
};

// SettingsView draws one part of the block. A caller that already holds
// the block passes it; otherwise the view reads it itself.
function SettingsView({
  settings,
  part,
}: {
  settings: EvaluationSettingsView | null;
  part: EvaluationSettingsPart;
}) {
  if (!settings) return null;
  const rows = settingRows(settings, part);
  if (!rows) return null;
  const mark = (key: string) =>
    settings.sources[key] === "configuration" ? "configured" : "default";
  const items =
    part === "monitors" ? (settings.evaluation.monitors?.items ?? []) : [];
  const declared =
    part === "evaluators" ? (settings.evaluation.evaluators ?? []) : [];
  return (
    <details
      className={`${part === "evaluators" ? "panel " : ""}evaluation-settings is-${part}`}
      data-testid="evaluation-settings"
    >
      <summary>
        Settings <small>{partSummary[part]}</small>
      </summary>
      <dl aria-label="Evaluation settings">
        {rows.map(([name, value, source, help]) => (
          <div key={name}>
            <dt>
              <code>{name}</code>
            </dt>
            <dd>
              {value} <small>({mark(source)})</small>
              {help && <small className="setting-help">{help}</small>}
            </dd>
          </div>
        ))}
      </dl>
      {items.length > 0 && (
        <ul aria-label="Monitors declared in YAML">
          {items.map((m) => (
            <li key={m.id}>
              <strong>{m.name}</strong> <small>({m.team_id})</small>:{" "}
              {declaredLine(m)}
            </li>
          ))}
        </ul>
      )}
      {declared.length > 0 && (
        <ul aria-label="Evaluators declared in YAML">
          {declared.map((d) => (
            <li key={d.id}>
              <strong>{d.name}</strong> <small>({d.team_id})</small>:{" "}
              {declaredEvaluatorLine({
                id: d.id,
                team_id: d.team_id,
                name: d.name,
                code: d.code,
                judge_model: d.judge_model,
                scope: d.scope,
                filter: d.filter,
                sample_rate: d.sample_rate,
                runs_on: d.runs_on,
                status: d.status,
              })}
            </li>
          ))}
        </ul>
      )}
      <small>
        Set in the <code>evaluation</code> block of the gateway configuration
        (YAML) and read at startup: change it there and restart. The console
        shows the values in effect.
      </small>
    </details>
  );
}

function SelfLoading({ part }: { part: EvaluationSettingsPart }) {
  return <SettingsView settings={useEvaluationSettings()} part={part} />;
}

export function EvaluationSettings({
  part,
  settings,
}: {
  part: EvaluationSettingsPart;
  settings?: EvaluationSettingsView | null;
}) {
  if (settings !== undefined)
    return <SettingsView settings={settings} part={part} />;
  return <SelfLoading part={part} />;
}
