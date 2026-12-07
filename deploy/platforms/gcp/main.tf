# m7gtw on Google Cloud: a Cloud Run service from the published image, a
# Cloud SQL for PostgreSQL instance, and every secret in Secret Manager.

locals {
  # platform.env is KEY=VALUE lines written by generate-secrets.sh.
  platform_env = {
    for line in split("\n", file(var.platform_env_file)) :
    split("=", line)[0] => trimspace(join("=", slice(split("=", line), 1, length(split("=", line)))))
    if length(regexall("^[A-Z0-9_]+=", line)) > 0
  }
  from_platform_env = [
    "GATEWAY_UI_SESSION_KEY",
    "GATEWAY_PROVIDER_ENCRYPTION_KEY",
    "GATEWAY_UI_ADMIN_SHA256",
    "GATEWAY_CLIENT_KEY_SHA256",
  ]
  # The gateway reaches the database through the Unix socket Cloud Run mounts
  # at /cloudsql: no database port is open to any network.
  database_url = "postgres://${google_sql_user.gateway.name}:${random_password.database.result}@/${google_sql_database.gateway.name}?host=/cloudsql/${google_sql_database_instance.gateway.connection_name}"
  secrets = merge(
    { for key in local.from_platform_env : key => local.platform_env[key] },
    {
      GATEWAY_DATABASE_URL = local.database_url
      OPENAI_API_KEY       = var.openai_api_key
    },
  )
  # Cloud Run pulls only from Artifact Registry and Docker Hub, so the image
  # comes through a remote repository that proxies ghcr.io.
  image = "${var.region}-docker.pkg.dev/${var.project}/${google_artifact_registry_repository.ghcr.repository_id}/m7gtw/gateway:${var.gateway_version}"
}

resource "google_project_service" "required" {
  for_each = toset([
    "run.googleapis.com",
    "sqladmin.googleapis.com",
    "secretmanager.googleapis.com",
    "artifactregistry.googleapis.com",
  ])
  service = each.value
  # Another workload of the project may use the API: destroy leaves it on.
  disable_on_destroy = false
}

resource "google_artifact_registry_repository" "ghcr" {
  location      = var.region
  repository_id = "${var.name}-ghcr"
  description   = "Proxies ghcr.io for the m7gtw image"
  format        = "DOCKER"
  mode          = "REMOTE_REPOSITORY"
  remote_repository_config {
    docker_repository {
      custom_repository {
        uri = "https://ghcr.io"
      }
    }
  }
  depends_on = [google_project_service.required]
}

resource "random_password" "database" {
  length = 32
  # Letters and digits only: the password is part of a URL.
  special = false
}

resource "google_sql_database_instance" "gateway" {
  name                = "${var.name}-db"
  region              = var.region
  database_version    = "POSTGRES_16"
  deletion_protection = var.deletion_protection

  settings {
    tier              = var.database_tier
    edition           = "ENTERPRISE"
    availability_type = "ZONAL"
    disk_size         = var.database_disk_gb
    disk_autoresize   = true

    backup_configuration {
      enabled = var.database_backups
    }
    # PostgreSQL's own record of connections, lock waits, temporary files and
    # checkpoints, in Cloud Logging: none of these flags restarts the instance.
    database_flags {
      name  = "log_checkpoints"
      value = "on"
    }
    database_flags {
      name  = "log_connections"
      value = "on"
    }
    database_flags {
      name  = "log_disconnections"
      value = "on"
    }
    database_flags {
      name  = "log_lock_waits"
      value = "on"
    }
    # Every temporary file, whatever its size.
    database_flags {
      name  = "log_temp_files"
      value = "0"
    }
    # A public address with no authorized network: nothing connects to it
    # directly, only Cloud Run's authenticated, encrypted Cloud SQL connection.
    ip_configuration {
      ipv4_enabled = true
      ssl_mode     = "ENCRYPTED_ONLY"
    }
  }
  depends_on = [google_project_service.required]
}

# Destroy removes the database and the user with the instance. Dropping them
# one by one first fails: the gateway's last connections are still open, and
# the user owns every table.
resource "google_sql_database" "gateway" {
  name            = "gateway"
  instance        = google_sql_database_instance.gateway.name
  deletion_policy = "ABANDON"
}

