---
title: "N-1/N upgrade test"
description: "During a rolling upgrade the previous release (N-1) and the new one (N) run against the same PostgreSQL database for a while. The N-1/N upgrade test proves w..."
---

During a rolling upgrade the previous release (N-1) and the new one (N) run against the same PostgreSQL database for a while. The N-1/N upgrade test proves what happens then, with the real binaries: it builds N-1 from a git ref and N from the current tree, and runs both against one database.

## Run it

Run these from the root of the checkout. You need Git, the Go toolchain, and Docker unless you give a database.

1. **Build the console once.** The binary embeds it.

   ```sh
   npm --prefix web ci && npm --prefix web run build
   ```

   You should see `web/dist` created.

2. **Run the test** against a release tag, or any accepted commit.

   ```sh
   scripts/upgrade-n1-n.sh --previous v1.4.0
   ```

   You should see two identification lines, then the `go test -v` output of `TestUpgradeN1N`:

   ```text
   N-1: v1.4.0 (<short commit>)
   N:   <short commit> plus the working tree
   ```

3. **Verify the result.** The run passed when `go test` ends with `--- PASS: TestUpgradeN1N` and `ok`, and the script exits 0. `--- SKIP` means the test did not receive both binaries and the database: run it through the script, not with `go test` alone.

If it fails:

| Message | What to do |
| --- | --- |
| `git ref <ref> is not available here (fetch the tag or commit first).` | Fetch the tag or commit, then rerun |
| `No released version in CHANGELOG.md and no --previous: name the N-1 git ref (a release tag or an accepted commit).` | Pass `--previous <ref>` |
| `build the console first: npm --prefix web ci && npm --prefix web run build` | Run step 1 |
| `PostgreSQL did not start` | The owned container did not pass `pg_isready` within 60 attempts, one second apart; check Docker, or set `GATEWAY_UPGRADE_DATABASE_URL` |
| `unknown argument: <arg>` | Use only `--previous <ref>`, `--keep` or `-h` |
| `--- FAIL: TestUpgradeN1N` | The test output names the step that broke, with the gateway's logs when a binary exited before ready (`exited before ready` or `not ready`) |

The inputs:

| Input | Meaning | Default |
| --- | --- | --- |
| `--previous <ref>` or `GATEWAY_UPGRADE_PREVIOUS_REF` | The N-1 git ref: a release tag or an accepted commit | The newest released version in `CHANGELOG.md` (tag `v<version>`); the script stops and asks for a ref when there is none |
| `GATEWAY_UPGRADE_DATABASE_URL` | A PostgreSQL server where the test may create and drop its own database | An owned `postgres:16.15-alpine` container (pinned by digest) on a random local port, removed with its volumes at the end (needs Docker) |
| `--keep` | Keep the temporary directory with both binaries | off |

The script exports the N-1 tree with `git archive` into a temporary directory and builds it there; it never checks anything out in your working tree. When the old tree has no console build, the current one is embedded: the test exercises the API, not the console. It then runs `go test -run '^TestUpgradeN1N$' ./internal/deploytest/`, which skips unless both binaries and the database are given.

## What it checks

1. **N-1 alone** creates the schema, saves a model override through the console API and serves inference with usage recorded.
2. **N joins** the same database while N-1 keeps serving, and applies its new migrations (the test fails if N applies none).
3. **N-1 keeps working** during the rollout: inference, reads of its configuration, and a console write (accepted, or refused cleanly with a status, never a crash).
4. **N reads** what N-1 wrote and writes itself. A write right after N-1's answers `409` until N's control refresh sees the newer configuration version, as for any two replicas.
5. **A restarted N-1 refuses** the newer schema at boot: it exits with an error that says the database has a migration newer than it supports, instead of serving.
6. **Nothing is lost:** one usage event per provider call from both binaries, the latest model override, and the audit rows of both writes.

The test owns its database (`upgrade_<random>`) and drops it at the end; the mock provider runs inside the test process. No provider is called.

## What it means for your rollout

- Keep N-1 replicas running while N migrates: they keep serving with the schema they know.
- Exception: the upgrade to v0.1.10 is not rolling. It drops the legacy quota account tables that v0.1.9 reads for budgeted requests, so stop every v0.1.9 replica before v0.1.10 migrates.
- Do not restart an N-1 replica after N migrated: it refuses to start. Roll back by restoring the database backup taken before the upgrade, or by running N again.
- Per-release rollback steps (flags and fields an older binary refuses) are in `RELEASED.md` in the source tree; turn off the new flags and remove the new fields before rolling back.

## Limits

- The test covers the default PostgreSQL profile and the API, not optional engines, the console or the Helm chart.
- An N-1 build needs the Go toolchain of that release and network access for its modules when they are not in the local module cache.
