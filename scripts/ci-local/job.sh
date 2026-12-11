#!/bin/bash
# One job of the public CI workflow in the isolated runner (scripts/sandbox.py
# job, which scripts/ci-local.sh calls): the steps of
# .github/workflows/ci.yml for that job, in the same order, on a fresh
# clone of the commit at /src.
#
#   job.sh hygiene|JOB      JOB: a job of the workflow's stage matrix
#                           (static, unit, go-1, postgres-2, ...)
#
# Where each workflow step runs here: the tools it installs are in the image
# (scripts/ci-local/Dockerfile, the same installers and locks); the
# dependencies were fetched in phase one through the allowlist
# (scripts/ci-local/fetch.sh); the test service images are pulled, and the
# services started on this container's loopback, by the launcher. This job
# has no network.
#
# CI_LOCAL_MODE=cached mirrors a pull request run (cache volumes, gate
# records reused); clean mirrors a push run, which reads nothing an earlier
# run left (the launcher gives it fresh volumes).
set -euo pipefail
job=${1:?usage: job.sh hygiene or a job of the stage matrix}
step() { printf '\nci-local [%s]: %s\n' "$job" "$*"; }

step 'checkout (a fresh clone of the commit at /src: tracked files only, no build output, no ignored folder)'
cd /src
RUNNER_TEMP=$(mktemp -d /tmp/runner.XXXXXX)
export RUNNER_TEMP

want_go=$(sed -n 's/^toolchain go//p' go.mod)
have_go=$(go env GOVERSION | sed 's/^go//')
want_node=$(sed -n 's/^FROM .*node:\([0-9][0-9.]*\)-alpine@sha256:.*/\1/p' Dockerfile)
have_node=$(node --version | sed 's/^v//')
if [ "$want_go" != "$have_go" ] || [ "$want_node" != "$have_node" ]; then
  echo "ci-local: the image has Go $have_go and Node $have_node; the tree wants Go $want_go and Node $want_node. Move the pins in scripts/ci-local/Dockerfile (scripts/test_ci_local.py checks them)." >&2
  exit 2
fi

tooling=$HOME/.cache/m7gtw-tooling

if [ "$job" = hygiene ]; then
  step 'pinned gitleaks and actionlint (in the image)'
  step 'secret scan (history, index and working tree)'
  python3 scripts/security_secrets.py --tool "$tooling/hygiene-bin/gitleaks"
  step 'public tree rules'
  python3 scripts/check-public-tree.py
  step 'no local gate'
  python3 scripts/test_check_no_local_gate.py
  python3 scripts/check-no-local-gate.py
  step 'one release version everywhere'
  python3 scripts/test_check_release_version.py
  python3 -I scripts/check-release-version.py
  step 'no job runs only on main'
  python3 scripts/test_check_main_only_jobs.py
  python3 scripts/check-main-only-jobs.py
  step 'no tracked build output'
  python3 scripts/check-tracked-artifacts.py
  step 'actionlint'
  "$tooling/hygiene-bin/actionlint" -no-color -shellcheck= -pyflakes= .github/workflows/*.yml
  step 'passed'
  exit 0
fi

# The job's stage and shard, from the workflow's own matrix.
entry=$(grep -E "^ +- \{job: $job, stage: " .github/workflows/ci.yml || true)
if [ -z "$entry" ]; then
  echo "ci-local: no job $job in the stage matrix of .github/workflows/ci.yml" >&2
  exit 2
fi
stage=$(printf '%s\n' "$entry" | sed -E 's/.*stage: ([a-z-]+),.*/\1/')
shard=$(printf '%s\n' "$entry" | sed -E 's/.*shard: "?([0-9/]*)"?,.*/\1/')

step 'pinned helm and kubectl, the locked OpenAPI environment, the security tools (in the image)'
export OPENAPI_PYTHON=$tooling/openapi/bin/python
step 'dependencies, the documentation site and the landing included (fetched in phase one; the gate never downloads)'

if [ "$stage" = postgres ]; then
  step 'test services (pinned by digest, on this container loopback, started by the launcher)'
  [ -n "${GATEWAY_TEST_SERVICES_FILE:-}" ] || { echo 'ci-local: the PostgreSQL stage needs the services the launcher starts' >&2; exit 2; }
fi

step 'unprivileged user namespaces'
if ! unshare --net --map-root-user true; then
  echo 'ci-local: this container cannot create a user and network namespace (the Go tests run in one, cmd/denynet); the launcher runs it with scripts/ci-local/seccomp.json' >&2
  exit 2
fi

step "scripts/quality-gate.sh public (stage $stage${shard:+, shard $shard})"
mkdir -p "$RUNNER_TEMP/go-coverage"
export GATEWAY_GO_COVERAGE_DIR=$RUNNER_TEMP/go-coverage/profiles
# The base the ratchets compare with. The workflow names the pull request's
# base; here it is the commit's parent, since the integration squashes a
# change into one commit (a root commit has none, and the checks say so).
GATEWAY_PARITY_BASE_REF=$(git rev-parse --verify -q 'HEAD^{commit}^' || true)
export GATEWAY_PARITY_BASE_REF
# Every file's time from its content after the console build, as the
# workflow sets it, so Go's test cache in the cache volume serves what did
# not change.
export GATEWAY_GATE_CONTENT_MTIMES=1
GATEWAY_GATE_STAGES=$stage GATEWAY_GATE_SHARD=$shard scripts/quality-gate.sh public
step 'passed'
