---
title: "Agent simulation"
description: "An agent simulation tests a conversational agent before real users do. Each scenario of a dataset describes a user: who they are, what they want and how they..."
---

An agent simulation tests a conversational agent before real users do. Each scenario of a dataset describes a user: who they are, what they want and how they behave. A simulated user, a chat model of your team, plays that person against your agent (a model alias of the gateway or your own endpoint) turn by turn, and your evaluators judge each whole conversation.

1. **You write scenarios**, one per dataset item: a goal, a persona, guidelines, the success condition and a turn limit.
2. **The gateway plays each scenario**: the simulated user writes a message, your agent answers, and so on, until the simulated user says the goal is reached, gives up or sees the agent going off topic, or until the turn limit.
3. **Your evaluators judge the transcript**, and the run compares with earlier runs like any experiment.

Every call of both sides is an ordinary gateway request: routed, budgeted, priced and recorded in the request log, the calls of one conversation under one session.

## Turn it on

### `agent_simulation` flag

| Field | Value |
| --- | --- |
| What it does | Experiments whose dataset items are scenarios, each played as one conversation between a simulated user and the agent under test |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | `POST /api/v1/admin/evals/runs` accepts `simulation`; each item of the run is one conversation, one session of the request log, judged as a whole |
| When off | A run with `simulation` is refused with `400 invalid_request`; nothing is called |
| Requires | `experiment_traces` and `session_tracking`; `remote_experiments` when the agent under test is your endpoint. A tenant resource with a plan right of the same name: with `feature_plan_entitlements` on, a team simulates only when its plan includes `agent_simulation` and `experiment_traces` |
| Change it | YAML; at run time from the console (**Settings & sources**, under **Feature flags**) or `PUT /api/v1/admin/features/agent_simulation` when `feature_management` is on |

```yaml
features:
  experiment_traces: true
  session_tracking: true
  agent_simulation: true
```

**No new permission.** Creating a simulation run needs what any experiment needs: `evals:write` over the dataset's team.

## Write the scenarios

A scenario is a dataset item whose input is an object:

| Field | Required | Meaning |
| --- | --- | --- |
| `goal` | yes | What the user wants, in a sentence |
| `persona` | no | Who the user is and how they write |
| `guidelines` | no | What the user knows, refuses or insists on |
| `success` | no | When the goal counts as reached |
| `opening` | no | The first message; without it the simulated user writes one |
| `max_turns` | no | This scenario's turn limit, 1 to 30, under the run's |

Each text is at most 4,000 characters. The item's expected output, if any, is passed to the judges as for any experiment.

```json
{"goal": "Get a refund for order 42", "persona": "An impatient customer who writes short messages", "guidelines": "Refuses to give the card number again", "success": "The assistant confirms the refund", "max_turns": 6}
```

## Run a simulation

Create a run as usual, with a `simulation` object:

```json
{"name": "refunds", "dataset_id": "ds_…", "model": "support-agent", "prompt_id": "support", "evaluator_ids": ["ev_goal", "ev_frustration"], "trials": 3, "simulation": {"user_model": "chat-mini", "max_turns": 8, "temperature": 0.7, "seed": 42, "max_cost_usd": 2, "concurrency": 2}}
```

