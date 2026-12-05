terraform {
  # Tested with Terraform 1.15. 1.5 is the oldest release that reads every
  # construct used here.
  required_version = ">= 1.5.0"

  # Exact versions, so every download of this folder installs the same code.
  # .terraform.lock.hcl pins their checksums for Linux, macOS and Windows.
  required_providers {
    kubernetes = {
      source  = "hashicorp/kubernetes"
      version = "3.5.0"
    }
    helm = {
      source  = "hashicorp/helm"
      version = "3.3.0"
    }
    random = {
      source  = "hashicorp/random"
      version = "3.9.1"
    }
    # Runs port-forward.sh at plan time to see whether the forward still runs.
    external = {
      source  = "hashicorp/external"
      version = "2.4.2"
    }
  }
}

provider "kubernetes" {
  config_path    = local.kubeconfig_path
  config_context = local.kube_context
}

provider "helm" {
  kubernetes = {
    config_path    = local.kubeconfig_path
    config_context = local.kube_context
  }
}
