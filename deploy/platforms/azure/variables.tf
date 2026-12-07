variable "subscription_id" {
  description = "The Azure subscription ID that receives the resource group (az account show --query id -o tsv)."
  type        = string
}

variable "location" {
  description = "The Azure region. Some subscriptions cannot create PostgreSQL in every region: see the README."
  type        = string
  default     = "eastus2"
}

variable "name" {
  description = "The prefix of every resource name and the name of the resource group. The database server's name is global to Azure: change this when the name is taken."
  type        = string
  default     = "m7gtw"

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,20}$", var.name))
    error_message = "name is 2 to 21 lowercase letters, digits and hyphens, starting with a letter."
  }
}

variable "gateway_version" {
  description = "The released version of ghcr.io/m7gtw/gateway to run. Never a moving tag."
  type        = string
  default     = "0.1.0"
}

variable "platform_env_file" {
  description = "The platform.env that deploy/platforms/generate-secrets.sh wrote: the three token hashes and the two keys."
  type        = string
  default     = "m7gtw-secrets/platform.env"
}

variable "openai_api_key" {
  description = "Your OpenAI key. Leave the default to add providers in the console later."
  type        = string
  default     = "unset"
  sensitive   = true
}

variable "database_sku" {
  description = "The PostgreSQL Flexible Server SKU. B_Standard_B1ms is the smallest (burstable, 1 vCPU, 2 GiB)."
  type        = string
  default     = "B_Standard_B1ms"
}

variable "database_storage_mb" {
  description = "The database storage in MB. 32768 is the minimum."
  type        = number
  default     = 32768
}

variable "min_replicas" {
  description = "Replicas kept running. 0 lets Container Apps stop the gateway when idle (the next request waits for a start); 1 keeps it running and is billed all the time."
  type        = number
  default     = 0
}
