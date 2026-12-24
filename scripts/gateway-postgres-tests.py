#!/usr/bin/env python3
"""Run the gateway's PostgreSQL test packages, in parallel parts.

The fast gate's Go round runs without a database, so every PostgreSQL test of
the gateway package skips there, and only the full gate ran them. Between two
full runs they rotted unseen: an assertion left behind by a rename, a read
racing an asynchronous writer and two windows that depended on the database's
clock agreeing with the gateway's. The fast gate now runs this step
inside its own owned fixture (scripts/with-test-services.py supplies
GATEWAY_TEST_DATABASE_URL).

The package's test binary is built once and its whole inventory is split
round robin into parallel parts, one process each. Every test clones its own
database from its process's migrated template (internal/testdatabase), so the
parts share the server and nothing else, and a part fails on its own. There is
no retry and no skipped part: a failure fails the step.

The Enterprise modules whose tests drive a whole gateway on PostgreSQL
(MODULE_PACKAGES, those tests were tests of the gateway package before)
run here too, each as one more part with its own test binary; without this
step they would skip in the fast gate, as the gateway's own did.

The money-path invariants of the store package (MONEY_TESTS: the quota
ledger against its model under seeded random operations and its drift
check, settlement from a measurement proof, idempotent settlement and usage
writes, reports that count every valuation state; with them the key
lifecycle against its model; with them the storage area's owners on
PostgreSQL, docs/contracts.md) run as one more part, by name. A name
missing from the package fails the step, so a renamed or deleted invariant
test never stops running unnoticed.

The analytics store's tests need a ClickHouse server too. The fixture
once ran none and nothing set GATEWAY_TEST_CLICKHOUSE_*, so every one of
them skipped here, in the full and release gates and in CI. The fixture now
runs one, the step refuses to start without its variables, and the
analytics-store package (STORE_PACKAGES) runs here as one more part, after
the parallel ones.
"""

import argparse
import json
import math
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile
import time

import deny_network

ROOT = Path(__file__).resolve().parent.parent
PACKAGE = "./internal/gateway"
MODULE_PACKAGES = ["./ee/sso", "./ee/evals", "./ee/topicsapi", "./ee/auditchain", "./ee/auditretention", "./ee/customroles",
                   "./ee/evalcomments", "./ee/evaluationmetrics", "./ee/guardrailpolicies", "./ee/mcpaudit",
                   "./ee/promptdelegations", "./ee/promptlabels", "./ee/requestreplay", "./ee/routeexperiments",
                   "./ee/scim", "./ee/teamconsole"]
