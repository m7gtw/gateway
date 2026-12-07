# m7gtw on Google Cloud Run

This folder runs the published image `ghcr.io/m7gtw/gateway` on Cloud Run, with a Cloud SQL for PostgreSQL 16 database and every secret in Secret Manager. One `terraform apply` creates it all and ends with the HTTPS address of the gateway.

## What it creates

| Resource | What it is for |
| --- | --- |
| Cloud Run service `m7gtw` | The gateway, one instance at most, on an HTTPS address ending in `.run.app` |
| Cloud SQL instance `m7gtw-db` (`db-f1-micro`, 10 GB) | PostgreSQL 16, with the database and user `gateway` and a generated password; it logs connections, disconnections, lock waits, temporary files and checkpoints to Cloud Logging |
| Seven Secret Manager secrets `m7gtw-*` | The database URL, the two keys, the three token hashes and the OpenAI key |
| Artifact Registry repository `m7gtw-ghcr` | A proxy of `ghcr.io`: Cloud Run pulls only from Artifact Registry |
| Service account `m7gtw-gateway` | The gateway's identity: it reads those secrets and connects to Cloud SQL, nothing else |

It also enables four APIs on the project: Cloud Run, Cloud SQL Admin, Secret Manager and Artifact Registry.

The database has a public address with no authorized network, so nothing connects to it directly. The gateway reaches it through the Unix socket Cloud Run mounts at `/cloudsql`, which is authenticated and encrypted.

Cloud SQL is billed for every hour it exists, even when the gateway is idle; Cloud Run is billed per request with the default `min_instances = 0`. Check [Cloud SQL pricing](https://cloud.google.com/sql/pricing) and [Cloud Run pricing](https://cloud.google.com/run/pricing) for your region before you apply.

## Install

You need Terraform 1.5 or later and the Google Cloud CLI, signed in for Terraform (`gcloud auth application-default login`) on a project with billing enabled.

```bash
cd deploy/platforms/gcp
sh ../generate-secrets.sh
terraform init
terraform apply -var project=<your project ID>
```

**Expected:** `Apply complete! Resources: 34 added`, about 11 minutes later: Cloud SQL takes nine of them. Then:

```bash
terraform output next_steps
sh ../verify.sh "$(terraform output -raw url)"
```

**Expected:** nine lines that start with `ok`. Open the console address and sign in with `ADMIN_TOKEN` from `m7gtw-secrets/tokens.env`.

### When the first start runs out of time

The gateway creates its database schema at the first start and gives itself one minute for it. On the default `db-f1-micro` that took 46 seconds in our run. The folder sets `GATEWAY_DATABASE_MIGRATION_TIMEOUT=180s`, which raises the limit to three minutes from the version after 0.0.1; image 0.0.1 ignores the variable. With 0.0.1, if the apply ends with `The user-provided container failed the configured startup probe checks` and the service's log shows `postgres migration: context deadline exceeded`, run the same `terraform apply` again: the migration resumes where it stopped.

`generate-secrets.sh` writes `m7gtw-secrets/` here: `tokens.env` is the only copy of your tokens, and Terraform reads the hashes and keys from `platform.env`. Google Cloud never receives a token.

## Variables

| Variable | Default | What it does |
| --- | --- | --- |
| `project` | none, required | The project ID that receives every resource |
| `region` | `us-central1` | The region of the service, the database and the image repository |
| `name` | `m7gtw` | The prefix of every resource name |
| `gateway_version` | `0.1.0` | The released version to run; change it to upgrade |
| `platform_env_file` | `m7gtw-secrets/platform.env` | The file `generate-secrets.sh` wrote |
| `openai_api_key` | `unset` | Your OpenAI key (`export TF_VAR_openai_api_key=sk-...`); with the default, add providers in the console |
| `database_tier` | `db-f1-micro` | The Cloud SQL machine. The default is a shared core without an availability SLA: choose a larger tier for real use |
| `database_disk_gb` | `10` | The disk size; it grows by itself |
| `database_backups` | `true` | Daily automated backups |
| `deletion_protection` | `true` | Refuses to delete the database |
| `min_instances` | `0` | `0`: Cloud Run stops the gateway when idle and the next request waits for a start. `1`: it stays running and is billed all the time |

With `min_instances = 0` the gateway does no scheduled work while it is stopped. Set `1` for a gateway that must act between requests.

## Upgrade

Change `gateway_version` and apply again. The gateway migrates its database when it starts.

## The Terraform state holds secrets

`terraform.tfstate` in this folder holds the database password, the keys and the token hashes in clear text, and it is the only record of the install: without it, `terraform destroy` removes nothing. Keep it private, or configure a [remote backend](https://developer.hashicorp.com/terraform/language/backend/gcs) you control before the first apply.

## Remove everything

The database refuses deletion by default. Turn the protection off, destroy, then check that nothing is left:

```bash
terraform apply -var project=<your project ID> -var deletion_protection=false
terraform destroy -var project=<your project ID> -var deletion_protection=false
PROJECT=<your project ID> sh audit.sh
```

**Expected:** `Nothing of m7gtw is left in <your project ID>.` and exit status 0. `audit.sh` only reads; it lists every resource of the install that still exists and exits 1 when there is one.

Destroy deletes the database and its backups. The four APIs stay enabled, because other workloads of the project may use them; they cost nothing by themselves. The name of a deleted Cloud SQL instance cannot be used again for about a week: set `name` to install again sooner.
