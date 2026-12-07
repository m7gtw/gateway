terraform {
  # Tested with Terraform 1.15. 1.5 is the oldest release that reads every
  # construct used here.
  required_version = ">= 1.5.0"

  # Exact versions, so every download of this folder installs the same code.
  # .terraform.lock.hcl pins their checksums.
  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "8.12.0"
    }
    random = {
      source  = "hashicorp/random"
      version = "3.9.1"
    }
  }
}

provider "google" {
  project = var.project
  region  = var.region
}