MONEY_PACKAGE = "./internal/store"
MONEY_TESTS = (
    "TestQuotaLedgerConservedUnderRandomOperationsPostgres",
    "TestQuotaLedgerDriftIsDetectedPostgres",
    "TestQuotaLedgerCountsAChargeAfterAManualReleasePostgres",
    "TestModelPartsSurviveTheMeasurementProofPostgres",
    "TestMoneyReportsCountEveryValuationStatePostgres",
    "TestRevalueUsagePostgres",
    "TestEstimatedUsageSpendPostgres",
    "TestEstimatedValuationMigrationPostgres",
    "TestQuotaReservesAndSettlesEstimatedRatePostgres",
    "TestUsageRevaluationMigrationPostgres",
    "TestQuotaHierarchyConcurrentChildrenPostgres",
    "TestQuotaSettleTwicePostgres",
    "TestQuotaBackfillOffPeriodPostgres",
    "TestCustomerCeilingsConcurrentPostgres",
    "TestUsageRecordRetryIsIdempotentPostgres",
    # A cache saving is written beside the spend, once, and summed apart.
    "TestCacheHitSavingsMigrationPostgres",
    # The deferred writer retries execution audit records as it does usage.
    "TestExtensionExecutionRecordRetryIsIdempotentPostgres",
    "TestUsageWriteWideProducerAndNonfinitePostgres",
    "TestTokenCoverageNeverAboveAllCallsPostgres",
    "TestUsagePromptTokensSameOnEveryRoutePostgres",
    # The key lifecycle's model test, its regression for a retired prepared
    # credential, and the seed overrides it shares with the quota model test.
    "TestKeyLifecycleUnderRandomOperationsPostgres",
    "TestRetiredPreparedCredentialNeverActivatesPostgres",
    "TestPropertySeedOverrides",
    # The storage area's owners on PostgreSQL (docs/contracts.md: D5 and
    # the Storage section), so the fast gate runs them too.
    "TestMigrationsFreshUpgradeAndSecondRunPostgres",
    "TestMigrationRunnerRejectsUnsupportedHistory",
    "TestPendingMigrationsPostgresConcurrentUpgrade",
    "TestMigrationStepWaitsForLocksInBoundedAttempts",
    "TestStaleControlWriteIsRefusedPostgres",
    "TestAuditChainDetectsTamperingPostgres",
    "TestAuditChainDomainCutoverPostgres",
    "TestStorageBoundEndsAsUnavailablePostgres",
    "TestQueueClaimRaceDeliversOncePerLeasePostgres",
    "TestPostgresTLSActualSQLAndNoPlaintextFallback",
    "TestSQLRulesReadTheMigratedSchemaPostgres",
)
# Packages whose own tests need the fixture's PostgreSQL and ClickHouse
# (testservices.ClickHouse): every package whose tests call it runs in this
# step.
# They run after the parallel parts, not beside them: the analytics copy's
# first pass waits for every transaction older than its enable anywhere on
# the PostgreSQL server, so beside four busy gateway parts its tests wait on
# transactions they do not own; alone they take about a minute.
STORE_PACKAGES = ["./internal/clickhousestore"]
# Every package this step runs, in its order. scripts/gate_select.py reads
# the list: the changed gate runs the step only for the affected ones.
STEP_PACKAGES = [PACKAGE, *MODULE_PACKAGES, MONEY_PACKAGE, *STORE_PACKAGES]
MODULE = "github.com/m7gtw/gateway"
RUNNABLE = "^(Test|Example|Fuzz)"
DATABASE_ENV = "GATEWAY_TEST_DATABASE_URL"
# Without any of these the analytics-store tests would skip and the step
# would pass having proved nothing about them.
REQUIRED_ENV = (DATABASE_ENV, "GATEWAY_TEST_CLICKHOUSE_ADDRESS",
                "GATEWAY_TEST_CLICKHOUSE_USER", "GATEWAY_TEST_CLICKHOUSE_PASSWORD")
RESULT_LINE = re.compile(r"^(--- FAIL|FAIL|panic:|\s+\S+_test\.go:\d+:)")


class StepError(Exception):
    pass


def bounded_jobs(value):
    try:
        jobs = int(value)
    except ValueError:
        raise argparse.ArgumentTypeError("expected a whole number") from None
    if not 1 <= jobs <= 16:
        raise argparse.ArgumentTypeError("jobs must be between 1 and 16")
    return jobs


def timeout_minutes(value):
    if not re.fullmatch(r"[1-9][0-9]{0,2}m", value):
        raise argparse.ArgumentTypeError("timeout must be whole minutes, such as 20m")
    return value


def inventory(binary, package):
    result = subprocess.run([str(binary), "-test.list", RUNNABLE], cwd=ROOT / package,
                            text=True, capture_output=True)
    if result.returncode:
        raise StepError("the test inventory failed")
    names = result.stdout.splitlines()
    if not names or len(set(names)) != len(names) or any(not n.isidentifier() for n in names):
        raise StepError("empty, duplicate or invalid test inventory")
    return sorted(names)


# Seconds each gateway test took in one measured run (written by hand from
# go test -v; only the balance of the shards and parts depends on them). A
# test missing from the file counts as its unrecorded_seconds, under the
# empty name, which no test has.
TIMES = Path(__file__).resolve().with_name("gateway-postgres-times.json")


def load_times(path=TIMES):
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
        times = {str(name): float(seconds) for name, seconds in data["tests"].items()}
        times[""] = float(data.get("unrecorded_seconds", 0.1))
    except (OSError, ValueError, KeyError, TypeError, AttributeError):
        return {}
    # A zero, negative or non-finite time would pile tests into one bin and
    # leave others empty: such a file is not used, and the round robin stays.
    if not all(math.isfinite(seconds) and seconds > 0 for seconds in times.values()):
        return {}
    return times


