# m7gtw on Azure: a Container App from the published image and an Azure
# Database for PostgreSQL Flexible Server, in one resource group and one
# virtual network. The database has no public address.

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
    "GATEWAY_UI_VIEWER_SHA256",
    "GATEWAY_CLIENT_KEY_SHA256",
  ]
  # Azure requires TLS on every PostgreSQL connection.
  database_url = "postgres://${azurerm_postgresql_flexible_server.gateway.administrator_login}:${random_password.database.result}@${azurerm_postgresql_flexible_server.gateway.fqdn}:5432/${azurerm_postgresql_flexible_server_database.gateway.name}?sslmode=require"
  secrets = merge(
    { for key in local.from_platform_env : key => local.platform_env[key] },
    {
      GATEWAY_DATABASE_URL = local.database_url
      OPENAI_API_KEY       = var.openai_api_key
    },
  )
  secret_names = toset(concat(local.from_platform_env, ["GATEWAY_DATABASE_URL", "OPENAI_API_KEY"]))
}

# Everything lives in this group: deleting it removes the whole install.
resource "azurerm_resource_group" "gateway" {
  name     = var.name
  location = var.location
}

resource "azurerm_virtual_network" "gateway" {
  name                = "${var.name}-network"
  location            = azurerm_resource_group.gateway.location
  resource_group_name = azurerm_resource_group.gateway.name
  address_space       = ["10.42.0.0/16"]
}

resource "azurerm_subnet" "database" {
  name                 = "database"
  resource_group_name  = azurerm_resource_group.gateway.name
  virtual_network_name = azurerm_virtual_network.gateway.name
  address_prefixes     = ["10.42.0.0/28"]
  delegation {
    name = "postgresql"
    service_delegation {
      name    = "Microsoft.DBforPostgreSQL/flexibleServers"
      actions = ["Microsoft.Network/virtualNetworks/subnets/join/action"]
    }
  }
}

resource "azurerm_subnet" "apps" {
  name                 = "apps"
  resource_group_name  = azurerm_resource_group.gateway.name
  virtual_network_name = azurerm_virtual_network.gateway.name
  address_prefixes     = ["10.42.1.0/27"]
  delegation {
    name = "container-apps"
    service_delegation {
      name    = "Microsoft.App/environments"
      actions = ["Microsoft.Network/virtualNetworks/subnets/join/action"]
    }
  }
}

# The database's name resolves only inside the virtual network.
resource "azurerm_private_dns_zone" "database" {
  name                = "${var.name}.private.postgres.database.azure.com"
  resource_group_name = azurerm_resource_group.gateway.name
}

resource "azurerm_private_dns_zone_virtual_network_link" "database" {
  name                = "${var.name}-database"
  private_dns_zone_id = azurerm_private_dns_zone.database.id
  virtual_network_id  = azurerm_virtual_network.gateway.id
}

resource "random_password" "database" {
  length = 32
  # Letters and digits only: the password is part of a URL.
  special = false
}

resource "azurerm_postgresql_flexible_server" "gateway" {
  name                          = "${var.name}-db"
  resource_group_name           = azurerm_resource_group.gateway.name
  location                      = azurerm_resource_group.gateway.location
  version                       = "16"
  sku_name                      = var.database_sku
  storage_mb                    = var.database_storage_mb
  backup_retention_days         = 7
  administrator_login           = "gateway"
  administrator_password        = random_password.database.result
  delegated_subnet_id           = azurerm_subnet.database.id
  private_dns_zone_id           = azurerm_private_dns_zone.database.id
  public_network_access_enabled = false

  # Azure picks the availability zone; a later plan must not move the server.
  lifecycle {
    ignore_changes = [zone]
  }
  depends_on = [azurerm_private_dns_zone_virtual_network_link.database]
}

resource "azurerm_postgresql_flexible_server_database" "gateway" {
  name      = "gateway"
  server_id = azurerm_postgresql_flexible_server.gateway.id
  charset   = "UTF8"
  collation = "en_US.utf8"
}

resource "azurerm_log_analytics_workspace" "gateway" {
  name                = "${var.name}-logs"
  location            = azurerm_resource_group.gateway.location
  resource_group_name = azurerm_resource_group.gateway.name
  sku                 = "PerGB2018"
  retention_in_days   = 30
}

resource "azurerm_container_app_environment" "gateway" {
  name                       = "${var.name}-environment"
  location                   = azurerm_resource_group.gateway.location
  resource_group_name        = azurerm_resource_group.gateway.name
  logs_destination           = "log-analytics"
  log_analytics_workspace_id = azurerm_log_analytics_workspace.gateway.id
  infrastructure_subnet_id   = azurerm_subnet.apps.id
  # Pay per use: no dedicated machines.
  workload_profile {
    name                  = "Consumption"
    workload_profile_type = "Consumption"
  }
  # Azure names the infrastructure group; a later plan must not replace the environment.
  lifecycle {
    ignore_changes = [infrastructure_resource_group_name]
  }
}

resource "azurerm_container_app" "gateway" {
  name                         = var.name
  resource_group_name          = azurerm_resource_group.gateway.name
  container_app_environment_id = azurerm_container_app_environment.gateway.id
  revision_mode                = "Single"
  workload_profile_name        = "Consumption"

  # Container Apps keeps these encrypted and hands them to the container as
  # environment variables. Secret names allow only lowercase and hyphens.
  dynamic "secret" {
    for_each = local.secret_names
    content {
      name  = lower(replace(secret.value, "_", "-"))
      value = local.secrets[secret.value]
    }
  }

  ingress {
    external_enabled = true
    target_port      = 8080
    # Container Apps redirects HTTP to HTTPS.
    allow_insecure_connections = false
    traffic_weight {
      latest_revision = true
      percentage      = 100
    }
  }

  template {
    min_replicas = var.min_replicas
    # One replica: see "Kubernetes availability" in the docs before more.
    max_replicas = 1

    container {
      name   = "gateway"
      image  = "ghcr.io/m7gtw/gateway:${var.gateway_version}"
      cpu    = 0.5
      memory = "1Gi"

      env {
        name  = "PORT"
        value = "8080"
      }
      # Container Apps serves HTTPS only: console cookies always carry Secure.
      env {
        name  = "GATEWAY_ADMIN_ALLOW_INSECURE_HTTP"
        value = "false"
      }
      dynamic "env" {
        for_each = local.secret_names
        content {
          name        = env.value
          secret_name = lower(replace(env.value, "_", "-"))
        }
      }

      # The first start creates the database schema: allow two minutes.
      startup_probe {
        transport               = "HTTP"
        path                    = "/health/ready"
        port                    = 8080
        interval_seconds        = 5
        timeout                 = 3
        failure_count_threshold = 24
      }
      readiness_probe {
        transport = "HTTP"
        path      = "/health/ready"
        port      = 8080
      }
      liveness_probe {
        transport        = "HTTP"
        path             = "/health/live"
        port             = 8080
        interval_seconds = 30
      }
    }
  }
}
