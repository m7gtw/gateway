---
title: "Experiments as traces and regression suites"
description: "An experiment item is now one trace with its judges inside, runs show their cost, datasets keep versions, and a regression suite gives CI an exit code."
date: 2026-12-04
author: team
category: article
tags: [evals, observability, testing, feature-flags]
docs:
  - title: Experiments as traces and regression suites
    href: /docs/features/experiment-traces/
  - title: An item is one trace
    href: /docs/features/experiment-traces/#an-item-is-one-trace
  - title: Dataset versions
    href: /docs/features/experiment-traces/#dataset-versions
  - title: Regression suites
    href: /docs/features/experiment-traces/#regression-suites
  - title: Remote experiments
    href: /docs/features/experiment-traces/#remote-experiments
  - title: Trials
    href: /docs/features/experiment-traces/#trials
  - title: What a run costs
    href: /docs/features/evals/#what-a-run-costs
  - title: Evals lists
    href: /docs/features/evals/#lists-columns-views-exports-and-pages
draft: false
---

An experiment runs a dataset against a model alias and scores each answer. This post covers what changed around it: what a run costs, how it is traced, how datasets are versioned, and how a suite fails a CI job.

## Cost and request links

The experiment list has a Cost column, and the run detail shows the run's cost and each item's, covering the item's model call and its judge calls. The amounts are read from the request log the gateway already writes. A run with a request that has no known price shows the known part marked `partial`; a run with no known price shows `Unknown`, never zero.

Every request ID on the Evals screens links to its request log entry and journey. Neither change needs a new flag; the cost shows with `usage_valuation`.

## An item is one trace

With `experiment_traces`, an item's model call is the root of its trace and each evaluator is a `judge` span under it. A run of 4 items with 2 evaluators is 4 traces, not 12. The trace page shows the run, the dataset item, its version and the expected output.

The same flag adds:

- **Dataset versions.** Every write is one version, with a history, a diff between two versions, item restore, and a run on an older version.
- **Add to dataset** from a span, with a field mapping and a preview.
- **Judge a past run again** with other evaluators, with a cost estimate first.
- An `experiment_finished` alert event, once per run.

## Regression suites

With `regression_suites`, a suite runs a dataset against an alias and asserts what every item must keep passing. An assertion is an evaluator with pass criteria or a sentence a judge model answers true or false. The suite sets how many trials of an item must pass (`pass_threshold`) and a minimum pass rate over the items (`min_pass_rate`).

With `evals_public_api`, a key of the suite's team runs it from CI:

```sh
run=$(curl -fsS -X POST "$GATEWAY/v1/eval-suites/$SUITE/runs" \
  -H "Authorization: Bearer $KEY" -H "traceparent: $TRACEPARENT" | jq -r .run_id)
while :; do
  v=$(curl -fsS "$GATEWAY/v1/eval-suites/runs/$run" -H "Authorization: Bearer $KEY")
  code=$(echo "$v" | jq -r '.exit_code // empty')
  [ -n "$code" ] && { echo "$v" | jq .; exit "$code"; }
  sleep 5
done
```

The exit code is 0 for `passed`, 1 for `failed` and 2 for `error`. The verdict lists each failing item and the assertions it failed.

## Remote experiments, trials and summaries

With `remote_experiments`, a run is executed by the team's own endpoint instead of an alias. The gateway sends each item in a signed call, your service runs its application and returns the output, and the output is judged like a model's answer.

`trials` on a run (1 to 10) runs each item that many times. The run detail shows the mean and spread per item and evaluator, pass@k (at least one trial passed) and pass^k (every trial passed). Task cost and judge cost are shown apart, and two item traces open side by side.

With `experiment_summaries`, **Summarize the comparison** writes a few sentences on 2 to 5 compared runs through a chat alias the team chooses. The call carries the runs' figures only, never an item's content, and the summary is not stored.

## The Evals lists

The Experiments, Datasets, Evaluators, Scores and Score configs lists share one toolbar: a column chooser, saved views, CSV export and paging. A comparison's address can be shared and reloaded.

The four flags are off by default and belong to the Enterprise edition. `experiment_traces` requires `evaluation_tracing`, and `span_store` to store the spans. The other three require `experiment_traces`.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
