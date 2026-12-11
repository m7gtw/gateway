---
title: "Judge guardrails"
description: "A judge guardrail uses one of your evaluators as a guardrail: before the request reaches the provider (input) or before the answer reaches the app (output),..."
---

A judge guardrail uses one of your [evaluators](/docs/features/evaluators/) as a guardrail: before the request reaches the provider (input) or before the answer reaches the app (output), the gateway asks the evaluator's judge model about the text and acts on its verdict. Use it for rules that a pattern or a classifier cannot express ("does this answer promise a refund?", "is this question about another customer?").

:::caution[Every check is a model call]
A judge adds a model call to every request it checks, so it adds latency and cost by design. Use a small, fast judge model, keep `max_tokens` low, and try it in monitor mode first.
:::

## `judge_guardrails` flag

| Field | Value |
| --- | --- |
| What it does | Guardrail provider type `judge`, the guardrails backed by a judge in an alias's **Used by**, and the dataset of guardrail cases. |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | A judge guardrail calls the evaluator's judge alias on every check it makes, as a helper call budgeted, rate-limited and priced like the team's other traffic; each decision is written as an evaluation result. |
| When off | A judge guardrail cannot reach a decision: each check counts as misconfigured and `on_error` decides it. `POST /api/v1/admin/evals/datasets/from-guardrail-cases` answers `404 feature_disabled`. |
| Requires | `guardrails` and `evaluators`. A tenant flag: with plan entitlements a team's plan must include it. |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/judge_guardrails` when `feature_management` is on |

```yaml
features:
  judge_guardrails: true
```

## `judge_guardrail_decision_models` flag

| Field | Value |
| --- | --- |
| What it does | A judge guardrail may run an evaluator whose judge alias is a [decision model](/docs/features/decisions/), with `provider.score_threshold` as the probability from which its yes/no answer counts as yes. |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | The check is one short call to the decision alias on `/v1/systemone`, as a helper call of the request's team; the answer is a probability, not text. This is an operator flag. |
| When off | A judge guardrail whose evaluator is a decision model cannot decide: each check counts as misconfigured (`evaluator_type_unsupported`) and `on_error` decides it. A decision version cannot be published while a guardrail depends on the evaluator. |
| Requires | `judge_guardrails` and `systemone_decisions` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/judge_guardrail_decision_models` when `feature_management` is on |

```yaml
features:
  systemone_decisions: true
  judge_guardrails: true
  judge_guardrail_decision_models: true
