variable "project" {
  description = "The Google Cloud project ID that receives every resource."
  type        = string
}

variable "region" {
  description = "The region of the Cloud Run service, the Cloud SQL instance and the image repository."
  type        = string
  default     = "us-central1"
}

variable "name" {
  description = "The prefix of every resource name. Change it to keep two installs in one project."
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
  default     = "0.1.5"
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

variable "database_tier" {
  description = "The Cloud SQL machine tier. db-f1-micro is the smallest (shared core); it has no availability SLA."
  type        = string
  default     = "db-f1-micro"
}

variable "database_disk_gb" {
  description = "The Cloud SQL disk size in GB. 10 is the minimum; the disk grows by itself when it fills."
  type        = number
  default     = 10
}

variable "database_backups" {
  description = "Daily automated backups of the database."
  type        = bool
  default     = true
}

variable "deletion_protection" {
  description = "Refuse to delete the database. Set it to false and apply before terraform destroy."
  type        = bool
  default     = true
}

variable "min_instances" {
  description = "Instances kept running. 0 lets Cloud Run stop the gateway when idle (the next request waits for a start); 1 keeps it warm and is billed all the time."
  type        = number
  default     = 0
}
