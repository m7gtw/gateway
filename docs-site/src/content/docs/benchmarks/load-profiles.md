---
title: "Load profiles"
description: "This gateway under an open-model load: requests arrive on a fixed schedule whatever the gateway is doing, and each latency counts from the instant the reques..."
---

This gateway under an open-model load: requests arrive on a fixed schedule whatever the gateway is doing, and each latency counts from the instant the request was scheduled to be sent, so time spent queueing at saturation is in the percentiles instead of hidden by a client that waits. The upstream is the simulated provider; no real provider is called.

This page is generated from [`load-profiles.json`](https://github.com/m7gtw/gateway/blob/main/docs/benchmarks/load-profiles.json) by `scripts/render-performance.py`. The method, the profiles and how to run them are in [How performance is measured](/docs/performance/method/#open-model-load-profiles-2026-12-06); per-request cost at fixed concurrency is in [Performance](/docs/performance/overview/).

Environment: two Compute Engine n2-standard-4 hosts (4 vCPU, 16 GB, Intel Cascade Lake or Ice Lake) in one zone, Ubuntu 24.04; the gateway with the shipped defaults and per-request persistence, and its PostgreSQL 16 (shared_buffers 4GB, max_wal_size 16GB, checkpoint_timeout 30min, checkpoint_completion_target 0.9) on one host with a 50 GB balanced persistent disk; gwbench -load and the simulated provider (gwbench -mock, instant answers of 16 tokens) on the other.

In every table, *arrivals/s* is the rate asked for and *answered/s* the successful answers per second of schedule; an arrival counts as an error when it is refused, fails, times out or is not sent because too many requests are outstanding. The `direct` target is the simulated provider called without the gateway, at the same schedule: the load generator's own baseline.

## Arrival rates in steps, 250 to 4,000 per second, 45 s each

**m7gtw**: most requests outstanding at once 8,192.

| Stage | arrivals/s | answered/s | p50 | p95 | p99 | errors |
|---|---|---|---|---|---|---|
| 250/s | 250 | 250 | 3.7 ms | 5.4 ms | 6.1 ms | 0.00% |
| 500/s | 500 | 500 | 4.0 ms | 6.0 ms | 7.3 ms | 0.00% |
| 750/s | 750 | 750 | 6.7 ms | 11.6 ms | 17.0 ms | 0.00% |
| 1000/s | 1,000 | 897 | 3,162.1 ms | 3,260.4 ms | 3,293.2 ms | 10.29% |
| 1500/s | 1,500 | 857 | 3,129.3 ms | 3,260.4 ms | 3,326.0 ms | 42.87% |
| 2000/s | 2,000 | 795 | 2,670.6 ms | 3,358.7 ms | 3,424.3 ms | 60.24% |
| 3000/s | 3,000 | 813 | 2,637.8 ms | 3,326.0 ms | 3,424.3 ms | 72.90% |
| 4000/s | 4,000 | 795 | 2,670.6 ms | 3,391.5 ms | 3,489.8 ms | 80.14% |
| all stages | 1,625 | 707 | 2,605.1 ms | 3,293.2 ms | 3,424.3 ms | 56.49% |

direct: most requests outstanding at once 31.

| Stage | arrivals/s | answered/s | p50 | p95 | p99 | errors |
|---|---|---|---|---|---|---|
| 250/s | 250 | 250 | 0.5 ms | 0.7 ms | 0.8 ms | 0.00% |
| 500/s | 500 | 500 | 0.4 ms | 0.5 ms | 0.7 ms | 0.00% |
| 750/s | 750 | 750 | 0.4 ms | 0.5 ms | 0.7 ms | 0.00% |
| 1000/s | 1,000 | 1,000 | 0.3 ms | 0.4 ms | 0.8 ms | 0.00% |
| 1500/s | 1,500 | 1,500 | 0.3 ms | 0.4 ms | 0.7 ms | 0.00% |
| 2000/s | 2,000 | 2,000 | 0.3 ms | 0.3 ms | 1.0 ms | 0.00% |
| 3000/s | 3,000 | 3,000 | 0.3 ms | 0.3 ms | 1.4 ms | 0.00% |
| 4000/s | 4,000 | 4,000 | 0.2 ms | 0.5 ms | 2.3 ms | 0.00% |
| all stages | 1,625 | 1,625 | 0.3 ms | 0.5 ms | 1.4 ms | 0.00% |

Measured on 2026-12-07 at commit `8b45ea14b`; source: gwbench.

## A ramp from 100 to 2,000 arrivals per second

**m7gtw**: most requests outstanding at once 5,074.

| Stage | arrivals/s | answered/s | p50 | p95 | p99 | errors |
|---|---|---|---|---|---|---|
| hold 100/s | 100 | 100 | 3.4 ms | 3.8 ms | 4.3 ms | 0.00% |
| ramp 100 to 2000/s | 100 to 2,000 | 690 | 2,605.1 ms | 3,326.0 ms | 3,457.0 ms | 34.30% |
| hold 2000/s | 2,000 | 815 | 2,670.6 ms | 3,358.7 ms | 3,391.5 ms | 59.26% |
| all stages | 1,079 | 666 | 2,605.1 ms | 3,326.0 ms | 3,424.3 ms | 38.31% |

By window of 10 s, from the start of the run:

| Window | arrivals/s | answered/s | p50 | p95 | p99 | errors |
|---|---|---|---|---|---|---|
| 0s-10s | 100 | 100 | 3.5 ms | 4.4 ms | 4.8 ms | 0.00% |
| 10s-20s | 100 | 100 | 3.4 ms | 3.9 ms | 4.4 ms | 0.00% |
| 20s-30s | 100 | 100 | 3.3 ms | 3.8 ms | 4.0 ms | 0.00% |
| 30s-40s | 134 | 134 | 3.1 ms | 3.7 ms | 4.2 ms | 0.00% |
| 40s-50s | 202 | 202 | 3.4 ms | 5.9 ms | 6.6 ms | 0.00% |
| 50s-1m0s | 270 | 270 | 3.8 ms | 5.4 ms | 6.4 ms | 0.00% |
| 1m0s-1m10s | 338 | 338 | 4.1 ms | 6.4 ms | 7.6 ms | 0.00% |
| 1m10s-1m20s | 405 | 405 | 4.0 ms | 6.0 ms | 6.9 ms | 0.00% |
| 1m20s-1m30s | 473 | 473 | 4.3 ms | 14.4 ms | 17.8 ms | 0.00% |
| 1m30s-1m40s | 541 | 541 | 4.4 ms | 6.8 ms | 9.9 ms | 0.00% |
| 1m40s-1m50s | 609 | 609 | 4.4 ms | 6.5 ms | 7.8 ms | 0.00% |
| 1m50s-2m0s | 677 | 677 | 4.9 ms | 7.6 ms | 10.7 ms | 0.00% |
| 2m0s-2m10s | 745 | 745 | 6.0 ms | 12.1 ms | 44.3 ms | 0.00% |
| 2m10s-2m20s | 812 | 812 | 7.1 ms | 11.2 ms | 14.1 ms | 0.00% |
| 2m20s-2m30s | 880 | 880 | 81.4 ms | 203.8 ms | 224.3 ms | 0.00% |
| 2m30s-2m40s | 948 | 948 | 214.0 ms | 643.1 ms | 725.0 ms | 0.00% |
| 2m40s-2m50s | 1,016 | 1,016 | 1,122.3 ms | 2,277.4 ms | 2,342.9 ms | 0.00% |
| 2m50s-3m0s | 1,084 | 928 | 3,129.3 ms | 3,260.4 ms | 3,293.2 ms | 14.40% |
| 3m0s-3m10s | 1,152 | 844 | 3,162.1 ms | 3,326.0 ms | 3,326.0 ms | 26.74% |
| 3m10s-3m20s | 1,220 | 855 | 3,162.1 ms | 3,260.4 ms | 3,260.4 ms | 29.88% |
| 3m20s-3m30s | 1,288 | 809 | 3,227.6 ms | 3,326.0 ms | 3,358.7 ms | 37.20% |
| 3m30s-3m40s | 1,355 | 758 | 3,260.4 ms | 3,424.3 ms | 3,457.0 ms | 44.06% |
| 3m40s-3m50s | 1,423 | 775 | 3,260.4 ms | 3,391.5 ms | 3,457.0 ms | 45.56% |
| 3m50s-4m0s | 1,491 | 773 | 3,227.6 ms | 3,424.3 ms | 3,457.0 ms | 48.15% |
| 4m0s-4m10s | 1,559 | 699 | 2,834.4 ms | 4,145.2 ms | 4,177.9 ms | 55.16% |
| 4m10s-4m20s | 1,627 | 790 | 2,703.4 ms | 3,391.5 ms | 3,457.0 ms | 51.44% |
| 4m20s-4m30s | 1,695 | 816 | 2,703.4 ms | 3,326.0 ms | 3,358.7 ms | 51.84% |
| 4m30s-4m40s | 1,762 | 813 | 2,670.6 ms | 3,326.0 ms | 3,358.7 ms | 53.88% |
| 4m40s-4m50s | 1,830 | 810 | 2,637.8 ms | 3,358.7 ms | 3,391.5 ms | 55.77% |
| 4m50s-5m0s | 1,898 | 814 | 2,637.8 ms | 3,326.0 ms | 3,391.5 ms | 57.13% |
| 5m0s-5m10s | 1,966 | 784 | 2,670.6 ms | 3,424.3 ms | 3,457.0 ms | 60.12% |
| 5m10s-5m20s | 2,000 | 793 | 2,670.6 ms | 3,358.7 ms | 3,391.5 ms | 60.37% |
| 5m20s-5m30s | 2,000 | 800 | 2,637.8 ms | 3,358.7 ms | 3,391.5 ms | 59.99% |
| 5m30s-5m40s | 2,000 | 852 | 2,637.8 ms | 3,293.2 ms | 3,358.7 ms | 57.41% |

Measured on 2026-12-07 at commit `8b45ea14b`; source: gwbench.

## A spike: 300, then 1,500 for 30 s, then 300 arrivals per second

**m7gtw**: most requests outstanding at once 4,035.

| Stage | arrivals/s | answered/s | p50 | p95 | p99 | errors |
|---|---|---|---|---|---|---|
| before 300/s | 300 | 300 | 3.6 ms | 5.9 ms | 7.0 ms | 0.00% |
| spike 1500/s | 1,500 | 953 | 2,637.8 ms | 3,260.4 ms | 3,293.2 ms | 36.45% |
| after 300/s | 300 | 300 | 4.1 ms | 383.0 ms | 2,539.5 ms | 0.01% |
| all stages | 500 | 409 | 5.0 ms | 3,227.6 ms | 3,293.2 ms | 18.23% |

By window of 10 s, from the start of the run:

| Window | arrivals/s | answered/s | p50 | p95 | p99 | errors |
|---|---|---|---|---|---|---|
| 0s-10s | 100 | 100 | 3.6 ms | 4.3 ms | 4.6 ms | 0.00% |
| 10s-20s | 300 | 300 | 3.9 ms | 6.2 ms | 7.1 ms | 0.00% |
| 20s-30s | 300 | 300 | 3.8 ms | 6.3 ms | 7.1 ms | 0.00% |
| 30s-40s | 300 | 300 | 3.8 ms | 6.2 ms | 7.3 ms | 0.00% |
| 40s-50s | 300 | 300 | 3.6 ms | 5.6 ms | 6.6 ms | 0.00% |
| 50s-1m0s | 300 | 300 | 3.5 ms | 5.5 ms | 6.7 ms | 0.00% |
| 1m0s-1m10s | 300 | 300 | 3.5 ms | 5.3 ms | 6.6 ms | 0.00% |
| 1m10s-1m20s | 1,500 | 1,157 | 2,474.0 ms | 3,227.6 ms | 3,227.6 ms | 22.85% |
| 1m20s-1m30s | 1,500 | 842 | 3,162.1 ms | 3,260.4 ms | 3,326.0 ms | 43.85% |
| 1m30s-1m40s | 1,500 | 860 | 3,162.1 ms | 3,293.2 ms | 3,293.2 ms | 42.65% |
| 1m40s-1m50s | 300 | 300 | 117.2 ms | 2,703.4 ms | 3,096.6 ms | 0.13% |
| 1m50s-2m0s | 300 | 300 | 3.9 ms | 6.2 ms | 7.3 ms | 0.00% |
| 2m0s-2m10s | 300 | 300 | 3.8 ms | 6.2 ms | 7.3 ms | 0.00% |
| 2m10s-2m20s | 300 | 300 | 3.8 ms | 5.7 ms | 7.1 ms | 0.00% |
| 2m20s-2m30s | 300 | 300 | 3.9 ms | 5.8 ms | 7.1 ms | 0.00% |
| 2m30s-2m40s | 300 | 300 | 4.0 ms | 6.4 ms | 7.4 ms | 0.00% |
| 2m40s-2m50s | 300 | 300 | 3.9 ms | 6.0 ms | 7.1 ms | 0.00% |
| 2m50s-3m0s | 300 | 300 | 3.9 ms | 6.3 ms | 7.2 ms | 0.00% |
| 3m0s-3m10s | 300 | 300 | 3.9 ms | 6.4 ms | 7.2 ms | 0.00% |

Measured on 2026-12-07 at commit `8b45ea14b`; source: gwbench.

## Streamed answers of the realistic model, 100 to 600 arrivals per second

**m7gtw**: most requests outstanding at once 401.

| Stage | arrivals/s | answered/s | p50 | p95 | p99 | errors |
|---|---|---|---|---|---|---|
| 100/s | 100 | 100 | 618.5 ms | 618.5 ms | 618.5 ms | 0.00% |
| 200/s | 200 | 200 | 618.5 ms | 618.5 ms | 618.5 ms | 0.00% |
| 400/s | 400 | 400 | 618.5 ms | 618.5 ms | 626.7 ms | 0.00% |
| 600/s | 600 | 600 | 618.5 ms | 643.1 ms | 651.3 ms | 0.00% |
| all stages | 325 | 325 | 618.5 ms | 634.9 ms | 643.1 ms | 0.00% |

Measured on 2026-12-07 at commit `8b45ea14b`; source: gwbench.

## A soak: 400 arrivals per second for 2.5 hours

**m7gtw**: most requests outstanding at once 627.

| Stage | arrivals/s | answered/s | p50 | p95 | p99 | errors |
|---|---|---|---|---|---|---|
| soak 400/s | 400 | 400 | 3.9 ms | 6.0 ms | 7.5 ms | 0.00% |

By window of 300 s, from the start of the run:

| Window | arrivals/s | answered/s | p50 | p95 | p99 | errors |
|---|---|---|---|---|---|---|
| 0s-5m0s | 390 | 390 | 4.4 ms | 6.8 ms | 8.8 ms | 0.00% |
| 5m0s-10m0s | 400 | 400 | 4.2 ms | 6.4 ms | 8.2 ms | 0.00% |
| 10m0s-15m0s | 400 | 400 | 3.9 ms | 6.0 ms | 7.6 ms | 0.00% |
| 15m0s-20m0s | 400 | 400 | 4.2 ms | 6.4 ms | 7.8 ms | 0.00% |
| 20m0s-25m0s | 400 | 400 | 4.3 ms | 6.6 ms | 12.2 ms | 0.00% |
| 25m0s-30m0s | 400 | 400 | 4.0 ms | 6.3 ms | 177.2 ms | 0.00% |
| 30m0s-35m0s | 400 | 400 | 4.0 ms | 6.2 ms | 7.8 ms | 0.00% |
| 35m0s-40m0s | 400 | 400 | 4.4 ms | 6.7 ms | 8.5 ms | 0.00% |
| 40m0s-45m0s | 400 | 400 | 4.2 ms | 6.4 ms | 7.8 ms | 0.00% |
| 45m0s-50m0s | 400 | 400 | 3.8 ms | 5.9 ms | 7.3 ms | 0.00% |
| 50m0s-55m0s | 400 | 400 | 4.0 ms | 6.0 ms | 6.9 ms | 0.00% |
| 55m0s-1h0m0s | 400 | 400 | 3.5 ms | 5.6 ms | 6.4 ms | 0.00% |
| 1h0m0s-1h5m0s | 400 | 400 | 3.6 ms | 5.7 ms | 6.4 ms | 0.00% |
| 1h5m0s-1h10m0s | 400 | 400 | 3.8 ms | 5.8 ms | 7.4 ms | 0.00% |
| 1h10m0s-1h15m0s | 400 | 400 | 3.8 ms | 5.9 ms | 7.6 ms | 0.00% |
| 1h15m0s-1h20m0s | 400 | 400 | 3.5 ms | 5.6 ms | 6.7 ms | 0.00% |
| 1h20m0s-1h25m0s | 400 | 400 | 3.7 ms | 5.7 ms | 6.5 ms | 0.00% |
| 1h25m0s-1h30m0s | 400 | 400 | 3.6 ms | 5.7 ms | 6.4 ms | 0.00% |
| 1h30m0s-1h35m0s | 400 | 400 | 3.8 ms | 6.0 ms | 7.9 ms | 0.00% |
| 1h35m0s-1h40m0s | 400 | 400 | 3.6 ms | 5.7 ms | 6.7 ms | 0.00% |
| 1h40m0s-1h45m0s | 400 | 400 | 3.5 ms | 5.6 ms | 6.6 ms | 0.00% |
| 1h45m0s-1h50m0s | 400 | 400 | 3.5 ms | 5.6 ms | 6.9 ms | 0.00% |
| 1h50m0s-1h55m0s | 400 | 400 | 3.9 ms | 5.9 ms | 6.9 ms | 0.00% |
| 1h55m0s-2h0m0s | 400 | 400 | 3.7 ms | 5.7 ms | 6.7 ms | 0.00% |
| 2h0m0s-2h5m0s | 400 | 400 | 3.7 ms | 5.9 ms | 13.0 ms | 0.00% |
| 2h5m0s-2h10m0s | 400 | 400 | 3.8 ms | 5.9 ms | 6.8 ms | 0.00% |
| 2h10m0s-2h15m0s | 400 | 400 | 4.0 ms | 6.0 ms | 7.2 ms | 0.00% |
| 2h15m0s-2h20m0s | 400 | 400 | 3.9 ms | 6.0 ms | 7.3 ms | 0.00% |
| 2h20m0s-2h25m0s | 400 | 400 | 3.8 ms | 5.9 ms | 7.6 ms | 0.00% |
| 2h25m0s-2h30m0s | 400 | 400 | 3.6 ms | 5.7 ms | 6.6 ms | 0.00% |
| 2h30m0s-2h30m10s | 400 | 400 | 3.7 ms | 5.8 ms | 6.7 ms | 0.00% |

Resources of the gateway process, sampled every 10 s over 151 minutes (906 samples); the trend is the least-squares slope:

| Resource | first | last | min | max | trend per hour |
|---|---|---|---|---|---|
| Resident memory (MB) | 130.88 | 84.29 | 82.35 | 232.76 | -3.90 |
| Go heap (MB) | 114.29 | 27.01 | 9.09 | 138.04 | -0.64 |
| Goroutines | 46.00 | 58.00 | 45.00 | 691.00 | -7.47 |
| Open file descriptors | 11.00 | 22.00 | 11.00 | 652.00 | -7.20 |
| Open sockets | 6.00 | 17.00 | 6.00 | 647.00 | -7.20 |
| Threads | 9.00 | 13.00 | 9.00 | 13.00 | +0.11 |
| Host CPU busy (fraction) | 0.22 | 0.03 | 0.00 | 0.58 | -0.01 |

Measured on 2026-12-07 at commit `92a960554`; source: gwbench.

## How to update

Run the profile with `gwbench -load`, then record the reports it printed: `gwbench -from reports.json [-samples samples.jsonl] -record docs/benchmarks/load-profiles.json -scenario <id> -title "..." -commit <sha>`, and run `python3 scripts/render-performance.py`. The gate fails if this page is not up to date with the JSON.
