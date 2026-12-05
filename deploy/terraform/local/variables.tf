# Every variable has a default: `terraform apply` with none set installs a
# working gateway in the current kubeconfig context.

variable "kubeconfig_path" {
  description = "Path of the kubeconfig file. Terraform does not read KUBECONFIG: pass its value here when you use it."
  type        = string
  default     = "~/.kube/config"
}

variable "kube_context" {
  description = "kubeconfig context to install into. Empty: the file's current context (kubectl config current-context)."
  type        = string
  default     = ""
}

variable "namespace" {
  description = "Namespace of the gateway, its PostgreSQL and its Secret."
  type        = string
  default     = "m7gtw"
}

variable "create_namespace" {
  description = "Create the namespace and delete it on destroy, which also removes the database volume. false: use an existing namespace; the database volume then stays after destroy."
  type        = bool
  default     = true
}

variable "release_name" {
  description = "Helm release name. The gateway Deployment and Service are named <release_name>-gateway."
  type        = string
  default     = "gateway"
}

variable "image_repository" {
  description = "Gateway image repository. A local build is gateway (tag local), loaded into the cluster."
  type        = string
  default     = "ghcr.io/m7gtw/gateway"
}

variable "image_tag" {
  description = "Gateway image tag: the release version, without a leading v."
  type        = string
  default     = "0.0.1"
}

variable "image_digest" {
  description = "Image digest (sha256:...). When set it takes precedence over the tag; RELEASED.md records the digest of every release."
  type        = string
  default     = ""
}

variable "chart_repository" {
  description = "Helm chart repository (an oci:// address). Empty: chart is a local path, such as the chart folder of a source checkout."
  type        = string
  default     = "oci://ghcr.io/m7gtw/charts"
}

variable "chart" {
  description = "Chart name in chart_repository, or a local chart path when chart_repository is empty."
  type        = string
  default     = "gateway"
}

variable "chart_version" {
  description = "Chart version in chart_repository. Ignored for a local chart path."
  type        = string
  default     = "0.0.1"
}

variable "secret_name" {
  description = "Name of the Kubernetes Secret this module writes and the chart reads (gateway.existingSecret)."
  type        = string
  default     = "gateway-secrets"
}

variable "openai_api_key" {
  description = "OpenAI API key for the example model chat-default. Set it with the TF_VAR_openai_api_key environment variable. Empty: a placeholder, and everything but the call to OpenAI works."
  type        = string
  default     = ""
  sensitive   = true
}

variable "expose" {
  description = "How this machine reaches the gateway. port-forward: apply starts a kubectl port-forward on local_port and keeps it running (macOS and Linux). nodeport: a NodePort Service on node_port. loadbalancer: a LoadBalancer Service on load_balancer_port. none: nothing; run the port_forward_command output yourself."
  type        = string
  default     = "port-forward"

  validation {
    condition     = contains(["port-forward", "nodeport", "loadbalancer", "none"], var.expose)
    error_message = "expose must be port-forward, nodeport, loadbalancer or none."
  }
}

variable "service_port" {
  description = "Port of the gateway Service inside the cluster."
  type        = number
  default     = 8080
}

variable "local_port" {
  description = "Port on this machine of the port-forward (expose = port-forward, and the port_forward_command output)."
  type        = number
  default     = 8080

  validation {
    condition     = var.local_port >= 1 && var.local_port <= 65535 && floor(var.local_port) == var.local_port
    error_message = "local_port must be between 1 and 65535."
  }
}

variable "port_forward_timeout_seconds" {
  description = "With expose = port-forward: how long apply waits for the gateway to answer through the forward before it fails, in whole seconds. Changing it does not restart a running forward."
  type        = number
  default     = 60

  validation {
    condition     = var.port_forward_timeout_seconds >= 1 && var.port_forward_timeout_seconds <= 3600 && floor(var.port_forward_timeout_seconds) == var.port_forward_timeout_seconds
    error_message = "port_forward_timeout_seconds must be a whole number of seconds, 1 to 3600."
  }
}

variable "node_port" {
  description = "With expose = nodeport: the node port of the gateway, fixed so a k3d or kind port mapping can name it before the install."
  type        = number
  default     = 30080

  validation {
    condition     = var.node_port >= 30000 && var.node_port <= 32767
    error_message = "node_port must be in the Kubernetes node port range, 30000 to 32767."
  }
}

variable "load_balancer_port" {
  description = "With expose = loadbalancer: the port of the LoadBalancer Service."
  type        = number
  default     = 8080

  validation {
    condition     = var.load_balancer_port >= 1 && var.load_balancer_port <= 65535
    error_message = "load_balancer_port must be between 1 and 65535."
  }
}

variable "helm_timeout_seconds" {
  description = "How long the install waits for every Pod to be ready. The first install also pulls the images and runs the database migrations."
  type        = number
  default     = 600
}

variable "extra_values" {
  description = "More chart values, as YAML documents applied after this module's own (deploy/helm/gateway/values.yaml lists every value). Example: [file(\"my-values.yaml\")]."
  type        = list(string)
  default     = []
}

variable "collector" {
  description = "Also run the chart's example OpenTelemetry Collector. The gateway sends telemetry to it only with features.otlp_logs / otlp_traces / otlp_metrics on in the gateway YAML (pass it with extra_values, gateway.config); off by default, as the gateway never needs a collector."
  type        = bool
  default     = false
}
