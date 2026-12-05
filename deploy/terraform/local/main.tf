locals {
  kubeconfig_path = pathexpand(var.kubeconfig_path)
  kube_context    = var.kube_context == "" ? null : var.kube_context
  namespace       = var.create_namespace ? kubernetes_namespace_v1.gateway[0].metadata[0].name : var.namespace
  # Object names the chart derives from the release (deploy/helm/gateway/templates/_helpers.tpl).
  service_name = "${var.release_name}-gateway"
  # The chart's PostgreSQL Service (database.bundled.serviceName), the host of the URL below.
  database_host = "gateway-postgres"
}

resource "kubernetes_namespace_v1" "gateway" {
  count = var.create_namespace ? 1 : 0
  metadata {
    name   = var.namespace
    labels = { "app.kubernetes.io/part-of" = "m7gtw" }
  }
}

# The console's shared administrator and read-only sign-ins, and the client
# key of the example app: the prefixes of scripts/bootstrap-local-secrets.py.
# Only their SHA-256 goes into the Secret; read them with terraform output.
resource "random_password" "admin_token" {
  length  = 64
  special = false
}

resource "random_password" "viewer_token" {
  length  = 64
  special = false
}

resource "random_password" "client_token" {
  length  = 64
  special = false
}

# Letters and digits only, so the password goes into the database URL as is.
resource "random_password" "database" {
  length  = 48
  special = false
}

# Used only by the optional analytics store (analyticsStore.bundled.enabled).
resource "random_password" "analytics_store" {
  length  = 48
  special = false
}

# 32-byte keys, written as 64 hexadecimal characters.
resource "random_bytes" "session_key" {
  length = 32
}

resource "random_bytes" "provider_encryption_key" {
  length = 32
}

locals {
  admin_token  = "gw_admin_${random_password.admin_token.result}"
  viewer_token = "gw_viewer_${random_password.viewer_token.result}"
  client_token = "gw_${random_password.client_token.result}"
}

# The Secret the chart reads (gateway.existingSecret), with the keys and value
# formats of `scripts/bootstrap-local-secrets.py --target kubernetes`.
resource "kubernetes_secret_v1" "gateway" {
  metadata {
    name      = var.secret_name
    namespace = local.namespace
    labels    = { "app.kubernetes.io/part-of" = "m7gtw" }
  }
  data = {
    GATEWAY_UI_ADMIN_SHA256          = sha256(local.admin_token)
    GATEWAY_UI_VIEWER_SHA256         = sha256(local.viewer_token)
    GATEWAY_CLIENT_KEY_SHA256        = sha256(local.client_token)
    GATEWAY_UI_SESSION_KEY           = random_bytes.session_key.hex
    GATEWAY_PROVIDER_ENCRYPTION_KEY  = random_bytes.provider_encryption_key.hex
    GATEWAY_DATABASE_PASSWORD        = random_password.database.result
    GATEWAY_DATABASE_URL             = "postgres://gateway:${random_password.database.result}@${local.database_host}:5432/gateway?sslmode=disable"
    GATEWAY_ANALYTICS_STORE_PASSWORD = random_password.analytics_store.result
    OPENAI_API_KEY                   = var.openai_api_key == "" ? "sk-local-placeholder" : var.openai_api_key
  }
}

resource "helm_release" "gateway" {
  name       = var.release_name
  namespace  = local.namespace
  repository = var.chart_repository == "" ? null : var.chart_repository
  chart      = var.chart
  version    = var.chart_repository == "" ? null : var.chart_version

  # Wait until every Pod is ready, and roll a failed install back instead of
  # leaving half of it behind.
  wait    = true
  atomic  = true
  timeout = var.helm_timeout_seconds

  # Only what this module must decide; everything else keeps the chart's
  # shipped default, feature flags included (the bundled gateway YAML).
  values = concat([yamlencode({
    image = {
      repository = var.image_repository
      tag        = var.image_tag
      digest     = var.image_digest
    }
    gateway = { existingSecret = kubernetes_secret_v1.gateway.metadata[0].name }
    # The chart's Service stays inside the cluster: expose.tf makes the
    # gateway reachable from this machine (var.expose).
    service = {
      type = "ClusterIP"
      port = var.service_port
    }
    # The chart's example OpenTelemetry Collector, off unless asked for.
    collector = { enabled = var.collector }
  })], var.extra_values)
}
