# m7gtw on Azure Container Apps

This folder runs the published image `ghcr.io/m7gtw/gateway` on Azure Container Apps, with an Azure Database for PostgreSQL Flexible Server, all in one resource group. One `terraform apply` creates it and ends with the HTTPS address of the gateway.

## What it creates

| Resource | What it is for |
| --- | --- |
| Resource group `m7gtw` | Holds everything below; deleting it removes the install |
| Container App `m7gtw` in the environment `m7gtw-environment` | The gateway, one replica at most, on an HTTPS address ending in `.azurecontainerapps.io` |
| PostgreSQL Flexible Server `m7gtw-db` (`B_Standard_B1ms`, 32 GB) | PostgreSQL 16, with the database and user `gateway` and a generated password |
| Virtual network `m7gtw-network` and a private DNS zone | The database has no public address: only the Container App reaches it |
| Log Analytics workspace `m7gtw-logs` | The gateway's logs, kept 30 days |

The secrets (the database URL, the two keys, the three token hashes and the OpenAI key) are Container Apps secrets: stored encrypted and handed to the container as environment variables.

Terraform also registers four resource providers on the subscription (`Microsoft.App`, `Microsoft.DBforPostgreSQL`, `Microsoft.Network`, `Microsoft.OperationalInsights`). A registration is free.

The database server is billed for every hour it exists, even when the gateway is idle; the Container App is billed per use with the default `min_replicas = 0`. Check [PostgreSQL pricing](https://azure.microsoft.com/pricing/details/postgresql/flexible-server/) and [Container Apps pricing](https://azure.microsoft.com/pricing/details/container-apps/) for your region before you apply.

## Install

You need Terraform 1.5 or later and the Azure CLI, signed in (`az login`).

```bash
cd deploy/platforms/azure
sh ../generate-secrets.sh
terraform init
terraform apply -var subscription_id="$(az account show --query id -o tsv)"
```

**Expected:** `Apply complete! Resources: 12 added`, about 8 minutes later: the database takes five of them. Then:

```bash
terraform output next_steps
sh ../verify.sh "$(terraform output -raw url)"
```

**Expected:** nine lines that start with `ok`. Open the console address and sign in with `ADMIN_TOKEN` from `m7gtw-secrets/tokens.env`.

`generate-secrets.sh` writes `m7gtw-secrets/` here: `tokens.env` is the only copy of your tokens, and Terraform reads the hashes and keys from `platform.env`. Azure never receives a token.

### When the region refuses the database

Some subscriptions, mostly new or free ones, cannot create PostgreSQL in every region. The apply then stops after about two minutes with `SkuNotAvailable` ("Specified SKU is not supported in this region") or `LocationIsOfferRestricted`, even when `az postgres flexible-server list-skus` lists the SKU there. Run `terraform destroy` with the same variables, then apply with another region, for example `-var location=centralus`.

## Variables

| Variable | Default | What it does |
| --- | --- | --- |
| `subscription_id` | none, required | The subscription that receives the resource group |
| `location` | `eastus2` | The Azure region |
| `name` | `m7gtw` | The resource group's name and the prefix of every resource. The database server's name is global to Azure: change it when the name is taken |
| `gateway_version` | `0.0.1` | The released version to run; change it to upgrade |
| `platform_env_file` | `m7gtw-secrets/platform.env` | The file `generate-secrets.sh` wrote |
| `openai_api_key` | `unset` | Your OpenAI key (`export TF_VAR_openai_api_key=sk-...`); with the default, add providers in the console |
| `database_sku` | `B_Standard_B1ms` | The database machine. The default is burstable: choose a General Purpose SKU for real use |
| `database_storage_mb` | `32768` | The database storage |
| `min_replicas` | `0` | `0`: Container Apps stops the gateway when idle and the next request waits for a start. `1`: it stays running and is billed all the time |

With `min_replicas = 0` Container Apps stops the gateway after five minutes without a request. The next request then waits for a start, 42 seconds in our run, and the gateway does no scheduled work while it is stopped. Set `1` for real use.

## Upgrade

Change `gateway_version` and apply again. The gateway migrates its database when it starts.

## The Terraform state holds secrets

`terraform.tfstate` in this folder holds the database password, the keys and the token hashes in clear text, and it is the only record of the install. Keep it private, or configure a [remote backend](https://developer.hashicorp.com/terraform/language/backend/azurerm) you control before the first apply.

## Remove everything

```bash
terraform destroy -var subscription_id="$(az account show --query id -o tsv)"
sh audit.sh
```

**Expected:** `Nothing of m7gtw is left in the subscription.` and exit status 0. `audit.sh` only reads; it lists what still exists and exits 1 when there is something. Pass `NAME=<name>` when you changed `name`.

Destroy deletes the database and its backups; export what you need first. Deleting the Container Apps environment is the slow step: 24 minutes in our run.

Three things stay, none of them billed: the resource provider registrations; the Log Analytics workspace, which Azure keeps recoverable for 14 days; and the Network Watcher that Azure adds by itself, in the resource group `NetworkWatcherRG`, to every region where a subscription has a virtual network. The audit does not list them.
