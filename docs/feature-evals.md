# Evals, prompts and Playground

The gateway includes the full evaluation cycle: datasets, experiments, judges and human annotation on real traffic. Alongside it come versioned prompts and a Playground for testing, so you can measure before you switch models or change a prompt.

This page is the overview: each row below names its flag and links to the page that documents it.

## Evals

Four flags build the base that the other evaluation features use:

- **`evaluation_results`:** every score is an [evaluation result](evaluation-results.md) attached to the span, trace or session it judged, shown on the request log and the trace, and exported over OTLP.
- **`evaluation_tracing`:** each judge run is [its own trace linked to what it judged](evaluation-tracing.md); request log rows say whether a request came from your application, a judge or an experiment; evaluators report health and 7-day cost; and Cost shows evaluation spend as its own line.
- **`evaluation_metrics`:** every result is also a [metric](evaluation-metrics.md): Prometheus and OTLP series with a pass-rate formula, evaluation metrics and dimensions in the analytics query, and a Quality tab on the Usage screen.
- **`evaluation_monitors`:** a team sets [monitors](evaluation-monitors.md) over an evaluator's pass rate, result count, judge spend, a span query or an evaluator's health, with a backtest, and is told through its alert channels when one crosses its threshold and when it recovers.

### Evaluation features

