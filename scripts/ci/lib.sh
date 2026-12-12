# Sourced first by every job script of scripts/ci/ (docs/ci.md). It moves to
# the repository root, stops at the first failing command and refuses to run
# on a development machine: a job runs on a GitHub-hosted runner or in the
# isolated runner (scripts/sandbox.py, which sets CI_SANDBOX and mounts its
# harness), never on macOS (AGENTS.md rule 15). uname and the harness are
# named by absolute path, so no variable or PATH entry stands in for them.
set -eu
ci_self=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)/$(basename -- "$0")
cd "$(dirname "$ci_self")/../.."
if [ "$(/usr/bin/uname -s)" = Darwin ] || { [ "${GITHUB_ACTIONS:-}" != true ] \
    && ! { [ "${CI_SANDBOX:-}" = 1 ] && [ -f /harness/runner.sh ]; }; }; then
  echo "$0: refused on this machine: a CI job runs on GitHub Actions or in the isolated runner (scripts/sandbox.py run -- sh $0)" >&2
  exit 2
fi
tools="${SECURITY_TOOLS:-$HOME/.cache/m7gtw-tooling/bin}"
# The locked OpenAPI environment's conventional home (the isolated runner's
# image has it there; the workflow exports the variable).
if [ -z "${OPENAPI_PYTHON:-}" ] && [ -x "$HOME/.cache/m7gtw-tooling/openapi/bin/python" ]; then
  OPENAPI_PYTHON="$HOME/.cache/m7gtw-tooling/openapi/bin/python"
fi
# The security analyses run with GOTOOLCHAIN=local, so they see the standard
# library of the Go on PATH: an older one than go.mod's toolchain would report
# its fixed vulnerabilities instead of saying which Go is missing.
ci_go_toolchain() {
  GOTOOLCHAIN=local python3 -I -c 'import re, subprocess, sys
want = re.search(r"^toolchain go([0-9.]+)$", open("go.mod").read(), re.M)
have = subprocess.run(["go", "env", "GOVERSION"], capture_output=True, text=True, check=True).stdout.strip().removeprefix("go")
key = lambda v: [int(x) for x in re.findall(r"[0-9]+", v)]
if want and key(have) < key(want[1]):
    sys.exit("Go " + have + " is older than the go.mod toolchain " + want[1] + "; put Go " + want[1] + " or newer first on PATH")'
}
# The console build: every Go package that embeds it (package web) and every
# browser spec needs web/dist. The workflow installs the dependencies; the
# isolated runner's fetch phase does. With GATEWAY_CONTENT_MTIMES=1 (the
# workflow's Go jobs) every file's time then comes from its content, so Go's
# test-result cache, restored from the run of main that seeded it, serves a
# package whose inputs did not change (scripts/normalize-mtimes.py).
ci_console() {
  [ -d web/node_modules ] || npm --prefix web ci --ignore-scripts --no-audit --no-fund
  npm --prefix web run build
  if [ "${GATEWAY_CONTENT_MTIMES:-}" = 1 ]; then
    python3 scripts/normalize-mtimes.py
  fi
}
# ci_services MODE "$@": run this script again, once, under the owned runner
# (scripts/with-test-services.py): mode "release" starts PostgreSQL, Redis,
# Memcached and ClickHouse for it and removes them at the end; mode "fast"
# starts none. Both refuse a shared endpoint or a paid provider opt-in in the
# environment.
ci_services() {
  ci_mode=$1
  shift
  [ -z "${GATEWAY_GATE_RUNNER:-}" ] || return 0
  exec python3 scripts/with-test-services.py --gate-mode "$ci_mode" --command-timeout-seconds 3600 -- sh "$ci_self" "$@"
}
# try COMMAND...: run it and go on after a failure, so one run of a job of
# independent checks lists every failure; ci_verdict then fails the job.
ci_failed=
try() {
  echo "ci: $*"
  if ! "$@"; then
    echo "ci: FAILED: $*" >&2
    ci_failed="$ci_failed
  $*"
  fi
}
ci_verdict() {
  [ -z "$ci_failed" ] || { echo "ci: failed:$ci_failed" >&2; exit 1; }
}
