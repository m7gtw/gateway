terraform {
  # Tested with Terraform 1.15. 1.5 is the oldest release that reads every
  # construct used here.
  required_version = ">= 1.5.0"

  # Exact versions, so every download of this folder installs the same code.
  # .terraform.lock.hcl pins their checksums.
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "6.75.0"
    }
    random = {
      source  = "hashicorp/random"
      version = "3.9.1"
    }
  }
}

provider "aws" {
  region = var.region
  default_tags {
    tags = {
      app = var.name
    }
  }
}
