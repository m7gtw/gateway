---
title: "Load tests on a fixed schedule."
description: "gwbench now sends requests on a schedule set before the run and counts latency from the scheduled instant. Its first run found a collapse under overload, now fixed."
date: 2026-12-07
author: team
category: article
tags: [performance, testing, observability]
docs:
  - title: Load profiles
    href: /docs/benchmarks/load-profiles/
  - title: How the load profiles are measured
    href: /docs/performance/method/#open-model-load-profiles-2026-12-06
  - title: Usage records the database did not take in time
    href: /docs/operate/managed-postgres/#usage-records-the-database-did-not-take-in-time
draft: false
---

Until now every number we published came from a fixed number of clients: each one sends a request, waits for the answer, and sends the next. That measures what a request costs. It does not measure what happens when more requests arrive than the gateway can serve, because a client that waits stops sending.

`gwbench -load` sends on a schedule instead. This post covers what it does, what its first run found, and the numbers.

## Why a waiting client hides the problem.

Take a server that freezes for 600 ms once. Two clients in a loop are stuck for those 600 ms and then carry on. Out of 600 requests, two were slow. The p99 looks healthy.

Real traffic does not wait. At 300 requests per second, 180 requests arrive during the freeze and every one of them waits. This is called coordinated omission: the load generator coordinates with the server's stall and omits the samples that would have shown it.

We planted exactly that server in a test. Fixed concurrency reports a p99 near the 2 ms service time. The open model reports a p99 above 300 ms, and its threshold fails the run.

## What the tool does.

A profile is a list of stages. Each stage has a duration and an arrival rate, constant or a linear ramp from the stage before:

```json
{"targets": [{"name": "m7gtw", "base_url": "http://127.0.0.1:8080/v1", "model": "instant", "key_env": "GATEWAY_KEY"}],
 "load": {"stages": [
            {"name": "before", "duration": "60s", "rate": 300},
            {"name": "spike", "duration": "30s", "rate": 1500},
            {"name": "after", "duration": "90s", "rate": 300, "thresholds": {"p99_ms": 100, "error_rate": 0}}],
          "max_tokens": 16, "prompt": "load test", "window": "10s"}}
```

- The send instants are computed from the stages before the run. Two runs of one profile send at the same instants.
- Each request is sent at its instant whatever the earlier ones are doing, and its latency counts from that instant.
- Past `max_in_flight` outstanding requests an arrival is dropped and counted as an error. The schedule never slows down.
- Thresholds on p50, p95, p99 and the error rate fail the run with exit code 1.
- A soak reports by window and samples the gateway's memory, goroutines, file descriptors and sockets, each with its trend per hour.

The upstream is the simulated provider that `gwbench -mock` serves. No real provider is called.

## What the first run found.

We ran it on two cloud hosts with 4 vCPUs each: the gateway and its PostgreSQL on one, the load generator and the simulated provider on the other.

Up to about 750 arrivals per second the gateway answered everything. Past that, it should have kept answering about 750 per second and refused the rest. It did not:

| Arrivals per second | Answered per second, before | Answered per second, after |
|---|---|---|
| 500 | 500 | 500 |
| 1,000 | 639 | 896 |
| 1,500 | 134 | 784 |
| 2,000 | 148 | 738 |
| 4,000 | 277 | 670 |

The cause was one database write. Every request refused with `503 overloaded` still wrote its usage record before its handler ended. On a saturated database those writes queued for the connection pool ahead of the receipts of the requests being served. The receipts timed out, so those requests failed too.

A refused request carries no charge, so its record does not have to be written at once. It now goes to the background writer that already retries usage records, which is one writer instead of one per refused request. Refusing load no longer adds load.

No answered request lost its usage record, before or after: we counted the rows against the answers.

## The database sets the tail.

The first soak showed a p50 of 4.7 ms with a p99 of 1,004 ms. The gateway was not the cause. PostgreSQL with its default settings checkpointed every two minutes at 400 requests per second, and each checkpoint stalled commits for about a second.

With four settings sized for the host (`shared_buffers`, `max_wal_size`, `checkpoint_timeout`, `checkpoint_completion_target`), the same rate held a p99 of 7.5 ms. The docs now say how to size them.

## The numbers.

The final run, with the fix and the PostgreSQL settings, on the same two hosts. Every profile passed its thresholds.

**Capacity.** Up to 750 arrivals per second the gateway answered all of them, with a p99 of 17 ms at 750. From 1,000 arrivals per second up to 4,000 it kept answering 795 to 897 per second and refused the rest with `503`. The load generator, calling the simulated provider directly on the same schedule, answered all 4,000 per second with a p99 of 2.3 ms, so the limit was the gateway's host, not the generator.

**A ramp** from 100 to 2,000 arrivals per second found the same point without choosing the steps: a p99 under 45 ms up to about 810 per second, 224 ms at 880, the first refusals near 1,080, and about 800 answers per second held at 2,000.

**A spike** from 300 to 1,500 arrivals per second for 30 seconds: before it, a p99 of 7 ms; during it, 953 answers per second and the rest refused; in the ten seconds after it, the queue drained with a p99 of 3.1 s; ten seconds later the p99 was back at 7.3 ms. Of the arrivals after the spike, 0.01% failed.

**Streaming.** With the realistic simulated model (300 ms to the first token, then 16 tokens 20 ms apart, so about 620 ms per answer), 100 to 600 streamed requests per second all completed, with a p50 of 618.5 ms and a p99 of 651 ms at 600 per second.

**A soak of two and a half hours at 400 requests per second:** 3,600,000 requests, no error, a p50 of 3.9 ms and a p99 of 7.5 ms. The p99 of 29 of the 30 five-minute windows stayed between 6.4 and 13 ms; one window reached 177 ms, when one usage write took 1.1 s. The gateway's resident memory stayed between 82 and 155 MB and ended at 84 MB; goroutines, file descriptors and sockets went back to their resting values after their one peak, and after the first minutes none of them grew. PostgreSQL grew to 8,879 MB with 5.3 million usage records, and its checkpoints, spread over 27 minutes each, synced in at most 40 ms.

## Run it yourself.

```sh
go run ./cmd/gwbench -mock 0.0.0.0:18096
go run ./cmd/gwbench -load spike.json -markdown
```

`gwbench` is in the repository, with the simulated provider and the resource sampler. A short profile also runs in our full and release gates: 3,250 requests on a schedule with a spike, which fails on a lost request, a queue the spike leaves behind, a missing usage record or a goroutine leak.

Shipped in [m7gtw 0.1.0](https://github.com/m7gtw/gateway/releases/tag/v0.1.0).
