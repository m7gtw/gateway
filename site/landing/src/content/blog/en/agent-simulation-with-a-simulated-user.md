---
title: "Agent simulation with a simulated user"
description: "Each dataset item is a scenario that a simulated user plays against your agent, turn by turn, and your evaluators judge each whole conversation."
date: 2026-12-04
author: team
category: article
tags: [evals, agents]
docs:
  - title: Agent simulation
    href: /docs/features/agent-simulation/
  - title: Write the scenarios
    href: /docs/features/agent-simulation/#write-the-scenarios
  - title: Remote experiments
    href: /docs/features/experiment-traces/#remote-experiments
  - title: Sessions and end users
    href: /docs/features/sessions-and-users/
draft: false
---

An agent simulation tests a conversational agent before real users do. Each item of a dataset is a scenario: who the user is, what they want and how they behave. A simulated user, a chat alias of your team, plays that person against your agent turn by turn. Your evaluators then judge each whole conversation, and the run compares with earlier runs like any experiment.

## A scenario

A scenario is a dataset item whose input is an object. Only `goal` is required:

```json
{"goal": "Get a refund for order 42", "persona": "An impatient customer who writes short messages", "guidelines": "Refuses to give the card number again", "success": "The assistant confirms the refund", "max_turns": 6}
```

## A run

Create an experiment run as usual, on `POST /api/v1/admin/evals/runs` or in the console's new-run form, with a `simulation` object:

```json
{"name": "refunds", "dataset_id": "ds_…", "model": "support-agent", "prompt_id": "support", "evaluator_ids": ["ev_goal", "ev_frustration"], "trials": 3, "simulation": {"user_model": "chat-mini", "max_turns": 8, "temperature": 0.7, "seed": 42, "max_cost_usd": 2, "concurrency": 2}}
```

- `model` and `prompt_id` are the agent under test. With `remote_experiments` on, a `remote_endpoint_id` replaces `model` and your own service is the agent: the endpoint must be in `sync` mode, the run takes no `prompt_id`, and each turn is one signed POST.
- `simulation.user_model` is the enabled chat alias that plays the user.
- A conversation ends when the simulated user reports `goal_reached`, `gave_up` or `off_topic`, or at the turn limit, `simulation.max_turns`: 8 by default, 30 at most. A scenario's own `max_turns` can only lower it.
- `trials` repeats each scenario 1 to 10 times, each repetition its own conversation.
- `simulation.max_cost_usd` is the run's spend ceiling over both sides and the judges. It is checked before each call, so a run can pass it by the calls in flight.

## What a run records

Every call of both sides is an ordinary gateway request: routed, budgeted, priced and logged, with one session per conversation. The item's output is the transcript, ending with how it ended, for example `[end: goal_reached after 3 turns]`. The run reports a count per end, and its cost counts the agent, the simulated user and the judges.

:::caution[Read a few transcripts first]
A simulated user is a model. It can be more patient, more compliant or more consistent than a person. The gallery's `simulator_drift` judge checks whether the simulated user kept its persona, goal and guidelines. A run whose drift scores fail is measuring the simulator, not your agent.
:::

## Turn it on

```yaml
features:
  experiment_traces: true
  session_tracking: true
  agent_simulation: true
```

`agent_simulation` is off by default, belongs to the Enterprise edition and requires `experiment_traces` and `session_tracking`, plus `remote_experiments` when the agent is your endpoint.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