def balanced(names, count, times):
    """names in count bins by recorded time, the longest first to the least
    loaded bin (ties to the lowest index): every name once, the same bins
    for the same inputs; each bin sorted."""
    default = times.get("", 0.1)
    bins, loads = [[] for _ in range(count)], [0.0] * count
    for name in sorted(names, key=lambda n: (-times.get(n, default), n)):
        target = min(range(count), key=lambda b: (loads[b], b))
        bins[target].append(name)
        loads[target] += times.get(name, default)
    return [sorted(b) for b in bins]


def split(names, jobs, times=None):
    """At most jobs parts, none empty: every name once; balanced by recorded
    time when there is one, round robin otherwise."""
    jobs = min(jobs, len(names))
    if times:
        return balanced(names, jobs, times)
    return [names[i::jobs] for i in range(jobs)]


def shard_spec(value):
    """K/N: the K-th of N parallel CI jobs, 1 <= K <= N <= 16."""
    match = re.fullmatch(r"([1-9][0-9]?)/([1-9][0-9]?)", value)
    if not match or int(match.group(1)) > int(match.group(2)) or int(match.group(2)) > 16:
        raise argparse.ArgumentTypeError("shard must be K/N with 1 <= K <= N <= 16, such as 2/4")
    return int(match.group(1)), int(match.group(2))


def shard_packages(packages, shard):
    """The packages one shard builds, in the step's order: the gateway
    package (each shard runs a share of its tests, shard_names) and every
    N-th of the others from the K-th."""
    index, count = shard
    others = [p for p in packages if p != PACKAGE]
    mine = {p for position, p in enumerate(others) if position % count == index - 1}
    return [p for p in packages if p == PACKAGE or p in mine]


def shard_names(names, shard, times=None):
    """A shard's share of the gateway package's tests: its bin of the
    recorded-time balance, or every N-th name of the sorted inventory from
    the K-th without one."""
    index, count = shard
    if times:
        return balanced(names, count, times)[index - 1]
    return names[index - 1::count]


