#!/bin/sh
# Installs m7gtw on a Kubernetes cluster you already have on Google Cloud, AWS
# or Azure, from that cloud's Cloud Shell, with the Terraform module of
# deploy/terraform/local (the Helm chart with its bundled PostgreSQL).
#
#   CLUSTER=my-cluster LOCATION=us-central1 sh deploy/platforms/cloud-shell/install.sh gcp
#   CLUSTER=my-cluster REGION=us-east-1     sh deploy/platforms/cloud-shell/install.sh aws
#   CLUSTER=my-cluster RESOURCE_GROUP=my-rg sh deploy/platforms/cloud-shell/install.sh azure
#
# It creates no cloud resource and no cluster: it reads the cluster's
# credentials into a kubeconfig of its own and runs `terraform apply`, which
# shows the plan and asks before changing anything. The gateway is not exposed
# to the internet; you reach it through a port-forward.
#
# Environment: CLUSTER (required); LOCATION (gcp: region or zone), REGION
# (aws), RESOURCE_GROUP (azure); OPENAI_API_KEY (optional).
set -eu
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
module=$(CDPATH= cd -- "$here/../../terraform/local" && pwd)
cloud=${1:-}
cluster=${CLUSTER:-}
kubeconfig=$HOME/.m7gtw-cloud-shell.kubeconfig

usage() {
  sed -n '2,9p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
}
need() {
  command -v "$1" >/dev/null 2>&1 || { echo "$1 is not on PATH. $2" >&2; exit 2; }
}
required() { # name value
  [ -n "$2" ] || { echo "Set $1. See the first lines of $0." >&2; exit 2; }
}

case "$cloud" in gcp|aws|azure) ;; *) usage ;; esac
required CLUSTER "$cluster"
need kubectl "Cloud Shell ships it; elsewhere see https://kubernetes.io/docs/tasks/tools/"
need terraform "Google Cloud Shell and Azure Cloud Shell ship it; on AWS CloudShell install it first: https://developer.hashicorp.com/terraform/install"

# The credentials go to a kubeconfig of their own, never to ~/.kube/config.
export KUBECONFIG="$kubeconfig"
case "$cloud" in
  gcp)
    required LOCATION "${LOCATION:-}"
    need gcloud "Run this in Google Cloud Shell."
    gcloud container clusters get-credentials "$cluster" --location "$LOCATION"
    ;;
  aws)
    required REGION "${REGION:-}"
    need aws "Run this in AWS CloudShell."
    aws eks update-kubeconfig --name "$cluster" --region "$REGION" --kubeconfig "$kubeconfig"
    ;;
  azure)
    required RESOURCE_GROUP "${RESOURCE_GROUP:-}"
    need az "Run this in Azure Cloud Shell."
    az aks get-credentials --name "$cluster" --resource-group "$RESOURCE_GROUP" --file "$kubeconfig" --overwrite-existing
    ;;
esac
chmod 600 "$kubeconfig"

cat <<EOF

Terraform keeps its state in $module/terraform.tfstate.
  - The state holds the administrator token, the client token and the database
    password in clear text. Anyone who can read this Cloud Shell home can read them.
  - It is the only record of what was installed: without it, terraform destroy
    removes nothing. A Cloud Shell home is not a backup: Google deletes it after
    120 days without use, AWS after 120 days, and an Azure session without a
    storage account loses it when the session ends.
  - For anything you keep, move the state to a remote backend you control
    (a bucket with encryption and access limited to operators) before applying.

EOF

if [ -n "${OPENAI_API_KEY:-}" ]; then
  export TF_VAR_openai_api_key="$OPENAI_API_KEY"
fi
terraform -chdir="$module" init -input=false
# No port-forward managed by Terraform: a Cloud Shell session ends, and the
# forward with it. Start it yourself, as printed below.
terraform -chdir="$module" apply -var "kubeconfig_path=$kubeconfig" -var expose=none

cat <<EOF

m7gtw is installed. In this shell:
  $(terraform -chdir="$module" output -raw port_forward_command)
then open the port it prints (Google Cloud Shell: Web Preview on that port).
  Administrator token:  terraform -chdir=$module output -raw admin_token
  Remove everything:    terraform -chdir=$module destroy -var kubeconfig_path=$kubeconfig -var expose=none
EOF