resource "google_sql_user" "gateway" {
  name            = "gateway"
  instance        = google_sql_database_instance.gateway.name
  password        = random_password.database.result
  deletion_policy = "ABANDON"
}

resource "google_secret_manager_secret" "gateway" {
  for_each  = toset(keys(nonsensitive(local.secrets)))
  secret_id = "${var.name}-${lower(replace(each.value, "_", "-"))}"
  replication {
    auto {}
  }
  depends_on = [google_project_service.required]
}

resource "google_secret_manager_secret_version" "gateway" {
  for_each    = google_secret_manager_secret.gateway
  secret      = each.value.id
  secret_data = local.secrets[each.key]
}

# The identity the gateway runs as: it may read these secrets and connect to
# Cloud SQL, nothing else.
resource "google_service_account" "gateway" {
  account_id   = "${var.name}-gateway"
  display_name = "m7gtw gateway on Cloud Run"
}

resource "google_secret_manager_secret_iam_member" "gateway" {
  for_each  = google_secret_manager_secret.gateway
  secret_id = each.value.id
  role      = "roles/secretmanager.secretAccessor"
  member    = google_service_account.gateway.member
}

resource "google_project_iam_member" "cloudsql_client" {
  project = var.project
  role    = "roles/cloudsql.client"
  member  = google_service_account.gateway.member
}

resource "google_cloud_run_v2_service" "gateway" {
  name     = var.name
  location = var.region
  ingress  = "INGRESS_TRAFFIC_ALL"
  # The database carries its own protection; the service holds no data.
  deletion_protection = false

  template {
    service_account = google_service_account.gateway.email
    scaling {
      min_instance_count = var.min_instances
      # One instance: see "Kubernetes availability" in the docs before more.
      max_instance_count = 1
    }
    volumes {
      name = "cloudsql"
      cloud_sql_instance {
        instances = [google_sql_database_instance.gateway.connection_name]
      }
    }
    containers {
      image = local.image
      # Cloud Run sets PORT to this port by itself.
      ports {
        container_port = 8080
      }
      resources {
        limits = {
          cpu    = "1"
          memory = "512Mi"
        }
        # More CPU while the gateway starts and migrates its database.
        startup_cpu_boost = true
      }
      # Cloud Run serves HTTPS only: console cookies always carry Secure.
      env {
        name  = "GATEWAY_ADMIN_ALLOW_INSECURE_HTTP"
        value = "false"
      }
      # The first start creates the whole schema. The smallest Cloud SQL
      # machine has taken 46 seconds for it; the gateway's own limit is one
      # minute, so give it three. Image 0.0.1 ignores this variable.
      env {
        name  = "GATEWAY_DATABASE_MIGRATION_TIMEOUT"
        value = "180s"
      }
      dynamic "env" {
        for_each = google_secret_manager_secret.gateway
        content {
          name = env.key
          value_source {
            secret_key_ref {
              secret  = env.value.secret_id
              version = "latest"
            }
          }
        }
      }
      volume_mounts {
        name       = "cloudsql"
        mount_path = "/cloudsql"
      }
      # The first start creates the database schema: allow four minutes,
      # the longest Cloud Run lets a start take and more than the migration
      # limit above.
      startup_probe {
        http_get {
          path = "/health/ready"
          port = 8080
        }
        period_seconds    = 5
        timeout_seconds   = 3
        failure_threshold = 48
      }
      liveness_probe {
        http_get {
          path = "/health/live"
          port = 8080
        }
        period_seconds = 30
      }
    }
  }

  depends_on = [
    google_secret_manager_secret_version.gateway,
    google_secret_manager_secret_iam_member.gateway,
    google_project_iam_member.cloudsql_client,
    google_sql_user.gateway,
    google_sql_database.gateway,
  ]
}

# The gateway authenticates every request itself (client keys, console
# tokens), so Cloud Run lets anyone reach it.
resource "google_cloud_run_v2_service_iam_member" "public" {
  name     = google_cloud_run_v2_service.gateway.name
  location = google_cloud_run_v2_service.gateway.location
  role     = "roles/run.invoker"
  member   = "allUsers"
}
