#!/bin/sh
# Phase one of a sandbox run (scripts/sandbox.py): the dependencies the tree
# locks, on an internal network whose only way out is the allowlist proxy
# (the Go module proxy, its checksum database, the npm registry). No
# repository code runs here: `go mod download` builds nothing and npm runs
# no install script (--ignore-scripts, the defence against install-script
# worms). A project whose lock and Node did not change since its packages
# were installed is not installed again (sync mode keeps node_modules, as a
# checkout does).
set -eu
cd "${SANDBOX_SOURCE:-/src}"
started=$(date +%s)
go mod download
echo "fetch: Go modules in $(( $(date +%s) - started )) s"
# A project's .npmrc may set only these keys: a registry, a script shell or
# any other setting the tree chose could reach a host the proxy allows or
# run a program during the install.
npmrc_allowed="save-exact ignore-scripts engine-strict fund audit"
for project in ${SANDBOX_NPM_PROJECTS:-web}; do
  [ -f "$project/package-lock.json" ] || continue
  if [ -f "$project/.npmrc" ]; then
    for key in $(sed -n 's/^[[:space:]]*\([^#;=[:space:]][^=[:space:]]*\)[[:space:]]*=.*/\1/p' "$project/.npmrc"); do
      case " $npmrc_allowed " in *" $key "*) ;; *) echo "fetch: $project/.npmrc sets $key, which the fetch phase refuses" >&2; exit 1 ;; esac
    done
    if grep -vEq '^[[:space:]]*([#;].*)?$|^[[:space:]]*[A-Za-z-]+[[:space:]]*=' "$project/.npmrc"; then
      echo "fetch: $project/.npmrc holds a line the fetch phase cannot read" >&2
      exit 1
    fi
  fi
  stamp="$project/node_modules/.sandbox-lock"
  want="$(sha256sum "$project/package-lock.json" | cut -d' ' -f1) $(node --version) $(uname -m)"
  if [ -f "$stamp" ] && [ "$(cat "$stamp")" = "$want" ]; then
    echo "fetch: $project/node_modules is current"
    continue
  fi
  started=$(date +%s)
  npm --prefix "$project" ci --ignore-scripts --userconfig=/dev/null --prefer-offline --no-audit --no-fund --loglevel=error
  printf '%s\n' "$want" > "$stamp"
  echo "fetch: $project installed in $(( $(date +%s) - started )) s"
done
