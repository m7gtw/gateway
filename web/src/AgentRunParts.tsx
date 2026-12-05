import {
  basisExplanation,
  basisLabel,
  taskWording,
  type AgentRunTask,
} from "./agentRunModel.ts";

// Small parts the Agent runs list and the run thread share.

// TaskText draws a run's task. The text is the caller's content: it is
// always a text node, never markup.
export function TaskText({ task }: { task: AgentRunTask | undefined }) {
  const w = taskWording(task);
  return w.content ? (
    <span className="agent-run-task is-content">{w.text}</span>
  ) : (
    <span className="agent-run-task is-state">{w.text}</span>
  );
}

export function BasisChip({
  basis,
  server,
  prefix = "",
}: {
  basis: string | undefined;
  server?: Record<string, string>;
  prefix?: string;
}) {
  if (!basis) return null;
  return (
    <span
      className={`trace-chip agent-run-basis agent-run-basis-${basisLabel(basis)}`}
      title={basisExplanation(basis, server)}
    >
      {prefix}
      {basisLabel(basis)}
    </span>
  );
}
