---
title: "Agent evaluations: tasks, targets and trials"
description: "A runner in the Python client runs every task on every agent or model a few times, and the gateway answers a scorecard with the cost per solved task."
date: 2026-12-04
author: team
category: article
tags: [evals, agents]
docs:
  - title: Agent evaluations
    href: /docs/features/agent-evaluations/
  - title: Write the tasks
    href: /docs/features/agent-evaluations/#write-the-tasks
  - title: Read the scorecard
    href: /docs/features/agent-evaluations/#read-the-scorecard
  - title: Experiments as traces
    href: /docs/features/experiment-traces/
draft: false
---

An agent evaluation answers one question with numbers: which agent configuration or model solves your tasks most often, and at what cost per solved task. You write the tasks once. A runner in the Python client runs every task on every target for 1 to 10 trials and checks each outcome on your machine. The gateway reads cost, tokens and model calls from its own request log and answers a scorecard per target.

No agent code and no check runs in the gateway. The runner never runs a command that came from the gateway.

## A task file

```toml
name = "support agent"
dataset = "agent-tasks"
trials = 3

[[targets]]
label = "small"
kind = "model"
model = "gpt-small"

[[targets]]
label = "claude-agent"
kind = "claude_agent_sdk"
model = "claude-fast"

[[tasks]]
id = "write-file"
prompt = "Write the word done into answer.txt."
files = { "README.md" = "Write your answer in answer.txt." }
[[tasks.checks]]
kind = "command"
argv = ["grep", "-qx", "done", "answer.txt"]
```

A target is a model alias of the gateway (with a small tool loop over three workspace tools), an agent of the Claude Agent SDK, an agent of the OpenAI Agents SDK, or a function of yours. A check is a predicate on the answer, a judge, or a command run in the trial's workspace. Each trial gets its own workspace.

## Run it

```bash
export GATEWAY_URL=https://gateway.example.com
export GATEWAY_API_KEY=...
python -m m7gtw_prompts.agent_eval run tasks.toml --min-pass-rate 0.8
```

The runner prints one line per attempt and then the scorecard. With `--min-pass-rate`, it exits 1 when a target is below the rate, so a CI job can fail on it.

Every model call of a trial carries the trial's `traceparent`, so each trial is one trace, and the trace page names its experiment item. Judge checks run in a trace of their own.

## The scorecard

`GET /v1/agent-evals/{id}` and the console, under **Evals → Experiments**, show every target side by side:

- pass rate, where errors and missing trials count as not passed;
- pass@k and pass^k: the share of tasks with at least one passing trial, and with every trial passing;
- agent cost and judge cost from the gateway's ledger, and cost per successful task;
- tokens, model and tool calls, latency p50 and p95, and failure classes;
- a recommended target: the lowest cost per success among those within five points of the best pass rate.

A cost the ledger does not know is reported as `partial` or `unknown`, never as zero.

## Turn it on

```yaml
features:
  evals: true
  evals_public_api: true
  evaluation_results: true
  evaluation_tracing: true
  experiment_traces: true
  span_store: true
  agent_evaluations: true
```

`agent_evaluations` is off by default, belongs to the Enterprise edition and requires `experiment_traces` and `evals_public_api`. The key needs the scopes `evals:read` and `evals:write`, besides `route:chat` for the model calls.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
