# Isolated validation runs

Each integration gate owns its PostgreSQL, Redis, Memcached and ClickHouse fixtures. Run the normal gate entry point; it creates a unique local Docker Compose project, supplies test endpoints to the checks and verifies cleanup afterward. These are development/CI services. The gateway's production deployment and its standalone PostgreSQL/in-memory-cache defaults remain described in [deployment modes](deployment-modes.md).

1. The gate acquires its checkout's artifact lock and starts an owned run.
2. The runner provisions private PostgreSQL, Redis, Memcached and ClickHouse fixtures and supplies their endpoints to the existing checks.
3. After the checks, the runner verifies ownership, removes its resources and records both the test result and cleanup evidence. Either failure makes the run fail.

## Run a gate or an integration command

The gate modes run in CI only (`fast`, `full` and `release`, and the public repository's `public` and `public-release`); on a workstation `scripts/quality-gate.sh` refuses every mode and names the one path: a branch, `python3 scripts/integration-pipeline.py`, the pull request's CI. An integration command runs in the isolated runner with the owned services:

```sh
python3 -I -S "$(sed -n 1p ~/.config/m7gtw-sandbox/harness)/scripts/sandbox.py" run --postgres -- go test -count=1 ./internal/store ./internal/gateway
```

The supported gate entry supplies a finite **aggregate command budget**: 1800 seconds for `fast`, 14400 seconds (four hours) for `full` and `release`. This bounds the whole sequential checks process, including builds, browser tests and both Go passes. The generic `with-test-services.py` command keeps its 1800-second default and existing explicit `--command-timeout-seconds` override. An aggregate deadline is separate from an individual Go invocation's timeout: in `full` and `release`, `scripts/go-test-shards.py --timeout=60m` bounds each `go test` invocation (Go's default of 10 minutes cut the store package's PostgreSQL tests on a 2-vCPU GitHub runner; they took 9.4 minutes, 13 with the race detector, in a 2-CPU Linux container), while `fast` keeps Go's default. It does not promise that every nested check can consume its maximum simultaneously. Group inventory, sequential fail-first execution, assertions, shutdown grace and cleanup remain unchanged.

An aggregate expiry fails the gate and leaves any unfinished check without a verdict. Never count an earlier partial run as a complete pass, silently resume it as success, or retry an unchanged failed gate until green. Diagnose whether a test, service, lifecycle or configured whole-workload budget ended the run; preserve its evidence, validate the correction and require a complete current run. The finite profile allowance accommodates the composite workload; it is not a performance target or a relaxed test assertion.

The validation wrapper requires Python 3 and a POSIX host (Linux, macOS or WSL). Integration runs additionally require a running local Docker engine, Compose with `up --wait`, and the pinned images already present. OrbStack is one local option; no particular Kubernetes distribution or production runtime is required. Native gateway/SDK platform support is a separate certification from this developer wrapper.

Install the browser revision selected by the locked Playwright dependency before the browser suite runs. The gate checks that it can launch before starting the browser suite; it never downloads a browser itself. Its default cache is private to the checkout (an explicit `PLAYWRIGHT_BROWSERS_PATH` wins):

```sh
PLAYWRIGHT_BROWSERS_PATH="$PWD/web/.playwright-browsers" \
  node web/node_modules/playwright/cli.js install chromium --no-shell
```

`npm --prefix web run test:browser` builds an owned temporary preview binary. The Python wrapper directly owns both the actual Go preview process and the browser command, with bounded readiness and process-group teardown. It checks the server's exit status itself: a successful Playwright result cannot hide a server or cleanup failure. The preview retains its port-zero listener; its exact loopback origin binds the browser configuration and synthetic filter preferences. State and binaries stay inside the wrapper's private temporary directory and are removed after teardown. Operator state paths are not reused. `CONSOLE_PREVIEW_PORT` can explicitly select a port; two invocations cannot share that explicit port. The preview has no operator backend or credentials, so browser fixtures do not replace real gateway/API/service validation.

The developer wrapper `scripts/with-console-preview.py` forwards command arguments without a shell, including test filters and `--list`. It accepts `--build-timeout-seconds` (60), `--startup-timeout-seconds` (60), `--command-timeout-seconds` (1800) and `--shutdown-grace-seconds` (5), each from 1 to 86400 seconds. These are test-tool controls; they do not configure the production gateway. `npm run test:browser` (the whole suite, as the gate runs it) passes `--command-timeout-seconds 7200`: on a 2-vCPU GitHub runner the 1,489 tests outlived 1800 seconds (24.6 minutes in a 2-CPU Linux container on the development machine, whose cores are faster), and two hours stays inside the gate's four-hour budget and the browser job's limit.

Managed wrappers advertise their actual child shutdown grace through `GATEWAY_TEST_PARENT_SHUTDOWN_GRACE_SECONDS`. This is runner metadata, not an operator override. A nested wrapper checks the composed TERM wait, KILL/reap wait and cleanup allowance before starting its resources. The browser wrapper requires `4 × its grace + 2` seconds: two waits for the browser, two for the preview, and a two-second coordination margin. Its default therefore needs 22 seconds; the outer integration runner grants 30. Explicit shorter combinations fail admission instead of leaving processes behind. Direct wrappers without a managed parent retain their own bounded lifecycle.

Each teardown stage checks the complete group, including after its leader exits. The second stage must prove absence after KILL within the reserved reap budget; a remaining or uninspectable group fails validation. Containerized gate hosts need an init that reaps orphaned children. A passing test command alone cannot certify that those processes disappeared.

| Entry | Services and scope |
| --- | --- |
| `fast` | Unit/static checks without fixtures, then one nested owned fixture for the PostgreSQL and ClickHouse tests of the gateway package and of the Enterprise module packages listed in the script, the money-path invariants of the store package and, after them, the analytics-store package (`scripts/gateway-postgres-tests.py`). Other integration tests without endpoints remain explicitly skipped and are not certified by this profile. |
| `full` | Fresh owned services, the existing complete development checks, browser regression, package checks, Go/race/vet and documentation build. |
| `release` | Fresh owned services plus the existing release requirements, pinned OpenAPI tooling and security checks. Deterministic security-input work is tracked separately; a successful development profile is not a release verdict. |
| `with-test-services.py -- command ...` | Fresh services for the exact argument vector, without a shell. The command's exit status is preserved; it is not automatically a full gate. |

Unset `GATEWAY_TEST_DATABASE_URL`, `GATEWAY_TEST_REDIS_URL`, `GATEWAY_TEST_MEMCACHED_ADDRESS` and `GATEWAY_TEST_CLICKHOUSE_ADDRESS`, `_USER` and `_PASSWORD` in the invoking environment. They are outputs of the owned runner now, not a way to point a gate at a shared database. The wrapper rejects inherited endpoints before starting anything. Inside the owned fixture (`GATEWAY_TEST_RUN_ID` set) an analytics-store test without the ClickHouse variables fails instead of skipping (`internal/testservices`); a plain `go test` outside the fixture still skips it. Real-provider opt-ins named `GATEWAY_TEST_REAL_*` are rejected in gate mode; approved paid-provider smoke tests belong to a separate explicit validation. This runner is process/resource supervision, not a network sandbox for arbitrary commands.

## Go test groups

Within the owned fixture, the gateway package runs in deterministic sequential groups of at most 64 top-level entries. The test runner inventories tests, examples and fuzz seed entries, verifies coverage without duplicates, and preserves the normal per-invocation timeout and failure status. It does not run database groups concurrently, retry a failed group or omit one. Other packages are tested separately; release keeps uncached execution and full/release retain race coverage. A cumulative timeout in a growing package is not a passing result or a reason to weaken its test assertions.

An internal `scripts/quality-gate-checks.sh` retains the check sequence and is not an independent supported entry point. CI calls `quality-gate.sh`; no Git hook runs a gate.

## Defaults and controls

Image defaults and Compose settings live in [the validation manifest](../deploy/validation/test-services/compose.yaml). The runner validates the effective configuration before creating resources: exactly the four services (PostgreSQL, Redis, Memcached, ClickHouse), pinned versions/digests, ephemeral loopback ports, project-owned networks/volumes and no host mounts or privilege. It never pulls an image automatically. Preload a changed, approved exact image explicitly before running; an override must preserve the fixture's protocol/data-layout contract.

| Environment override | Default | Meaning |
| --- | --- | --- |
| `GATEWAY_TEST_POSTGRES_IMAGE` | PostgreSQL `16.15-alpine`, pinned digest | PostgreSQL fixture; same versioned base as the standalone deployment example. |
| `GATEWAY_TEST_REDIS_IMAGE` | Redis `7.4.11-alpine`, pinned digest | Redis fixture. |
| `GATEWAY_TEST_MEMCACHED_IMAGE` | Memcached `1.6.45-alpine`, pinned digest | Memcached fixture. |
| `GATEWAY_TEST_CLICKHOUSE_IMAGE` | ClickHouse `25.12.11.4`, pinned digest | Analytics-store fixture; the same image the deployment profiles pin. Native port 9000; a per-run user and password. |
| `GATEWAY_TEST_POSTGRES_MEMORY` | `512m` | Container memory ceiling. |
| `GATEWAY_TEST_REDIS_MEMORY` | `128m` | Container memory ceiling. |
| `GATEWAY_TEST_MEMCACHED_MEMORY` | `128m` | Container memory ceiling. |
| `GATEWAY_TEST_CLICKHOUSE_MEMORY` | `2g` | Container memory ceiling; at 1g the Topics test under the race detector hit ClickHouse's memory limit (about 1.2 GiB in use at its peak). |
| `GATEWAY_TEST_MEMCACHED_CACHE_MB` | `32` | Memcached's cache allocation; UDP is disabled. |

| CLI option | Default | Meaning |
| --- | --- | --- |
| `--startup-timeout-seconds` | `180` | Per-phase budget for ephemeral TLS generation and Compose/Memcached readiness: three minutes of headroom (the four services are ready in 3 to 6 s on the public CI's 4-vCPU runners). A service whose health check keeps failing is marked unhealthy after its retries and Compose stops waiting then, before this limit; the failure names the service, the time it took and the limit, and prints the service's last 40 log lines and last three health check outputs, the run's passwords replaced. (ClickHouse failed this way in 1 start of 64: its health check passed the run's password on the client's command line, and a password starting with `-` was parsed as an option. The check now passes no credential; the client reads it from the container's environment.) Configuration/image validation and endpoint control calls have separate bounded Docker deadlines; this is not a total startup wall-clock bound. |
| `--command-timeout-seconds` | `1800` for the generic runner; gate entry explicitly uses `1800` fast / `14400` full or release | Aggregate command execution deadline; bounded TERM/KILL/reap follows. |
| `--cleanup-timeout-seconds` | `30` | Resource inspection/removal budget, excluding bounded Docker-process teardown. |
| `--shutdown-grace-seconds` | `30` | Command-group TERM grace, followed by an equal KILL/reap bound. Nested wrappers must finish within the advertised pre-KILL grace. |
| `--docker-timeout-seconds` | `15` | Deadline of individual Docker control calls, excluding bounded process termination. |
| `--docker-context` | Current selected context | Explicit local context; does not change the global context selection. |

Timeout values are whole seconds from 1 to 86400. Docker control calls also have bounded process termination. Contexts must resolve to a local Unix socket/named pipe or loopback TCP endpoint. The currently validated host profile is macOS/OrbStack with Linux ARM64 fixture images; other host/architecture claims require their own real run.

The child receives fresh `GATEWAY_TEST_DATABASE_URL`, `GATEWAY_TEST_REDIS_URL`, `GATEWAY_TEST_MEMCACHED_ADDRESS`, `GATEWAY_TEST_RUN_ID` and `GATEWAY_TEST_COMPOSE_PROJECT`. The PostgreSQL password is generated per run and supplied through process environment; it is not written into the versioned YAML, command arguments or runner events. The wrapper provides an empty Compose environment file to avoid loading a checkout's `.env` implicitly. Endpoints and credentials belong only to the test process.

## Concurrency, cancellation and cleanup

Each run has its own database, cache data, network, labelled volumes and dynamically allocated host ports. Inside it, the PostgreSQL tests of `internal/gateway` and `internal/store` do not migrate per test: each test process migrates one template database once (`gw_tpl_<unix>_<random>`, within `testdatabase.FromScratchBudget`, 3 minutes) and every test gets its own clone (`CREATE DATABASE gw_t_<random> TEMPLATE …`), dropped when the test ends (each clone is set to `synchronous_commit = off`: a clone writes some 9 MB of WAL and a drop forces a checkpoint, so with parallel suites on one machine a commit waited seconds for the disk; a committed row is still visible to every session at once, and the writes the gateway makes synchronous itself, such as the durable receipt, still set it on for their transaction); the package's `TestMain` drops the template, and a template older than six hours, left by a killed process, is dropped by the next one (`internal/testdatabase`). The test role needs `CREATEDB` (the owned runner's role is the database owner); without it each test falls back to a fresh schema migrated from version 0 within the same budget. Tests that exercise the migrations themselves still start from an empty schema, with that explicit budget. Concurrent runs cannot share migration markers just because two branches use the same default test database name.