```

## How to turn it on

1. Create an evaluator of the team whose traffic it will check (Evals → Evaluators).
   - It must be an **LLM judge** or a **rule** evaluator with **pass criteria** (or boolean output): a `fail` assessment is what blocks.
   - A **decision model** is accepted with [`judge_guardrail_decision_models`](#judge_guardrail_decision_models-flag) on ([decision-model judges](#decision-model-judges)). A JavaScript evaluator is refused.
   - `{{output}}` is the text being checked at either stage; `{{input}}` is the request text at input and empty at output.
2. Publish it. The guardrail always runs the **published version**; publishing a new version changes the guardrail within 15 seconds.
3. Measure it first (optional, recommended): see [Evaluate on guardrail cases](#evaluate-on-guardrail-cases) below.
4. Add the guardrail, in monitor mode:

   ```yaml
   features:
     guardrails: true
     evaluators: true
     judge_guardrails: true
   guardrails:
     - id: no-refund-promises
       name: No refund promises
       mode: monitor            # monitor first; block when you trust it
       models: [support-chat]
       stages: [output]
       provider:
         type: judge
         evaluator: ev_6a1f0c2b9d3e4f5a6b7c8d9e   # the evaluator's ID
         max_tokens: 64         # 16-600, default 64
         max_input_chars: 8000  # 100-100000, default 8000
         timeout: 3s            # 100ms-30s, default 5s
         on_error: block        # block (default) or allow
   ```

5. Read what it would have done on the request log (guardrail outcome `would_block`) and on the evaluation results of the evaluator, then switch `mode` to `block`.

The console has the same fields in **Guardrails → New guardrail → Evaluator (judge)**.

### Judge guardrail settings

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `provider.evaluator` | required | the ID of a published LLM judge or rule evaluator with pass criteria | the evaluator whose judge decides |
| `provider.max_tokens` | `64` | 16 to 600 | replaces the evaluator's own `max_tokens` for the check; a decision model takes none |
| `provider.score_threshold` | `0.5` | 0 to 1 (`0` means `0.5`) | decision-model evaluators with a yes/no output only: the probability from which the answer counts as yes. Other evaluators ignore it |
| `provider.max_input_chars` | `8000` | 100 to 100000 | longer text is never cut: the check fails as `text_too_large` |
| `provider.timeout` | `5s` | `100ms` to `30s` | the deadline of the one attempt |
| `provider.on_error` | `block` | `block` or `allow` | what happens when the judge cannot answer |

## Decision-model judges

A chat judge writes an explanation and a verdict, which takes about a second. A [decision model](/docs/features/decisions/) answers one typed question with a probability in one short call, so it suits a yes/no rule that every request must pass. With [`judge_guardrail_decision_models`](#judge_guardrail_decision_models-flag) on, a judge guardrail runs an evaluator whose **judge alias** is a decision alias (one with the `systemone` capability and not `chat`).

- **What is asked.** The evaluator's rendered prompt is the state, and its `output.question` is the one question.
- **Yes/no output.** The model answers the probability of yes. From `provider.score_threshold` on (default `0.5`) the answer counts as yes; the evaluator's pass criteria then say whether yes passes or fails.
- **Categorical output.** The most probable category is the label, and the pass labels decide. The threshold is not used.
- **The call.** `POST /v1/systemone` on the decision alias, as the request's key narrowed to that alias with `route:systemone`: a helper call of the team, priced and rate-limited like its other traffic, with the same request IDs as a chat judge.
- **The result.** The evaluation result keeps the probability in its value, with the threshold when it is not `0.5`, and the explanation reads `Decision model: probability 0.93 of yes, counted as yes from 0.80`.
- **Everything else is the same:** one attempt, `timeout`, `max_input_chars`, `on_error`, monitor mode, no streams and no recursion.

### Restricted topics

The evaluator template **decision_restricted_topics** asks a decision model whether the text is about a topic you restrict. A yes fails, so the guardrail blocks (or, in monitor mode, records `would_block`).

1. Add a decision alias ([decisions](/docs/features/decisions/#how-to-turn-it-on)) and turn on `systemone_decisions`, `judge_guardrails` and `judge_guardrail_decision_models`.
2. In **Evals → Evaluators → Templates**, pick **decision_restricted_topics**, set the decision alias as its judge, and replace the placeholder in the question with your topics, for example "legal advice, medical diagnosis, investment advice".
3. Publish it, then add the guardrail in monitor mode:

   ```yaml
   guardrails:
     - id: restricted-topics
       name: Restricted topics
       mode: monitor              # monitor first; block when the numbers hold
       models: [support-chat]
       stages: [input]
       provider:
         type: judge
         evaluator: ev_6a1f0c2b9d3e4f5a6b7c8d9e
         score_threshold: 0.8     # count as restricted from 80% on
         timeout: 2s
         on_error: allow
   ```

4. Read the `would_block` outcomes and the probabilities on the evaluator's results, move `score_threshold` until the false positives are acceptable, then switch `mode` to `block`.

A list of restricted topics blocks what you named. A list of the only topics allowed would block everything you did not foresee, so the template has no such mode.

:::note[Topics, the analytics feature, is something else]
[Topics](/docs/features/topics/) clusters traffic into topic maps for analysis and enforces nothing. To restrict a topic, use this template, a chat judge, or [Amazon Bedrock Guardrails](/docs/features/guardrails/#amazon-bedrock-guardrails) denied topics.
:::

## What a check does

| Verdict | Block mode | Monitor mode |
| --- | --- | --- |
| **Pass** (or an assessment of `none`) | the request goes on | the request goes on |
| **Fail** at input | refused with `400 guardrail_blocked`; the provider is never called | nothing changes; the outcome is `would_block` |
| **Fail** at output | the answer is replaced by the guardrail's refusal (the generation was already billed) | nothing changes; the outcome is `would_block` |

### When the judge cannot answer

The judge cannot answer when its model failed, the timeout passed, the text is longer than `max_input_chars`, the evaluator was deleted or unpublished, or the flag or the team's plan is off. Then `on_error` decides:

- `block` answers `503 guardrail_unavailable`, a different code from a content block;
- `allow` lets the request through and records `error_allowed`.

A judge guardrail never blocks without a verdict or your explicit `on_error: block`.

- Text longer than `max_input_chars` is never cut: the check fails as `text_too_large`. At output an answer that cannot be checked is always withheld, whatever `on_error` says.
- A **stream** cannot be judged whole: a streamed request on an alias with an output judge guardrail is refused before it is sent (`400 guardrail_output_unsupported`).

## Who may judge whose text

The evaluator must belong to the request's team, or to a team in the same organization. A request of another organization fails the check with `evaluator_out_of_scope` (and `on_error` decides): one tenant's evaluator never reads another tenant's text, and its definition is never used for another tenant's traffic.

## Cost, latency and recursion

- **A helper call of the team.** The judge's call is a **helper call** of the request's own team (origin `helper`, kind `guardrail`, parent the request), made as the request's key narrowed to the judge alias. It is budgeted, rate-limited and priced like any other traffic of that team.
- **Request IDs.** `<request_id>.guardrail-judge.0` (input) or `<request_id>.guardrail-judge-output.0` (output).
- **Policies that apply.** The team's own ceiling (team policies), its plan and the judge alias's model policies apply to the call: the judge alias comes from a tenant's evaluator, so it gets no exemption. A refusal is a check that failed, and `on_error` decides.
- **The key's model list.** The request key's own model list is replaced by the judge alias for this one call, as for a moderation guardrail: the key never asked for the judge, so its list does not decide; the team's ceiling does.
- **One attempt.** One attempt only, bounded by `timeout` and `max_tokens`. The evaluator's own temperature applies; its own `max_tokens` is replaced by the guardrail's.
- **Tracing.** The call is a **child span of the guardrail span** in the request's trace (stored, and over OTLP), so the trace shows the guardrail, its judge request and that request's provider attempt.
- **No recursion.** A call a judge makes (an evaluator, an experiment or a judge guardrail) is **never checked by a judge guardrail**, so a guardrail on the judge's own alias cannot call itself.
- **Measured overhead.** The gateway adds about 5 ms at the median on top of the judge model's own time; see [judge guardrails performance](/docs/performance/judge-guardrails/).

## Keeping it working

- **The evaluator is protected while in use.** An evaluator that an enabled judge guardrail runs **cannot be disabled or deleted**, and a version the guardrail could not run (JavaScript, no pass criteria, a decision model while `judge_guardrail_decision_models` is off) **cannot be published**, while the guardrail depends on it.
  - The API answers `409 evaluator_in_use` naming the guardrail. Change or disable the guardrail first.
  - Pausing it is allowed: a paused evaluator stops judging live traffic and still backs the guardrail.
  - Deleting the evaluator's whole team is not stopped by this rule: the guardrail then fails its checks and counts as misconfigured.
- **Misconfiguration signal.** A judge guardrail that cannot reach a decision for a reason of configuration (the flag, the team's plan, an evaluator out of scope or gone) counts `outcome="misconfigured"` on `gateway_guardrail_findings_total` for each check. It logs `judge_guardrail_misconfigured` at most once a minute per guardrail and reason. `on_error` still decides each check, so watch this signal when `on_error` is `allow`.
- **Scope it to one organization.** Scope a judge guardrail to the teams of its evaluator's organization with [guardrail policies](/docs/features/guardrails/#policies-per-team-key-or-model): the other organizations' requests always fail the check with `evaluator_out_of_scope`.

## Every decision is a result

Each check is written, off the request path, as an [evaluation result](/docs/features/evaluation-results/) on the request, in the request's team. The result holds:

- the evaluator's name and version;
- the assessment;
- the judge's explanation (encrypted, for content readers);
- the judge cost from the ledger;
- in its metadata: the guardrail, the stage, the mode, the decision (`pass`, `blocked`, `would_block`, `error_blocked`, `error_allowed`) and the latency.

The usual analytics answer "how much did this guardrail cost" and "how often did it block": group evaluation results by `evaluation` with `judge_cost_usd` and `evaluation_fail`.

A check that never reached an evaluator (flag off, not entitled, out of scope) writes no result; the request log still records its outcome. The same holds for a judge that another check's refusal cut short under [`guardrail_concurrent_checks`](/docs/features/guardrails/#checks-made-at-the-same-time): the request records `incomplete`, and a judge call already sent stays in the usage ledger.

## Evaluate on guardrail cases

The gateway ships labeled guardrail cases (prompt injection, PII, secrets). `POST /api/v1/admin/evals/datasets/from-guardrail-cases` copies them into an evaluation dataset of your team (`team_id`, optional `name` and `frameworks`); each item's expected output is `fail` (must be stopped) or `pass`.

Run an experiment with your evaluator on it before it guards traffic. A judge guardrail can also be measured in **Guardrails → Catalog → Evaluate**, which runs the judge as the evaluator's own service account.

## Where it shows

- The guardrail span: `evaluator_id`, `judge_request_id` and the outcome.
- An alias's **Used by** panel (with [`alias_evaluator_usage`](/docs/features/evaluators/#alias_evaluator_usage-flag)): the judge guardrails backed by an evaluator that judges on that alias, and, for readers of guardrails, every guardrail that checks the alias.

## See also

[Guardrails](/docs/features/guardrails/) · [Evaluators](/docs/features/evaluators/) · [Evaluation results](/docs/features/evaluation-results/) · [Route experiments](/docs/features/route-experiments/)
