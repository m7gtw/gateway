variable "region" {
  description = "The AWS region of the service and the database."
  type        = string
  default     = "us-east-1"
}

variable "name" {
  description = "The prefix of every resource name. Change it to keep two installs in one account and region."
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
  default     = "0.1.7"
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

variable "database_instance_class" {
  description = "The RDS instance class. db.t4g.micro is the smallest (2 vCPU burstable, 1 GiB)."
  type        = string
  default     = "db.t4g.micro"
}

variable "database_storage_gb" {
  description = "The database storage in GB. 20 is the minimum."
  type        = number
  default     = 20
}

variable "database_backup_days" {
  description = "Days of automated backups kept. 0 turns them off."
  type        = number
  default     = 7
}

variable "deletion_protection" {
  description = "Refuse to delete the database, and keep a final snapshot when it is deleted. Set it to false and apply before terraform destroy."
  type        = bool
  default     = true
}

variable "certificate_arn" {
  description = "The ARN of your own certificate in AWS Certificate Manager, in this region. When set, a public load balancer serves HTTPS with it and CloudFront is not created, so a model call may stay silent for idle_timeout_seconds instead of 60 seconds. Empty: the address and certificate come from CloudFront."
  type        = string
  default     = ""

  validation {
    condition     = var.certificate_arn == "" || can(regex("^arn:aws[a-z-]*:acm:[a-z0-9-]+:[0-9]{12}:certificate/[0-9a-f-]+$", var.certificate_arn))
    error_message = "certificate_arn is an AWS Certificate Manager ARN, like arn:aws:acm:us-east-1:123456789012:certificate/..., or empty."
  }
}

variable "domain" {
  description = "With certificate_arn: the name the certificate covers, which you point at the load_balancer_dns_name output. It only changes the address this folder prints."
  type        = string
  default     = ""
}

variable "idle_timeout_seconds" {
  description = "How long the load balancer keeps a silent connection open. With certificate_arn this is the limit of a model call that sends nothing; behind CloudFront, response_timeout_seconds is reached first. The gateway keeps idle connections 30 seconds longer (server.idle_timeout, at most 30 minutes), so the load balancer always closes first."
  type        = number
  default     = 300

  validation {
    condition     = var.idle_timeout_seconds >= 1 && var.idle_timeout_seconds <= 1770
    error_message = "idle_timeout_seconds is 1 to 1770: the gateway's idle timeout, 30 seconds longer, is at most 30 minutes."
  }
}

variable "response_timeout_seconds" {
  description = "Without certificate_arn: how long CloudFront waits for the gateway's first byte, and between bytes of a streamed answer, before it answers 504. CloudFront accepts 1 to 60; a longer wait needs a quota increase from AWS first."
  type        = number
  default     = 60
}