| Feature | What it does | Flag | Learn more |
|---|---|---|---|
| **Evaluators** | An evaluator owns where it runs: span, trace or session scope with idle windows, a query-language filter, sampling and status; every save is a version with a readable spec, compare and restore; the editor tests on real traffic and shows the weekly volume and cost before Publish; a daily cost ceiling | `evaluators` | [Evaluators](evaluators.md#evaluators-flag) |
| **Code, templates, runs on chosen traffic** | JavaScript code evaluators in the extension sandbox with no host operation, a library of more than 60 judges, decision models, code and rules with fixtures, and Evaluate selection, a query over past traffic or a run on one trace, with progress and cancel | `code_evaluators` | [Evaluators](evaluators.md#code-evaluators) |
| **Datasets** | Versioned inputs and expected outputs, imported from CSV or from real captures | `evals` | [Evals](evals.md) |
| **Experiments** | Runs a dataset against a model or prompt and compares runs side by side, with charts | `evals` | [Evals](evals.md) |
| **Experiments as traces** | Each item one trace with its judges nested, dataset version history with diff, notes and restore, a run on an older version, Add to dataset from a span, judging a past run again with an estimate, the experiment_finished alert and the experiments an alias serves | `experiment_traces` | [Experiments as traces](experiment-traces.md) |
| **Remote experiments** | The team's own service executes the items, signed, behind the outbound URL guard; outputs answered or posted back, judged like any other | `remote_experiments` | [Remote experiments](experiment-traces.md#remote-experiments) |
| **Comparison summaries** | A short summary of compared runs through the team's chosen alias, estimated first, never stored | `experiment_summaries` | [Comparison summaries](experiment-traces.md#comparison-summaries) |
| **Regression suites** | Assertions (evaluators or sentences) over a dataset with trials, a pass threshold and a minimum pass rate, and a CI verdict with exit codes | `regression_suites` | [Regression suites](experiment-traces.md#regression-suites) |
| **Agent evaluations** | Tasks × targets × trials run on the client (Python runner and CLI; model aliases, the Claude Agent SDK, the OpenAI Agents SDK) with predicate, judge and command checks; each trial one trace; a scorecard with pass rate, pass@k, cost per successful task from the ledger, latency and failure classes | `agent_evaluations` | [Agent evaluations](agent-evaluations.md) |
| **Agent simulation** | Scenarios (goal, persona, guidelines, success, turn limit) played by a simulated user, a chat alias of the team, against the agent under test (an alias or the team's endpoint) until the goal, a give-up, off topic or the turn limit; each conversation one session of priced requests, judged as a whole by the run's evaluators; repetitions, a spend ceiling, a concurrency limit and a count of how conversations ended | `agent_simulation` | [Agent simulation](agent-simulation.md) |
| **LLM-as-judge evaluators** | LLM judge with templates, code evaluators and a decision-model judge | `evals` | [Evals](evals.md) |
| **Scores** | Numeric, categorical and boolean scores, also through the API (`POST /v1/scores`) | `evals` | [Evals](evals.md) |
| **Real traffic** | Captures samples of real requests (encrypted, with retention) and judges them with evaluators filtered in the query language | `eval_capture` | [Evals](evals.md) |
| **One capture policy** | Rules judge chat, Messages, Responses and generateContent requests, streams included, from the team's content capture: the request after guardrail masking and the answer, never the request as received | `content_capture_evaluation` | [Content capture](content-capture.md#one-policy-for-audit-and-evaluation-content_capture_evaluation) |
| **Reasoning and images for judges** | An evaluator can opt in to read the model's reasoning (`include_reasoning`), kept apart from the answer; a multimodal judge gets captured images back from the media store | `content_capture_reasoning`, `content_capture_media` | [Content capture](content-capture.md#the-models-reasoning-content_capture_reasoning) |
| **Annotation queues** | Human reviewers score, correct the output and comment, with mentions and Markdown | `eval_capture` | [Evals](evals.md) |
| **Human review** | A queue takes traces and spans and shows each item as the trace view does, with the judges' results; several people review one item under their own locks, and the item carries every reviewer's value, the final value of each field and whether they differed; item assignment, required fields, drafts, export, and calibration of each judge against the reviewers | `review_multi_annotator` | [Human review](human-review.md) |
| **Review automations** | A rule in the query language fills a review queue or a dataset from live traffic, forward only, with a sample rate and caps | `review_automations` | [Human review](human-review.md#automations) |
| **Topics** | Traces, sessions and agent runs clustered into named topics per facet (Intent, Sentiment, Outcome, Issues, Signals) on your own models and keys: live maps and snapshots, treemap, scatter and table with spend, latency, error rate and pass rate per topic, the topic term in the trace explorer and in evaluator rules, a dataset or an evaluator from a topic, an MCP server and `gateway topics` commands | `topics`, `topics_custom_facets` | [Topics](topics.md) |
| **Findings** | Topic changes and model-free cost and reliability detectors (prompts never cached, large tool results, verbose answers, recurring tool errors, retry loops, wasted spend) raised as alerts with their impact and evidence | `topics_findings` | [Topics](topics.md#findings) |
| **Public API** | Datasets and experiments from the SDK or from CI (`/v1/datasets`, `/v1/dataset-runs`) | `evals_public_api` | [Evals](evals.md) |
| **Evaluators and results from code** | Read results (`GET /v1/evaluations`) and keep evaluators as code (`PUT /v1/evaluators/{name}`, publish) with scoped keys; run a dataset with local evaluators from the Python client | `public_trace_api` | [Public trace API](public-trace-api.md) |
| **Result retention** | Evaluation results and dataset runs follow the metadata retention window; annotations and datasets are kept | `evaluation_result_retention` | [Public trace API](public-trace-api.md#retention-of-results) |

## Prompts and Playground

| Feature | What it does | Flag | Learn more |
|---|---|---|---|
| **Versioned prompts** | Templates with immutable revisions, explicit publishing and local rendering | `prompt_registry`, `prompt_management` | [Prompts](prompt-registry.md) |
| **Mandatory system prompt** | Applies a static published system-only revision to an owning team's Chat alias before guardrails and quotas | `system_prompt` | [System prompt](enforced-system-prompt.md) |
| **Per-team read access** | Each team reads its own prompts | `prompt_scoped_read` | [Prompts](prompt-registry.md) |
| **Playground** | Chat with streaming, image input, media modes (image, video, speech, transcription) and comparison between models | `playground`, `playground_streaming`, `playground_images` | [Playground](playground.md) |
| **From log to Playground** | Opens a captured request in the Playground to reproduce it | `eval_capture` | [Evals](evals.md) |