Gates also take an exclusive `.quality-gate.lock` within their checkout, because site/UI/package generation writes local artifacts. A second gate in the same checkout is refused; use another worktree for a concurrent full validator. Direct integration commands with independent fixtures can run concurrently when they do not write the same build outputs. The lock inode is retained; kernel ownership is released when the runner exits.

The runner supervises its child and Docker CLI process groups. Signals record cancellation rather than interrupting process-handle assignment. Startup failure, command failure, deadline and SIGINT/SIGTERM all reach bounded cleanup; the child failure/signal status remains a failure. Descendants cannot outlive a normally reaped leader by merely ignoring TERM. This is supervision of owned POSIX groups, not confinement of hostile code that deliberately detaches itself.

Before deletion, the runner inspects live container/network/volume identities and requires both the exact Compose project and explicit run-owner label. It refuses unexpected members, unowned mounts or foreign network/volume users. It removes inspected container/network IDs and owned volumes, then checks for residual project resources. It never prunes the daemon or deletes a broad orphan set. Missing cleanup produces a nonzero result and a scoped recovery command, even when the test itself passed.

## Recover an interrupted run

Structured stderr events `test_run_started` and `test_services_ready` contain the non-secret run ID, captured Docker context and daemon ID. Keep those three values; changing context does not move existing resources. A process killed with SIGKILL or a stopped Docker engine cannot finish cleanup itself.

