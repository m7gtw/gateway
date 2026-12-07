#!/bin/sh
# Lists what an m7gtw install still holds in a Google Cloud project. Run it
# after terraform destroy: it prints every resource left and exits 1 when
# there is one, 0 when the project holds nothing of the install.
#
#   PROJECT=<project ID> [REGION=us-central1] [NAME=m7gtw] sh audit.sh
#
# It only reads. The APIs terraform apply enabled stay enabled; they cost
# nothing by themselves.
set -u
project=${PROJECT:-}
region=${REGION:-us-central1}
name=${NAME:-m7gtw}
[ -n "$project" ] || { echo "Set PROJECT to the project ID, for example: PROJECT=my-project sh $0" >&2; exit 64; }
command -v gcloud >/dev/null 2>&1 || { echo "gcloud is not on PATH" >&2; exit 64; }

# Warnings go to a file: only what a listing prints counts as a resource.
errors=$(mktemp)
trap 'rm -f "$errors"' EXIT HUP INT TERM
left=0
check() { # check LABEL gcloud-arguments...
  label=$1
  shift
  if ! found=$(gcloud "$@" --quiet --project "$project" --format 'value(name)' 2>"$errors" </dev/null); then
    found=$(cat "$errors")
    # An API that is off holds no resource; anything else is a failed check.
    # --quiet keeps gcloud from offering to enable it.
    case $found in
      *"not enabled"*|*"has not been used"*|*"is disabled"*) found= ;;
      *) echo "FAIL  $label: could not list ($(printf '%s\n' "$found" | grep -m 1 .))"; left=$((left + 1)); return ;;
    esac
  fi
  if [ -n "$found" ]; then
    echo "LEFT  $label:"
    printf '%s\n' "$found" | sed 's/^/        /'
    left=$((left + 1))
  else
    echo "gone  $label"
  fi
}

check "Cloud Run service $name" run services list --region "$region" --filter "metadata.name=$name"
check "Cloud SQL instance $name-db" sql instances list --filter "name=$name-db"
check "Secret Manager secrets $name-*" secrets list --filter "name~/secrets/$name-"
check "Artifact Registry repository $name-ghcr" artifacts repositories list --location "$region" --filter "name~/repositories/$name-ghcr\$"
check "service account $name-gateway" iam service-accounts list --filter "email~^$name-gateway@"

if [ "$left" -eq 0 ]; then
  echo "Nothing of $name is left in $project."
  exit 0
fi
echo "$left kind(s) of resource are left or could not be checked."
exit 1
