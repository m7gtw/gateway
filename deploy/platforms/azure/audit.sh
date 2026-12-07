#!/bin/sh
# Lists what an m7gtw install still holds in an Azure subscription. Run it
# after terraform destroy: it prints every resource left and exits 1 when
# there is one, 0 when the subscription holds nothing of the install.
#
#   [NAME=m7gtw] sh audit.sh
#
# It only reads, in the subscription the Azure CLI is signed in to.
set -u
name=${NAME:-m7gtw}
command -v az >/dev/null 2>&1 || { echo "the Azure CLI (az) is not on PATH" >&2; exit 64; }

# Warnings go to a file: only what a listing prints counts as a resource.
errors=$(mktemp)
trap 'rm -f "$errors"' EXIT HUP INT TERM
left=0
check() { # check LABEL az-arguments...
  label=$1
  shift
  if ! found=$(az "$@" --output tsv 2>"$errors"); then
    found=$(cat "$errors")
    echo "FAIL  $label: could not list ($(printf '%s\n' "$found" | grep -m 1 .))"
    left=$((left + 1))
    return
  fi
  if [ -n "$found" ]; then
    echo "LEFT  $label:"
    printf '%s\n' "$found" | sed 's/^/        /'
    left=$((left + 1))
  else
    echo "gone  $label"
  fi
}

# The install is one resource group, plus the group Container Apps manages
# for the environment's infrastructure (its name starts with ME_).
check "resource group $name" group list --query "[?name=='$name'].name"
check "Container Apps infrastructure group of $name" group list --query "[?starts_with(name, 'ME_$name-environment')].name"
check "resources tagged or named after $name" resource list --query "[?resourceGroup=='$name'].id"
check "PostgreSQL server $name-db" postgres flexible-server list --query "[?name=='$name-db'].id"

if [ "$left" -eq 0 ]; then
  echo "Nothing of $name is left in the subscription."
  exit 0
fi
echo "$left kind(s) of resource are left or could not be checked."
exit 1
