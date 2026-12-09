---
title: "Gateway benchmark reproduction"
description: "Per-cell results of other AI gateways and of this one, from a private run of a public, open-source gateway benchmark. It measures pure per-request proxy over..."
---

Per-cell results of other AI gateways and of this one, from a private run of a public, open-source gateway benchmark. It measures pure per-request proxy overhead, in microseconds.

- **How:** each gateway on its own box, pinned to the same four cores, against an instant mock upstream.
- **Source:** this page is generated from [`reproduction.json`](https://github.com/m7gtw/gateway/blob/main/docs/benchmarks/reproduction.json) by `scripts/render-performance.py`.
- **Realistic upstream and persistence:** see [Same-machine comparison](/docs/benchmarks/same-machine/), a comparison on one machine.

:::caution[Read this first]
This is a **private reproduction** of the [On the Bench gateway method](https://onthebench.ai/gateways), run by us. It is **not** their published board, and they did not review it.
:::

## How this run was made

| Fact | This run |
|---|---|
| Date | 2026-10-30 to 2026-10-31 |
| Hardware | AWS m7g.4xlarge (Graviton3, 16 cores, 64 GB), Ubuntu 24.04, in us-east-1c, one fresh box per gateway |
| Cores | gateway on cores 0-3; load generator on cores 4-9; mock upstream on cores 10-15 |
| Cost | about US$12.45 for about 18.7 box-hours |
| Measuring engine | pinned at `f3adbb1`, the same commit the board uses |
| Mock upstream | built locally from that same source with a different toolchain, so its digest (sha256 `368b8b1f…`) is not the board's (`c32b9ff4…`) |
| Box image | Every box ran on the Ubuntu AMI of 2026-10-23 (kernel 7.0.0-1014-aws, docker.io 29.1.3), while the board's August rows ran on the July AMI: the method resolves the AMI at launch and does not pin it. |

**Box health.** Before each run, the harness measures the mock directly. Our boxes read 3.1–10.4% below the board's baseline, so absolute numbers near the rig's limit (over ~40k req/s) read about 10% low. Comparisons inside this run share one instrument.

### Calibration

Each entrant was compared with the board's own snapshot of the same version. Every metric outside the band is listed under [Calibration against the board](#calibration-against-the-board), with the known cause where one is recorded.

| Gateway | Per-cell metrics | Known cause |
|---|---|---|
| Busbar | 88 of 99 within ±12% | — |
| LiteLLM · Python | 86 of 98 within ±12% | — |
| Bifrost | 33 of 80 within ±12% | [recorded](#bifrost) |
| Portkey | 107 of 108 within ±12% | — |
| GoModel | 104 of 112 within ±12% | — |
| One-API | 12 of 14 within ±12% | [recorded](#one-api) |

### About this gateway's rows

**m7gtw (current)**

- Build `3a4981c` of this repository (the main branch on 2026-11-19, with the per-request CPU cuts), one linux/arm64 binary (sha256 `86cdb43b63e8c97917839785539ced6c0fe6d066e589e5d810cab0d687f141d9`), checked by sha256 on each box and never published. It runs with its defaults: asynchronous log writes and GC pacing 200.
- Measured on 2026-11-19, not on the October boxes: six new m7g.4xlarge boxes of the same type, AMI, zone, cores and instrument.
- On those same boxes the previous build `06a6477` was measured again and landed on its 2026-11-18 numbers (median +1.6% added p50, +1.7% CPU per request, −1.3% unbounded throughput, within 0.2% memory). On 2026-11-18 the October build `c601184` had landed on its October numbers, so this row compares with the October rows of the other entrants. See [Our gateway: 06a6477 vs 3a4981c (per-request CPU cuts)](#our-gateway-06a6477-vs-3a4981c-per-request-cpu-cuts).
- PostgreSQL (which the gateway requires) ran on cores 14-15, off the gateway's cores, with every per-request persistence feature off; it is not counted in the CPU or memory figures.
- Streams sustained is 1,024 for the same reason as the earlier builds: the default admission limit (512 requests in flight, 2 s wait).

**m7gtw (October)**

- Build `c601184` of this repository, one linux/arm64 binary (sha256 `2f71a830875b480fd031a0e4b0db1fad465718c944e09b1e0ce292aa5a754266`). It reached each box only by scp, its sha256 was checked there, and it was never published.
- Its 24 cells (4 client dialects × 6 upstreams) are split over 4 harness definitions that share that one binary, and each cell was measured once.
- The Anthropic, Gemini, Cohere and Bedrock providers allow one capability per alias, and the harness sends one model name per upstream column, so the chat, Responses and Messages rows into those columns need different aliases under the same name.
- Streams sustained is exactly 1,024 on every streaming cell. The cause is this gateway's default admission limit (512 requests in flight, 2 s wait), identified in the November rerun; see [The 1,024 sustained-streams ceiling](#the-1024-sustained-streams-ceiling).

### Scope

Each entrant is measured on the cells it declares; undeclared cells are never probed.

| Gateway | Cells measured |
|---|---|
| m7gtw (current) | every cell it serves, 24 cells |
| m7gtw (October) | every cell it serves, 24 cells |
| Busbar | 7 of 36 declared cells (limited to the cells comparable with this product's matrix) |
| LiteLLM · Python | its full declared matrix, 8 cells |
| Bifrost | its full declared matrix, 6 (+1 untestable) cells |
| Portkey | its full declared matrix, 8 cells |
| GoModel | its full declared matrix, 8 cells |
| One-API | its full declared matrix, 1 (+1 untestable) cells |

## Our gateway: 06a6477 vs 3a4981c (per-request CPU cuts)

This gateway's build `06a6477`, the row **m7gtw (current)** until this run, and the build `3a4981c`, which adds the per-request CPU cuts, were measured on 2026-11-19, both on each of six AWS boxes, on all 24 cells this gateway serves. Each per-cell table below shows the two builds side by side and the change from `06a6477` to `3a4981c`.

**What changed.** CPU per request is down on every one of the 24 cells. Both builds are CPU-bound on the four gateway cores, so throughput follows.

| Metric | Median change, `06a6477` → `3a4981c` | Across the 24 cells |
|---|---|---|
| CPU per request | −8.0% (261.6 → 240.8 µs) | down on every cell, from −6.6% (anthropic → cohere) to −10.5% (openai → openai) |
| Unbounded frontier | +9.8% | up on every cell, up to +13.9% on openai → openai |
| 1 ms frontier | +11.8% | up on every cell |
| Added p50 | −22 µs (268 → 246 µs, −7.9%) | 22 of 24 cells down by 5% or more; no cell worse |
| Added p99 | −7.0% (330.5 → 312.5 µs) | no cell worse |
| Streams sustained | 1,024 in both builds | for the reason given in the next section |
| Added time to first token | moves by a few percent | its p99, measured on four cells, is the noisiest number here |
| Idle memory | +2.1% (35.9 → 36.7 MiB) | nearly unchanged |
| Memory under load | +2.7% (54.5 → 56.2 MiB) | nearly unchanged |

The memory change is in line with the 2-3 MiB the asynchronous log queue added when it was measured locally.

**The instrument held.** `06a6477`, measured again on these boxes, lands on its 2026-11-18 numbers:

- across the 24 cells, the median difference is +1.6% in added p50, +1.7% in CPU per request, −1.3% in unbounded throughput and within 0.2% in idle and steady memory;
- every cell is within 10% on CPU per request and memory, and 23 of 24 on the unbounded frontier.

The differences above therefore come from the builds, not from the boxes. The same chain makes the new row comparable with the October rows of the other entrants: on 2026-11-18 the October build landed on its October numbers on boxes of the same kind.

### Builds

| Build | Commit | linux/arm64 binary sha256 | What it is |
|---|---|---|---|
| `06a6477` | `06a6477ad5670b50aee3c746a5cb30f9b320969b` | `11a20f6987bc47edf698fd20b7f476edcc07165938fc541a063362826f9f99ca` | The build shown as m7gtw (current) from 2026-11-18 until this run, measured in the section below; rebuilt byte for byte. |
| `3a4981c` | `3a4981ce4058e0269c0197e5ca2056226792704b` | `86cdb43b63e8c97917839785539ced6c0fe6d066e589e5d810cab0d687f141d9` | The main branch on 2026-11-19, with the per-request CPU cuts: no GenAI decode or span when nothing reads them, no canary mapping without a canary policy, one root context value, and the per-request log line written asynchronously (the default). |

### Method

On 2026-11-19 the build `06a6477` and the build `3a4981c` were measured on six new AWS boxes, both on each box, so every difference here is between two builds that ran on the same machine. The other entrants were not rerun.

In the cross-gateway tables further down, the row **m7gtw (current)** is now `3a4981c` from this run; the `06a6477` measurements appear only here and in the next section.

**What repeats the 2026-11-18 run:**

- the measuring engine pinned at `f3adbb1` and the mock built from it (the same digests);
- m7g.4xlarge boxes on the same Ubuntu AMI (`ami-09a93d801db0bafae`) in us-east-1c with docker.io 29.1.3;
- the gateway on cores 0-3, the load generator on 4-9 and the mock on 10-15, PostgreSQL 16.15 on 14-15;
- the same OS tuning, windows, concurrency ladder, latency bounds and memory protocol;
- the `06a6477` binary, rebuilt from its commit, matches the 2026-11-18 binary byte for byte.

**How each box ran.** Each box ran the same four-cell slice as on 2026-11-18, for both builds, one after the other. The order alternated between boxes (`06a6477` first on s1, s3 and s5; `3a4981c` first on s2, s4 and s6), and the harness checked box health before each build.

The `3a4981c` definitions are the `06a6477` ones with only the binary changed: the configuration file and the environment are byte for byte the same. So the new build runs with its defaults (asynchronous log writes, GC pacing 200), and every feature that persists per request stays off, as before.

The sustained-streams ceiling is the same admission limit in both builds; see [The 1,024 sustained-streams ceiling](#the-1024-sustained-streams-ceiling) in the next section.

**Provisioning.** The boxes were created and destroyed with Terraform. A first attempt lost SSH to every box six minutes in, when this machine's public IP changed (the security group admits a single /32); it was destroyed and audited before anything was measured.

The second attempt ran with a watcher that moves the SSH rule with Terraform if the IP changes, and with a longer reachability probe in the harness; the IP did not change again. The definitions, the harness patch, the scripts and the raw snapshots of this run are in the maintainers' benchmark kit.

### Boxes

| Box | Instance | Zone | Cells | Order | Box health before each build |
|---|---|---|---|---|---|
| s1 | `i-0ab28e2a2cff2a114` | us-east-1c | openai → openai, openai → openai-responses, openai → gemini, openai → cohere | `06a6477` then `3a4981c` | 06a6477: 446,662 req/s (-10.5%); 3a4981c: 432,562 req/s (-8.5%) |
| s2 | `i-034ae10f3d65eacc3` | us-east-1c | openai → anthropic, openai → bedrock, openai-responses → openai, openai-responses → openai-responses | `3a4981c` then `06a6477` | 3a4981c: 454,398 req/s (-9.0%); 06a6477: 443,148 req/s (-7.1%) |
| s3 | `i-04ed8ed1d98424c8e` | us-east-1c | anthropic → openai, anthropic → openai-responses, gemini → openai, gemini → openai-responses | `06a6477` then `3a4981c` | 06a6477: 443,091 req/s (-11.3%); 3a4981c: 437,395 req/s (-7.2%) |
| s4 | `i-02f00b1f20b7341c0` | us-east-1c | gemini → anthropic, gemini → gemini, gemini → cohere, gemini → bedrock | `3a4981c` then `06a6477` | 3a4981c: 453,219 req/s (-9.2%); 06a6477: 446,432 req/s (-6.3%) |
| s5 | `i-098acf9996715204e` | us-east-1c | openai-responses → anthropic, openai-responses → gemini, openai-responses → cohere, openai-responses → bedrock | `06a6477` then `3a4981c` | 06a6477: 457,248 req/s (-8.4%); 3a4981c: 447,480 req/s (-6.4%) |
| s6 | `i-06e55bd6c4b1e7eb8` | us-east-1c | anthropic → anthropic, anthropic → gemini, anthropic → cohere, anthropic → bedrock | `3a4981c` then `06a6477` | 3a4981c: 459,125 req/s (-8.0%); 06a6477: 446,952 req/s (-6.7%) |

### PostgreSQL

**Proved before any spend.** The proof made for `06a6477` was repeated for `3a4981c`: in a linux/arm64 container with the same mock and `pg_stat_statements` on, 84,000 requests covered every dialect of the 24 cells, streaming included.

- The database saw the same rate under load as idle, about 10 statements per second from the configuration reconcile loop.
- No statement appeared under load that had not run while idle.
- No row was written.
- The excess over the idle rate was at most 0.002 statements per request.
- Every one of the 84,000 requests left its log line, written by the asynchronous writer.

**On the boxes**, both builds show the same counters: about 10.7 statements per second through each build's roughly 50-minute run, the reconcile loop's idle rate.

The first build on each box wrote 197 rows, whichever build it was, and the second wrote none: those rows come from the first start-ups after the schema is applied, not from traffic. Each box's counters are in the maintainers' benchmark kit (`pgstat-s1.txt` to `-s6.txt`).

### Headline

Per metric, across the cells that measured it in both builds: how many moved by 5% or more in the better or worse direction, the median change from `06a6477` to `3a4981c`, and the best and worst cell. Every value is in the per-cell tables below.

| Metric | Cells | Better (≥5%) | Within 5% | Worse (≥5%) | Median change | Best cell | Worst cell |
|---|---|---|---|---|---|---|---|
| Added p50 (µs) | 24 | 22 | 2 | 0 | -7.9% | openai → openai (-14.4%) | gemini → cohere (-3.5%) |
| Added p99 (µs) | 24 | 17 | 7 | 0 | -7.0% | gemini → openai (-14.6%) | openai-responses → bedrock (-1.0%) |
| CPU per request (µs) | 24 | 24 | 0 | 0 | -8.0% | openai → openai (-10.5%) | anthropic → cohere (-6.6%) |
| Added TTFT p50 (µs) | 4 | 2 | 2 | 0 | -2.8% | openai → openai (-6.5%) | anthropic → openai (+1.4%) |
| Added TTFT p99 (µs) | 4 | 1 | 1 | 2 | +6.0% | anthropic → anthropic (-7.4%) | anthropic → openai (+23.3%) |
| Streams sustained | 4 | 0 | 4 | 0 | +0.0% | openai → openai (+0.0%) | anthropic → anthropic (+0.0%) |
| Idle (MiB) | 24 | 0 | 24 | 0 | +2.1% | openai-responses → bedrock (+1.1%) | anthropic → bedrock (+2.8%) |
| Steady (MiB) | 24 | 0 | 24 | 0 | +2.7% | gemini → bedrock (+1.7%) | gemini → openai-responses (+4.1%) |
| Frontier 1 ms (req/s) | 24 | 24 | 0 | 0 | +11.8% | anthropic → gemini (+13.5%) | anthropic → anthropic (+9.5%) |
| Frontier Unbounded (req/s) | 24 | 24 | 0 | 0 | +9.8% | openai → openai (+13.9%) | gemini → bedrock (+6.9%) |

### Added latency, per cell

| Cell | Added p50 (µs) · 06a6477 | Added p50 (µs) · 3a4981c | Added p50 (µs) · Δ | Added p99 (µs) · 06a6477 | Added p99 (µs) · 3a4981c | Added p99 (µs) · Δ | Gateway p99 at c=1 (µs) · 06a6477 | Gateway p99 at c=1 (µs) · 3a4981c | Gateway p99 at c=1 (µs) · Δ | Direct p99 at c=1 (µs) · 06a6477 | Direct p99 at c=1 (µs) · 3a4981c | Direct p99 at c=1 (µs) · Δ |
|---|---|---|---|---|---|---|---|---|---|---|---|---|
| openai → openai | 208 | 178 | -14.4% | 249 | 220 | -11.6% | 286 | 256 | -10.5% | 37 | 36 | -2.7% |
| openai → openai-responses | 233 | 215 | -7.7% | 286 | 258 | -9.8% | 325 | 295 | -9.2% | 39 | 37 | -5.1% |
| openai → anthropic | 235 | 216 | -8.1% | 285 | 268 | -6.0% | 321 | 303 | -5.6% | 36 | 35 | -2.8% |
| openai → gemini | 255 | 236 | -7.5% | 314 | 299 | -4.8% | 350 | 336 | -4.0% | 36 | 37 | +2.8% |
| openai → cohere | 227 | 213 | -6.2% | 272 | 259 | -4.8% | 309 | 296 | -4.2% | 37 | 37 | 0.0% |
| openai → bedrock | 251 | 230 | -8.4% | 308 | 296 | -3.9% | 343 | 331 | -3.5% | 35 | 35 | 0.0% |
| openai-responses → openai | 263 | 233 | -11.4% | 320 | 279 | -12.8% | 354 | 313 | -11.6% | 34 | 34 | 0.0% |
| openai-responses → openai-responses | 219 | 188 | -14.2% | 257 | 229 | -10.9% | 291 | 263 | -9.6% | 34 | 34 | 0.0% |
| openai-responses → anthropic | 294 | 267 | -9.2% | 384 | 338 | -12.0% | 417 | 371 | -11.0% | 33 | 33 | 0.0% |
| openai-responses → gemini | 310 | 284 | -8.4% | 400 | 378 | -5.5% | 433 | 409 | -5.5% | 33 | 31 | -6.1% |
| openai-responses → cohere | 290 | 269 | -7.2% | 381 | 331 | -13.1% | 413 | 366 | -11.4% | 32 | 35 | +9.4% |
| openai-responses → bedrock | 309 | 285 | -7.8% | 411 | 407 | -1.0% | 443 | 440 | -0.7% | 32 | 33 | +3.1% |
| anthropic → openai | 248 | 221 | -10.9% | 305 | 281 | -7.9% | 340 | 317 | -6.8% | 35 | 36 | +2.9% |
| anthropic → openai-responses | 273 | 256 | -6.2% | 347 | 326 | -6.1% | 382 | 362 | -5.2% | 35 | 36 | +2.9% |
| anthropic → anthropic | 226 | 196 | -13.3% | 278 | 245 | -11.9% | 307 | 274 | -10.7% | 29 | 29 | 0.0% |
| anthropic → gemini | 302 | 273 | -9.6% | 407 | 350 | -14.0% | 436 | 382 | -12.4% | 29 | 32 | +10.3% |
| anthropic → cohere | 278 | 257 | -7.6% | 353 | 332 | -5.9% | 384 | 361 | -6.0% | 31 | 29 | -6.5% |
| anthropic → bedrock | 302 | 280 | -7.3% | 390 | 377 | -3.3% | 418 | 405 | -3.1% | 28 | 28 | 0.0% |
| gemini → openai | 255 | 223 | -12.5% | 316 | 270 | -14.6% | 352 | 307 | -12.8% | 36 | 37 | +2.8% |
| gemini → openai-responses | 275 | 258 | -6.2% | 341 | 328 | -3.8% | 377 | 363 | -3.7% | 36 | 35 | -2.8% |
| gemini → anthropic | 295 | 272 | -7.8% | 389 | 352 | -9.5% | 422 | 387 | -8.3% | 33 | 35 | +6.1% |
| gemini → gemini | 213 | 186 | -12.7% | 262 | 227 | -13.4% | 295 | 260 | -11.9% | 33 | 33 | 0.0% |
| gemini → cohere | 282 | 272 | -3.5% | 356 | 351 | -1.4% | 390 | 384 | -1.5% | 34 | 33 | -2.9% |
| gemini → bedrock | 300 | 286 | -4.7% | 412 | 388 | -5.8% | 446 | 422 | -5.4% | 34 | 34 | 0.0% |

### CPU cost per request, per cell

| Cell | CPU per request (µs) · 06a6477 | CPU per request (µs) · 3a4981c | CPU per request (µs) · Δ | Core utilisation · 06a6477 | Core utilisation · 3a4981c | Core utilisation · Δ | Window rate (req/s) · 06a6477 | Window rate (req/s) · 3a4981c | Window rate (req/s) · Δ |
|---|---|---|---|---|---|---|---|---|---|
| openai → openai | 191.1 | 171.0 | -10.5% | 0.97 | 0.98 | +0.7% | 20,363 | 22,925 | +12.6% |
| openai → openai-responses | 224.5 | 206.4 | -8.0% | 0.97 | 0.98 | +0.8% | 17,321 | 18,986 | +9.6% |
| openai → anthropic | 225.8 | 205.8 | -8.9% | 0.98 | 0.98 | +0.1% | 17,429 | 19,149 | +9.9% |
| openai → gemini | 249.5 | 226.1 | -9.4% | 0.97 | 0.98 | +0.5% | 15,644 | 17,355 | +10.9% |
| openai → cohere | 222.7 | 204.7 | -8.1% | 0.97 | 0.98 | +0.7% | 17,536 | 19,216 | +9.6% |
| openai → bedrock | 246.1 | 222.5 | -9.6% | 0.97 | 0.98 | +0.5% | 15,874 | 17,644 | +11.2% |
| openai-responses → openai | 250.6 | 228.3 | -8.9% | 0.97 | 0.98 | +1.1% | 15,489 | 17,185 | +10.9% |
| openai-responses → openai-responses | 200.4 | 182.7 | -8.8% | 0.97 | 0.97 | +0.9% | 19,368 | 21,420 | +10.6% |
| openai-responses → anthropic | 288.2 | 265.0 | -8.1% | 0.97 | 0.98 | +0.5% | 13,548 | 14,804 | +9.3% |
| openai-responses → gemini | 308.4 | 281.8 | -8.6% | 0.97 | 0.98 | +0.5% | 12,678 | 13,937 | +9.9% |
| openai-responses → cohere | 284.9 | 265.2 | -6.9% | 0.97 | 0.98 | +1.0% | 13,623 | 14,781 | +8.5% |
| openai-responses → bedrock | 306.8 | 284.0 | -7.4% | 0.97 | 0.98 | +0.5% | 12,717 | 13,804 | +8.5% |
| anthropic → openai | 236.0 | 217.2 | -8.0% | 0.98 | 0.98 | +0.6% | 16,615 | 18,152 | +9.3% |
| anthropic → openai-responses | 272.6 | 253.4 | -7.1% | 0.97 | 0.98 | +0.6% | 14,369 | 15,554 | +8.2% |
| anthropic → anthropic | 207.9 | 191.9 | -7.7% | 0.97 | 0.98 | +0.9% | 18,772 | 20,512 | +9.3% |
| anthropic → gemini | 301.9 | 277.3 | -8.1% | 0.97 | 0.98 | +0.2% | 12,977 | 14,150 | +9.0% |
| anthropic → cohere | 276.6 | 258.3 | -6.6% | 0.98 | 0.98 | -0.2% | 14,208 | 15,188 | +6.9% |
| anthropic → bedrock | 303.4 | 280.6 | -7.5% | 0.98 | 0.98 | +0.1% | 12,926 | 13,990 | +8.2% |
| gemini → openai | 244.1 | 224.9 | -7.8% | 0.97 | 0.98 | +0.7% | 15,950 | 17,435 | +9.3% |
| gemini → openai-responses | 277.6 | 255.6 | -7.9% | 0.97 | 0.98 | +0.1% | 14,106 | 15,338 | +8.7% |
| gemini → anthropic | 291.2 | 270.0 | -7.3% | 0.97 | 0.98 | +0.7% | 13,419 | 14,578 | +8.6% |
| gemini → gemini | 194.1 | 178.7 | -8.0% | 0.96 | 0.97 | +1.2% | 19,900 | 21,880 | +9.9% |
| gemini → cohere | 283.4 | 263.8 | -6.9% | 0.97 | 0.98 | +0.7% | 13,802 | 14,925 | +8.1% |
| gemini → bedrock | 308.3 | 283.9 | -7.9% | 0.97 | 0.98 | +0.7% | 12,652 | 13,839 | +9.4% |

### Throughput frontier, per cell

| Cell | 1 ms · 06a6477 | 1 ms · 3a4981c | 1 ms · Δ | 5 ms · 06a6477 | 5 ms · 3a4981c | 5 ms · Δ | 10 ms · 06a6477 | 10 ms · 3a4981c | 10 ms · Δ |
|---|---|---|---|---|---|---|---|---|---|
| openai → openai | 15,045 @ c=4 | 17,016 @ c=4 | +13.1% | 20,771 @ c=16 | 23,654 @ c=32 | +13.9% | 20,771 @ c=16 | 23,654 @ c=32 | +13.9% |
| openai → openai-responses | 13,055 @ c=4 | 14,456 @ c=4 | +10.7% | 17,703 @ c=16 | 19,477 @ c=16 | +10.0% | 17,754 @ c=32 | 19,576 @ c=32 | +10.3% |
| openai → anthropic | 12,969 @ c=4 | 14,534 @ c=4 | +12.1% | 17,493 @ c=16 | 19,490 @ c=16 | +11.4% | 17,510 @ c=32 | 19,590 @ c=32 | +11.9% |
| openai → gemini | 12,156 @ c=4 | 13,652 @ c=4 | +12.3% | 16,135 @ c=16 | 17,967 @ c=16 | +11.4% | 16,206 @ c=32 | 18,109 @ c=32 | +11.7% |
| openai → cohere | 13,140 @ c=4 | 14,562 @ c=4 | +10.8% | 17,876 @ c=16 | 19,453 @ c=16 | +8.8% | 18,046 @ c=32 | 19,501 @ c=32 | +8.1% |
| openai → bedrock | 12,136 @ c=4 | 13,687 @ c=4 | +12.8% | 16,229 @ c=16 | 18,179 @ c=16 | +12.0% | 16,280 @ c=32 | 18,277 @ c=32 | +12.3% |
| openai-responses → openai | 12,018 @ c=4 | 13,549 @ c=4 | +12.7% | 15,906 @ c=16 | 17,569 @ c=16 | +10.5% | 15,986 @ c=32 | 17,639 @ c=32 | +10.3% |
| openai-responses → openai-responses | 14,548 @ c=4 | 15,981 @ c=4 | +9.9% | 19,930 @ c=32 | 22,177 @ c=32 | +11.3% | 19,973 @ c=32 | 22,177 @ c=32 | +11.0% |
| openai-responses → anthropic | 10,520 @ c=4 | 11,700 @ c=4 | +11.2% | 13,815 @ c=16 | 14,869 @ c=16 | +7.6% | 13,815 @ c=16 | 14,938 @ c=32 | +8.1% |
| openai-responses → gemini | 9,965 @ c=4 | 11,277 @ c=4 | +13.2% | 12,866 @ c=16 | 14,238 @ c=16 | +10.7% | 12,912 @ c=32 | 14,287 @ c=32 | +10.6% |
| openai-responses → cohere | 10,673 @ c=4 | 11,882 @ c=4 | +11.3% | 13,959 @ c=16 | 15,053 @ c=16 | +7.8% | 13,975 @ c=32 | 15,204 @ c=32 | +8.8% |
| openai-responses → bedrock | 9,957 @ c=4 | 11,167 @ c=4 | +12.2% | 12,955 @ c=16 | 14,001 @ c=16 | +8.1% | 12,966 @ c=32 | 14,008 @ c=32 | +8.0% |
| anthropic → openai | 12,482 @ c=4 | 14,003 @ c=4 | +12.2% | 16,681 @ c=16 | 18,267 @ c=16 | +9.5% | 16,703 @ c=32 | 18,343 @ c=32 | +9.8% |
| anthropic → openai-responses | 11,101 @ c=4 | 12,292 @ c=4 | +10.7% | 14,583 @ c=16 | 15,771 @ c=16 | +8.1% | 14,714 @ c=32 | 15,886 @ c=32 | +8.0% |
| anthropic → anthropic | 14,243 @ c=4 | 15,591 @ c=4 | +9.5% | 19,203 @ c=16 | 21,141 @ c=32 | +10.1% | 19,270 @ c=32 | 21,141 @ c=32 | +9.7% |
| anthropic → gemini | 10,214 @ c=4 | 11,592 @ c=4 | +13.5% | 13,257 @ c=16 | 14,554 @ c=16 | +9.8% | 13,273 @ c=32 | 14,584 @ c=32 | +9.9% |
| anthropic → cohere | 10,962 @ c=4 | 12,191 @ c=4 | +11.2% | 14,333 @ c=16 | 15,513 @ c=16 | +8.2% | 14,333 @ c=16 | 15,632 @ c=32 | +9.1% |
| anthropic → bedrock | 10,130 @ c=4 | 11,477 @ c=4 | +13.3% | 13,086 @ c=16 | 14,270 @ c=16 | +9.0% | 13,155 @ c=32 | 14,310 @ c=32 | +8.8% |
| gemini → openai | 12,355 @ c=4 | 13,753 @ c=4 | +11.3% | 16,624 @ c=16 | 17,987 @ c=16 | +8.2% | 16,687 @ c=32 | 18,026 @ c=32 | +8.0% |
| gemini → openai-responses | 10,932 @ c=4 | 12,152 @ c=4 | +11.2% | 14,316 @ c=16 | 15,585 @ c=16 | +8.9% | 14,374 @ c=32 | 15,629 @ c=32 | +8.7% |
| gemini → anthropic | 10,407 @ c=4 | 11,728 @ c=4 | +12.7% | 13,529 @ c=16 | 14,849 @ c=16 | +9.8% | 13,607 @ c=32 | 15,000 @ c=32 | +10.2% |
| gemini → gemini | 14,789 @ c=4 | 16,509 @ c=4 | +11.6% | 20,175 @ c=16 | 22,623 @ c=32 | +12.1% | 20,175 @ c=16 | 22,623 @ c=32 | +12.1% |
| gemini → cohere | 10,715 @ c=4 | 11,868 @ c=4 | +10.8% | 14,010 @ c=16 | 15,095 @ c=16 | +7.7% | 14,077 @ c=32 | 15,095 @ c=16 | +7.2% |
| gemini → bedrock | 10,014 @ c=4 | 11,321 @ c=4 | +13.1% | 13,009 @ c=16 | 13,995 @ c=16 | +7.6% | 13,078 @ c=32 | 13,995 @ c=16 | +7.0% |

| Cell | 50 ms · 06a6477 | 50 ms · 3a4981c | 50 ms · Δ | 100 ms · 06a6477 | 100 ms · 3a4981c | 100 ms · Δ | Unbounded · 06a6477 | Unbounded · 3a4981c | Unbounded · Δ |
|---|---|---|---|---|---|---|---|---|---|
| openai → openai | 20,771 @ c=16 | 23,654 @ c=32 | +13.9% | 20,771 @ c=16 | 23,654 @ c=32 | +13.9% | 20,771 @ c=16 | 23,654 @ c=32 | +13.9% |
| openai → openai-responses | 17,754 @ c=32 | 19,576 @ c=32 | +10.3% | 17,754 @ c=32 | 19,576 @ c=32 | +10.3% | 17,754 @ c=32 | 19,576 @ c=32 | +10.3% |
| openai → anthropic | 17,510 @ c=32 | 19,590 @ c=32 | +11.9% | 17,510 @ c=32 | 19,590 @ c=32 | +11.9% | 17,510 @ c=32 | 19,590 @ c=32 | +11.9% |
| openai → gemini | 16,206 @ c=32 | 18,109 @ c=32 | +11.7% | 16,206 @ c=32 | 18,109 @ c=32 | +11.7% | 16,206 @ c=32 | 18,109 @ c=32 | +11.7% |
| openai → cohere | 18,046 @ c=32 | 19,501 @ c=32 | +8.1% | 18,046 @ c=32 | 19,501 @ c=32 | +8.1% | 18,046 @ c=32 | 19,501 @ c=32 | +8.1% |
| openai → bedrock | 16,280 @ c=32 | 18,277 @ c=32 | +12.3% | 16,280 @ c=32 | 18,277 @ c=32 | +12.3% | 16,280 @ c=32 | 18,277 @ c=32 | +12.3% |
| openai-responses → openai | 15,986 @ c=32 | 17,639 @ c=32 | +10.3% | 15,986 @ c=32 | 17,639 @ c=32 | +10.3% | 15,986 @ c=32 | 17,639 @ c=32 | +10.3% |
| openai-responses → openai-responses | 19,973 @ c=32 | 22,177 @ c=32 | +11.0% | 19,973 @ c=32 | 22,177 @ c=32 | +11.0% | 19,973 @ c=32 | 22,177 @ c=32 | +11.0% |
| openai-responses → anthropic | 13,815 @ c=16 | 14,938 @ c=32 | +8.1% | 13,815 @ c=16 | 14,938 @ c=32 | +8.1% | 13,815 @ c=16 | 14,938 @ c=32 | +8.1% |
| openai-responses → gemini | 12,912 @ c=32 | 14,294 @ c=64 | +10.7% | 12,912 @ c=32 | 14,294 @ c=64 | +10.7% | 12,912 @ c=32 | 14,294 @ c=64 | +10.7% |
| openai-responses → cohere | 13,975 @ c=32 | 15,204 @ c=32 | +8.8% | 13,975 @ c=32 | 15,204 @ c=32 | +8.8% | 13,975 @ c=32 | 15,204 @ c=32 | +8.8% |
| openai-responses → bedrock | 12,966 @ c=32 | 14,008 @ c=32 | +8.0% | 12,966 @ c=32 | 14,008 @ c=32 | +8.0% | 12,966 @ c=32 | 14,008 @ c=32 | +8.0% |
| anthropic → openai | 16,703 @ c=32 | 18,343 @ c=32 | +9.8% | 16,703 @ c=32 | 18,343 @ c=32 | +9.8% | 16,703 @ c=32 | 18,343 @ c=32 | +9.8% |
| anthropic → openai-responses | 14,716 @ c=64 | 15,886 @ c=32 | +8.0% | 14,716 @ c=64 | 15,886 @ c=32 | +8.0% | 14,716 @ c=64 | 15,886 @ c=32 | +8.0% |
| anthropic → anthropic | 19,270 @ c=32 | 21,141 @ c=32 | +9.7% | 19,270 @ c=32 | 21,141 @ c=32 | +9.7% | 19,270 @ c=32 | 21,141 @ c=32 | +9.7% |
| anthropic → gemini | 13,273 @ c=32 | 14,584 @ c=32 | +9.9% | 13,273 @ c=32 | 14,584 @ c=32 | +9.9% | 13,273 @ c=32 | 14,584 @ c=32 | +9.9% |
| anthropic → cohere | 14,362 @ c=64 | 15,632 @ c=32 | +8.8% | 14,362 @ c=64 | 15,632 @ c=32 | +8.8% | 14,362 @ c=64 | 15,632 @ c=32 | +8.8% |
| anthropic → bedrock | 13,155 @ c=32 | 14,310 @ c=32 | +8.8% | 13,155 @ c=32 | 14,310 @ c=32 | +8.8% | 13,155 @ c=32 | 14,310 @ c=32 | +8.8% |
| gemini → openai | 16,687 @ c=32 | 18,026 @ c=32 | +8.0% | 16,687 @ c=32 | 18,026 @ c=32 | +8.0% | 16,687 @ c=32 | 18,026 @ c=32 | +8.0% |
| gemini → openai-responses | 14,374 @ c=32 | 15,629 @ c=32 | +8.7% | 14,374 @ c=32 | 15,629 @ c=32 | +8.7% | 14,374 @ c=32 | 15,629 @ c=32 | +8.7% |
| gemini → anthropic | 13,607 @ c=32 | 15,000 @ c=32 | +10.2% | 13,607 @ c=32 | 15,000 @ c=32 | +10.2% | 13,607 @ c=32 | 15,000 @ c=32 | +10.2% |
| gemini → gemini | 20,175 @ c=16 | 22,623 @ c=32 | +12.1% | 20,175 @ c=16 | 22,623 @ c=32 | +12.1% | 20,175 @ c=16 | 22,623 @ c=32 | +12.1% |
| gemini → cohere | 14,077 @ c=32 | 15,095 @ c=16 | +7.2% | 14,077 @ c=32 | 15,095 @ c=16 | +7.2% | 14,077 @ c=32 | 15,095 @ c=16 | +7.2% |
| gemini → bedrock | 13,087 @ c=64 | 13,995 @ c=16 | +6.9% | 13,087 @ c=64 | 13,995 @ c=16 | +6.9% | 13,087 @ c=64 | 13,995 @ c=16 | +6.9% |

### Streaming, per cell

Only the cells the mock can stream (OpenAI and Anthropic upstreams, OpenAI and Anthropic clients).

| Cell | Added TTFT p50 (µs) · 06a6477 | Added TTFT p50 (µs) · 3a4981c | Added TTFT p50 (µs) · Δ | Added TTFT p99 (µs) · 06a6477 | Added TTFT p99 (µs) · 3a4981c | Added TTFT p99 (µs) · Δ | Streams sustained · 06a6477 | Streams sustained · 3a4981c | Streams sustained · Δ |
|---|---|---|---|---|---|---|---|---|---|
| openai → openai | 309 | 289 | -6.5% | 369 | 361 | -2.2% | 1,024 | 1,024 | 0.0% |
| openai → anthropic | 400 | 379 | -5.2% | 553 | 631 | +14.1% | 1,024 | 1,024 | 0.0% |
| anthropic → openai | 355 | 360 | +1.4% | 416 | 513 | +23.3% | 1,024 | 1,024 | 0.0% |
| anthropic → anthropic | 314 | 313 | -0.3% | 394 | 365 | -7.4% | 1,024 | 1,024 | 0.0% |

| Cell | Frames/s · 06a6477 | Frames/s · 3a4981c | Frames/s · Δ | Headroom · 06a6477 | Headroom · 3a4981c | Headroom · Δ | Added gap p50 (µs) · 06a6477 | Added gap p50 (µs) · 3a4981c | Added gap p50 (µs) · Δ | Added gap p99 (µs) · 06a6477 | Added gap p99 (µs) · 3a4981c | Added gap p99 (µs) · Δ |
|---|---|---|---|---|---|---|---|---|---|---|---|---|
| openai → openai | 24,267 | 24,172 | -0.4% | 0.47 | 0.46 | -0.4% | 6 | 14 | +133.3% | 10 | 1 | -90.0% |
| openai → anthropic | 24,127 | 24,089 | -0.2% | 0.46 | 0.46 | -0.2% | 0 | 0 | — | 6 | below resolution | — |
| anthropic → openai | 24,603 | 24,607 | 0.0% | 0.47 | 0.47 | 0.0% | 5 | 2 | -60.0% | below resolution | below resolution | — |
| anthropic → anthropic | 24,668 | 24,741 | +0.3% | 0.47 | 0.48 | +0.3% | 1 | 3 | +200.0% | below resolution | below resolution | — |

### Memory, per cell

| Cell | Idle (MiB) · 06a6477 | Idle (MiB) · 3a4981c | Idle (MiB) · Δ | Steady (MiB) · 06a6477 | Steady (MiB) · 3a4981c | Steady (MiB) · Δ | Peak (MiB) · 06a6477 | Peak (MiB) · 3a4981c | Peak (MiB) · Δ |
|---|---|---|---|---|---|---|---|---|---|
| openai → openai | 36.2 | 36.7 | +1.6% | 53.1 | 54.6 | +2.8% | 55.4 | 56.5 | +2.0% |
| openai → openai-responses | 35.8 | 36.8 | +2.8% | 53.1 | 54.4 | +2.5% | 55.0 | 56.2 | +2.2% |
| openai → anthropic | 35.9 | 36.6 | +2.2% | 54.0 | 55.2 | +2.3% | 56.3 | 56.5 | +0.3% |
| openai → gemini | 35.9 | 36.8 | +2.5% | 53.9 | 55.2 | +2.4% | 55.4 | 57.8 | +4.2% |
| openai → cohere | 36.1 | 36.7 | +1.6% | 53.8 | 55.2 | +2.7% | 55.5 | 57.1 | +2.8% |
| openai → bedrock | 36.0 | 36.8 | +2.5% | 53.9 | 55.5 | +3.0% | 55.9 | 58.0 | +3.8% |
| openai-responses → openai | 36.1 | 36.6 | +1.4% | 54.5 | 56.3 | +3.2% | 56.9 | 58.3 | +2.5% |
| openai-responses → openai-responses | 35.9 | 36.6 | +1.8% | 53.2 | 54.6 | +2.8% | 54.8 | 57.1 | +4.0% |
| openai-responses → anthropic | 35.8 | 36.4 | +1.8% | 55.1 | 56.4 | +2.4% | 57.2 | 58.7 | +2.7% |
| openai-responses → gemini | 35.8 | 36.6 | +2.1% | 55.3 | 56.8 | +2.6% | 57.4 | 59.7 | +3.9% |
| openai-responses → cohere | 35.8 | 36.7 | +2.6% | 54.8 | 56.3 | +2.8% | 57.8 | 57.8 | -0.1% |
| openai-responses → bedrock | 36.2 | 36.6 | +1.1% | 55.4 | 56.3 | +1.8% | 57.1 | 59.2 | +3.8% |
| anthropic → openai | 35.9 | 36.8 | +2.5% | 54.7 | 56.0 | +2.4% | 57.2 | 58.0 | +1.3% |
| anthropic → openai-responses | 36.0 | 36.6 | +1.6% | 54.6 | 56.2 | +2.9% | 56.5 | 58.4 | +3.3% |
| anthropic → anthropic | 36.0 | 36.6 | +1.7% | 52.8 | 54.4 | +3.1% | 54.9 | 56.0 | +2.0% |
| anthropic → gemini | 35.6 | 36.6 | +2.6% | 55.2 | 56.4 | +2.2% | 57.0 | 58.6 | +2.8% |
| anthropic → cohere | 35.8 | 36.6 | +2.2% | 54.8 | 56.0 | +2.1% | 56.5 | 58.1 | +2.8% |
| anthropic → bedrock | 35.8 | 36.8 | +2.8% | 55.0 | 56.2 | +2.3% | 56.9 | 58.5 | +2.8% |
| gemini → openai | 35.8 | 36.7 | +2.5% | 54.4 | 56.4 | +3.6% | 56.9 | 58.5 | +2.7% |
| gemini → openai-responses | 36.1 | 36.7 | +1.7% | 54.4 | 56.6 | +4.1% | 56.1 | 58.5 | +4.3% |
| gemini → anthropic | 36.2 | 36.6 | +1.2% | 54.5 | 56.1 | +2.9% | 56.3 | 58.7 | +4.3% |
| gemini → gemini | 35.8 | 36.7 | +2.4% | 52.9 | 54.4 | +3.0% | 55.5 | 56.4 | +1.7% |
| gemini → cohere | 36.1 | 36.7 | +1.7% | 54.7 | 56.2 | +2.8% | 56.1 | 58.2 | +3.6% |
| gemini → bedrock | 35.8 | 36.7 | +2.6% | 55.4 | 56.3 | +1.7% | 57.8 | 58.1 | +0.5% |

| Cell | Post-load (MiB) · 06a6477 | Post-load (MiB) · 3a4981c | Post-load (MiB) · Δ | Growth (MiB/min) · 06a6477 | Growth (MiB/min) · 3a4981c | Growth (MiB/min) · Δ | Plateaued · 06a6477 | Plateaued · 3a4981c |
|---|---|---|---|---|---|---|---|---|
| openai → openai | 53.2 | 54.4 | +2.3% | -0.12 | -0.05 | +0.08 | no | no |
| openai → openai-responses | 53.4 | 54.5 | +2.0% | -0.14 | +0.05 | +0.20 | no | no |
| openai → anthropic | 54.0 | 55.5 | +2.8% | +0.00 | -0.02 | -0.02 | no | no |
| openai → gemini | 54.3 | 55.5 | +2.2% | +0.01 | +0.01 | -0.01 | no | no |
| openai → cohere | 54.2 | 55.2 | +1.8% | +0.06 | +0.09 | +0.03 | no | no |
| openai → bedrock | 54.0 | 55.2 | +2.1% | +0.15 | +0.03 | -0.11 | no | no |
| openai-responses → openai | 54.4 | 56.3 | +3.5% | -0.00 | -0.05 | -0.04 | no | no |
| openai-responses → openai-responses | 53.4 | 54.8 | +2.6% | -0.05 | -0.11 | -0.07 | no | no |
| openai-responses → anthropic | 55.3 | 54.9 | -0.7% | +0.11 | +0.17 | +0.07 | no | no |
| openai-responses → gemini | 55.0 | 57.0 | +3.6% | +0.09 | +0.09 | -0.01 | no | no |
| openai-responses → cohere | 54.9 | 56.3 | +2.5% | +0.04 | +0.09 | +0.05 | no | no |
| openai-responses → bedrock | 55.3 | 56.9 | +2.9% | -0.02 | +0.13 | +0.15 | no | no |
| anthropic → openai | 54.9 | 54.4 | -0.8% | +0.07 | +0.06 | -0.02 | no | no |
| anthropic → openai-responses | 53.7 | 56.2 | +4.6% | -0.02 | +0.13 | +0.15 | no | no |
| anthropic → anthropic | 52.9 | 54.0 | +2.2% | +0.03 | +0.11 | +0.08 | no | no |
| anthropic → gemini | 55.6 | 55.6 | +0.1% | +0.04 | +0.09 | +0.05 | no | no |
| anthropic → cohere | 54.9 | 55.5 | +1.1% | +0.05 | +0.11 | +0.06 | no | no |
| anthropic → bedrock | 55.0 | 56.0 | +1.8% | +0.05 | -0.07 | -0.11 | no | no |
| gemini → openai | 54.3 | 56.5 | +4.2% | +0.02 | +0.15 | +0.13 | no | no |
| gemini → openai-responses | 54.7 | 56.3 | +3.0% | +0.20 | +0.08 | -0.12 | no | no |
| gemini → anthropic | 49.5 | 56.1 | +13.4% | +0.07 | +0.03 | -0.05 | no | no |
| gemini → gemini | 51.9 | 54.6 | +5.1% | +0.05 | +0.01 | -0.04 | no | no |
| gemini → cohere | 54.7 | 56.0 | +2.3% | +0.27 | +0.04 | -0.23 | no | no |
| gemini → bedrock | 55.5 | 56.7 | +2.1% | +0.07 | -0.11 | -0.18 | no | no |

### Cost and teardown

Six m7g.4xlarge boxes ran for about 11.9 box-hours in total, at the on-demand price queried on the day: US$0.6528 per hour, plus 60 GB of gp3 and a public IPv4 address, US$0.6644 per box-hour.

| Attempt | Box-hours | Note |
|---|---|---|
| Measured attempt | 10.8 | about 1.8 hours per box, from creation to self-power-off |
| First attempt | 1.1 | destroyed after about 11 minutes |
| **Total** | **about 11.9** | about **US$7.90** |

**Teardown.** Each box powered itself off once its results were pulled, and `terraform destroy` removed the rest. A strict audit of us-east-1 after each attempt found no instance in any non-terminated state, and no volume, snapshot, AMI, security group, key pair, network interface, Elastic IP, VPC object, S3 bucket or IAM entity left.

The resource-tagging index still listed the terminated instances, their volumes and the security-group rules a minute after the destroy; each entry was checked by ID (terminated, or not found) and is recorded in the audit file. The Terraform state is empty and the local private key was deleted.

Teardown audited 2026-11-19 07:12:30 UTC: no instance or volume left in the account (`teardown-audit-final.txt`, sha256 `38518ca31fc193ca98b288fe48195380dea98ce2d091351c3a897fb6fdba93fe`).

### Snapshots of this run

Raw harness snapshots, versioned gzipped in the maintainers' benchmark kit with the definitions, the harness patch and the Terraform that ran them. The digest is of the uncompressed JSON.

| Box | Build | Snapshot | sha256 | Run (UTC) |
|---|---|---|---|---|
| s1 | `06a6477` | `result_m7gtw-06a6477-s1_2026-11-19T05-24-31Z.json` | `18b3d7eebf56` | 2026-11-19 05:24:31 UTC |
| s1 | `3a4981c` | `result_m7gtw-3a4981c-s1_2026-11-19T06-17-05Z.json` | `1299e55f3dd0` | 2026-11-19 06:17:05 UTC |
| s2 | `3a4981c` | `result_m7gtw-3a4981c-s2_2026-11-19T05-24-45Z.json` | `8c991f45c388` | 2026-11-19 05:24:45 UTC |
| s2 | `06a6477` | `result_m7gtw-06a6477-s2_2026-11-19T06-17-18Z.json` | `61b92a62d8df` | 2026-11-19 06:17:18 UTC |
| s3 | `06a6477` | `result_m7gtw-06a6477-s3_2026-11-19T05-24-19Z.json` | `1be465301fa6` | 2026-11-19 05:24:19 UTC |
| s3 | `3a4981c` | `result_m7gtw-3a4981c-s3_2026-11-19T06-16-54Z.json` | `b0e6b98c3702` | 2026-11-19 06:16:54 UTC |
| s4 | `3a4981c` | `result_m7gtw-3a4981c-s4_2026-11-19T05-24-18Z.json` | `4e2c23bb7992` | 2026-11-19 05:24:18 UTC |
| s4 | `06a6477` | `result_m7gtw-06a6477-s4_2026-11-19T06-14-01Z.json` | `a76e334fb56c` | 2026-11-19 06:14:01 UTC |
| s5 | `06a6477` | `result_m7gtw-06a6477-s5_2026-11-19T05-24-33Z.json` | `ac4b5d7a867a` | 2026-11-19 05:24:33 UTC |
| s5 | `3a4981c` | `result_m7gtw-3a4981c-s5_2026-11-19T06-14-20Z.json` | `369afb7d6d6a` | 2026-11-19 06:14:20 UTC |
| s6 | `3a4981c` | `result_m7gtw-3a4981c-s6_2026-11-19T05-24-05Z.json` | `51912332105f` | 2026-11-19 05:24:05 UTC |
| s6 | `06a6477` | `result_m7gtw-06a6477-s6_2026-11-19T06-16-39Z.json` | `d134ce53b6ac` | 2026-11-19 06:16:39 UTC |

Full digests, in `sha256sum -c` format:

```text
18b3d7eebf569dbc0114a2edc5e4fa474acb66b14848f7a5ea6903138e372996  result_m7gtw-06a6477-s1_2026-11-19T05-24-31Z.json
1299e55f3dd0440ee3a9d2ea0064b3a5df20efa75c34d3dba66332460dfeaff9  result_m7gtw-3a4981c-s1_2026-11-19T06-17-05Z.json
8c991f45c38898a7c0cd36cbcf867663b6250601b5a9a7ab14f95a665680a0d0  result_m7gtw-3a4981c-s2_2026-11-19T05-24-45Z.json
61b92a62d8dfa0842ff066605f25673f2e6e5ec5c1d2514daaaee149469f27cd  result_m7gtw-06a6477-s2_2026-11-19T06-17-18Z.json
1be465301fa6dc829c9613bcf1d893257bd202b9e4aae221020ad51d00f138c8  result_m7gtw-06a6477-s3_2026-11-19T05-24-19Z.json
b0e6b98c37020a0d2a708970f4863196e584aef4a2fb538858d2385cbe3d0a17  result_m7gtw-3a4981c-s3_2026-11-19T06-16-54Z.json
4e2c23bb7992e51218fbc28b0201b179a56b31d2b088fc0c03d10cf3c45687e4  result_m7gtw-3a4981c-s4_2026-11-19T05-24-18Z.json
a76e334fb56c56ecbbc6c452bb83f619ffe9eaaa4499d8ff1106da217cd79ad4  result_m7gtw-06a6477-s4_2026-11-19T06-14-01Z.json
ac4b5d7a867a9a4b00af2197f648fab554721f1d08329353cf02aba87d4ad76a  result_m7gtw-06a6477-s5_2026-11-19T05-24-33Z.json
369afb7d6d6a57e22bc5e615cd0374de2ff57740d974261f9699baf8d44abcf9  result_m7gtw-3a4981c-s5_2026-11-19T06-14-20Z.json
51912332105ff68f77e494564dd5077006f50e191eb8d53e696fc849a145ec42  result_m7gtw-3a4981c-s6_2026-11-19T05-24-05Z.json
d134ce53b6acdec25d4b9687991fa533770f35ecdd7a2443cc46ca3f7dc078b8  result_m7gtw-06a6477-s6_2026-11-19T06-16-39Z.json
```

## Our gateway: October build vs current build

This gateway's October build `c601184` and its current build `06a6477` were measured again on 2026-11-18, both on each of six AWS boxes, on all 24 cells this gateway serves. Each per-cell table below shows the two builds side by side and the change from `c601184` to `06a6477`.

**What changed.** On every one of the 24 cells, the current build adds a little more at the median and much less in the tail. Memory is the clear regression.

| Metric | Change, `c601184` → `06a6477` (median of the cells) | Across the 24 cells |
|---|---|---|
| Added p50 | up 41 µs (237 → 278 µs, +17%) | — |
| Added p99 | down 311 µs (681 → 354 µs, −46%) | — |
| CPU per request | unchanged: 270 µs in both builds | 19 of 24 cells within 5% |
| Throughput frontier, no latency bound | unchanged, median +3.6% | 22 of 24 cells within 5% |
| Throughput frontier, 1 ms bound | median −4.5% | 11 cells lose 5% or more |
| Streams sustained | the same 1,024 in both builds | the reason is below |
| Added time to first token | up 34 µs (+10%) | — |
| Idle resident memory | 23.6 → 35.9 MiB (+52%) | on every cell |
| Resident memory under load | 33.4 → 54.8 MiB (+63%) | on every cell |

**The instrument held.** The October build, rerun on the same boxes, lands on its October numbers:

- across the 24 cells, the median difference from the October page is −2.6% in added p50, −1.8% in CPU per request, +1.9% in unbounded throughput and within 0.3% in idle and steady memory;
- every cell is within 10% on those metrics;
- 22 of 24 are within the ±12% calibration band on the added p99, the noisiest metric.

The differences above therefore come from the builds, not from the boxes.

### Builds

| Build | Commit | linux/arm64 binary sha256 | What it is |
|---|---|---|---|
| `c601184` | `c6011844802bd6095e958ccb1efca9f3458ac1b7` | `2f71a830875b480fd031a0e4b0db1fad465718c944e09b1e0ce292aa5a754266` | The October build, measured on 2026-10-30/31 with the other entrants; rebuilt byte for byte. |
| `06a6477` | `06a6477ad5670b50aee3c746a5cb30f9b320969b` | `11a20f6987bc47edf698fd20b7f476edcc07165938fc541a063362826f9f99ca` | The current build (the main branch on 2026-11-18), with PostgreSQL, which the gateway requires. |

### Method

The October run measured this gateway's build `c601184` alongside the other entrants. On 2026-11-18 that same build and the current build `06a6477` were measured again, on the same six AWS boxes, so every difference below is between two builds that ran on the same machine.

The other entrants were not rerun: their rows further down are the October ones, unchanged. Until 2026-11-19 the current build's measurement was also shown in those tables as the row **m7gtw (current)**, next to **m7gtw (October)**; since then that row is the build `3a4981c` (previous section).

The October build's rerun landing on its October numbers is what makes those rows comparable with the others.

**What repeats October:**

- the measuring engine pinned at `f3adbb1` and the mock built from it (the same digests as in October);
- m7g.4xlarge boxes on the same Ubuntu AMI (`ami-09a93d801db0bafae`, kernel 7.0.0-1014-aws, docker.io 29.1.3) in us-east-1c;
- the gateway on cores 0-3, the load generator on 4-9 and the mock on 10-15;
- the same OS tuning, windows, concurrency ladder, latency bounds and memory protocol;
- the `c601184` binary, rebuilt from its commit, whose sha256 matches the October binary exactly.

**How each box ran.** Each box ran one slice of four cells for both builds, one after the other. The harness checks box health before each build. The order alternated between boxes (October build first on s1, s3 and s5; current build first on s2, s4 and s6), so a slow drift over a box's life cannot favour one build.

Each slice is the October definition with its matrix narrowed to those four cells. The configuration file is the October one, byte for byte, and the current build adds only the storage block it needs to start.

Its features stay as in October: every feature that persists per request (durable usage, valuation, analytics, request logs, timing, caching, limits) is absent, which means off.

The boxes were created and destroyed with Terraform; the harness itself created nothing in AWS. The definitions, the harness patch, the Terraform, the scripts and the raw snapshots of this run are in the maintainers' benchmark kit.

### Boxes

| Box | Instance | Zone | Cells | Order | Box health before each build |
|---|---|---|---|---|---|
| s1 | `i-093214a1644fe5d31` | us-east-1c | openai → openai, openai → openai-responses, openai → gemini, openai → cohere | `c601184` then `06a6477` | c601184: 444,717 req/s (-10.9%); 06a6477: 439,169 req/s (-7.0%) |
| s2 | `i-0468dbdd2e477681a` | us-east-1c | openai → anthropic, openai → bedrock, openai-responses → openai, openai-responses → openai-responses | `06a6477` then `c601184` | 06a6477: 449,521 req/s (-10.0%); c601184: 441,316 req/s (-7.0%) |
| s3 | `i-08bfcbb059bec9893` | us-east-1c | anthropic → openai, anthropic → openai-responses, gemini → openai, gemini → openai-responses | `c601184` then `06a6477` | c601184: 452,086 req/s (-9.4%); 06a6477: 438,344 req/s (-7.8%) |
| s4 | `i-0ef06a686decb71e3` | us-east-1c | gemini → anthropic, gemini → gemini, gemini → cohere, gemini → bedrock | `06a6477` then `c601184` | 06a6477: 461,963 req/s (-7.5%); c601184: 449,456 req/s (-6.5%) |
| s5 | `i-08cb8cb8056613546` | us-east-1c | openai-responses → anthropic, openai-responses → gemini, openai-responses → cohere, openai-responses → bedrock | `c601184` then `06a6477` | c601184: 452,015 req/s (-9.5%); 06a6477: 436,019 req/s (-8.3%) |
| s6 | `i-0a446a1e14caae3be` | us-east-1c | anthropic → anthropic, anthropic → gemini, anthropic → cohere, anthropic → bedrock | `06a6477` then `c601184` | 06a6477: 459,997 req/s (-7.9%); c601184: 451,034 req/s (-6.0%) |

### PostgreSQL

**PostgreSQL ran on every box.** The current build refuses to start without PostgreSQL, so the pinned `postgres:16.15-alpine` image ran on every box for the whole run, for both builds, on cores 14-15.

- Those cores belong to the mock's set and never to the gateway's.
- `c601184` never opens a database; it measured on a box in the same state.
- The current build's schema was applied once, with `gateway migrate`, before its run, so no measured cold start migrates.
- Neither the CPU nor the memory figures include PostgreSQL: the harness measures the gateway's own process tree.

**Proved before any spend:** the benchmark profile does no per-request database work. In a linux/arm64 container with the same mock and `pg_stat_statements` on, 84,000 requests covered every dialect of the 24 cells, streaming included.

- The database saw the same rate under load as idle, about 10 statements per second.
- No statement appeared under load that had not run while idle.
- No row was written.
- The excess over the idle rate was at most 0.003 statements per request.

Those statements are the gateway's configuration reconcile loop: a read-only pass over its override tables about every 5 seconds, whatever the traffic.

One profile, the Responses-to-other-upstreams slice, shows 10.9 statements per second idle and 0 under load. That is not an error: its load window lasted 3 seconds and fell between two reconcile passes, so it caught none. Under load the loop does exactly what it does idle, once every ~5 seconds; requests neither add passes nor suppress them.

**On the boxes**, the counters printed before and after each build's run tell the same story:

- while `c601184` ran, PostgreSQL received no statement and no connection;
- while `06a6477` ran, it received 10.75 statements per second on every box, the reconcile loop's idle rate, through roughly an hour of traffic each.

The 197 rows each run wrote came from the gateway's start-ups: the harness cold-starts the gateway several times per cell. Each box's counters are in the kit (`snapshots/pgstat-s1.txt` to `-s6.txt`).

### The 1,024 sustained-streams ceiling

In October every streaming cell sustained exactly 1,024 streams and failed at 1,025. The cause is this gateway's default admission control, identical in both builds: `network.max_inflight_requests` defaults to 512 and `network.inflight_wait` to 2 s.

**How the ceiling arises.** A paced mock stream lasts about 1.3 to 1.6 s.

1. When N streams open at once, 512 are admitted and the rest wait.
2. The second batch of 512 is admitted as the first ends, within the 2 s wait.
3. The 1,025th would need a third batch, waits past 2 s and is answered `503 overloaded`.

The ceiling is therefore 2 × 512 = 1,024, set by the defaults and not by the rig or the engine.

**Evidence**, measured locally on both builds with the same mock:

- with no gateway in the path, the mock carries 1,025 and 2,048 concurrent streams;
- through either build, exactly 1,024 of 1,025, 1,100 or 2,048 streams complete and every other one gets `503 overloaded`;
- with `max_inflight_requests: 4096` or `inflight_wait: 5s`, set only in a test configuration, both builds complete all 2,048;
- the harness's own `otb run` on one cell reproduced October's ladder rung for rung: it passes at 1,024, and at every failing rung N exactly N − 1,024 streams errored.

The gateway was not changed and the benchmark configuration keeps the defaults, so both builds read 1,024 here.

:::tip[More concurrent long streams]
An operator who expects more concurrent long streams raises `network.max_inflight_requests` (and `network.max_connections_per_host`, which should stay at or above it).
:::

### Headline

Per metric, across the cells that measured it in both builds: how many moved by 5% or more in the better or worse direction, the median change from `c601184` to `06a6477`, and the best and worst cell. Every value is in the per-cell tables below.

| Metric | Cells | Better (≥5%) | Within 5% | Worse (≥5%) | Median change | Best cell | Worst cell |
|---|---|---|---|---|---|---|---|
| Added p50 (µs) | 24 | 0 | 0 | 24 | +17.3% | gemini → bedrock (+14.2%) | gemini → gemini (+27.4%) |
| Added p99 (µs) | 24 | 24 | 0 | 0 | -46.4% | openai → cohere (-54.1%) | anthropic → openai (-33.6%) |
| CPU per request (µs) | 24 | 0 | 19 | 5 | +0.5% | openai → cohere (-1.7%) | gemini → gemini (+7.7%) |
| Added TTFT p50 (µs) | 4 | 0 | 0 | 4 | +9.8% | openai → openai (+6.5%) | openai → anthropic (+17.2%) |
| Added TTFT p99 (µs) | 4 | 1 | 3 | 0 | -0.9% | anthropic → anthropic (-22.6%) | openai → openai (+3.8%) |
| Streams sustained | 4 | 0 | 4 | 0 | +0.0% | openai → openai (+0.0%) | anthropic → anthropic (+0.0%) |
| Idle (MiB) | 24 | 0 | 0 | 24 | +52.2% | openai-responses → bedrock (+50.4%) | anthropic → anthropic (+56.2%) |
| Steady (MiB) | 24 | 0 | 0 | 24 | +63.1% | anthropic → gemini (+60.0%) | openai-responses → anthropic (+65.2%) |
| Frontier 1 ms (req/s) | 24 | 2 | 11 | 11 | -4.5% | gemini → openai (+58.0%) | openai-responses → openai-responses (-12.1%) |
| Frontier Unbounded (req/s) | 24 | 2 | 22 | 0 | +3.6% | openai → cohere (+8.4%) | anthropic → gemini (-3.4%) |

### Added latency, per cell

| Cell | Added p50 (µs) · c601184 | Added p50 (µs) · 06a6477 | Added p50 (µs) · Δ | Added p99 (µs) · c601184 | Added p99 (µs) · 06a6477 | Added p99 (µs) · Δ | Gateway p99 at c=1 (µs) · c601184 | Gateway p99 at c=1 (µs) · 06a6477 | Gateway p99 at c=1 (µs) · Δ | Direct p99 at c=1 (µs) · c601184 | Direct p99 at c=1 (µs) · 06a6477 | Direct p99 at c=1 (µs) · Δ |
|---|---|---|---|---|---|---|---|---|---|---|---|---|
| openai → openai | 175 | 208 | +18.9% | 444 | 251 | -43.5% | 478 | 284 | -40.6% | 34 | 33 | -2.9% |
| openai → openai-responses | 205 | 235 | +14.6% | 578 | 285 | -50.7% | 613 | 319 | -48.0% | 35 | 34 | -2.9% |
| openai → anthropic | 194 | 227 | +17.0% | 491 | 270 | -45.0% | 524 | 304 | -42.0% | 33 | 34 | +3.0% |
| openai → gemini | 211 | 252 | +19.4% | 557 | 302 | -45.8% | 591 | 334 | -43.5% | 34 | 32 | -5.9% |
| openai → cohere | 198 | 231 | +16.7% | 603 | 277 | -54.1% | 636 | 309 | -51.4% | 33 | 32 | -3.0% |
| openai → bedrock | 207 | 241 | +16.4% | 619 | 301 | -51.4% | 652 | 334 | -48.8% | 33 | 33 | 0.0% |
| openai-responses → openai | 212 | 254 | +19.8% | 557 | 304 | -45.4% | 589 | 336 | -43.0% | 32 | 32 | 0.0% |
| openai-responses → openai-responses | 169 | 210 | +24.3% | 419 | 249 | -40.6% | 452 | 282 | -37.6% | 33 | 33 | 0.0% |
| openai-responses → anthropic | 239 | 280 | +17.2% | 742 | 358 | -51.8% | 772 | 387 | -49.9% | 30 | 29 | -3.3% |
| openai-responses → gemini | 244 | 295 | +20.9% | 737 | 434 | -41.1% | 766 | 463 | -39.6% | 29 | 29 | 0.0% |
| openai-responses → cohere | 237 | 275 | +16.0% | 712 | 357 | -49.9% | 742 | 386 | -48.0% | 30 | 29 | -3.3% |
| openai-responses → bedrock | 250 | 291 | +16.4% | 710 | 406 | -42.8% | 739 | 435 | -41.1% | 29 | 29 | 0.0% |
| anthropic → openai | 228 | 285 | +25.0% | 559 | 371 | -33.6% | 596 | 407 | -31.7% | 37 | 36 | -2.7% |
| anthropic → openai-responses | 257 | 305 | +18.7% | 762 | 400 | -47.5% | 797 | 436 | -45.3% | 35 | 36 | +2.9% |
| anthropic → anthropic | 189 | 222 | +17.5% | 427 | 261 | -38.9% | 456 | 293 | -35.7% | 29 | 32 | +10.3% |
| anthropic → gemini | 241 | 294 | +22.0% | 676 | 373 | -44.8% | 708 | 405 | -42.8% | 32 | 32 | 0.0% |
| anthropic → cohere | 238 | 274 | +15.1% | 690 | 344 | -50.1% | 721 | 374 | -48.1% | 31 | 30 | -3.2% |
| anthropic → bedrock | 259 | 297 | +14.7% | 703 | 379 | -46.1% | 733 | 409 | -44.2% | 30 | 30 | 0.0% |
| gemini → openai | 236 | 280 | +18.6% | 685 | 351 | -48.8% | 719 | 387 | -46.2% | 34 | 36 | +5.9% |
| gemini → openai-responses | 262 | 311 | +18.7% | 790 | 407 | -48.5% | 827 | 442 | -46.6% | 37 | 35 | -5.4% |
| gemini → anthropic | 249 | 291 | +16.9% | 782 | 363 | -53.6% | 812 | 392 | -51.7% | 30 | 29 | -3.3% |
| gemini → gemini | 164 | 209 | +27.4% | 436 | 251 | -42.4% | 466 | 283 | -39.3% | 30 | 32 | +6.7% |
| gemini → cohere | 243 | 282 | +16.0% | 741 | 361 | -51.3% | 772 | 393 | -49.1% | 31 | 32 | +3.2% |
| gemini → bedrock | 268 | 306 | +14.2% | 755 | 403 | -46.6% | 784 | 434 | -44.6% | 29 | 31 | +6.9% |

### CPU cost per request, per cell

| Cell | CPU per request (µs) · c601184 | CPU per request (µs) · 06a6477 | CPU per request (µs) · Δ | Core utilisation · c601184 | Core utilisation · 06a6477 | Core utilisation · Δ | Window rate (req/s) · c601184 | Window rate (req/s) · 06a6477 | Window rate (req/s) · Δ |
|---|---|---|---|---|---|---|---|---|---|
| openai → openai | 186.7 | 192.8 | +3.2% | 0.94 | 0.97 | +2.5% | 20,330 | 20,194 | -0.7% |
| openai → openai-responses | 228.9 | 228.1 | -0.3% | 0.94 | 0.97 | +2.8% | 16,584 | 17,099 | +3.1% |
| openai → anthropic | 212.2 | 219.6 | +3.5% | 0.95 | 0.98 | +2.3% | 18,078 | 17,863 | -1.2% |
| openai → gemini | 232.6 | 244.8 | +5.2% | 0.94 | 0.97 | +3.1% | 16,217 | 15,886 | -2.0% |
| openai → cohere | 223.5 | 219.7 | -1.7% | 0.94 | 0.97 | +3.1% | 16,904 | 17,723 | +4.8% |
| openai → bedrock | 236.3 | 238.9 | +1.1% | 0.94 | 0.97 | +2.8% | 16,064 | 16,329 | +1.6% |
| openai-responses → openai | 238.1 | 243.9 | +2.5% | 0.95 | 0.97 | +1.8% | 16,043 | 15,946 | -0.6% |
| openai-responses → openai-responses | 181.0 | 192.8 | +6.5% | 0.94 | 0.96 | +2.5% | 20,887 | 20,104 | -3.7% |
| openai-responses → anthropic | 277.4 | 277.1 | -0.1% | 0.95 | 0.97 | +2.4% | 13,737 | 14,080 | +2.5% |
| openai-responses → gemini | 277.0 | 295.8 | +6.8% | 0.95 | 0.97 | +2.3% | 13,779 | 13,198 | -4.2% |
| openai-responses → cohere | 274.3 | 272.9 | -0.5% | 0.95 | 0.97 | +2.1% | 13,911 | 14,282 | +2.7% |
| openai-responses → bedrock | 293.9 | 293.9 | 0.0% | 0.95 | 0.97 | +2.5% | 12,950 | 13,278 | +2.5% |
| anthropic → openai | 252.9 | 261.3 | +3.3% | 0.95 | 0.98 | +2.9% | 15,068 | 15,003 | -0.4% |
| anthropic → openai-responses | 293.8 | 295.0 | +0.4% | 0.95 | 0.97 | +2.8% | 12,973 | 13,273 | +2.3% |
| anthropic → anthropic | 196.8 | 202.4 | +2.9% | 0.95 | 0.97 | +1.3% | 19,471 | 19,176 | -1.5% |
| anthropic → gemini | 281.1 | 297.5 | +5.8% | 0.95 | 0.97 | +2.8% | 13,509 | 13,118 | -2.9% |
| anthropic → cohere | 274.2 | 271.0 | -1.2% | 0.95 | 0.98 | +3.0% | 13,867 | 14,456 | +4.2% |
| anthropic → bedrock | 297.9 | 297.9 | 0.0% | 0.95 | 0.97 | +2.7% | 12,799 | 13,145 | +2.7% |
| gemini → openai | 265.2 | 266.6 | +0.5% | 0.94 | 0.97 | +2.8% | 14,313 | 14,634 | +2.2% |
| gemini → openai-responses | 302.4 | 300.7 | -0.6% | 0.94 | 0.97 | +3.1% | 12,546 | 13,008 | +3.7% |
| gemini → anthropic | 289.8 | 290.6 | +0.3% | 0.95 | 0.98 | +3.0% | 13,127 | 13,487 | +2.7% |
| gemini → gemini | 180.0 | 193.8 | +7.7% | 0.94 | 0.96 | +2.9% | 20,916 | 19,995 | -4.4% |
| gemini → cohere | 285.1 | 285.0 | 0.0% | 0.95 | 0.97 | +2.3% | 13,351 | 13,657 | +2.3% |
| gemini → bedrock | 306.6 | 305.5 | -0.4% | 0.95 | 0.97 | +2.8% | 12,421 | 12,815 | +3.2% |

### Throughput frontier, per cell

| Cell | 1 ms · c601184 | 1 ms · 06a6477 | 1 ms · Δ | 5 ms · c601184 | 5 ms · 06a6477 | 5 ms · Δ | 10 ms · c601184 | 10 ms · 06a6477 | 10 ms · Δ |
|---|---|---|---|---|---|---|---|---|---|
| openai → openai | 16,075 @ c=4 | 15,106 @ c=4 | -6.0% | 19,836 @ c=16 | 20,766 @ c=16 | +4.7% | 19,836 @ c=16 | 20,766 @ c=16 | +4.7% |
| openai → openai-responses | 13,554 @ c=4 | 13,086 @ c=4 | -3.5% | 17,008 @ c=16 | 17,595 @ c=16 | +3.5% | 17,008 @ c=16 | 17,642 @ c=32 | +3.7% |
| openai → anthropic | 14,244 @ c=4 | 13,421 @ c=4 | -5.8% | 17,621 @ c=16 | 18,093 @ c=16 | +2.7% | 17,621 @ c=16 | 18,219 @ c=32 | +3.4% |
| openai → gemini | 13,423 @ c=4 | 12,044 @ c=4 | -10.3% | 16,425 @ c=8 | 15,930 @ c=16 | -3.0% | 16,425 @ c=8 | 15,993 @ c=32 | -2.6% |
| openai → cohere | 13,786 @ c=4 | 13,467 @ c=4 | -2.3% | 16,782 @ c=16 | 18,141 @ c=16 | +8.1% | 16,782 @ c=16 | 18,189 @ c=32 | +8.4% |
| openai → bedrock | 13,406 @ c=4 | 12,560 @ c=4 | -6.3% | 16,906 @ c=16 | 16,868 @ c=16 | -0.2% | 16,906 @ c=16 | 16,868 @ c=16 | -0.2% |
| openai-responses → openai | 13,198 @ c=4 | 12,325 @ c=4 | -6.6% | 16,091 @ c=16 | 16,407 @ c=16 | +2.0% | 16,103 @ c=32 | 16,510 @ c=32 | +2.5% |
| openai-responses → openai-responses | 16,728 @ c=4 | 14,710 @ c=4 | -12.1% | 20,901 @ c=16 | 20,220 @ c=32 | -3.3% | 20,901 @ c=16 | 20,220 @ c=32 | -3.3% |
| openai-responses → anthropic | 11,540 @ c=4 | 11,055 @ c=4 | -4.2% | 13,872 @ c=16 | 14,347 @ c=16 | +3.4% | 13,872 @ c=16 | 14,347 @ c=16 | +3.4% |
| openai-responses → gemini | 11,500 @ c=4 | 10,348 @ c=4 | -10.0% | 13,780 @ c=16 | 13,382 @ c=16 | -2.9% | 13,780 @ c=16 | 13,409 @ c=32 | -2.7% |
| openai-responses → cohere | 11,635 @ c=4 | 11,132 @ c=4 | -4.3% | 13,921 @ c=16 | 14,511 @ c=16 | +4.2% | 13,921 @ c=16 | 14,550 @ c=32 | +4.5% |
| openai-responses → bedrock | 10,850 @ c=4 | 10,421 @ c=4 | -4.0% | 12,996 @ c=16 | 13,478 @ c=16 | +3.7% | 13,011 @ c=32 | 13,478 @ c=16 | +3.6% |
| anthropic → openai | 12,357 @ c=4 | 11,527 @ c=4 | -6.7% | 15,045 @ c=16 | 15,218 @ c=16 | +1.1% | 15,045 @ c=16 | 15,218 @ c=16 | +1.1% |
| anthropic → openai-responses | 10,778 @ c=4 | 10,275 @ c=4 | -4.7% | 12,933 @ c=16 | 13,389 @ c=16 | +3.5% | 12,933 @ c=16 | 13,389 @ c=16 | +3.5% |
| anthropic → anthropic | 15,407 @ c=4 | 14,459 @ c=4 | -6.2% | 19,080 @ c=16 | 19,740 @ c=16 | +3.5% | 19,126 @ c=32 | 19,879 @ c=32 | +3.9% |
| anthropic → gemini | 11,535 @ c=4 | 10,381 @ c=4 | -10.0% | 14,071 @ c=16 | 13,571 @ c=16 | -3.6% | 14,072 @ c=32 | 13,596 @ c=32 | -3.4% |
| anthropic → cohere | 11,618 @ c=4 | 11,137 @ c=4 | -4.1% | 13,955 @ c=16 | 14,592 @ c=16 | +4.6% | 13,979 @ c=32 | 14,716 @ c=32 | +5.3% |
| anthropic → bedrock | 10,751 @ c=4 | 10,278 @ c=4 | -4.4% | 12,828 @ c=16 | 13,354 @ c=16 | +4.1% | 12,937 @ c=32 | 13,448 @ c=32 | +3.9% |
| gemini → openai | 7,097 @ c=2 | 11,210 @ c=4 | +58.0% | 14,728 @ c=16 | 14,878 @ c=16 | +1.0% | 14,728 @ c=16 | 14,878 @ c=16 | +1.0% |
| gemini → openai-responses | 10,530 @ c=4 | 10,109 @ c=4 | -4.0% | 12,667 @ c=8 | 13,123 @ c=16 | +3.6% | 12,667 @ c=8 | 13,123 @ c=16 | +3.6% |
| gemini → anthropic | 11,083 @ c=4 | 10,596 @ c=4 | -4.4% | 13,164 @ c=16 | 13,723 @ c=16 | +4.2% | 13,164 @ c=16 | 13,806 @ c=32 | +4.9% |
| gemini → gemini | 16,982 @ c=4 | 15,171 @ c=4 | -10.7% | 20,923 @ c=8 | 20,414 @ c=16 | -2.4% | 20,923 @ c=8 | 20,414 @ c=16 | -2.4% |
| gemini → cohere | 11,193 @ c=4 | 10,708 @ c=4 | -4.3% | 13,368 @ c=16 | 13,887 @ c=16 | +3.9% | 13,368 @ c=16 | 13,928 @ c=32 | +4.2% |
| gemini → bedrock | 6,387 @ c=2 | 10,022 @ c=4 | +56.9% | 12,439 @ c=16 | 12,874 @ c=16 | +3.5% | 12,439 @ c=16 | 12,962 @ c=32 | +4.2% |

| Cell | 50 ms · c601184 | 50 ms · 06a6477 | 50 ms · Δ | 100 ms · c601184 | 100 ms · 06a6477 | 100 ms · Δ | Unbounded · c601184 | Unbounded · 06a6477 | Unbounded · Δ |
|---|---|---|---|---|---|---|---|---|---|
| openai → openai | 19,836 @ c=16 | 20,766 @ c=16 | +4.7% | 19,836 @ c=16 | 20,766 @ c=16 | +4.7% | 19,836 @ c=16 | 20,766 @ c=16 | +4.7% |
| openai → openai-responses | 17,008 @ c=16 | 17,642 @ c=32 | +3.7% | 17,008 @ c=16 | 17,642 @ c=32 | +3.7% | 17,008 @ c=16 | 17,642 @ c=32 | +3.7% |
| openai → anthropic | 17,621 @ c=16 | 18,219 @ c=32 | +3.4% | 17,621 @ c=16 | 18,219 @ c=32 | +3.4% | 17,621 @ c=16 | 18,219 @ c=32 | +3.4% |
| openai → gemini | 16,425 @ c=8 | 15,993 @ c=32 | -2.6% | 16,425 @ c=8 | 15,993 @ c=32 | -2.6% | 16,425 @ c=8 | 15,993 @ c=32 | -2.6% |
| openai → cohere | 16,782 @ c=16 | 18,189 @ c=32 | +8.4% | 16,782 @ c=16 | 18,189 @ c=32 | +8.4% | 16,782 @ c=16 | 18,189 @ c=32 | +8.4% |
| openai → bedrock | 16,906 @ c=16 | 16,868 @ c=16 | -0.2% | 16,906 @ c=16 | 16,868 @ c=16 | -0.2% | 16,906 @ c=16 | 16,868 @ c=16 | -0.2% |
| openai-responses → openai | 16,109 @ c=64 | 16,535 @ c=64 | +2.6% | 16,109 @ c=64 | 16,535 @ c=64 | +2.6% | 16,109 @ c=64 | 16,535 @ c=64 | +2.6% |
| openai-responses → openai-responses | 20,901 @ c=16 | 20,220 @ c=32 | -3.3% | 20,901 @ c=16 | 20,220 @ c=32 | -3.3% | 20,901 @ c=16 | 20,220 @ c=32 | -3.3% |
| openai-responses → anthropic | 13,872 @ c=16 | 14,347 @ c=16 | +3.4% | 13,872 @ c=16 | 14,347 @ c=16 | +3.4% | 13,872 @ c=16 | 14,347 @ c=16 | +3.4% |
| openai-responses → gemini | 13,780 @ c=16 | 13,409 @ c=32 | -2.7% | 13,780 @ c=16 | 13,409 @ c=32 | -2.7% | 13,780 @ c=16 | 13,409 @ c=32 | -2.7% |
| openai-responses → cohere | 13,921 @ c=16 | 14,550 @ c=32 | +4.5% | 13,921 @ c=16 | 14,550 @ c=32 | +4.5% | 13,921 @ c=16 | 14,550 @ c=32 | +4.5% |
| openai-responses → bedrock | 13,011 @ c=32 | 13,478 @ c=16 | +3.6% | 13,011 @ c=32 | 13,478 @ c=16 | +3.6% | 13,011 @ c=32 | 13,478 @ c=16 | +3.6% |
| anthropic → openai | 15,045 @ c=16 | 15,218 @ c=16 | +1.1% | 15,045 @ c=16 | 15,218 @ c=16 | +1.1% | 15,045 @ c=16 | 15,218 @ c=16 | +1.1% |
| anthropic → openai-responses | 12,933 @ c=16 | 13,389 @ c=16 | +3.5% | 12,933 @ c=16 | 13,389 @ c=16 | +3.5% | 12,933 @ c=16 | 13,389 @ c=16 | +3.5% |
| anthropic → anthropic | 19,126 @ c=32 | 19,879 @ c=32 | +3.9% | 19,126 @ c=32 | 19,879 @ c=32 | +3.9% | 19,126 @ c=32 | 19,879 @ c=32 | +3.9% |
| anthropic → gemini | 14,072 @ c=32 | 13,596 @ c=32 | -3.4% | 14,072 @ c=32 | 13,596 @ c=32 | -3.4% | 14,072 @ c=32 | 13,596 @ c=32 | -3.4% |
| anthropic → cohere | 13,979 @ c=32 | 14,732 @ c=64 | +5.4% | 13,979 @ c=32 | 14,732 @ c=64 | +5.4% | 13,979 @ c=32 | 14,732 @ c=64 | +5.4% |
| anthropic → bedrock | 12,937 @ c=32 | 13,493 @ c=64 | +4.3% | 12,937 @ c=32 | 13,493 @ c=64 | +4.3% | 12,937 @ c=32 | 13,493 @ c=64 | +4.3% |
| gemini → openai | 14,728 @ c=16 | 14,878 @ c=16 | +1.0% | 14,728 @ c=16 | 14,878 @ c=16 | +1.0% | 14,728 @ c=16 | 14,878 @ c=16 | +1.0% |
| gemini → openai-responses | 12,667 @ c=8 | 13,123 @ c=16 | +3.6% | 12,667 @ c=8 | 13,123 @ c=16 | +3.6% | 12,667 @ c=8 | 13,123 @ c=16 | +3.6% |
| gemini → anthropic | 13,164 @ c=16 | 13,806 @ c=32 | +4.9% | 13,164 @ c=16 | 13,806 @ c=32 | +4.9% | 13,164 @ c=16 | 13,806 @ c=32 | +4.9% |
| gemini → gemini | 20,923 @ c=8 | 20,414 @ c=16 | -2.4% | 20,923 @ c=8 | 20,414 @ c=16 | -2.4% | 20,923 @ c=8 | 20,414 @ c=16 | -2.4% |
| gemini → cohere | 13,368 @ c=16 | 13,928 @ c=32 | +4.2% | 13,368 @ c=16 | 13,928 @ c=32 | +4.2% | 13,368 @ c=16 | 13,928 @ c=32 | +4.2% |
| gemini → bedrock | 12,439 @ c=16 | 12,962 @ c=32 | +4.2% | 12,439 @ c=16 | 12,962 @ c=32 | +4.2% | 12,439 @ c=16 | 12,962 @ c=32 | +4.2% |

### Streaming, per cell

Only the cells the mock can stream (OpenAI and Anthropic upstreams, OpenAI and Anthropic clients).

| Cell | Added TTFT p50 (µs) · c601184 | Added TTFT p50 (µs) · 06a6477 | Added TTFT p50 (µs) · Δ | Added TTFT p99 (µs) · c601184 | Added TTFT p99 (µs) · 06a6477 | Added TTFT p99 (µs) · Δ | Streams sustained · c601184 | Streams sustained · 06a6477 | Streams sustained · Δ |
|---|---|---|---|---|---|---|---|---|---|
| openai → openai | 291 | 310 | +6.5% | 368 | 382 | +3.8% | 1,024 | 1,024 | 0.0% |
| openai → anthropic | 325 | 381 | +17.2% | 657 | 655 | -0.3% | 1,024 | 1,024 | 0.0% |
| anthropic → openai | 386 | 426 | +10.4% | 487 | 480 | -1.4% | 1,024 | 1,024 | 0.0% |
| anthropic → anthropic | 291 | 318 | +9.3% | 464 | 359 | -22.6% | 1,024 | 1,024 | 0.0% |

| Cell | Frames/s · c601184 | Frames/s · 06a6477 | Frames/s · Δ | Headroom · c601184 | Headroom · 06a6477 | Headroom · Δ | Added gap p50 (µs) · c601184 | Added gap p50 (µs) · 06a6477 | Added gap p50 (µs) · Δ | Added gap p99 (µs) · c601184 | Added gap p99 (µs) · 06a6477 | Added gap p99 (µs) · Δ |
|---|---|---|---|---|---|---|---|---|---|---|---|---|
| openai → openai | 24,311 | 24,257 | -0.2% | 0.47 | 0.47 | -0.2% | 2 | 0 | -100.0% | below resolution | below resolution | — |
| openai → anthropic | 24,158 | 24,082 | -0.3% | 0.46 | 0.46 | -0.3% | 6 | 3 | -50.0% | 15 | 5 | -66.7% |
| anthropic → openai | 24,369 | 24,455 | +0.4% | 0.47 | 0.47 | +0.4% | below resolution | below resolution | — | 13 | 33 | +153.8% |
| anthropic → anthropic | 24,740 | 24,715 | -0.1% | 0.48 | 0.48 | -0.1% | below resolution | below resolution | — | below resolution | 2 | — |

### Memory, per cell

| Cell | Idle (MiB) · c601184 | Idle (MiB) · 06a6477 | Idle (MiB) · Δ | Steady (MiB) · c601184 | Steady (MiB) · 06a6477 | Steady (MiB) · Δ | Peak (MiB) · c601184 | Peak (MiB) · 06a6477 | Peak (MiB) · Δ |
|---|---|---|---|---|---|---|---|---|---|
| openai → openai | 23.5 | 36.1 | +53.2% | 32.9 | 53.1 | +61.3% | 34.6 | 55.7 | +61.0% |
| openai → openai-responses | 23.4 | 35.8 | +52.7% | 33.0 | 53.4 | +61.8% | 34.2 | 55.3 | +61.7% |
| openai → anthropic | 23.6 | 35.8 | +52.1% | 33.2 | 54.0 | +62.5% | 34.6 | 55.9 | +61.7% |
| openai → gemini | 23.6 | 36.0 | +52.4% | 33.1 | 54.0 | +63.3% | 34.7 | 55.5 | +60.1% |
| openai → cohere | 23.5 | 35.9 | +52.9% | 33.1 | 54.1 | +63.4% | 34.6 | 55.6 | +60.6% |
| openai → bedrock | 23.9 | 36.0 | +50.6% | 33.4 | 53.9 | +61.5% | 34.9 | 55.9 | +60.2% |
| openai-responses → openai | 23.8 | 35.9 | +50.8% | 33.5 | 54.9 | +64.0% | 35.0 | 58.1 | +66.1% |
| openai-responses → openai-responses | 23.1 | 35.9 | +55.7% | 32.8 | 52.8 | +60.9% | 35.0 | 55.6 | +58.8% |
| openai-responses → anthropic | 23.2 | 35.8 | +54.3% | 33.4 | 55.2 | +65.2% | 35.3 | 57.4 | +62.6% |
| openai-responses → gemini | 23.6 | 35.9 | +52.3% | 34.2 | 55.4 | +62.1% | 35.7 | 57.1 | +60.1% |
| openai-responses → cohere | 23.6 | 35.8 | +51.8% | 33.4 | 55.0 | +64.5% | 34.8 | 56.6 | +62.7% |
| openai-responses → bedrock | 23.8 | 35.8 | +50.4% | 33.9 | 55.3 | +62.9% | 35.9 | 57.2 | +59.3% |
| anthropic → openai | 23.4 | 36.1 | +54.1% | 33.6 | 54.9 | +63.7% | 34.9 | 57.3 | +64.2% |
| anthropic → openai-responses | 23.6 | 35.9 | +51.7% | 33.5 | 54.6 | +62.9% | 35.0 | 55.9 | +59.8% |
| anthropic → anthropic | 23.0 | 35.9 | +56.2% | 33.0 | 53.0 | +60.6% | 35.0 | 54.7 | +56.2% |
| anthropic → gemini | 23.7 | 35.9 | +51.4% | 34.4 | 55.0 | +60.0% | 35.9 | 57.4 | +59.8% |
| anthropic → cohere | 23.5 | 35.8 | +52.3% | 33.5 | 54.9 | +63.9% | 35.0 | 56.8 | +62.4% |
| anthropic → bedrock | 23.5 | 35.7 | +51.6% | 33.9 | 55.3 | +63.3% | 35.5 | 56.8 | +60.0% |
| gemini → openai | 23.5 | 35.9 | +53.1% | 33.4 | 54.6 | +63.4% | 35.0 | 56.8 | +62.6% |
| gemini → openai-responses | 23.8 | 35.9 | +51.2% | 33.6 | 55.0 | +64.0% | 34.8 | 56.5 | +62.3% |
| gemini → anthropic | 23.3 | 35.8 | +53.5% | 33.4 | 55.0 | +64.7% | 35.4 | 57.3 | +62.0% |
| gemini → gemini | 23.7 | 35.8 | +51.1% | 32.6 | 53.1 | +62.6% | 34.9 | 55.8 | +60.0% |
| gemini → cohere | 23.8 | 35.8 | +50.8% | 33.9 | 54.8 | +61.7% | 35.2 | 56.6 | +60.7% |
| gemini → bedrock | 23.7 | 35.9 | +51.8% | 33.7 | 55.4 | +64.3% | 35.3 | 57.8 | +63.7% |

| Cell | Post-load (MiB) · c601184 | Post-load (MiB) · 06a6477 | Post-load (MiB) · Δ | Growth (MiB/min) · c601184 | Growth (MiB/min) · 06a6477 | Growth (MiB/min) · Δ | Plateaued · c601184 | Plateaued · 06a6477 |
|---|---|---|---|---|---|---|---|---|
| openai → openai | 33.0 | 53.1 | +60.8% | +0.05 | +0.14 | +0.09 | no | no |
| openai → openai-responses | 33.4 | 53.4 | +60.0% | -0.01 | +0.12 | +0.13 | no | no |
| openai → anthropic | 33.1 | 54.0 | +63.0% | +0.07 | -0.04 | -0.10 | no | no |
| openai → gemini | 32.8 | 54.2 | +65.0% | +0.01 | +0.02 | +0.01 | no | no |
| openai → cohere | 33.2 | 54.2 | +63.3% | +0.00 | -0.01 | -0.01 | no | no |
| openai → bedrock | 33.3 | 53.9 | +62.0% | -0.05 | +0.01 | +0.06 | no | no |
| openai-responses → openai | 33.0 | 55.3 | +67.6% | -0.04 | +0.23 | +0.27 | no | no |
| openai-responses → openai-responses | 32.2 | 52.6 | +63.4% | -0.04 | -0.02 | +0.02 | no | no |
| openai-responses → anthropic | 33.5 | 54.2 | +61.9% | +0.06 | +0.14 | +0.07 | no | no |
| openai-responses → gemini | 34.2 | 55.3 | +61.5% | +0.07 | -0.01 | -0.09 | no | no |
| openai-responses → cohere | 33.3 | 55.0 | +65.2% | -0.09 | +0.03 | +0.12 | no | no |
| openai-responses → bedrock | 33.6 | 55.3 | +64.5% | -0.03 | -0.11 | -0.08 | no | no |
| anthropic → openai | 33.4 | 54.6 | +63.7% | -0.05 | +0.19 | +0.23 | no | no |
| anthropic → openai-responses | 32.6 | 55.4 | +70.0% | -0.04 | +0.09 | +0.13 | no | no |
| anthropic → anthropic | 32.7 | 53.4 | +63.5% | +0.00 | +0.06 | +0.06 | no | no |
| anthropic → gemini | 34.3 | 50.5 | +47.5% | +0.02 | +0.09 | +0.07 | no | no |
| anthropic → cohere | 33.0 | 54.7 | +65.5% | +0.04 | +0.02 | -0.02 | no | no |
| anthropic → bedrock | 33.9 | 54.9 | +62.0% | +0.00 | -0.02 | -0.02 | no | no |
| gemini → openai | 33.6 | 55.1 | +64.0% | +0.07 | +0.05 | -0.02 | no | no |
| gemini → openai-responses | 33.5 | 54.6 | +63.1% | -0.03 | +0.09 | +0.11 | no | no |
| gemini → anthropic | 33.5 | 54.7 | +63.5% | +0.06 | -0.01 | -0.07 | no | no |
| gemini → gemini | 29.7 | 52.9 | +78.0% | +0.03 | -0.07 | -0.10 | no | no |
| gemini → cohere | 32.6 | 49.9 | +52.9% | -0.01 | -0.08 | -0.07 | no | no |
| gemini → bedrock | 33.1 | 55.2 | +66.7% | -0.04 | -0.09 | -0.05 | no | no |

### Cost and teardown

Six m7g.4xlarge boxes ran in parallel for 11.7 box-hours in total, from creation to self-termination. That includes about ten minutes that five of them spent idle while Terraform waited for capacity in us-east-1c for the sixth.

At the on-demand price queried on the day (US$0.6528 per hour, plus 60 GB of gp3 and a public IPv4 address, US$0.6644 per box-hour), that is about **US$7.75**.

**Teardown.** Each box powered itself off once its results were pulled. `terraform destroy` then removed the network, the security group and the key pair, and a strict audit of us-east-1 found no instance in any non-terminated state, and no volume, snapshot, AMI, security group, key pair, network interface, Elastic IP, VPC object, S3 bucket or IAM entity left.

The resource-tagging index still listed the terminated instances, their volumes and two security-group rules a minute after the destroy; each entry was checked by ID (terminated, or not found) and is recorded in the audit file, as in October. The local private key was deleted.

Teardown audited 2026-11-18 18:31:49 UTC: no instance or volume left in the account (`teardown-audit-final.txt`, sha256 `6d5c0f7d07aaffda1d1a8126e70d9c9488ea9589889b8a3d316af76468d272d6`).

### Snapshots of this run

Raw harness snapshots, versioned gzipped in the maintainers' benchmark kit with the definitions, the harness patch and the Terraform that ran them. The digest is of the uncompressed JSON.

| Box | Build | Snapshot | sha256 | Run (UTC) |
|---|---|---|---|---|
| s1 | `c601184` | `result_m7gtw-c601184-s1_2026-11-18T16-39-39Z.json` | `46ff9649e2ae` | 2026-11-18 16:39:39 UTC |
| s1 | `06a6477` | `result_m7gtw-06a6477-s1_2026-11-18T17-32-19Z.json` | `2192fe718a12` | 2026-11-18 17:32:19 UTC |
| s2 | `06a6477` | `result_m7gtw-06a6477-s2_2026-11-18T16-39-40Z.json` | `1d4867573610` | 2026-11-18 16:39:40 UTC |
| s2 | `c601184` | `result_m7gtw-c601184-s2_2026-11-18T17-32-13Z.json` | `0fc603c238c0` | 2026-11-18 17:32:13 UTC |
| s3 | `c601184` | `result_m7gtw-c601184-s3_2026-11-18T16-42-57Z.json` | `2b4b737f6a3e` | 2026-11-18 16:42:57 UTC |
| s3 | `06a6477` | `result_m7gtw-06a6477-s3_2026-11-18T17-35-42Z.json` | `4bf7d5b126ed` | 2026-11-18 17:35:42 UTC |
| s4 | `06a6477` | `result_m7gtw-06a6477-s4_2026-11-18T16-39-38Z.json` | `036c349556ad` | 2026-11-18 16:39:38 UTC |
| s4 | `c601184` | `result_m7gtw-c601184-s4_2026-11-18T17-29-22Z.json` | `3bc337b476b9` | 2026-11-18 17:29:22 UTC |
| s5 | `c601184` | `result_m7gtw-c601184-s5_2026-11-18T16-39-50Z.json` | `bc49488d2cc1` | 2026-11-18 16:39:50 UTC |
| s5 | `06a6477` | `result_m7gtw-06a6477-s5_2026-11-18T17-29-39Z.json` | `c31ba2156e37` | 2026-11-18 17:29:39 UTC |
| s6 | `06a6477` | `result_m7gtw-06a6477-s6_2026-11-18T16-39-33Z.json` | `8781902c26d1` | 2026-11-18 16:39:33 UTC |
| s6 | `c601184` | `result_m7gtw-c601184-s6_2026-11-18T17-32-07Z.json` | `67f5f30274db` | 2026-11-18 17:32:07 UTC |

Full digests, in `sha256sum -c` format:

```text
46ff9649e2ae7c3e6fcc019503a6a65f430a0fcb6b379c0fd98d092632e553bb  result_m7gtw-c601184-s1_2026-11-18T16-39-39Z.json
2192fe718a12186af8aab95c3c5631c9ce3cfa347bf76bc11708193f791bc425  result_m7gtw-06a6477-s1_2026-11-18T17-32-19Z.json
1d48675736103a2dca3475a01b0d1c426a0108a4a28f9a4531e4577ee1c98b27  result_m7gtw-06a6477-s2_2026-11-18T16-39-40Z.json
0fc603c238c0216e0b94d83a2a8ff3cde1be6ae64daa25358f7378b28731ae5b  result_m7gtw-c601184-s2_2026-11-18T17-32-13Z.json
2b4b737f6a3e55628cd6aa7644129be597239a353933eaae6a164b9c5f0c5469  result_m7gtw-c601184-s3_2026-11-18T16-42-57Z.json
4bf7d5b126ed611086f9b842942b43a2235c1e33b93af81d35a6faff7b608d09  result_m7gtw-06a6477-s3_2026-11-18T17-35-42Z.json
036c349556ada211a906ced9b91e3ebac87fdc3405b66db851446ac91e112bba  result_m7gtw-06a6477-s4_2026-11-18T16-39-38Z.json
3bc337b476b9f2db8c3887069292e798f516fe3cde641e5b08c46d4b7e4666ab  result_m7gtw-c601184-s4_2026-11-18T17-29-22Z.json
bc49488d2cc140da1aa59eb557c93bd0e417e9ef2e8ad128a6e9b5b157534221  result_m7gtw-c601184-s5_2026-11-18T16-39-50Z.json
c31ba2156e37be0e2d8fd13a781fbf62754b4ca529f06571d0c23a2484d41356  result_m7gtw-06a6477-s5_2026-11-18T17-29-39Z.json
8781902c26d12fbd09a21180e9fef4a8964306f1df2230ae51ed405439004a44  result_m7gtw-06a6477-s6_2026-11-18T16-39-33Z.json
67f5f30274db360125735a5e8818070a6e30be4b85762d17879081a8d02dfb92  result_m7gtw-c601184-s6_2026-11-18T17-32-07Z.json
```

## Entrants

| Gateway | Version | Cells declared on the board | Cells measured | Run (UTC) | Box health |
|---|---|---|---|---|---|
| **m7gtw (current)** (this product) | `3a4981c` | — | 24 | 2026-11-19 05:24:05 UTC | 432,562 req/s (-8.5%); 454,398 req/s (-9.0%); 437,395 req/s (-7.2%); 453,219 req/s (-9.2%); 447,480 req/s (-6.4%); 459,125 req/s (-8.0%) |
| **m7gtw (October)** (this product) | `c601184` | — | 24 | 2026-10-30 22:49:57 UTC | 461,546 req/s (-7.4%); 452,450 req/s (-9.2%); 440,883 req/s (-7.3%); 438,465 req/s (-3.1%) |
| Busbar | `1.5.5` | 36 | 7 | 2026-10-30 10:42:01 UTC | 447,358 req/s (-10.4%) |
| LiteLLM · Python | `v1.98.0` | 8 | 8 | 2026-10-30 13:17:04 UTC | 461,215 req/s (-7.6%) |
| Bifrost | `v1.6.11` | 6 (+1 untestable) | 6 | 2026-10-30 16:46:24 UTC | 459,016 req/s (-8.0%) |
| Portkey | `1.15.2` | 8 | 8 | 2026-10-30 18:12:08 UTC | 462,182 req/s (-7.3%) |
| GoModel | `0.1.82` | 8 | 8 | 2026-10-30 20:29:34 UTC | 463,124 req/s (-7.1%) |
| One-API | `v0.6.10` | 1 (+1 untestable) | 1 | 2026-10-30 22:33:19 UTC | 469,917 req/s (-5.7%) |

## Served cells

The harness measures six client dialects (rows) against six upstream dialects (columns). A cell is measured only when the entrant declares it; the mock cannot stream Gemini, Cohere or Bedrock, so those cells are measured without streaming.

<div data-bench-chart="matrix"></div>

| Gateway | Served cells | Untestable | Not declared |
|---|---|---|---|
| **m7gtw (current)** (this product) | 24: openai → openai, openai → openai-responses, openai → anthropic, openai → gemini, openai → cohere, openai → bedrock, openai-responses → openai, openai-responses → openai-responses, openai-responses → anthropic, openai-responses → gemini, openai-responses → cohere, openai-responses → bedrock, anthropic → openai, anthropic → openai-responses, anthropic → anthropic, anthropic → gemini, anthropic → cohere, anthropic → bedrock, gemini → openai, gemini → openai-responses, gemini → anthropic, gemini → gemini, gemini → cohere, gemini → bedrock | — | 12 |
| **m7gtw (October)** (this product) | 24: openai → openai, openai → openai-responses, openai → anthropic, openai → gemini, openai → cohere, openai → bedrock, openai-responses → openai, openai-responses → openai-responses, openai-responses → anthropic, openai-responses → gemini, openai-responses → cohere, openai-responses → bedrock, anthropic → openai, anthropic → openai-responses, anthropic → anthropic, anthropic → gemini, anthropic → cohere, anthropic → bedrock, gemini → openai, gemini → openai-responses, gemini → anthropic, gemini → gemini, gemini → cohere, gemini → bedrock | — | 12 |
| Busbar | 7: openai → openai, openai → anthropic, openai → gemini, openai → cohere, openai-responses → openai-responses, anthropic → anthropic, gemini → gemini | — | 29 |
| LiteLLM · Python | 8: openai → openai, openai → openai-responses, openai → anthropic, openai → gemini, openai → cohere, openai → bedrock, openai-responses → openai-responses, anthropic → anthropic | — | 28 |
| Bifrost | 6: openai → openai, openai → anthropic, openai → gemini, openai → cohere, openai-responses → openai-responses, anthropic → openai-responses | openai → bedrock | 29 |
| Portkey | 8: openai → openai, openai → anthropic, openai → gemini, openai → cohere, openai → bedrock, openai-responses → openai-responses, anthropic → anthropic, anthropic → bedrock | — | 28 |
| GoModel | 8: openai → openai, openai → anthropic, openai → gemini, openai → bedrock, openai-responses → openai-responses, openai-responses → anthropic, anthropic → openai, anthropic → anthropic | — | 28 |
| One-API | 1: openai → openai | openai → bedrock | 34 |

## Added latency

What the gateway adds at concurrency 1, on each entrant's headline cell (openai → openai where served): the gateway's percentile minus the same request sent directly to the mock. Lower is better.

<div data-bench-chart="latency"></div>

| Gateway | Cell | Added p50 (µs) | Added p99 (µs) | Gateway p99 at c=1 (µs) | Direct p99 at c=1 (µs) |
|---|---|---|---|---|---|
| **m7gtw (current)** (this product) | openai → openai | 178 | 220 | 256 | 36 |
| **m7gtw (October)** (this product) | openai → openai | 181 | 432 | 465 | 33 |
| Busbar | openai → openai | 80 | 92 | 124 | 32 |
| LiteLLM · Python | openai → openai | 6,106 | 7,656 | 7,688 | 32 |
| Bifrost | openai → openai | 601 | 1,211 | 1,244 | 33 |
| Portkey | openai → openai | 1,193 | 3,741 | 3,775 | 34 |
| GoModel | openai → openai | 679 | 2,713 | 2,746 | 33 |
| One-API | openai → openai | 34,008 | 1,430,396 | 1,430,429 | 33 |

## CPU cost per request

Gateway CPU time (user plus system, across its process tree) over one 6-second window at concurrency 8, divided by the requests served. Lower is better.

<div data-bench-chart="cpu"></div>

| Gateway | Cell | CPU per request (µs) | Core utilisation | Window rate (req/s) |
|---|---|---|---|---|
| **m7gtw (current)** (this product) | openai → openai | 171.0 | 0.98 | 22,925 |
| **m7gtw (October)** (this product) | openai → openai | 185.7 | 0.96 | 20,694 |
| Busbar | openai → openai | 69.2 | 0.95 | 55,373 |
| LiteLLM · Python | openai → openai | 5,933 | 0.25 | 169 |
| Bifrost | openai → openai | 911.5 | 0.95 | 4,203 |
| Portkey | openai → openai | 1,526 | 0.30 | 799 |
| GoModel | openai → openai | 1,118 | 0.52 | 1,858 |
| One-API | openai → openai | 3,256 | 0.03 | 35 |

## Throughput frontier

The most requests per second the cell carried in a 6-second window with no failures and a p99 under each bound, climbing a doubling concurrency ladder. A bound with no qualifying window reads *below resolution*. Higher is better.

<div data-bench-chart="frontier"></div>

| Gateway | Cell | 1 ms | 5 ms | 10 ms | 50 ms | 100 ms | Unbounded |
|---|---|---|---|---|---|---|---|
| **m7gtw (current)** (this product) | openai → openai | 17,016 @ c=4 | 23,654 @ c=32 | 23,654 @ c=32 | 23,654 @ c=32 | 23,654 @ c=32 | 23,654 @ c=32 |
| **m7gtw (October)** (this product) | openai → openai | 16,098 @ c=4 | 20,090 @ c=16 | 20,090 @ c=16 | 20,090 @ c=16 | 20,090 @ c=16 | 20,090 @ c=16 |
| Busbar | openai → openai | 59,039 @ c=16 | 59,039 @ c=16 | 59,039 @ c=16 | 59,039 @ c=16 | 59,039 @ c=16 | 59,039 @ c=16 |
| LiteLLM · Python | openai → openai | below resolution | below resolution | 172 @ c=1 | 172 @ c=1 | 174 @ c=8 | 176 @ c=512 |
| Bifrost | openai → openai | below resolution | 3,909 @ c=4 | 4,125 @ c=8 | 4,171 @ c=32 | 4,205 @ c=128 | 4,638 @ c=2048 |
| Portkey | openai → openai | below resolution | 855 @ c=2 | 855 @ c=2 | 855 @ c=2 | 855 @ c=2 | 855 @ c=2 |
| GoModel | openai → openai | below resolution | 1,732 @ c=2 | 1,804 @ c=4 | 2,553 @ c=64 | 2,577 @ c=128 | 2,577 @ c=128 |
| One-API | openai → openai | below resolution | below resolution | below resolution | 33 @ c=1 | 33 @ c=1 | 37 @ c=16 |

## Streaming

Added time to first token at concurrency 1, and the most concurrent streams the cell carried with every frame delivered and no stall. Headroom is the frame rate held divided by the mock's paced ceiling. The benchmark's authors note that streams sustained varies by up to 2.1× between runs.

<div data-bench-chart="ttft"></div>

<div data-bench-chart="streams"></div>

| Gateway | Cell | Added TTFT p50 (µs) | Added TTFT p99 (µs) | Streams sustained | Frames/s | Headroom |
|---|---|---|---|---|---|---|
| **m7gtw (current)** (this product) | openai → openai | 289 | 361 | 1,024 | 24,172 | 0.46 |
| **m7gtw (October)** (this product) | openai → openai | 282 | 525 | 1,024 | 24,358 | 0.47 |
| Busbar | openai → openai | 167 | 306 | not measured | not measured | not measured |
| LiteLLM · Python | openai → openai | 8,361 | 9,824 | 168 | 1,427 | 0.17 |
| Bifrost | openai → openai | 791 | 1,074 | 639 | 26,473 | 0.82 |
| Portkey | openai → openai | 27,970 | 29,293 | 1,151 | 5,180 | 0.09 |
| GoModel | openai → openai | 922 | 2,031 | 2,240 | 62,522 | 0.55 |
| One-API | openai → openai | 722 | 744 | 210 | 9,301 | 0.87 |

## Memory

Resident memory of the gateway's process tree: idle for 60 s after a cold start, then 300 s of load at concurrency 32, then 60 s with the load removed. Growth is the slope over the last 60 s of load. Lower is better.

<div data-bench-chart="memory"></div>

| Gateway | Cell | Idle (MiB) | Steady (MiB) | Peak (MiB) | Post-load (MiB) | Growth (MiB/min) | Plateaued |
|---|---|---|---|---|---|---|---|
| **m7gtw (current)** (this product) | openai → openai | 36.7 | 54.6 | 56.5 | 54.4 | -0.05 | no |
| **m7gtw (October)** (this product) | openai → openai | 23.2 | 33.0 | 34.3 | 33.1 | -0.09 | no |
| Busbar | openai → openai | 7.4 | 21.5 | 22.6 | 15.5 | -0.35 | no |
| LiteLLM · Python | openai → openai | 746.8 | 780.9 | 780.9 | 780.9 | +0.06 | yes |
| Bifrost | openai → openai | 280.5 | 758.6 | 880.5 | 575.2 | +60.78 | no |
| Portkey | openai → openai | 123.3 | 243.4 | 250.0 | 139.5 | +0.62 | no |
| GoModel | openai → openai | 54.4 | 84.2 | 86.7 | 85.2 | +0.39 | no |
| One-API | openai → openai | 78.8 | 143.3 | 145.8 | 142.5 | -0.03 | yes |

## Full results per gateway

Every served cell of every entrant. Translation cells (the client and the upstream speak different dialects) are published only when the harness proved the upstream request had the right shape.

### m7gtw (current) `3a4981c`

| Cell | Translation verified | Added p50 (µs) | Added p99 (µs) | Gateway p99 at c=1 (µs) | Direct p99 at c=1 (µs) | CPU per request (µs) | Core utilisation | Window rate (req/s) |
|---|---|---|---|---|---|---|---|---|
| openai → openai | same dialect | 178 | 220 | 256 | 36 | 171.0 | 0.98 | 22,925 |
| openai → openai-responses | yes | 215 | 258 | 295 | 37 | 206.4 | 0.98 | 18,986 |
| openai → anthropic | yes | 216 | 268 | 303 | 35 | 205.8 | 0.98 | 19,149 |
| openai → gemini | yes | 236 | 299 | 336 | 37 | 226.1 | 0.98 | 17,355 |
| openai → cohere | yes | 213 | 259 | 296 | 37 | 204.7 | 0.98 | 19,216 |
| openai → bedrock | yes | 230 | 296 | 331 | 35 | 222.5 | 0.98 | 17,644 |
| openai-responses → openai | yes | 233 | 279 | 313 | 34 | 228.3 | 0.98 | 17,185 |
| openai-responses → openai-responses | same dialect | 188 | 229 | 263 | 34 | 182.7 | 0.97 | 21,420 |
| openai-responses → anthropic | yes | 267 | 338 | 371 | 33 | 265.0 | 0.98 | 14,804 |
| openai-responses → gemini | yes | 284 | 378 | 409 | 31 | 281.8 | 0.98 | 13,937 |
| openai-responses → cohere | yes | 269 | 331 | 366 | 35 | 265.2 | 0.98 | 14,781 |
| openai-responses → bedrock | yes | 285 | 407 | 440 | 33 | 284.0 | 0.98 | 13,804 |
| anthropic → openai | yes | 221 | 281 | 317 | 36 | 217.2 | 0.98 | 18,152 |
| anthropic → openai-responses | yes | 256 | 326 | 362 | 36 | 253.4 | 0.98 | 15,554 |
| anthropic → anthropic | same dialect | 196 | 245 | 274 | 29 | 191.9 | 0.98 | 20,512 |
| anthropic → gemini | yes | 273 | 350 | 382 | 32 | 277.3 | 0.98 | 14,150 |
| anthropic → cohere | yes | 257 | 332 | 361 | 29 | 258.3 | 0.98 | 15,188 |
| anthropic → bedrock | yes | 280 | 377 | 405 | 28 | 280.6 | 0.98 | 13,990 |
| gemini → openai | yes | 223 | 270 | 307 | 37 | 224.9 | 0.98 | 17,435 |
| gemini → openai-responses | yes | 258 | 328 | 363 | 35 | 255.6 | 0.98 | 15,338 |
| gemini → anthropic | yes | 272 | 352 | 387 | 35 | 270.0 | 0.98 | 14,578 |
| gemini → gemini | same dialect | 186 | 227 | 260 | 33 | 178.7 | 0.97 | 21,880 |
| gemini → cohere | yes | 272 | 351 | 384 | 33 | 263.8 | 0.98 | 14,925 |
| gemini → bedrock | yes | 286 | 388 | 422 | 34 | 283.9 | 0.98 | 13,839 |

| Cell | 1 ms | 5 ms | 10 ms | 50 ms | 100 ms | Unbounded |
|---|---|---|---|---|---|---|
| openai → openai | 17,016 @ c=4 | 23,654 @ c=32 | 23,654 @ c=32 | 23,654 @ c=32 | 23,654 @ c=32 | 23,654 @ c=32 |
| openai → openai-responses | 14,456 @ c=4 | 19,477 @ c=16 | 19,576 @ c=32 | 19,576 @ c=32 | 19,576 @ c=32 | 19,576 @ c=32 |
| openai → anthropic | 14,534 @ c=4 | 19,490 @ c=16 | 19,590 @ c=32 | 19,590 @ c=32 | 19,590 @ c=32 | 19,590 @ c=32 |
| openai → gemini | 13,652 @ c=4 | 17,967 @ c=16 | 18,109 @ c=32 | 18,109 @ c=32 | 18,109 @ c=32 | 18,109 @ c=32 |
| openai → cohere | 14,562 @ c=4 | 19,453 @ c=16 | 19,501 @ c=32 | 19,501 @ c=32 | 19,501 @ c=32 | 19,501 @ c=32 |
| openai → bedrock | 13,687 @ c=4 | 18,179 @ c=16 | 18,277 @ c=32 | 18,277 @ c=32 | 18,277 @ c=32 | 18,277 @ c=32 |
| openai-responses → openai | 13,549 @ c=4 | 17,569 @ c=16 | 17,639 @ c=32 | 17,639 @ c=32 | 17,639 @ c=32 | 17,639 @ c=32 |
| openai-responses → openai-responses | 15,981 @ c=4 | 22,177 @ c=32 | 22,177 @ c=32 | 22,177 @ c=32 | 22,177 @ c=32 | 22,177 @ c=32 |
| openai-responses → anthropic | 11,700 @ c=4 | 14,869 @ c=16 | 14,938 @ c=32 | 14,938 @ c=32 | 14,938 @ c=32 | 14,938 @ c=32 |
| openai-responses → gemini | 11,277 @ c=4 | 14,238 @ c=16 | 14,287 @ c=32 | 14,294 @ c=64 | 14,294 @ c=64 | 14,294 @ c=64 |
| openai-responses → cohere | 11,882 @ c=4 | 15,053 @ c=16 | 15,204 @ c=32 | 15,204 @ c=32 | 15,204 @ c=32 | 15,204 @ c=32 |
| openai-responses → bedrock | 11,167 @ c=4 | 14,001 @ c=16 | 14,008 @ c=32 | 14,008 @ c=32 | 14,008 @ c=32 | 14,008 @ c=32 |
| anthropic → openai | 14,003 @ c=4 | 18,267 @ c=16 | 18,343 @ c=32 | 18,343 @ c=32 | 18,343 @ c=32 | 18,343 @ c=32 |
| anthropic → openai-responses | 12,292 @ c=4 | 15,771 @ c=16 | 15,886 @ c=32 | 15,886 @ c=32 | 15,886 @ c=32 | 15,886 @ c=32 |
| anthropic → anthropic | 15,591 @ c=4 | 21,141 @ c=32 | 21,141 @ c=32 | 21,141 @ c=32 | 21,141 @ c=32 | 21,141 @ c=32 |
| anthropic → gemini | 11,592 @ c=4 | 14,554 @ c=16 | 14,584 @ c=32 | 14,584 @ c=32 | 14,584 @ c=32 | 14,584 @ c=32 |
| anthropic → cohere | 12,191 @ c=4 | 15,513 @ c=16 | 15,632 @ c=32 | 15,632 @ c=32 | 15,632 @ c=32 | 15,632 @ c=32 |
| anthropic → bedrock | 11,477 @ c=4 | 14,270 @ c=16 | 14,310 @ c=32 | 14,310 @ c=32 | 14,310 @ c=32 | 14,310 @ c=32 |
| gemini → openai | 13,753 @ c=4 | 17,987 @ c=16 | 18,026 @ c=32 | 18,026 @ c=32 | 18,026 @ c=32 | 18,026 @ c=32 |
| gemini → openai-responses | 12,152 @ c=4 | 15,585 @ c=16 | 15,629 @ c=32 | 15,629 @ c=32 | 15,629 @ c=32 | 15,629 @ c=32 |
| gemini → anthropic | 11,728 @ c=4 | 14,849 @ c=16 | 15,000 @ c=32 | 15,000 @ c=32 | 15,000 @ c=32 | 15,000 @ c=32 |
| gemini → gemini | 16,509 @ c=4 | 22,623 @ c=32 | 22,623 @ c=32 | 22,623 @ c=32 | 22,623 @ c=32 | 22,623 @ c=32 |
| gemini → cohere | 11,868 @ c=4 | 15,095 @ c=16 | 15,095 @ c=16 | 15,095 @ c=16 | 15,095 @ c=16 | 15,095 @ c=16 |
| gemini → bedrock | 11,321 @ c=4 | 13,995 @ c=16 | 13,995 @ c=16 | 13,995 @ c=16 | 13,995 @ c=16 | 13,995 @ c=16 |

| Cell | Added TTFT p50 (µs) | Added TTFT p99 (µs) | Streams sustained | Frames/s | Headroom | Added gap p50 (µs) | Added gap p99 (µs) |
|---|---|---|---|---|---|---|---|
| openai → openai | 289 | 361 | 1,024 | 24,172 | 0.46 | 14 | 1 |
| openai → openai-responses | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai → anthropic | 379 | 631 | 1,024 | 24,089 | 0.46 | 0 | below resolution |
| openai → gemini | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai → cohere | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai → bedrock | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → openai | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → openai-responses | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → anthropic | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → gemini | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → cohere | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → bedrock | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| anthropic → openai | 360 | 513 | 1,024 | 24,607 | 0.47 | 2 | below resolution |
| anthropic → openai-responses | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| anthropic → anthropic | 313 | 365 | 1,024 | 24,741 | 0.48 | 3 | below resolution |
| anthropic → gemini | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| anthropic → cohere | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| anthropic → bedrock | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| gemini → openai | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| gemini → openai-responses | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| gemini → anthropic | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| gemini → gemini | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| gemini → cohere | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| gemini → bedrock | untestable | untestable | untestable | untestable | untestable | untestable | untestable |

| Cell | Idle (MiB) | Steady (MiB) | Peak (MiB) | Post-load (MiB) | Growth (MiB/min) | Plateaued |
|---|---|---|---|---|---|---|
| openai → openai | 36.7 | 54.6 | 56.5 | 54.4 | -0.05 | no |
| openai → openai-responses | 36.8 | 54.4 | 56.2 | 54.5 | +0.05 | no |
| openai → anthropic | 36.6 | 55.2 | 56.5 | 55.5 | -0.02 | no |
| openai → gemini | 36.8 | 55.2 | 57.8 | 55.5 | +0.01 | no |
| openai → cohere | 36.7 | 55.2 | 57.1 | 55.2 | +0.09 | no |
| openai → bedrock | 36.8 | 55.5 | 58.0 | 55.2 | +0.03 | no |
| openai-responses → openai | 36.6 | 56.3 | 58.3 | 56.3 | -0.05 | no |
| openai-responses → openai-responses | 36.6 | 54.6 | 57.1 | 54.8 | -0.11 | no |
| openai-responses → anthropic | 36.4 | 56.4 | 58.7 | 54.9 | +0.17 | no |
| openai-responses → gemini | 36.6 | 56.8 | 59.7 | 57.0 | +0.09 | no |
| openai-responses → cohere | 36.7 | 56.3 | 57.8 | 56.3 | +0.09 | no |
| openai-responses → bedrock | 36.6 | 56.3 | 59.2 | 56.9 | +0.13 | no |
| anthropic → openai | 36.8 | 56.0 | 58.0 | 54.4 | +0.06 | no |
| anthropic → openai-responses | 36.6 | 56.2 | 58.4 | 56.2 | +0.13 | no |
| anthropic → anthropic | 36.6 | 54.4 | 56.0 | 54.0 | +0.11 | no |
| anthropic → gemini | 36.6 | 56.4 | 58.6 | 55.6 | +0.09 | no |
| anthropic → cohere | 36.6 | 56.0 | 58.1 | 55.5 | +0.11 | no |
| anthropic → bedrock | 36.8 | 56.2 | 58.5 | 56.0 | -0.07 | no |
| gemini → openai | 36.7 | 56.4 | 58.5 | 56.5 | +0.15 | no |
| gemini → openai-responses | 36.7 | 56.6 | 58.5 | 56.3 | +0.08 | no |
| gemini → anthropic | 36.6 | 56.1 | 58.7 | 56.1 | +0.03 | no |
| gemini → gemini | 36.7 | 54.4 | 56.4 | 54.6 | +0.01 | no |
| gemini → cohere | 36.7 | 56.2 | 58.2 | 56.0 | +0.04 | no |
| gemini → bedrock | 36.7 | 56.3 | 58.1 | 56.7 | -0.11 | no |

### m7gtw (October) `c601184`

| Cell | Translation verified | Added p50 (µs) | Added p99 (µs) | Gateway p99 at c=1 (µs) | Direct p99 at c=1 (µs) | CPU per request (µs) | Core utilisation | Window rate (req/s) |
|---|---|---|---|---|---|---|---|---|
| openai → openai | same dialect | 181 | 432 | 465 | 33 | 185.7 | 0.96 | 20,694 |
| openai → openai-responses | yes | 208 | 556 | 587 | 31 | 230.6 | 0.94 | 16,428 |
| openai → anthropic | yes | 205 | 511 | 543 | 32 | 228.3 | 0.95 | 16,748 |
| openai → gemini | yes | 206 | 551 | 584 | 33 | 232.0 | 0.94 | 16,342 |
| openai → cohere | yes | 199 | 500 | 532 | 32 | 225.5 | 0.95 | 16,864 |
| openai → bedrock | yes | 222 | 727 | 757 | 30 | 248.6 | 0.95 | 15,301 |
| openai-responses → openai | yes | 225 | 607 | 640 | 33 | 251.9 | 0.95 | 15,097 |
| openai-responses → openai-responses | same dialect | 178 | 436 | 466 | 30 | 190.4 | 0.94 | 19,896 |
| openai-responses → anthropic | yes | 256 | 760 | 791 | 31 | 295.1 | 0.95 | 12,925 |
| openai-responses → gemini | yes | 262 | 778 | 808 | 30 | 288.8 | 0.95 | 13,240 |
| openai-responses → cohere | yes | 251 | 739 | 770 | 31 | 286.0 | 0.95 | 13,324 |
| openai-responses → bedrock | yes | 264 | 776 | 807 | 31 | 309.9 | 0.95 | 12,272 |
| anthropic → openai | yes | 217 | 602 | 632 | 30 | 233.5 | 0.95 | 16,392 |
| anthropic → openai-responses | yes | 243 | 724 | 756 | 32 | 277.0 | 0.95 | 13,717 |
| anthropic → anthropic | same dialect | 192 | 450 | 479 | 29 | 203.4 | 0.94 | 18,659 |
| anthropic → gemini | yes | 252 | 730 | 759 | 29 | 287.5 | 0.95 | 13,260 |
| anthropic → cohere | yes | 247 | 723 | 752 | 29 | 281.5 | 0.95 | 13,519 |
| anthropic → bedrock | yes | 268 | 773 | 805 | 32 | 302.5 | 0.95 | 12,560 |
| gemini → openai | yes | 235 | 657 | 687 | 30 | 259.4 | 0.94 | 14,621 |
| gemini → openai-responses | yes | 255 | 731 | 760 | 29 | 295.2 | 0.95 | 12,909 |
| gemini → anthropic | yes | 252 | 763 | 794 | 31 | 295.9 | 0.95 | 12,856 |
| gemini → gemini | same dialect | 167 | 450 | 482 | 32 | 182.0 | 0.94 | 20,661 |
| gemini → cohere | yes | 247 | 707 | 738 | 31 | 288.3 | 0.94 | 13,157 |
| gemini → bedrock | yes | 264 | 781 | 813 | 32 | 310.9 | 0.94 | 12,204 |

| Cell | 1 ms | 5 ms | 10 ms | 50 ms | 100 ms | Unbounded |
|---|---|---|---|---|---|---|
| openai → openai | 16,098 @ c=4 | 20,090 @ c=16 | 20,090 @ c=16 | 20,090 @ c=16 | 20,090 @ c=16 | 20,090 @ c=16 |
| openai → openai-responses | 13,658 @ c=4 | 17,314 @ c=16 | 17,314 @ c=16 | 17,314 @ c=16 | 17,314 @ c=16 | 17,314 @ c=16 |
| openai → anthropic | 13,510 @ c=4 | 16,409 @ c=16 | 16,409 @ c=16 | 16,409 @ c=16 | 16,409 @ c=16 | 16,409 @ c=16 |
| openai → gemini | 13,503 @ c=4 | 16,991 @ c=16 | 16,991 @ c=16 | 16,991 @ c=16 | 16,991 @ c=16 | 16,991 @ c=16 |
| openai → cohere | 13,826 @ c=4 | 16,893 @ c=16 | 16,915 @ c=32 | 16,915 @ c=32 | 16,915 @ c=32 | 16,915 @ c=32 |
| openai → bedrock | 12,662 @ c=4 | 15,407 @ c=16 | 15,407 @ c=16 | 15,407 @ c=16 | 15,407 @ c=16 | 15,407 @ c=16 |
| openai-responses → openai | 12,667 @ c=4 | 15,845 @ c=16 | 15,845 @ c=16 | 15,845 @ c=16 | 15,845 @ c=16 | 15,845 @ c=16 |
| openai-responses → openai-responses | 15,953 @ c=4 | 19,811 @ c=16 | 19,811 @ c=16 | 19,811 @ c=16 | 19,811 @ c=16 | 19,811 @ c=16 |
| openai-responses → anthropic | 11,007 @ c=4 | 13,088 @ c=16 | 13,088 @ c=16 | 13,088 @ c=16 | 13,088 @ c=16 | 13,088 @ c=16 |
| openai-responses → gemini | 11,040 @ c=4 | 13,112 @ c=8 | 13,112 @ c=8 | 13,112 @ c=8 | 13,112 @ c=8 | 13,112 @ c=8 |
| openai-responses → cohere | 11,041 @ c=4 | 13,181 @ c=8 | 13,181 @ c=8 | 13,181 @ c=8 | 13,181 @ c=8 | 13,181 @ c=8 |
| openai-responses → bedrock | 6,383 @ c=2 | 12,369 @ c=16 | 12,420 @ c=32 | 12,420 @ c=32 | 12,420 @ c=32 | 12,420 @ c=32 |
| anthropic → openai | 12,984 @ c=4 | 15,853 @ c=16 | 15,861 @ c=32 | 15,861 @ c=32 | 15,861 @ c=32 | 15,861 @ c=32 |
| anthropic → openai-responses | 11,496 @ c=4 | 13,890 @ c=16 | 13,890 @ c=16 | 13,890 @ c=16 | 13,890 @ c=16 | 13,890 @ c=16 |
| anthropic → anthropic | 15,097 @ c=4 | 18,537 @ c=16 | 18,537 @ c=16 | 18,537 @ c=16 | 18,537 @ c=16 | 18,537 @ c=16 |
| anthropic → gemini | 3,348 @ c=1 | 13,844 @ c=8 | 13,844 @ c=8 | 13,844 @ c=8 | 13,844 @ c=8 | 13,844 @ c=8 |
| anthropic → cohere | 11,391 @ c=4 | 13,615 @ c=8 | 13,615 @ c=8 | 13,615 @ c=8 | 13,615 @ c=8 | 13,615 @ c=8 |
| anthropic → bedrock | 6,254 @ c=2 | 12,523 @ c=16 | 12,523 @ c=16 | 12,523 @ c=16 | 12,523 @ c=16 | 12,523 @ c=16 |
| gemini → openai | 12,316 @ c=4 | 14,760 @ c=16 | 14,765 @ c=32 | 14,765 @ c=32 | 14,765 @ c=32 | 14,765 @ c=32 |
| gemini → openai-responses | 10,905 @ c=4 | 12,970 @ c=16 | 12,970 @ c=16 | 12,970 @ c=16 | 12,970 @ c=16 | 12,970 @ c=16 |
| gemini → anthropic | 10,943 @ c=4 | 12,891 @ c=8 | 12,891 @ c=8 | 12,891 @ c=8 | 12,891 @ c=8 | 12,891 @ c=8 |
| gemini → gemini | 16,712 @ c=4 | 20,455 @ c=16 | 20,455 @ c=16 | 20,455 @ c=16 | 20,455 @ c=16 | 20,455 @ c=16 |
| gemini → cohere | 11,096 @ c=4 | 13,218 @ c=8 | 13,218 @ c=8 | 13,218 @ c=8 | 13,218 @ c=8 | 13,218 @ c=8 |
| gemini → bedrock | 6,272 @ c=2 | 12,260 @ c=16 | 12,260 @ c=16 | 12,260 @ c=16 | 12,260 @ c=16 | 12,260 @ c=16 |

| Cell | Added TTFT p50 (µs) | Added TTFT p99 (µs) | Streams sustained | Frames/s | Headroom | Added gap p50 (µs) | Added gap p99 (µs) |
|---|---|---|---|---|---|---|---|
| openai → openai | 282 | 525 | 1,024 | 24,358 | 0.47 | 0 | below resolution |
| openai → openai-responses | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai → anthropic | 351 | 609 | 1,024 | 24,086 | 0.46 | 0 | below resolution |
| openai → gemini | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai → cohere | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai → bedrock | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → openai | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → openai-responses | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → anthropic | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → gemini | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → cohere | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → bedrock | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| anthropic → openai | 341 | 492 | 1,024 | 24,570 | 0.47 | below resolution | 47 |
| anthropic → openai-responses | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| anthropic → anthropic | 292 | 401 | 1,024 | 24,635 | 0.47 | below resolution | 4 |
| anthropic → gemini | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| anthropic → cohere | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| anthropic → bedrock | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| gemini → openai | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| gemini → openai-responses | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| gemini → anthropic | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| gemini → gemini | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| gemini → cohere | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| gemini → bedrock | untestable | untestable | untestable | untestable | untestable | untestable | untestable |

| Cell | Idle (MiB) | Steady (MiB) | Peak (MiB) | Post-load (MiB) | Growth (MiB/min) | Plateaued |
|---|---|---|---|---|---|---|
| openai → openai | 23.2 | 33.0 | 34.3 | 33.1 | -0.09 | no |
| openai → openai-responses | 23.0 | 33.1 | 34.8 | 32.1 | -0.05 | no |
| openai → anthropic | 23.6 | 33.2 | 34.4 | 32.9 | +0.12 | no |
| openai → gemini | 23.4 | 33.2 | 34.7 | 33.1 | +0.03 | no |
| openai → cohere | 23.7 | 33.1 | 34.7 | 33.2 | -0.05 | no |
| openai → bedrock | 23.5 | 33.3 | 34.6 | 33.4 | +0.07 | no |
| openai-responses → openai | 23.1 | 33.2 | 34.5 | 33.3 | -0.08 | no |
| openai-responses → openai-responses | 23.0 | 32.6 | 34.3 | 32.1 | +0.01 | no |
| openai-responses → anthropic | 23.6 | 33.6 | 35.5 | 34.0 | +0.02 | no |
| openai-responses → gemini | 23.6 | 34.2 | 35.7 | 32.4 | -0.06 | no |
| openai-responses → cohere | 23.4 | 33.5 | 35.2 | 33.7 | +0.04 | no |
| openai-responses → bedrock | 23.4 | 33.6 | 35.2 | 33.0 | -0.07 | no |
| anthropic → openai | 23.6 | 33.5 | 34.9 | 33.4 | -0.02 | no |
| anthropic → openai-responses | 23.7 | 33.7 | 35.1 | 33.6 | -0.04 | no |
| anthropic → anthropic | 23.2 | 32.8 | 33.9 | 32.9 | +0.08 | no |
| anthropic → gemini | 23.6 | 34.3 | 35.4 | 34.3 | +0.04 | no |
| anthropic → cohere | 23.6 | 33.8 | 35.6 | 34.1 | +0.01 | no |
| anthropic → bedrock | 23.0 | 33.4 | 35.2 | 33.7 | +0.03 | no |
| gemini → openai | 23.6 | 33.5 | 35.0 | 33.5 | -0.06 | no |
| gemini → openai-responses | 23.2 | 33.4 | 34.9 | 33.2 | -0.12 | no |
| gemini → anthropic | 23.1 | 33.4 | 35.1 | 33.4 | +0.03 | no |
| gemini → gemini | 23.6 | 32.5 | 34.0 | 31.7 | +0.04 | no |
| gemini → cohere | 23.3 | 33.4 | 35.0 | 33.4 | -0.06 | no |
| gemini → bedrock | 23.7 | 33.8 | 35.3 | 33.3 | -0.08 | no |

### Busbar `1.5.5`

| Cell | Translation verified | Added p50 (µs) | Added p99 (µs) | Gateway p99 at c=1 (µs) | Direct p99 at c=1 (µs) | CPU per request (µs) | Core utilisation | Window rate (req/s) |
|---|---|---|---|---|---|---|---|---|
| openai → openai | same dialect | 80 | 92 | 124 | 32 | 69.2 | 0.95 | 55,373 |
| openai → anthropic | yes | 109 | 125 | 155 | 30 | 90.5 | 0.95 | 42,336 |
| openai → gemini | yes | 97 | 109 | 140 | 31 | 85.8 | 0.96 | 45,012 |
| openai → cohere | yes | 91 | 102 | 133 | 31 | 83.2 | 0.96 | 46,345 |
| openai-responses → openai-responses | same dialect | 82 | 93 | 124 | 31 | 70.3 | 0.95 | 54,513 |
| anthropic → anthropic | same dialect | 80 | 90 | 119 | 29 | 70.4 | 0.95 | 54,443 |
| gemini → gemini | same dialect | 82 | 93 | 122 | 29 | 74.3 | 0.96 | 51,804 |

| Cell | 1 ms | 5 ms | 10 ms | 50 ms | 100 ms | Unbounded |
|---|---|---|---|---|---|---|
| openai → openai | 59,039 @ c=16 | 59,039 @ c=16 | 59,039 @ c=16 | 59,039 @ c=16 | 59,039 @ c=16 | 59,039 @ c=16 |
| openai → anthropic | 45,337 @ c=16 | 45,337 @ c=16 | 45,337 @ c=16 | 45,337 @ c=16 | 45,337 @ c=16 | 45,337 @ c=16 |
| openai → gemini | 49,468 @ c=32 | 50,014 @ c=128 | 50,014 @ c=128 | 50,014 @ c=128 | 50,014 @ c=128 | 50,014 @ c=128 |
| openai → cohere | 50,974 @ c=32 | 51,476 @ c=128 | 51,476 @ c=128 | 51,476 @ c=128 | 51,476 @ c=128 | 51,476 @ c=128 |
| openai-responses → openai-responses | 59,222 @ c=16 | 59,222 @ c=16 | 59,222 @ c=16 | 59,222 @ c=16 | 59,222 @ c=16 | 59,222 @ c=16 |
| anthropic → anthropic | 55,615 @ c=16 | 55,615 @ c=16 | 55,615 @ c=16 | 55,615 @ c=16 | 55,615 @ c=16 | 55,615 @ c=16 |
| gemini → gemini | 56,857 @ c=32 | 58,068 @ c=128 | 58,068 @ c=128 | 58,068 @ c=128 | 58,068 @ c=128 | 58,068 @ c=128 |

| Cell | Added TTFT p50 (µs) | Added TTFT p99 (µs) | Streams sustained | Frames/s | Headroom | Added gap p50 (µs) | Added gap p99 (µs) |
|---|---|---|---|---|---|---|---|
| openai → openai | 167 | 306 | not measured | not measured | not measured | below resolution | below resolution |
| openai → anthropic | 178 | 391 | 4,096 | 23,830 | 0.11 | 8 | 79 |
| openai → gemini | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai → cohere | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → openai-responses | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| anthropic → anthropic | 118 | 309 | not measured | not measured | not measured | below resolution | 3 |
| gemini → gemini | untestable | untestable | untestable | untestable | untestable | untestable | untestable |

| Cell | Idle (MiB) | Steady (MiB) | Peak (MiB) | Post-load (MiB) | Growth (MiB/min) | Plateaued |
|---|---|---|---|---|---|---|
| openai → openai | 7.4 | 21.5 | 22.6 | 15.5 | -0.35 | no |
| openai → anthropic | 7.4 | 24.1 | 24.6 | 16.5 | +0.15 | no |
| openai → gemini | 7.4 | 20.9 | 22.3 | 15.7 | +1.63 | no |
| openai → cohere | 7.4 | 21.2 | 21.5 | 15.7 | -0.19 | yes |
| openai-responses → openai-responses | 7.4 | 21.1 | 21.7 | 15.7 | +0.42 | no |
| anthropic → anthropic | 7.4 | 21.9 | 23.2 | 16.3 | +0.41 | no |
| gemini → gemini | 7.4 | 21.8 | 22.4 | 16.2 | -0.12 | no |

### LiteLLM · Python `v1.98.0`

| Cell | Translation verified | Added p50 (µs) | Added p99 (µs) | Gateway p99 at c=1 (µs) | Direct p99 at c=1 (µs) | CPU per request (µs) | Core utilisation | Window rate (req/s) |
|---|---|---|---|---|---|---|---|---|
| openai → openai | same dialect | 6,106 | 7,656 | 7,688 | 32 | 5,933 | 0.25 | 169 |
| openai → openai-responses | yes | 6,822 | 7,807 | 7,839 | 32 | 6,817 | 0.25 | 148 |
| openai → anthropic | yes | 6,002 | 7,217 | 7,248 | 31 | 6,064 | 0.25 | 165 |
| openai → gemini | yes | 5,466 | 6,537 | 6,569 | 32 | 5,420 | 0.25 | 186 |
| openai → cohere | yes | 4,967 | 6,159 | 6,190 | 31 | 4,555 | 0.25 | 220 |
| openai → bedrock | yes | 6,994 | 8,180 | 8,210 | 30 | 7,040 | 0.25 | 142 |
| openai-responses → openai-responses | same dialect | 5,823 | 6,733 | 6,764 | 31 | 5,617 | 0.25 | 179 |
| anthropic → anthropic | same dialect | 7,298 | 8,538 | 8,568 | 30 | 7,194 | 0.25 | 140 |

| Cell | 1 ms | 5 ms | 10 ms | 50 ms | 100 ms | Unbounded |
|---|---|---|---|---|---|---|
| openai → openai | below resolution | below resolution | 172 @ c=1 | 172 @ c=1 | 174 @ c=8 | 176 @ c=512 |
| openai → openai-responses | below resolution | below resolution | 145 @ c=1 | 147 @ c=2 | 148 @ c=8 | 155 @ c=128 |
| openai → anthropic | below resolution | below resolution | 174 @ c=1 | 178 @ c=2 | 178 @ c=2 | 184 @ c=2048 |
| openai → gemini | below resolution | below resolution | 183 @ c=1 | 189 @ c=2 | 189 @ c=2 | 193 @ c=4096 |
| openai → cohere | below resolution | below resolution | 198 @ c=1 | 200 @ c=2 | 200 @ c=2 | 203 @ c=512 |
| openai → bedrock | below resolution | below resolution | 127 @ c=1 | 133 @ c=4 | 133 @ c=4 | 139 @ c=64 |
| openai-responses → openai-responses | below resolution | below resolution | 184 @ c=1 | 184 @ c=1 | 185 @ c=8 | 204 @ c=512 |
| anthropic → anthropic | below resolution | below resolution | 129 @ c=1 | 130 @ c=4 | 131 @ c=8 | 146 @ c=256 |

| Cell | Added TTFT p50 (µs) | Added TTFT p99 (µs) | Streams sustained | Frames/s | Headroom | Added gap p50 (µs) | Added gap p99 (µs) |
|---|---|---|---|---|---|---|---|
| openai → openai | 8,361 | 9,824 | 168 | 1,427 | 0.17 | 2 | 16 |
| openai → openai-responses | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai → anthropic | 8,864 | 10,100 | 173 | 1,476 | 0.17 | 1 | 5,493 |
| openai → gemini | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai → cohere | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai → bedrock | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → openai-responses | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| anthropic → anthropic | 7,649 | 9,806 | not measured | not measured | not measured | 0 | below resolution |

| Cell | Idle (MiB) | Steady (MiB) | Peak (MiB) | Post-load (MiB) | Growth (MiB/min) | Plateaued |
|---|---|---|---|---|---|---|
| openai → openai | 746.8 | 780.9 | 780.9 | 780.9 | +0.06 | yes |
| openai → openai-responses | 746.8 | 774.7 | 774.7 | 774.7 | +0.00 | yes |
| openai → anthropic | 747.4 | 774.5 | 774.5 | 774.5 | +0.00 | yes |
| openai → gemini | 746.5 | 810.0 | 810.0 | 810.0 | +0.01 | yes |
| openai → cohere | 746.8 | 773.4 | 773.4 | 773.4 | +0.00 | yes |
| openai → bedrock | 746.4 | 773.7 | 773.7 | 773.7 | +0.02 | yes |
| openai-responses → openai-responses | 747.1 | 773.6 | 773.6 | 773.6 | +0.00 | yes |
| anthropic → anthropic | 746.9 | 780.8 | 780.8 | 780.8 | +0.00 | yes |

### Bifrost `v1.6.11`

| Cell | Translation verified | Added p50 (µs) | Added p99 (µs) | Gateway p99 at c=1 (µs) | Direct p99 at c=1 (µs) | CPU per request (µs) | Core utilisation | Window rate (req/s) |
|---|---|---|---|---|---|---|---|---|
| openai → openai | same dialect | 601 | 1,211 | 1,244 | 33 | 911.5 | 0.95 | 4,203 |
| openai → anthropic | yes | 785 | 1,386 | 1,419 | 33 | 1,057 | 0.95 | 3,614 |
| openai → gemini | yes | 610 | 1,213 | 1,246 | 33 | 948.6 | 0.95 | 4,009 |
| openai → cohere | yes | 591 | 1,182 | 1,214 | 32 | 906.0 | 0.95 | 4,201 |
| openai-responses → openai-responses | same dialect | 612 | 1,216 | 1,251 | 35 | 916.7 | 0.95 | 4,179 |
| anthropic → openai-responses | yes | 614 | 1,259 | 1,294 | 35 | 928.9 | 0.95 | 4,115 |

| Cell | 1 ms | 5 ms | 10 ms | 50 ms | 100 ms | Unbounded |
|---|---|---|---|---|---|---|
| openai → openai | below resolution | 3,909 @ c=4 | 4,125 @ c=8 | 4,171 @ c=32 | 4,205 @ c=128 | 4,638 @ c=2048 |
| openai → anthropic | below resolution | 3,226 @ c=4 | 3,423 @ c=8 | 3,463 @ c=16 | 3,616 @ c=128 | 4,249 @ c=2048 |
| openai → gemini | below resolution | 4,069 @ c=4 | 4,372 @ c=8 | 4,389 @ c=16 | 4,389 @ c=16 | 4,722 @ c=2048 |
| openai → cohere | below resolution | 3,985 @ c=4 | 4,197 @ c=8 | 4,197 @ c=8 | 4,222 @ c=128 | 4,762 @ c=4096 |
| openai-responses → openai-responses | below resolution | 3,922 @ c=4 | 4,038 @ c=8 | 4,148 @ c=32 | 4,212 @ c=128 | 4,807 @ c=2048 |
| anthropic → openai-responses | below resolution | 3,905 @ c=4 | 4,104 @ c=8 | 4,120 @ c=16 | 4,123 @ c=64 | 4,617 @ c=2048 |

| Cell | Added TTFT p50 (µs) | Added TTFT p99 (µs) | Streams sustained | Frames/s | Headroom | Added gap p50 (µs) | Added gap p99 (µs) |
|---|---|---|---|---|---|---|---|
| openai → openai | 791 | 1,074 | 639 | 26,473 | 0.82 | 5 | 51 |
| openai → anthropic | 996 | 1,161 | 1,024 | 38,828 | 0.75 | below resolution | 6 |
| openai → gemini | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai → cohere | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → openai-responses | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| anthropic → openai-responses | untestable | untestable | untestable | untestable | untestable | untestable | untestable |

| Cell | Idle (MiB) | Steady (MiB) | Peak (MiB) | Post-load (MiB) | Growth (MiB/min) | Plateaued |
|---|---|---|---|---|---|---|
| openai → openai | 280.5 | 758.6 | 880.5 | 575.2 | +60.78 | no |
| openai → anthropic | 292.9 | 679.9 | 878.0 | 555.1 | +206.50 | no |
| openai → gemini | 275.2 | 736.9 | 885.4 | 590.1 | +87.97 | no |
| openai → cohere | 290.8 | 773.8 | 879.2 | 592.3 | +55.42 | no |
| openai-responses → openai-responses | 271.8 | 768.9 | 891.4 | 591.0 | +62.80 | no |
| anthropic → openai-responses | 292.1 | 779.0 | 923.3 | 607.6 | +78.49 | no |

### Portkey `1.15.2`

| Cell | Translation verified | Added p50 (µs) | Added p99 (µs) | Gateway p99 at c=1 (µs) | Direct p99 at c=1 (µs) | CPU per request (µs) | Core utilisation | Window rate (req/s) |
|---|---|---|---|---|---|---|---|---|
| openai → openai | same dialect | 1,193 | 3,741 | 3,775 | 34 | 1,526 | 0.30 | 799 |
| openai → anthropic | yes | 1,223 | 3,759 | 3,794 | 35 | 1,596 | 0.31 | 778 |
| openai → gemini | yes | 1,176 | 3,646 | 3,682 | 36 | 1,390 | 0.28 | 818 |
| openai → cohere | yes | 1,149 | 3,671 | 3,705 | 34 | 1,341 | 0.28 | 845 |
| openai → bedrock | yes | 1,392 | 4,378 | 4,413 | 35 | 1,724 | 0.30 | 688 |
| openai-responses → openai-responses | same dialect | 1,162 | 4,005 | 4,039 | 34 | 1,369 | 0.28 | 833 |
| anthropic → anthropic | same dialect | 1,159 | 3,638 | 3,674 | 36 | 1,525 | 0.29 | 777 |
| anthropic → bedrock | yes | 1,376 | 4,271 | 4,305 | 34 | 1,617 | 0.28 | 705 |

| Cell | 1 ms | 5 ms | 10 ms | 50 ms | 100 ms | Unbounded |
|---|---|---|---|---|---|---|
| openai → openai | below resolution | 855 @ c=2 | 855 @ c=2 | 855 @ c=2 | 855 @ c=2 | 855 @ c=2 |
| openai → anthropic | below resolution | 841 @ c=1 | 843 @ c=4 | 843 @ c=4 | 843 @ c=4 | 843 @ c=4 |
| openai → gemini | below resolution | 813 @ c=2 | 813 @ c=2 | 813 @ c=2 | 813 @ c=2 | 813 @ c=2 |
| openai → cohere | below resolution | 855 @ c=2 | 856 @ c=4 | 856 @ c=4 | 856 @ c=4 | 856 @ c=4 |
| openai → bedrock | below resolution | 725 @ c=2 | 725 @ c=2 | 725 @ c=2 | 725 @ c=2 | 725 @ c=2 |
| openai-responses → openai-responses | below resolution | 843 @ c=2 | 843 @ c=2 | 843 @ c=2 | 843 @ c=2 | 843 @ c=2 |
| anthropic → anthropic | below resolution | 833 @ c=1 | 842 @ c=2 | 842 @ c=2 | 842 @ c=2 | 842 @ c=2 |
| anthropic → bedrock | below resolution | 731 @ c=1 | 731 @ c=1 | 731 @ c=1 | 731 @ c=1 | 731 @ c=1 |

| Cell | Added TTFT p50 (µs) | Added TTFT p99 (µs) | Streams sustained | Frames/s | Headroom | Added gap p50 (µs) | Added gap p99 (µs) |
|---|---|---|---|---|---|---|---|
| openai → openai | 27,970 | 29,293 | 1,151 | 5,180 | 0.09 | below resolution | 578 |
| openai → anthropic | 28,115 | 29,900 | 1,031 | 4,975 | 0.09 | below resolution | 512 |
| openai → gemini | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai → cohere | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai → bedrock | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → openai-responses | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| anthropic → anthropic | 27,669 | 28,951 | 1,535 | 5,296 | 0.07 | 15 | 424 |
| anthropic → bedrock | untestable | untestable | untestable | untestable | untestable | untestable | untestable |

| Cell | Idle (MiB) | Steady (MiB) | Peak (MiB) | Post-load (MiB) | Growth (MiB/min) | Plateaued |
|---|---|---|---|---|---|---|
| openai → openai | 123.3 | 243.4 | 250.0 | 139.5 | +0.62 | no |
| openai → anthropic | 123.8 | 245.0 | 249.5 | 140.8 | +1.45 | no |
| openai → gemini | 124.2 | 246.0 | 249.9 | 141.1 | +0.23 | no |
| openai → cohere | 124.4 | 245.0 | 249.1 | 140.7 | +1.30 | no |
| openai → bedrock | 124.0 | 248.0 | 253.5 | 141.5 | -1.37 | no |
| openai-responses → openai-responses | 123.9 | 246.3 | 249.7 | 140.8 | +2.27 | no |
| anthropic → anthropic | 124.2 | 244.1 | 250.1 | 140.1 | +0.98 | no |
| anthropic → bedrock | 124.1 | 244.8 | 252.5 | 141.0 | +1.10 | no |

### GoModel `0.1.82`

| Cell | Translation verified | Added p50 (µs) | Added p99 (µs) | Gateway p99 at c=1 (µs) | Direct p99 at c=1 (µs) | CPU per request (µs) | Core utilisation | Window rate (req/s) |
|---|---|---|---|---|---|---|---|---|
| openai → openai | same dialect | 679 | 2,713 | 2,746 | 33 | 1,118 | 0.52 | 1,858 |
| openai → anthropic | yes | 656 | 2,647 | 2,678 | 31 | 1,099 | 0.51 | 1,877 |
| openai → gemini | yes | 684 | 2,861 | 2,891 | 30 | 1,103 | 0.51 | 1,844 |
| openai → bedrock | yes | 810 | 2,807 | 2,841 | 34 | 1,264 | 0.56 | 1,773 |
| openai-responses → openai-responses | same dialect | 670 | 3,041 | 3,072 | 31 | 1,222 | 0.58 | 1,907 |
| openai-responses → anthropic | yes | 664 | 2,741 | 2,774 | 33 | 1,228 | 0.58 | 1,898 |
| anthropic → openai | yes | 669 | 2,556 | 2,590 | 34 | 1,118 | 0.52 | 1,869 |
| anthropic → anthropic | same dialect | 663 | 2,271 | 2,305 | 34 | 1,058 | 0.54 | 2,047 |

| Cell | 1 ms | 5 ms | 10 ms | 50 ms | 100 ms | Unbounded |
|---|---|---|---|---|---|---|
| openai → openai | below resolution | 1,732 @ c=2 | 1,804 @ c=4 | 2,553 @ c=64 | 2,577 @ c=128 | 2,577 @ c=128 |
| openai → anthropic | below resolution | 1,736 @ c=2 | 1,807 @ c=4 | 2,542 @ c=64 | 2,568 @ c=128 | 2,568 @ c=128 |
| openai → gemini | below resolution | 1,719 @ c=2 | 1,788 @ c=4 | 2,550 @ c=64 | 2,550 @ c=64 | 2,550 @ c=64 |
| openai → bedrock | below resolution | 1,587 @ c=2 | 1,711 @ c=4 | 2,366 @ c=64 | 2,366 @ c=64 | 2,366 @ c=64 |
| openai-responses → openai-responses | below resolution | 1,720 @ c=2 | 1,825 @ c=4 | 2,442 @ c=64 | 2,442 @ c=64 | 2,442 @ c=64 |
| openai-responses → anthropic | below resolution | 1,742 @ c=2 | 1,827 @ c=4 | 2,473 @ c=64 | 2,478 @ c=128 | 2,478 @ c=128 |
| anthropic → openai | below resolution | 1,723 @ c=2 | 1,806 @ c=4 | 2,561 @ c=64 | 2,578 @ c=128 | 2,578 @ c=128 |
| anthropic → anthropic | below resolution | 1,887 @ c=2 | 2,000 @ c=4 | 2,920 @ c=64 | 2,970 @ c=128 | 2,970 @ c=128 |

| Cell | Added TTFT p50 (µs) | Added TTFT p99 (µs) | Streams sustained | Frames/s | Headroom | Added gap p50 (µs) | Added gap p99 (µs) |
|---|---|---|---|---|---|---|---|
| openai → openai | 922 | 2,031 | 2,240 | 62,522 | 0.55 | 0 | 38 |
| openai → anthropic | 887 | 2,032 | 1,591 | 53,091 | 0.66 | 2 | below resolution |
| openai → gemini | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai → bedrock | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → openai-responses | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| openai-responses → anthropic | untestable | untestable | untestable | untestable | untestable | untestable | untestable |
| anthropic → openai | 965 | 1,906 | 1,804 | 54,455 | 0.59 | below resolution | 7 |
| anthropic → anthropic | 781 | 1,642 | 9,147 | 100,483 | 0.22 | below resolution | 16 |

| Cell | Idle (MiB) | Steady (MiB) | Peak (MiB) | Post-load (MiB) | Growth (MiB/min) | Plateaued |
|---|---|---|---|---|---|---|
| openai → openai | 54.4 | 84.2 | 86.7 | 85.2 | +0.39 | no |
| openai → anthropic | 54.9 | 84.0 | 86.6 | 80.7 | -0.44 | no |
| openai → gemini | 54.7 | 84.0 | 86.7 | 84.9 | +0.18 | no |
| openai → bedrock | 55.4 | 86.0 | 88.5 | 83.4 | -0.22 | no |
| openai-responses → openai-responses | 54.8 | 89.0 | 98.7 | 84.9 | +0.53 | no |
| openai-responses → anthropic | 55.0 | 89.2 | 98.1 | 78.9 | -0.05 | no |
| anthropic → openai | 54.7 | 82.8 | 84.8 | 78.6 | +0.19 | no |
| anthropic → anthropic | 52.0 | 79.6 | 81.6 | 80.4 | -0.11 | no |

### One-API `v0.6.10`

| Cell | Translation verified | Added p50 (µs) | Added p99 (µs) | Gateway p99 at c=1 (µs) | Direct p99 at c=1 (µs) | CPU per request (µs) | Core utilisation | Window rate (req/s) |
|---|---|---|---|---|---|---|---|---|
| openai → openai | same dialect | 34,008 | 1,430,396 | 1,430,429 | 33 | 3,256 | 0.03 | 35 |

| Cell | 1 ms | 5 ms | 10 ms | 50 ms | 100 ms | Unbounded |
|---|---|---|---|---|---|---|
| openai → openai | below resolution | below resolution | below resolution | 33 @ c=1 | 33 @ c=1 | 37 @ c=16 |

| Cell | Added TTFT p50 (µs) | Added TTFT p99 (µs) | Streams sustained | Frames/s | Headroom | Added gap p50 (µs) | Added gap p99 (µs) |
|---|---|---|---|---|---|---|---|
| openai → openai | 722 | 744 | 210 | 9,301 | 0.87 | below resolution | 98 |

| Cell | Idle (MiB) | Steady (MiB) | Peak (MiB) | Post-load (MiB) | Growth (MiB/min) | Plateaued |
|---|---|---|---|---|---|---|
| openai → openai | 78.8 | 143.3 | 145.8 | 142.5 | -0.03 | yes |

## Calibration against the board

For each entrant, the same cells and metrics were compared with the board's own published snapshot of the same version, measured by the same engine commit. The comparison checks the instrument, not the gateways: a systematic offset means our boxes or our mock build read differently. Small absolute values (tens of microseconds of added time to first token) move by large percentages between runs.

### Busbar

88 of 99 per-cell metrics are within ±12% of the board snapshot `result_busbar_2026-08-21T16-36-32Z.json` (measured 2026-08-21 16:36:32 UTC).

| Cell | Metric | Board | This run | Difference |
|---|---|---|---|---|
| openai → openai | added TTFT p50 (µs) | 113 | 167 | +47.8% |
| openai → openai | added TTFT p99 (µs) | 256 | 306 | +19.5% |
| openai-responses → openai-responses | added latency p99 (µs) | 83 | 93 | +12.0% |
| openai → anthropic | added latency p50 (µs) | 96 | 109 | +13.5% |
| openai → anthropic | added latency p99 (µs) | 106 | 125 | +17.9% |
| openai → anthropic | added TTFT p50 (µs) | 132 | 178 | +34.8% |
| openai → anthropic | added TTFT p99 (µs) | 223 | 391 | +75.3% |
| openai → anthropic | frames/s | 27,399 | 23,830 | -13.0% |
| openai → anthropic | steady memory (MiB) | 21.14 | 24.07 | +13.9% |
| openai → anthropic | peak memory (MiB) | 21.48 | 24.64 | +14.7% |
| anthropic → anthropic | added TTFT p99 (µs) | 207 | 309 | +49.3% |

### LiteLLM · Python

86 of 98 per-cell metrics are within ±12% of the board snapshot `result_litellm-python_2026-08-26T19-08-49Z.json` (measured 2026-08-26 19:08:49 UTC).

| Cell | Metric | Board | This run | Difference |
|---|---|---|---|---|
| openai → openai | added TTFT p99 (µs) | 11,985 | 9,824 | -18.0% |
| anthropic → anthropic | frontier at 10 ms (req/s) | 149 | 129 | -13.4% |
| anthropic → anthropic | frontier at 50 ms (req/s) | 149 | 130 | -12.8% |
| anthropic → anthropic | frontier at 100 ms (req/s) | 149 | 131 | -12.1% |
| openai → anthropic | CPU per request (µs) | 5,349 | 6,064 | +13.4% |
| openai-responses → openai-responses | frontier at 10 ms (req/s) | 163 | 184 | +12.9% |
| openai → cohere | frontier at 10 ms (req/s) | 172 | 198 | +15.1% |
| openai → bedrock | CPU per request (µs) | 6,282 | 7,040 | +12.1% |
| openai → bedrock | frontier at 10 ms (req/s) | 149 | 127 | -14.8% |
| openai → bedrock | frontier at 50 ms (req/s) | 169 | 133 | -21.3% |
| openai → bedrock | frontier at 100 ms (req/s) | 169 | 133 | -21.3% |
| openai → bedrock | unbounded frontier (req/s) | 173 | 139 | -19.7% |

### Bifrost

33 of 80 per-cell metrics are within ±12% of the board snapshot `result_bifrost_2026-08-26T19-08-46Z.json` (measured 2026-08-26 19:08:46 UTC).

**Known cause.** This run used the same image tag (v1.6.11), a byte-identical entrant definition and an identical rendered configuration as the board's run of 2026-08-26, yet it reads consistently slower, with more CPU per request at the same core utilisation. The cause is not determined.

The box environment, which the method does not pin (the Ubuntu AMI, the kernel and the Docker version resolved at launch), has changed since August. But the other entrants measured on the same environment, GoModel among them, also a CPU-bound Go gateway, stay within the band, so the environment alone does not explain it.

The board has no second snapshot of this version to show its own run-to-run spread. Comparisons inside this run remain valid; absolute comparisons with the board for this entrant do not.

| Cell | Metric | Board | This run | Difference |
|---|---|---|---|---|
| openai → openai | added latency p50 (µs) | 526 | 601 | +14.3% |
| openai → openai | added latency p99 (µs) | 1,029 | 1,211 | +17.7% |
| openai → openai | CPU per request (µs) | 807 | 912 | +13.0% |
| openai → openai | frontier at 5 ms (req/s) | 4,570 | 3,909 | -14.5% |
| openai → openai | frontier at 10 ms (req/s) | 4,791 | 4,125 | -13.9% |
| openai → openai | frontier at 50 ms (req/s) | 4,844 | 4,171 | -13.9% |
| openai → openai | frontier at 100 ms (req/s) | 4,904 | 4,205 | -14.3% |
| openai → openai | unbounded frontier (req/s) | 5,535 | 4,638 | -16.2% |
| openai → openai | added TTFT p50 (µs) | 678 | 791 | +16.7% |
| openai → openai | added TTFT p99 (µs) | 930 | 1,074 | +15.5% |
| openai → openai | idle memory (MiB) | 217 | 280 | +29.3% |
| openai → anthropic | added latency p99 (µs) | 1,175 | 1,386 | +18.0% |
| openai → anthropic | CPU per request (µs) | 941 | 1,057 | +12.4% |
| openai → anthropic | frontier at 5 ms (req/s) | 3,821 | 3,226 | -15.6% |
| openai → anthropic | frontier at 10 ms (req/s) | 4,046 | 3,423 | -15.4% |
| openai → anthropic | frontier at 50 ms (req/s) | 4,086 | 3,463 | -15.2% |
| openai → anthropic | frontier at 100 ms (req/s) | 4,120 | 3,616 | -12.2% |
| openai → anthropic | added TTFT p99 (µs) | 1,026 | 1,161 | +13.2% |
| openai → anthropic | idle memory (MiB) | 247 | 293 | +18.5% |
| openai → anthropic | post-load memory (MiB) | 651 | 555 | -14.7% |
| openai-responses → openai-responses | added latency p50 (µs) | 537 | 612 | +14.0% |
| openai-responses → openai-responses | added latency p99 (µs) | 1,007 | 1,216 | +20.8% |
| openai-responses → openai-responses | frontier at 5 ms (req/s) | 4,516 | 3,922 | -13.2% |
| openai-responses → openai-responses | frontier at 10 ms (req/s) | 4,718 | 4,038 | -14.4% |
| openai-responses → openai-responses | frontier at 50 ms (req/s) | 4,719 | 4,148 | -12.1% |
| anthropic → openai-responses | added latency p50 (µs) | 527 | 614 | +16.5% |
| anthropic → openai-responses | added latency p99 (µs) | 1,009 | 1,259 | +24.8% |
| anthropic → openai-responses | CPU per request (µs) | 828 | 929 | +12.1% |
| anthropic → openai-responses | unbounded frontier (req/s) | 5,306 | 4,617 | -13.0% |
| anthropic → openai-responses | idle memory (MiB) | 236 | 292 | +24.0% |
| openai → gemini | added latency p50 (µs) | 519 | 610 | +17.5% |
| openai → gemini | added latency p99 (µs) | 987 | 1,213 | +22.9% |
| openai → gemini | CPU per request (µs) | 816 | 949 | +16.2% |
| openai → gemini | frontier at 5 ms (req/s) | 4,706 | 4,069 | -13.5% |
| openai → gemini | frontier at 10 ms (req/s) | 5,010 | 4,372 | -12.7% |
| openai → gemini | frontier at 50 ms (req/s) | 5,048 | 4,389 | -13.1% |
| openai → gemini | frontier at 100 ms (req/s) | 5,048 | 4,389 | -13.1% |
| openai → gemini | unbounded frontier (req/s) | 5,513 | 4,722 | -14.3% |
| openai → gemini | steady memory (MiB) | 838 | 737 | -12.1% |
| openai → cohere | added latency p50 (µs) | 514 | 591 | +15.0% |
| openai → cohere | added latency p99 (µs) | 952 | 1,182 | +24.2% |
| openai → cohere | frontier at 5 ms (req/s) | 4,751 | 3,985 | -16.1% |
| openai → cohere | frontier at 10 ms (req/s) | 4,990 | 4,197 | -15.9% |
| openai → cohere | frontier at 50 ms (req/s) | 4,990 | 4,197 | -15.9% |
| openai → cohere | frontier at 100 ms (req/s) | 4,990 | 4,222 | -15.4% |
| openai → cohere | unbounded frontier (req/s) | 5,604 | 4,762 | -15.0% |
| openai → cohere | idle memory (MiB) | 245 | 291 | +18.5% |

### Portkey

107 of 108 per-cell metrics are within ±12% of the board snapshot `result_portkey_2026-08-03T22-17-41Z.json` (measured 2026-08-03 22:17:41 UTC).

| Cell | Metric | Board | This run | Difference |
|---|---|---|---|---|
| openai → openai | streams sustained | 1,535 | 1,151 | -25.0% |

### GoModel

104 of 112 per-cell metrics are within ±12% of the board snapshot `result_gomodel_2026-08-26T19-08-45Z.json` (measured 2026-08-26 19:08:45 UTC).

| Cell | Metric | Board | This run | Difference |
|---|---|---|---|---|
| openai-responses → openai-responses | frontier at 50 ms (req/s) | 2,124 | 2,442 | +15.0% |
| anthropic → anthropic | added latency p99 (µs) | 2,584 | 2,271 | -12.1% |
| anthropic → anthropic | added TTFT p99 (µs) | 1,910 | 1,642 | -14.0% |
| anthropic → anthropic | streams sustained | 7,982 | 9,147 | +14.6% |
| openai-responses → anthropic | added latency p99 (µs) | 3,164 | 2,741 | -13.4% |
| openai-responses → anthropic | frontier at 50 ms (req/s) | 2,128 | 2,473 | +16.2% |
| openai → anthropic | added latency p99 (µs) | 2,303 | 2,647 | +14.9% |
| openai → openai | added latency p99 (µs) | 2,309 | 2,713 | +17.5% |

### One-API

12 of 14 per-cell metrics are within ±12% of the board snapshot `result_one-api_2026-08-03T22-17-39Z.json` (measured 2026-08-03 22:17:39 UTC).

**Known cause.** One-API serves a few requests per second at about 3% core utilisation, so two of its metrics rest on very few samples.

- **CPU per request** divides about the same CPU time (0.7 to 0.8 s) by the requests served in one 6-second window at concurrency 8: 46 in the board's run against 215 in this one.
- **The added p99** comes from fewer than 100 round trips at concurrency 1, so one or two slow requests, above one second in both runs, set it.
- **The added p50** matches the board within 0.3%.

| Cell | Metric | Board | This run | Difference |
|---|---|---|---|---|
| openai → openai | added latency p99 (µs) | 1,045,183 | 1,430,396 | +36.9% |
| openai → openai | CPU per request (µs) | 16,957 | 3,256 | -80.8% |

## Audit trail

Each entrant was admitted to this page only after `scripts/import-bench-snapshot.py` checked its raw snapshot:

- box health `pass`;
- the pinned engine commit with a clean tree;
- the expected mock digest;
- every declared cell served, or not served with a reason;
- translation cells verified upstream;
- no null, non-finite or impossible negative metric without a published reason;
- each throughput reading backed by a failure-free window under its bound;
- all memory phases present.

After the site is built, `scripts/check-benchmark-site.py` compares every number in these tables with the raw snapshots.

| Gateway | Snapshot | sha256 | Run (UTC) | Box teardown |
|---|---|---|---|---|
| **m7gtw (current)** (this product) | `result_m7gtw-3a4981c-s1_2026-11-19T06-17-05Z.json` | `1299e55f3dd0` | 2026-11-19 06:17:05 UTC | audited 2026-11-19 07:12:30 UTC: no instance or volume left in the account (`teardown-audit-final.txt`, sha256 `38518ca31fc1`) |
| **m7gtw (current)** (this product) | `result_m7gtw-3a4981c-s2_2026-11-19T05-24-45Z.json` | `8c991f45c388` | 2026-11-19 05:24:45 UTC | audited 2026-11-19 07:12:30 UTC: no instance or volume left in the account (`teardown-audit-final.txt`, sha256 `38518ca31fc1`) |
| **m7gtw (current)** (this product) | `result_m7gtw-3a4981c-s3_2026-11-19T06-16-54Z.json` | `b0e6b98c3702` | 2026-11-19 06:16:54 UTC | audited 2026-11-19 07:12:30 UTC: no instance or volume left in the account (`teardown-audit-final.txt`, sha256 `38518ca31fc1`) |
| **m7gtw (current)** (this product) | `result_m7gtw-3a4981c-s4_2026-11-19T05-24-18Z.json` | `4e2c23bb7992` | 2026-11-19 05:24:18 UTC | audited 2026-11-19 07:12:30 UTC: no instance or volume left in the account (`teardown-audit-final.txt`, sha256 `38518ca31fc1`) |
| **m7gtw (current)** (this product) | `result_m7gtw-3a4981c-s5_2026-11-19T06-14-20Z.json` | `369afb7d6d6a` | 2026-11-19 06:14:20 UTC | audited 2026-11-19 07:12:30 UTC: no instance or volume left in the account (`teardown-audit-final.txt`, sha256 `38518ca31fc1`) |
| **m7gtw (current)** (this product) | `result_m7gtw-3a4981c-s6_2026-11-19T05-24-05Z.json` | `51912332105f` | 2026-11-19 05:24:05 UTC | audited 2026-11-19 07:12:30 UTC: no instance or volume left in the account (`teardown-audit-final.txt`, sha256 `38518ca31fc1`) |
| **m7gtw (October)** (this product) | `result_m7gtw_2026-10-30T22-49-57Z.json` | `cbc81afeeb75` | 2026-10-30 22:49:57 UTC | audited 2026-10-31 04:08:13 UTC: no instance or volume left in the account (`teardown-audit-final.txt`, sha256 `5fc076107634`) |
| **m7gtw (October)** (this product) | `result_m7gtw-gemini_2026-10-31T01-08-20Z.json` | `8e28be858bdc` | 2026-10-31 01:08:20 UTC | audited 2026-10-31 04:08:13 UTC: no instance or volume left in the account (`teardown-audit-final.txt`, sha256 `5fc076107634`) |
| **m7gtw (October)** (this product) | `result_m7gtw-responses_2026-10-31T02-22-49Z.json` | `66296746815d` | 2026-10-31 02:22:49 UTC | audited 2026-10-31 04:08:13 UTC: no instance or volume left in the account (`teardown-audit-final.txt`, sha256 `5fc076107634`) |
| **m7gtw (October)** (this product) | `result_m7gtw-messages_2026-10-31T03-12-35Z.json` | `f29a70676f29` | 2026-10-31 03:12:35 UTC | audited 2026-10-31 04:08:13 UTC: no instance or volume left in the account (`teardown-audit-final.txt`, sha256 `5fc076107634`) |
| Busbar | `result_busbar_2026-10-30T10-42-01Z.json` | `be31728ca682` | 2026-10-30 10:42:01 UTC | audited 2026-10-30 15:47:16 UTC: no instance or volume left in the account (`teardown-audit-2.txt`, sha256 `819a0c69844d`) |
| LiteLLM · Python | `result_litellm-python_2026-10-30T13-17-04Z.json` | `0b4a0f1f15c2` | 2026-10-30 13:17:04 UTC | audited 2026-10-30 15:47:16 UTC: no instance or volume left in the account (`teardown-audit-2.txt`, sha256 `819a0c69844d`) |
| Bifrost | `result_bifrost_2026-10-30T16-46-24Z.json` | `f2a8cd067eee` | 2026-10-30 16:46:24 UTC | audited 2026-10-30 19:09:38 UTC: box i-0783fee631c6f3143 gone; 1 later campaign box(es) still running at audit time (`teardown-audit-bifrost.txt`, sha256 `f10728500a4a`) |
| Portkey | `result_portkey_2026-10-30T18-12-08Z.json` | `f2067d1a638c` | 2026-10-30 18:12:08 UTC | audited 2026-10-30 20:26:36 UTC: box i-00a5efd63522e414c gone; 1 later campaign box(es) still running at audit time (`teardown-audit-portkey.txt`, sha256 `3e1d7c79be31`) |
| GoModel | `result_gomodel_2026-10-30T20-29-34Z.json` | `296bfcab4400` | 2026-10-30 20:29:34 UTC | audited 2026-10-30 22:30:09 UTC: no instance or volume left in the account (`teardown-audit-gomodel.txt`, sha256 `0e89b914becf`) |
| One-API | `result_one-api_2026-10-30T22-33-19Z.json` | `d91855e440e8` | 2026-10-30 22:33:19 UTC | audited 2026-10-30 22:46:30 UTC: no instance or volume left in the account (`teardown-audit-one-api.txt`, sha256 `60e8338f31e8`) |

Full digests, in `sha256sum -c` format:

```text
1299e55f3dd0440ee3a9d2ea0064b3a5df20efa75c34d3dba66332460dfeaff9  result_m7gtw-3a4981c-s1_2026-11-19T06-17-05Z.json
8c991f45c38898a7c0cd36cbcf867663b6250601b5a9a7ab14f95a665680a0d0  result_m7gtw-3a4981c-s2_2026-11-19T05-24-45Z.json
b0e6b98c37020a0d2a708970f4863196e584aef4a2fb538858d2385cbe3d0a17  result_m7gtw-3a4981c-s3_2026-11-19T06-16-54Z.json
4e2c23bb7992e51218fbc28b0201b179a56b31d2b088fc0c03d10cf3c45687e4  result_m7gtw-3a4981c-s4_2026-11-19T05-24-18Z.json
369afb7d6d6a57e22bc5e615cd0374de2ff57740d974261f9699baf8d44abcf9  result_m7gtw-3a4981c-s5_2026-11-19T06-14-20Z.json
51912332105ff68f77e494564dd5077006f50e191eb8d53e696fc849a145ec42  result_m7gtw-3a4981c-s6_2026-11-19T05-24-05Z.json
cbc81afeeb75f2caf8fc3c19b26ae12938a42f24d44ebc07471803a241076607  result_m7gtw_2026-10-30T22-49-57Z.json
8e28be858bdcc5e91badf26b90eb683a0c9c9ab967fcbe534708916ef52d5ba1  result_m7gtw-gemini_2026-10-31T01-08-20Z.json
66296746815d20c48683064526e17ed54a4554ae0e55e757e4f65a151f4d74cd  result_m7gtw-responses_2026-10-31T02-22-49Z.json
f29a70676f294c60c69616618298e15e6a90c536c700ef9847ef6a0f3be6eee1  result_m7gtw-messages_2026-10-31T03-12-35Z.json
be31728ca682cf98d7c309007ee14c58214a7d5b832032569a2dbc05e6d236ef  result_busbar_2026-10-30T10-42-01Z.json
0b4a0f1f15c21f4558604eb012b045b123c71056441e1a150ff5ee8efdf283a2  result_litellm-python_2026-10-30T13-17-04Z.json
f2a8cd067eee2257b182918f594f3ce6ab981299403b71f206f17c93bdbfe8f3  result_bifrost_2026-10-30T16-46-24Z.json
f2067d1a638c918be1eaf7a039c3c50ef65be6800ffb881f49e1be2be01bd747  result_portkey_2026-10-30T18-12-08Z.json
296bfcab44006862cbf2dfce6ad9f85238ac2578fba9e992399aab4c33f63a47  result_gomodel_2026-10-30T20-29-34Z.json
d91855e440e830eafa7ba035320caac5cee656c5519a46f7dba8a449095e63f6  result_one-api_2026-10-30T22-33-19Z.json
```

## How to add an entrant

Validate the snapshot and record it; the script refuses a snapshot that fails any check and writes nothing:

```sh
python3 scripts/import-bench-snapshot.py <result_<entrant>_<time>.json> \
  --definition <harness>/gateways/<entrant>/definition.json \
  --calibrate <harness>/results/snapshots/<board snapshot>.json \
  --teardown <teardown audit>.txt
python3 scripts/render-performance.py
npm --prefix docs-site run build
python3 scripts/check-benchmark-site.py --snapshots <directory with the snapshots>
```

The options:

- `--ours` marks our own gateway.
- `--calibrate` and `--teardown` are optional; without them the page says the entrant is not calibrated or its teardown is not audited yet.
- `--box <instance id>` goes with an audit taken while a later box of the campaign still runs: the entrant's own instance must be gone and no volume left detached.
- `--calibration-note` records a known cause of a poor calibration, and `--note` (repeatable) a fact about the run; both are shown on this page. A blank line in `--calibration-note` starts a new paragraph.