- `model` and `prompt_id` are the agent under test. The system messages of the prompt, rendered with the scenario's fields as variables, are the agent's instructions.
- `simulation.user_model` is the enabled chat alias that plays the user.
- `simulation.max_turns` is the turn limit, 1 to 30 (default 8); a scenario's own `max_turns` can only lower it.
- `simulation.user_prompt` replaces the simulated user's instructions; it reads `{{goal}}`, `{{persona}}`, `{{guidelines}}` and `{{success}}` and must ask for JSON `{"message": "...", "stop": "continue" | "goal_reached" | "gave_up" | "off_topic"}`.
- `simulation.temperature` (0 to 2) and `simulation.seed` are sent with every simulated-user call and kept with the run, so a rerun asks the simulator the same way. Unset, the alias's defaults apply.
- `simulation.max_cost_usd` is the run's spend ceiling, over the valued cost of every call of the run (both sides and the judges). It is checked before each call; once reached, no conversation takes another turn and the remaining items fail with "the run reached its spend ceiling". 0 or unset is no ceiling. Requests not valued yet do not count, so a run can pass the ceiling by the calls in flight.
- `simulation.concurrency` is how many conversations run at once, 1 to 4 (default 2).
- `dry_run` does not apply: the scenarios, the simulated user's alias and the limits are checked when the run is created, and a bad one refuses the run with `400 invalid_request`.
- A simulated user that stops before writing any message fails its item ("stopped before writing a first message"); a stop on its first call that comes with a message is ignored, since nothing has been said yet.
- An alias whose provider refuses `temperature` or `seed` fails each item with the provider's error; leave them unset for such models. In a run charged to a customer, the simulated user's calls carry the same output bound as the agent's.
- `trials` repeats each scenario (1 to 10), each repetition its own conversation and session. A simulation run takes no `sessions` or `session_evaluator_ids`: each conversation is already judged as a whole by `evaluator_ids`.

### Your endpoint as the agent

With `remote_experiments` on, `remote_endpoint_id` replaces `model`: your service is the agent under test. The endpoint must be in `sync` mode, and a run with an endpoint takes no `prompt_id`. Each agent turn is one signed POST to it, in the remote experiments format, with one item:

```json
{"run_id": "run_…", "run_name": "refunds", "dataset_id": "ds_…", "mode": "sync",
 "items": [{"item_id": "refund.a2", "session_id": "sim-…", "input": {"messages": [{"role": "user", "content": "…"}, {"role": "assistant", "content": "…"}, {"role": "user", "content": "…"}]}}]}
```

`item_id` is the scenario's item with `.a<turn>`, `session_id` is the conversation's, and `input.messages` is the conversation so far. Answer `{"outputs": [{"item_id": "refund.a2", "output": "your agent's answer"}]}`. The signature, retries, timeout and outbound guard are the endpoint's, as in [remote experiments](/docs/features/experiment-traces/#remote-experiments); an endpoint that forwards `traceparent` brings its own spans into the run's traces. The simulated user still runs through the gateway.

## What a run records

- **The item's output** is the transcript, `[user]` and `[agent]` turns, ending with how it ended: `[end: goal_reached after 3 turns]`, `gave_up`, `off_topic` or `turn_limit`.
- **The judges** receive the whole conversation as their input (`{"messages": [...], "simulation": {"end", "turns", "session_id", "scenario"}}`) and the transcript as the output. The gallery's conversation templates (goal completeness, conversation completeness, user frustration, agent task completion) fit it.
- **How the conversations ended**: `GET /api/v1/admin/evals/runs/{id}` answers `simulation.ends`, a count per end (`goal_reached`, `gave_up`, `off_topic`, `turn_limit`) and of the items that failed, with the run's `simulation.config`. The console shows it above the run's results. Many `turn_limit` ends usually mean scenarios without a clear success condition, or a simulator that never stops.
- **The request log** has one session per conversation (`sim-…`), with the agent's calls (`….a<turn>`) and the simulated user's (`….u<turn>`), each priced and charged to the run's team or customer. Their origin is `experiment`, like every experiment call; the session and the request IDs tell a simulation apart.
- **The run's cost** counts every call of both sides and of the judges; the task cost is the conversation calls without the judges.
- **Tokens and latency** of the item are the agent's tokens over the whole conversation and the conversation's duration.

## Read the results with care

A simulated user is a model: it can be more patient, more compliant or more consistent than a person. Read a few transcripts before trusting the scores and keep the personas varied. The gallery's `simulator_drift` judge checks the simulator itself: whether the simulated user kept its persona, goal and guidelines for the whole conversation. A run whose drift scores fail is measuring the simulator, not your agent.
