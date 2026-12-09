---
title: "Run a background pass now"
description: "Five admin routes run at once what a worker does on its own cadence: an automation's sweep, two migrations, and the Topics and findings passes."
date: 2026-12-04
author: team
category: article
tags: [evals, observability]
docs:
  - title: Sweep an automation now
    href: /docs/features/human-review/#sweep-an-automation-now
  - title: The migration of older scores
    href: /docs/features/evaluation-results/#what-happens-when-you-turn-it-on
  - title: The evaluators API
    href: /docs/features/evaluators/#api
  - title: Run a Topics pass now
    href: /docs/features/topics/#run-a-pass-now
  - title: Findings
    href: /docs/features/topics/#findings
draft: false
---

Some of m7gtw's Enterprise features work in the background. A review automation sweeps every 30 seconds, Topics works its maps every 15 seconds and looks for findings every 15 minutes, and two migrations convert older data in batches. Until now, the only way to see the result of a change was to wait for the next pass.

Five admin routes now run one pass at once.

| Route | What runs | Permission |
| --- | --- | --- |
| `POST /api/v1/admin/automations/{id}/run` | One sweep of a review automation | `review_queues:manage` |
| `POST /api/v1/admin/evaluations/backfill` | One batch of the migration of older scores | `evals:manage`, a global role |
| `POST /api/v1/admin/evals/evaluators/fold-rules` | Converts every stored live-evaluation rule not yet converted into an evaluator | `evaluators:publish`, a global role |
| `POST /api/v1/admin/topics/run` | One Topics worker pass | `topics:configure` |
| `POST /api/v1/admin/topics/findings/run` | One findings pass | `topics:configure` |

## What each route guarantees

- **It is the worker's own step.** A sweep still looks forward only and respects the automation's caps. A Topics map is still worked by one replica at a time.
- **Asking twice does nothing twice.** A second sweep adds no item again, a second batch migrates only what is left, and a second findings pass adds no alert.
- **It answers what it did.** The sweep answers how many targets it matched and added; the batch answers how many rows it migrated and the progress.
- **It is behind the feature's flag** and the permission that manages the feature, and each run is one line in the audit log.

## An example

After you change an automation's query, sweep it and read what it added:

```sh
curl -X POST "$GATEWAY/api/v1/admin/automations/$AUTOMATION_ID/run" \
  -H "Authorization: Bearer $GATEWAY_ADMIN_TOKEN"
```

```json
{"automation":{"id":"auto_…","status":"active","added":2},"matched":3,"added":2,"paused_reason":"","error":""}
```

A paused automation answers `409 automation_paused`: resume it first.

:::reproduce
The routes are in `api/openapi.yaml` and in the console's endpoint explorer. Their tests are `TestRunNowRoutesPostgres` in `ee/evals` and in `ee/topicsapi`; each needs a PostgreSQL in `GATEWAY_TEST_DATABASE_URL`:

```sh
go test ./ee/evals ./ee/topicsapi -run TestRunNowRoutesPostgres
```
:::

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
