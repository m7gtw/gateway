---
title: "Agent evaluations"
description: "An agent evaluation answers one question with numbers: which agent configuration or model solves your tasks most often, and at what cost per solved task."
---

An agent evaluation answers one question with numbers: which agent configuration or model solves your tasks most often, and at what cost per solved task.

1. **You write the tasks once**, with the checks that decide whether each attempt succeeded.
2. **The runner in the Python client** runs every task against every target a few times, checks each outcome on your machine, and records it in the gateway.
3. **The gateway** reads the cost, tokens and model calls of each attempt from its own request log and answers a scorecard per target.

:::note[Nothing of yours runs in the gateway]
The runner executes **on the client**, in your environment. No agent code and no check runs in the gateway, and the runner never runs a command that came from the gateway: command checks come only from your own task file.
:::

## Turn it on

### `agent_evaluations` flag

| Field | Value |
| --- | --- |
| What it does | Records the plan and the outcomes of a client-side agent evaluation and answers a scorecard per target |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | `POST /v1/agent-evals`, `POST /v1/agent-evals/{id}/results`, `GET /v1/agent-evals/{id}`, the console scorecard on each of the evaluation's runs, and an attempt's trace named as its experiment item |
| When off | Those routes answer `404 feature_disabled`, and nothing is written |
| Requires | `experiment_traces` and `evals_public_api` (and `span_store` to store the traces); `durable_usage` for a scorecard that can read `metrics_complete` (see [Read the scorecard](#read-the-scorecard)). A tenant resource with a plan right of the same name: with `feature_plan_entitlements` on, a team runs agent evaluations only when its plan includes both `agent_evaluations` and `experiment_traces` |
| Change it | YAML; at run time from the console (**Settings & sources**, under **Feature flags**) or `PUT /api/v1/admin/features/agent_evaluations` when `feature_management` is on |

```yaml
features:
  agent_evaluations: true
```

**No new permission.** The key needs the scopes `evals:read` and `evals:write` (and `evaluators:read` for judge checks that use a team evaluator), and a console reader needs `evals:read` over the team.

### Steps

1. Turn on the flags in `features`:

   ```yaml
   features:
     evals: true
     evals_public_api: true
     evaluation_results: true
     evaluation_tracing: true
     experiment_traces: true
     span_store: true
     agent_evaluations: true
     # Recommended when a target streams (the Claude Agent SDK always does):
     stream_usage: true
   ```

   `stream_usage` lets the gateway read the token counts a provider reports at the end of a streamed answer. Without it a streamed call is recorded with unknown tokens and unknown cost, and the scorecard says so (never zero).

2. Create a key of the team that will own the results, and allow it the model aliases your targets and judges call. Its scopes:

   - `route:chat` (or `route:*`);
   - `evals:read` and `evals:write`;
   - `evaluators:read`, for judge checks through a team evaluator.

3. Install the Python client (Python 3.11 or later; no dependency of its own) and, only for the targets that use them, the agent SDKs:

   ```bash
   pip install ./clients/python            # m7gtw_prompts
   pip install claude-agent-sdk==0.2.189   # targets of kind claude_agent_sdk (the version tested)
   pip install openai-agents==0.26.0      # targets of kind openai_agents_sdk (the version tested)
   ```

## Write the tasks

A task file is TOML or JSON. It names the evaluation, the dataset the tasks are kept in, the number of trials, the targets and the tasks with their checks.

```toml
name = "support agent"     # the run names start with it; --name sets the whole name
dataset = "agent-tasks"     # a dataset of the team that the runner keeps
trials = 3                  # 1-10 attempts of every task on every target
max_concurrency = 4         # trials at once (1-64)

[[targets]]
label = "small"             # 1-40 letters, digits, dot, dash, underscore
kind = "model"
model = "gpt-small"         # a model alias of the gateway
[targets.settings]
max_turns = 6

[[targets]]
label = "claude-agent"
kind = "claude_agent_sdk"
model = "claude-fast"
[targets.settings]
max_turns = 8
allowed_tools = ["Read", "Write", "Edit"]

[[tasks]]
id = "capital"
prompt = "What is the capital of France? Answer in one word."
expected = "Paris"
[[tasks.checks]]
kind = "predicate"
op = "contains"
value = "Paris"
[[tasks.checks]]
kind = "judge"
model = "judge"
criteria = "The answer names the capital and nothing else."

[[tasks]]
id = "write-file"
prompt = "Write the word done into answer.txt."
timeout_s = 120
files = { "README.md" = "Write your answer in answer.txt." }
[[tasks.checks]]
kind = "command"
argv = ["grep", "-qx", "done", "answer.txt"]
timeout_s = 10
```

### Targets

| `kind` | What runs | Settings (all optional) |
| --- | --- | --- |
| `model` | The model alias through `POST /v1/chat/completions`, with a tool loop over three workspace tools: `read_file`, `write_file`, `list_files` | `max_turns` (8), `tools` (true; false sends no tools), `instructions` (a system message), `temperature` |
| `claude_agent_sdk` | An agent of the Claude Agent SDK, its every model call through the gateway's Messages API | `max_turns` (8), `allowed_tools` (`Read`, `Write`, `Edit`, `Glob`, `Grep`), `permission_mode` (`acceptEdits`), `instructions` (system prompt), `small_model` (the alias for the harness's own short calls; default the target's model) |
| `openai_agents_sdk` | An agent of the OpenAI Agents SDK over the gateway's chat completions, with the same three workspace tools; the SDK's own trace export is turned off | `max_turns` (8), `tools` (true), `instructions`, `api` (`chat`; `responses` uses the Responses API) |
| `custom` | Your own function, from Python only: `run(ctx)` gets the task, the workspace and `ctx.headers`, which it must send on every model call | — |

**How a `claude_agent_sdk` target reaches the gateway:** `ANTHROPIC_BASE_URL` is the gateway, the key goes as a bearer token, and the trial's `traceparent` goes as a custom header. Your own Claude settings and configuration directory are not loaded.

**Capabilities.** The model alias of a `claude_agent_sdk` target serves the `messages` capability; the others serve `chat`.

**What leaves your machine.** Only the settings named in the table are sent to the gateway with the plan, for the comparison; anything else in `settings` stays on your machine.

### Checks

Every check of a task runs after the attempt, in the attempt's own workspace (a fresh directory, with the task's `files`, removed at the end unless `--keep-workspaces`).

| `kind` | Fields | Passes when |
| --- | --- | --- |
| `predicate` | `op`, `value`, `path` | The operator `op` holds; see [Predicate operators](#predicate-operators) |
| `judge` | `model` and `criteria`, or `evaluator` | The judge alias answers `{"pass": true}` for the criteria (with the task and its `expected` answer), or the team's evaluator, read with `GET /v1/evaluators/{name}`, scores the answer past its pass rule |
| `command` | `argv` (a list; no shell), `timeout_s` (60), `expect_exit` (0), `stdout_contains` | The command exits with `expect_exit` (and prints `stdout_contains`) within the timeout |

The judge calls go through the gateway in a trace of their own, so their cost stays apart.

#### Predicate operators

| `op` | Checks |
| --- | --- |
| `contains`, `not_contains`, `equals` (after trimming), `regex` | The final answer |
| `file_exists`, `file_contains`, `file_equals` | The workspace file `path` |
| `tool_called` | A tool of that name was called |
| `max_tool_calls` | At most `value` calls |

From Python, `Predicate(fn=...)` takes any function of the outcome.

#### How a command check runs

- **Process group.** It runs in a process group of its own, killed whole at the timeout; whatever it left running in its group is killed when it ends.
- **Environment.** It gets your environment minus every variable whose name looks like a credential (`API_KEY`, `..._KEY`, `KEY_ID`, `TOKEN`, `SECRET`, `PASSWORD`, `CREDENTIAL`, an `AUTH` word such as `..._AUTH_...`; `GIT_AUTHOR_*` is kept) and any whose value holds the gateway key.
- **Output.** Only the last 64 KiB of its output are read (`stdout_contains` is looked for there).

A check that cannot run (a judge that does not answer, a command that is not installed, a path outside the workspace) gives no verdict: the attempt is an `error` with class `check_error`, not a fail.

## Run it

```bash
export GATEWAY_URL=https://gateway.example.com
export GATEWAY_API_KEY=...            # read from the environment, never from the command line
python -m m7gtw_prompts.agent_eval run tasks.toml
```

| Option | Effect |
| --- | --- |
| `--name NAME` | The evaluation's name (default: the file's `name` and the UTC time). A name the team used before is refused |
| `--trials N`, `--concurrency N` | Override the file |
| `--target LABEL`, `--task ID` | Run only these (repeatable) |
| `--no-report` | Run locally: no plan and no results in the gateway (the model calls are still recorded as usual); the scorecard has no costs |
| `--no-details` | Do not send check details (the tail of a failing command's output, a judge's reason) |
| `--json FILE` | Write the whole report: the plan, the scorecard and every outcome |
| `--min-pass-rate R` | Exit 1 when a target's pass rate is below `R` (default 0: report only) |
| `--keep-workspaces` | Keep each attempt's directory |
| `--allow-insecure-http` | Allow plain HTTP to a gateway that is not on loopback |

| Exit code | Meaning |
| --- | --- |
| `0` | Every target reached `--min-pass-rate` |
| `1` | One did not |
| `2` | The plan or the run was refused |

**You should see:** one line per attempt as it ends, and then the scorecard as a Markdown table.

**If you stop it.** A Ctrl-C records every attempt not yet run as an `error` of class `interrupted`, so an interrupted run never looks better than it was. Attempts already running finish before the process exits, and their workspaces are kept (the path is printed).

### Run it from Python

```python
from m7gtw_prompts.agent_eval import AgentEvalRunner, Task, Target, Predicate, Command, Judge

runner = AgentEvalRunner("https://gateway.example.com", key, max_concurrency=4)
report = runner.run(
    name="nightly-2026-11-27", dataset="agent-tasks", trials=3,
    tasks=[Task("capital", "What is the capital of France?", expected="Paris",
                checks=[Predicate("contains", "Paris"), Judge(criteria="Names Paris", model="judge")])],
    targets=[Target("small", "model", "gpt-small"), Target("agent", "openai_agents_sdk", "gpt-small")],
)
print(report["scorecard"]["recommended"])
```

`run_agent_eval(base_url, key, name=..., dataset=..., tasks=..., targets=..., trials=...)` is the same in one call. The client methods `create_agent_eval`, `record_agent_results` and `get_agent_eval` of `ObservabilityClient` call the API directly, for a runner of your own.

## What the gateway records

### The plan

`POST /v1/agent-evals` opens one experiment run per target, all at one instant of the dataset, named `<name> · <label>`.

- **With `tasks`** (what the runner sends) the tasks are written to the team's dataset `dataset_name`. The runner creates and keeps it the first time (`managed_by: agent_eval`). Afterwards only the tasks whose prompt, expected answer or metadata changed get a new version, recorded as a dataset version by the key.
- **A console dataset is never rewritten by a key.** For a dataset of that name created in the console the request answers `409 dataset_not_runner_kept`.
- **With `task_ids`** instead of `tasks` (from Python, with your own task definitions) the items of a console dataset run as they are.
- **No command is stored.** A task's metadata keeps the kind and name of each check, never a command.

### Each attempt is one trace

The runner mints a W3C trace for every trial before scheduling it and sends its `traceparent` on every model call the trial makes, whatever the harness. The gateway keeps the calls in that trace, and the trial's run item records it. So the trace page names the experiment item and **Traces of this run** lists the run's attempts.

Judge checks run in a second trace of their own.

### Outcomes

`POST /v1/agent-evals/{id}/results` takes 1–100 outcomes. Each holds the target, task and trial, `pass`, `fail` or `error`, a failure class, the trial's wall-clock time, the tool calls the harness made, each check's verdict and the two trace IDs.

A recorded attempt is final:

| The same attempt is sent again | Answer |
| --- | --- |
| With the same traces | A retried post: it replaces the attempt's outcome |
| With other traces | Refused (`409 trial_recorded`), so an attempt's calls are never dropped and a client cannot keep the best of several |
| With a trace that another run item of the team already holds, in any evaluation | Refused (`409 trace_claimed`), so a call is counted once |

### Costs come from the gateway

The scorecard reads the team's own request log rows of each trace, written since the evaluation was planned: a trace of another team's traffic adds nothing, and nothing the client says about cost or tokens is used.

### Failure classes

| Class | Outcome | When |
| --- | --- | --- |
| `wrong_answer` | fail | A predicate or judge check failed |
| `command_failed` | fail | A command check failed |
| `tool_misuse` | fail | A check failed and the harness called a tool with an error, or the same tool with the same arguments three times or more |
| `max_turns` | fail | The harness stopped at its turn limit |
| `timeout` | error | The attempt ran past the task's `timeout_s` (300 by default) |
| `provider_error` | error | A model call through the gateway was refused or failed |
| `agent_error` | error | The harness failed or reported an error |
| `harness_unavailable` | error | The SDK of the target's kind is not installed |
| `check_error` | error | No check failed but one could not run |
| `interrupted` | error | The runner was stopped (Ctrl-C) before the attempt finished; the attempt keeps its trace, so calls it made still count |

## Read the scorecard

`GET /v1/agent-evals/{id}` (key with `evals:read`) and, in the console, **Evals → Experiments**, any run of the evaluation: the **Agent evaluation scorecard** panel shows every target side by side.

| Field | Meaning |
| --- | --- |
| `planned`, `recorded`, `passed`, `failed`, `errors`, `missing` | Trials: tasks × trials, those recorded, and their outcomes |
| `pass_rate` | `passed / planned`: errors and missing trials count as not passed |
| `pass_at_k`, `pass_all_k` | Share of tasks with at least one passing trial, and with every trial passing |
| `agent_cost`, `judge_cost`, `total_cost` | The ledger's valuation of the trials' traces and of their judge traces: `known_usd` is the exact sum of the known amounts, `state` `known`, `partial` (some calls have no known price, or were accepted and are not in the ledger yet), `unknown` or `none` (no call recorded) |
| `cost_per_success_usd` | `total_cost / passed`; a lower bound when `cost_per_success_state` is `partial`; null when the cost is unknown or nothing passed. A trial with a verdict and no call in the ledger (a harness that did not send the trial's `traceparent`, a call outside the gateway) makes the cost `partial`, or `unknown` when nothing is known: never a cheaper figure |
| `input_tokens`, `output_tokens`, `model_calls` | From the ledger (model calls are distinct requests) |
| `tool_calls` | As the runner's harnesses reported them |
| `latency`, `model_latency` | Mean, p50 and p95 of the trial's wall clock (measured by the runner around the harness, its tool calls included and the checks excluded) and of the sum of its model calls' durations |
| `failure_classes` | Count per class |
| `pending_calls` | Calls of the trials' traces and judge traces that the gateway accepted and has not written to the ledger yet. The figures above do not hold them |
| `metrics_state` | Whether the figures are final: `complete`, `pending`, `incomplete` or `unverified` (see below) |
| `metrics_complete` | `true` only when `metrics_state` is `complete` |
| `tasks` | Per task: recorded, passed and errors |
| `recommended` | The target with the lowest cost per success among those within five points of the best pass rate; by pass rate alone when a candidate's cost is not known exactly |

`?trials=<label>` adds that target's trials: outcome, class, latency, tool calls, checks, the two trace IDs and each trace's ledger (with its own `pending_calls`). The console reads the same body at `GET /api/v1/admin/evals/agent-evals/{id}` (`evals:read` over the team; another team's evaluation answers 404).

### When the figures are final

The ledger row of a call is written just after its answer, so a scorecard read right after the last trial can be short of a call. `metrics_state` says whether it is:

| `metrics_state` | Meaning |
| --- | --- |
| `complete` | Every planned trial is recorded, every verdict has a call in the ledger, no cost is unknown or partial, and every call the gateway accepted for the trials' traces is in the ledger |
| `pending` | `pending_calls` is not zero: a call was answered and its ledger row is still being written. The counts and tokens will grow, and the costs read `partial` (a lower bound) until then. It ends by itself, within moments; a call whose write is lost is recorded with an unknown cost when its receipt's lease expires |
| `incomplete` | A trial is missing, a verdict has no call in the ledger, or a cost is unknown or partial |
| `unverified` | Nothing is known to be missing, but the gateway cannot prove it: `durable_usage` is off |

One call of a trial in the ledger does not make the trial complete: a task that takes two calls is `pending` while the second is being written. The gateway knows the calls a trial made from its [durable receipts](/docs/features/durable-usage/), written before each call reaches the provider. With `durable_usage` off no call is recorded before its ledger row, so a call still being written cannot be told from a call never made: the scorecard then reads `unverified`, never `complete`. Turn `durable_usage` on to get `complete`.

In the console, the scorecard's **Metrics** column shows each target's state: **Complete**, **Pending** with the number of calls not in the ledger yet, **Incomplete** (with the missing trials, when there are any) or **Unverified: durable usage is off**.

The runner waits up to five seconds (`settle_s`) for `metrics_complete` before it prints the scorecard; with `durable_usage` off it waits the whole time and prints what the ledger holds then.

### Costs of agent harnesses

:::caution[Prompt-cache writes need a price]
A harness that marks prompt-cache breakpoints (Claude Code, under the Claude Agent SDK, does on every call) is valued only when the model's price covers cache writes. With a manual price book entry of input and output rates alone, those calls are recorded with their tokens and an unknown cost, and the scorecard reads `unknown`.
:::

Use the automatic price catalog for those models (see [automatic pricing](/docs/features/automatic-pricing/): `automatic_price_catalog`, `external_model_catalog` and a price source such as `price_source_cost_map`) or compare their targets by pass rate.

What else to know when reading a harness's cost:

- **Budgets.** Claude Code's calls are also inside the budget profile, so a target under a budget is admitted and each call settles at its measured spend (see [budget profiles](/docs/features/quota-protocols/)).
- **Thinking.** Claude Code also asks for adaptive thinking on every call; thinking is billed inside the output tokens, so those calls are valued like any other (see [valuation](/docs/features/usage-valuation/)).
- **Input tokens.** A scorecard's `input_tokens` is the uncached input the provider reports: the cache reads and writes of such a harness are in its cost, not in that count.
- **Side calls.** Harnesses also make calls of their own (Claude Code's short side calls use `small_model`): they are part of the target's real cost and are counted.

## Where the agents run

The runner, its harnesses and your checks run with your user's rights on the machine that runs them.

| Harness | What it can reach |
| --- | --- |
| `model` and `openai_agents_sdk` | Files only through the three workspace tools, confined to the attempt's directory |
| Claude Code, under the Claude Agent SDK | Its own tools: `Read`, `Glob` and `Grep` accept absolute paths, so an agent can read files outside the workspace; a target that allows `Bash` or sets `permission_mode` to `bypassPermissions` can run anything |

:::caution[Tasks you do not trust]
The runner blanks every credential of the environment it hands to the harness (the gateway key goes only as its token). But for tasks you do not trust, run the runner in a container or a disposable machine.
:::

The plan's `instructions` setting (a system prompt) is sent with the target for the comparison; the reported settings of a target are limited to 2 KiB.

## Limits

| Limit | Value |
| --- | --- |
| Targets | 1–10 |
| Tasks | 1–500; tasks × trials at most 2000 per target |
| Trials | 1–10 |
| Results per request | 1–100 |
| Task input and expected output | 64 KiB each; metadata 4 KiB |
| Target settings | 2 KiB |
| Outcome output | 64 KiB (the runner sends at most 8 KiB, `max_output_chars`) |
| Checks per outcome | 20, details 500 characters |
| Plan body | 4 MiB |

## Isolation

An agent evaluation belongs to the key's team and its organization. A key or a console user of another team or organization reads or writes none of it (404), and the trial traces are read through the usual trace permissions. The scorecard reads only the evaluation team's own ledger rows. See [access control](/docs/features/access-control/).

## Answers

| Status | Code | When |
| --- | --- | --- |
| 404 | `feature_disabled` | A flag is off, or the team's plan lacks `agent_evaluations` or `experiment_traces` |
| 403 | `team_required` | The key has no team |
| 400 | `invalid_request`, `invalid_result` | Bounds, unknown fields, a target, task or trial outside the plan, a failure class on a passing trial |
| 404 | `not_found`, `task_not_found` | No such evaluation or dataset of the team; a task that is not an item of the dataset |
| 409 | `duplicate` | The team already has an evaluation of this name |
| 409 | `dataset_not_runner_kept` | Tasks sent for a dataset created in the console |
| 409 | `trace_claimed` | A trace already recorded for another run item of the team |
| 409 | `trial_recorded` | The trial is already recorded with other traces |
| 409 | `tasks_changed` | The dataset's tasks changed between the runner's write and the plan (another runner of the same dataset name): plan again |
