#!/bin/sh
# PostgreSQL is mandatory. The root Kustomization applies one by
# default; an environment overlay that brings its own database deletes it.
# Both paths are rendered here, the overlay from outside the repository as an
# operator would keep it.
set -eu
cd "$(dirname "$0")/.."
root=$(pwd)
overlay=$(mktemp -d)
trap 'rm -rf "$overlay"' EXIT HUP INT TERM
# Kustomize takes only relative bases.
base=$(python3 -c 'import os,sys; print(os.path.relpath(os.path.realpath(sys.argv[1]), os.path.realpath(sys.argv[2])))' "$root" "$overlay")
default_render=$(kubectl kustomize .)
printf '%s\n' "$default_render" | grep -Eq '^kind: StatefulSet$' || { echo 'Default Kustomize lacks PostgreSQL' >&2; exit 1; }
printf '%s\n' "$default_render" | grep -Eq '^  name: gateway-postgres$' || { echo 'Default Kustomize lacks the gateway-postgres Service' >&2; exit 1; }
db_image=$(awk '/^[[:space:]]*image: postgres:/ {print $2; exit}' deploy/docker/compose.yaml)
printf '%s\n' "$default_render" | grep -Fq "image: $db_image" || { echo 'Kustomize PostgreSQL image differs from Compose' >&2; exit 1; }
cat >"$overlay/kustomization.yaml" <<YAML
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - $base
patches:
  - patch: |-
      \$patch: delete
      apiVersion: apps/v1
      kind: StatefulSet
      metadata: {name: gateway-postgres, namespace: m7gtw}
  - patch: |-
      \$patch: delete
      apiVersion: v1
      kind: Service
      metadata: {name: gateway-postgres, namespace: m7gtw}
YAML
external_render=$(kubectl kustomize "$overlay")
if printf '%s\n' "$external_render" | grep -Eq 'gateway-postgres|^kind: StatefulSet$'; then
  echo 'External-database overlay still renders PostgreSQL' >&2
  exit 1
fi
printf '%s\n' "$external_render" | grep -Eq '^kind: Deployment$' || { echo 'External-database overlay lost the gateway' >&2; exit 1; }
echo 'Kustomize database profiles verified'