def selected_packages(path):
    """The step's packages a scripts/gate_select.py plan selects, in the
    step's order; every one for "all"."""
    try:
        selection = json.loads(Path(path).read_text(encoding="utf-8"))["go_postgres"]
    except (OSError, ValueError, KeyError, TypeError) as error:
        raise StepError(f"unreadable selection plan {path}: {error}") from None
    if selection == "all":
        return list(STEP_PACKAGES)
    if not isinstance(selection, list) or not all(isinstance(p, str) for p in selection):
        raise StepError(f"invalid go_postgres list in {path}")
    chosen = [p for p in STEP_PACKAGES if MODULE + p[1:] in selection]
    if not chosen:
        raise StepError(f"the selection plan {path} names none of this step's packages")
    return chosen


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--jobs", type=bounded_jobs, default=min(4, os.cpu_count() or 1),
                        help="parallel parts (default: 4, or fewer CPUs)")
    parser.add_argument("--timeout", type=timeout_minutes, default="20m", help="per part")
    # The hermetic gate passes it: every part runs through cmd/denynet,
    # proven first on this host with the fixture's services reachable
    # (scripts/deny_network.py).
    parser.add_argument("--deny-network", action="store_true",
                        help="run every part with outbound network denied, loopback and the owned services excepted")
    # A selection plan (scripts/gate_select.py): only the packages it names.
    parser.add_argument("--plan", help="run only the go_postgres packages of this selection plan (JSON)")
    # The public CI: one of N parallel jobs (the fast gate's GATEWAY_GATE_SHARD).
    parser.add_argument("--shard", type=shard_spec, metavar="K/N",
                        help="run only the K-th of N shares of the step (CI)")
    args = parser.parse_args(argv)
    if args.plan and args.shard:
        print("gateway PostgreSQL tests: a selection plan and a shard do not combine", file=sys.stderr)
        return 2
    missing = [name for name in REQUIRED_ENV if not os.environ.get(name)]
    if missing:
        # Without the database every PostgreSQL test would skip, and without
        # ClickHouse every analytics-store test: the step would pass having
        # proved nothing about them.
        print(f"gateway PostgreSQL tests: {', '.join(missing)} is not set; run through scripts/with-test-services.py",
              file=sys.stderr)
        return 2
    children = []

    def stop(signum, _frame):
        for child in children:
            if child.poll() is None:
                child.terminate()
        raise SystemExit(128 + signum)

    try:
        packages = selected_packages(args.plan) if args.plan else list(STEP_PACKAGES)
    except StepError as error:
        print(f"gateway PostgreSQL tests: {error}", file=sys.stderr)
        return 1
    if args.plan:
        print(f"gateway PostgreSQL tests: selected {', '.join(packages)}", flush=True)
    if args.shard:
        packages = shard_packages(packages, args.shard)
        print(f"gateway PostgreSQL tests: shard {args.shard[0]}/{args.shard[1]}: a share of {PACKAGE}'s tests"
              f"{' and ' + ', '.join(p for p in packages if p != PACKAGE) if len(packages) > 1 else ''}", flush=True)
    for signum in (signal.SIGINT, signal.SIGTERM):
        signal.signal(signum, stop)
    times = load_times()
    with tempfile.TemporaryDirectory(prefix="gateway-postgres-") as scratch:
        scratch = Path(scratch)
        # One part is (package, test binary, names): the gateway package in
        # args.jobs parts, then each module package whole, then the store's
        # money-path tests; the store packages' parts start once the others
        # have ended.
        parts = []
        wrapper = []
        try:
            if args.deny_network:
                wrapper = [deny_network.prepare(scratch)]
            for index, package in enumerate(packages):
                binary = scratch / f"package-{index}.test"
                if subprocess.run(["go", "test", "-c", "-o", str(binary), package], cwd=ROOT).returncode:
                    raise StepError(f"the test binary of {package} did not build")
                names = inventory(binary, package)
                if package == MONEY_PACKAGE:
                    missing = sorted(set(MONEY_TESTS) - set(names))
                    if missing:
                        raise StepError("money-path tests missing from " + package + ": " + ", ".join(missing))
                    names = sorted(MONEY_TESTS)
                if package == PACKAGE and args.shard:
                    names = shard_names(names, args.shard, times)
                    if not names:
                        raise StepError(f"shard {args.shard[0]}/{args.shard[1]} has none of {PACKAGE}'s tests to run")
                for part in split(names, args.jobs, times) if package == PACKAGE else [names]:
                    parts.append((package, binary, part))
        except (StepError, deny_network.DenialError, OSError) as error:
            print(f"gateway PostgreSQL tests: {error}", file=sys.stderr)
            return 1
        total = sum(len(part) for _, _, part in parts)
        later = sum(1 for package, _, _ in parts if package in STORE_PACKAGES)
        print(f"gateway PostgreSQL tests: {total} runnable functions in {len(parts) - later} parallel parts, then {later}", flush=True)
        started = time.monotonic()
        failed = []
        for wave in (False, True):
            wave_parts = [(i, part) for i, part in enumerate(parts, 1) if (part[0] in STORE_PACKAGES) == wave]
            running = []
            for index, (package, binary, part) in wave_parts:
                log = (scratch / f"part-{index}.log").open("w")
                pattern = "^(" + "|".join(re.escape(n) for n in part) + ")$"
                child = subprocess.Popen(
                    [*wrapper, str(binary), "-test.count=1", f"-test.timeout={args.timeout}", "-test.run", pattern],
                    cwd=ROOT / package, stdout=log, stderr=subprocess.STDOUT)
                children.append(child)
                running.append((index, child, log))
            for index, child, log in running:
                status = child.wait()
                log.close()
                elapsed = time.monotonic() - started
                print(f"gateway PostgreSQL tests: part {index}/{len(parts)} {'ok' if status == 0 else 'FAILED'} ({parts[index - 1][0]}, {len(parts[index - 1][2])} functions, {elapsed:.0f}s)", flush=True)
                if status:
                    failed.append(index)
        for index in failed:
            lines = (scratch / f"part-{index}.log").read_text(errors="replace").splitlines()
            print(f"--- part {index}: failures", flush=True)
            timed_out = False
            for line in lines:
                if RESULT_LINE.match(line):
                    print(line)
                    timed_out = line.startswith("panic: test timed out")
                elif timed_out and line.strip():
                    # The timeout's "running tests:" block names the test
                    # that hung; the goroutine dump after it is longer than
                    # the last lines below, which then never reach it.
                    print(line)
                else:
                    timed_out = False
            print(f"--- part {index}: last 60 lines", flush=True)
            print("\n".join(lines[-60:]), flush=True)
        return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