```sh
python3 scripts/with-test-services.py \
  --cleanup-run '<32-lowercase-hex-run-id>' \
  --docker-context '<captured-local-context>' \
  --expected-daemon-id '<captured-daemon-id>'
```

Copy the exact command from `test_cleanup_failed` when available. Recovery and automatic cleanup check the actual daemon binding before accessing resources and the live ownership labels before deletion. Recovery is idempotent on the original daemon. A mismatch or foreign resource remains an explicit failure; switching to an empty daemon is not evidence of cleanup. Shared endpoint/image overrides are not required to recover an existing run.

Managed-cloud database acceptance remains an explicit opt-in Cloud SQL rehearsal (a qualification kit the maintainers keep outside this repository) or another registered live profile. A local gate's success does not certify RDS/Cloud SQL, IAM, HA or a provider account.

## Evidence and regressions

`scripts/test_test_services.py` covers unsafe configuration, ownership, partial failure, residual resources, lock overlap/links, process groups, spawn-boundary cancellation, secret-free runner diagnostics, wrong-daemon recovery and paid opt-ins. The frontend unit suite also executes the real wrapper and pinned Playwright with a synthetic compiler/server, without needing a built UI or browser; it checks readiness bounds, exit/cleanup status, private files and command forwarding. Real acceptance additionally runs overlapping fixture projects, actual gateway/store/cache tests, the Go preview with Chromium and a gateway binary under PostgreSQL/cache configuration, then verifies every created resource was removed.

Design references: Docker's [Compose readiness contract](https://docs.docker.com/reference/cli/docker/compose/up/), [context selection](https://docs.docker.com/engine/manage-resources/contexts/) and [volume removal semantics](https://docs.docker.com/reference/cli/docker/container/rm/); Playwright's [output capture and process-group shutdown](https://playwright.dev/docs/test-webserver). Real run evidence and independent findings belong to the task checkpoint; synthetic tests and source presence do not certify an unexecuted profile.

## Default PostgreSQL and optional database profiles

PostgreSQL is the only database regression profile. Existing cache fixtures and owned cleanup remain unchanged. Future optional database adapters receive one initial support qualification; later general tasks reuse that evidence. Routine DDL/shared helpers/internal changes do not reopen certification. Only a registered concrete adapter regression permits its affected check, never another complete generic suite.
