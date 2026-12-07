terraform {
  # Tested with Terraform 1.15. 1.5 is the oldest release that reads every
  # construct used here.
  required_version = ">= 1.5.0"

  # Exact versions, so every download of this folder installs the same code.
  # .terraform.lock.hcl pins their checksums.
  required_providers {
    azurerm = {
      source  = "hashicorp/azurerm"
      version = "5.16.0"
    }
    random = {
      source  = "hashicorp/random"
      version = "3.9.1"
    }
  }
}

provider "azurerm" {
  features {}
  subscription_id = var.subscription_id
  # Only the four resource providers this folder uses are registered on the
  # subscription; a registration is free and destroy leaves it in place.
  resource_provider_registrations = "none"
  resource_providers_to_register = [
    "Microsoft.App",
    "Microsoft.DBforPostgreSQL",
    "Microsoft.Network",
    "Microsoft.OperationalInsights",
  ]
}
