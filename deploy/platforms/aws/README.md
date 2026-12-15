# m7gtw on AWS (ECS on Fargate)

This folder runs the published image `ghcr.io/m7gtw/gateway` as an Amazon ECS service on Fargate, with an Amazon RDS for PostgreSQL 16 database in a private network and an HTTPS address from CloudFront. One `terraform apply` creates it all and ends with the address of the gateway.

AWS App Runner would be the shorter path, but AWS no longer lets an account that never used it create a service (`Account ... can't create new App Runner services`), so this folder does not depend on it.

## What it creates

| Resource | What it is for |
| --- | --- |
| ECS cluster, task definition and service `m7gtw` (Fargate, 0.25 vCPU, 0.5 GB, one task) | The gateway, pulled straight from `ghcr.io` |
| RDS instance `m7gtw-db` (`db.t4g.micro`, 20 GB, encrypted) | PostgreSQL 16, with the database and user `gateway` and a generated password |
| CloudFront distribution and VPC origin (not with `certificate_arn`) | The HTTPS address, ending in `.cloudfront.net`, with AWS's certificate. Nothing is cached |
| Application Load Balancer `m7gtw` | Internal: receives CloudFront's private connection and checks `/health/ready`. With `certificate_arn` it is public and serves HTTPS itself |
| A VPC with two public and two private subnets | The gateway runs in the public ones, so it reaches the model providers without a NAT gateway; the database and the load balancer have no public address |
| Seven Parameter Store parameters `/m7gtw/*` (SecureString) | The database URL, the two keys, the three token hashes and the OpenAI key |
| IAM role `m7gtw-ecs-execution` and log group `/ecs/m7gtw` | Let ECS read the parameters and write the gateway's logs (kept 30 days). The gateway itself has no AWS permission |

The gateway accepts connections from the load balancer only. The load balancer has no public address and accepts CloudFront's origin-facing addresses only. Between CloudFront and the gateway the request travels over AWS's private connection in plain HTTP; from the client to CloudFront it is always HTTPS.

The database, the load balancer and the Fargate task are billed for every hour they exist. Check [RDS](https://aws.amazon.com/rds/postgresql/pricing/), [Elastic Load Balancing](https://aws.amazon.com/elasticloadbalancing/pricing/) and [Fargate](https://aws.amazon.com/fargate/pricing/) pricing for your region before you apply.

## Install

You need Terraform 1.5 or later and the AWS CLI signed in.

```bash
cd deploy/platforms/aws
sh ../generate-secrets.sh
terraform init
terraform apply
```

**Expected:** `Apply complete! Resources: 34 added`, about 15 minutes later: CloudFront's private connection takes eight of them and the database six. Then:

```bash
terraform output next_steps
sh ../verify.sh "$(terraform output -raw url)"
```

**Expected:** nine lines that start with `ok`. Open the console address and sign in with `ADMIN_TOKEN` from `m7gtw-secrets/tokens.env`.

`generate-secrets.sh` writes `m7gtw-secrets/` here: `tokens.env` is the only copy of your tokens, and Terraform reads the hashes and keys from `platform.env`. AWS never receives a token.

## Variables

| Variable | Default | What it does |
| --- | --- | --- |
| `region` | `us-east-1` | The AWS region of the service and the database |
| `name` | `m7gtw` | The prefix of every resource name |
| `gateway_version` | `0.1.9` | The released version to run; change it to upgrade |
| `platform_env_file` | `m7gtw-secrets/platform.env` | The file `generate-secrets.sh` wrote |
| `openai_api_key` | `unset` | Your OpenAI key (`export TF_VAR_openai_api_key=sk-...`); with the default, add providers in the console |
| `database_instance_class` | `db.t4g.micro` | The database machine. The default is burstable: choose a larger class for real use |
| `database_storage_gb` | `20` | The database storage |
| `database_backup_days` | `7` | Days of automated backups; `0` turns them off |
| `deletion_protection` | `true` | Refuses to delete the database, and keeps a final snapshot when it is deleted |
| `certificate_arn` | empty | The ARN of your own certificate in AWS Certificate Manager, in the same region. When set, a public load balancer serves HTTPS with it and CloudFront is not created: see [Your own certificate](#your-own-certificate) |
| `domain` | empty | With `certificate_arn`: the name the certificate covers. It only changes the address the folder prints |
| `idle_timeout_seconds` | `300` | How long the load balancer keeps a silent connection open, 1 to 1770. With `certificate_arn` it is the limit of a model call that sends nothing. The gateway keeps idle connections 30 seconds longer (`GATEWAY_HTTP_IDLE_TIMEOUT`, at least 90 seconds, above CloudFront's 60-second keep-alive), so the load balancer always closes an idle connection first and never reuses one the gateway closed (a `502`) |
| `response_timeout_seconds` | `60` | Without `certificate_arn`: how long CloudFront waits for the first byte of an answer, and between bytes of a streamed one, before it answers `504`. 1 to 60; AWS refuses a longer wait (`InvalidOriginReadTimeout`) until you ask for a [quota increase](https://docs.aws.amazon.com/AmazonCloudFront/latest/DeveloperGuide/cloudfront-limits.html) |

Behind CloudFront, a model call that sends nothing for longer than `response_timeout_seconds` ends with CloudFront's `504`. Streamed answers are not affected while tokens keep arriving. For longer silent calls, use your own certificate.

## Your own certificate

With a certificate of yours in AWS Certificate Manager (issued or imported, in the region of the install), the folder skips CloudFront. The load balancer becomes public, serves HTTPS with your certificate, and redirects plain HTTP to HTTPS.

```bash
terraform apply -var certificate_arn=arn:aws:acm:us-east-1:123456789012:certificate/<id> -var domain=gateway.example.com
terraform output load_balancer_dns_name
```

**Expected:** `Apply complete! Resources: 33 added`, about 7 minutes later, and the load balancer's name. Point your domain at that name with a CNAME or an alias record; the folder creates no DNS record. Then `sh ../verify.sh https://gateway.example.com`.

| | Without `certificate_arn` (default) | With `certificate_arn` |
| --- | --- | --- |
| Address | `https://<id>.cloudfront.net`, ready when the apply ends | Your domain, once you point it at the load balancer |
| Load balancer | Internal; only CloudFront reaches it | Public; HTTPS from anywhere, TLS 1.2 or later |
| A silent model call | `504` after `response_timeout_seconds` (60) | Kept for `idle_timeout_seconds` (300 by default) |
| You bring | Nothing | A domain and its certificate |

In our run a request that sent nothing for 75 seconds got its `200` through the public load balancer, and one that stayed silent past `idle_timeout_seconds` got the load balancer's `504` at 300 seconds. Changing `certificate_arn` on an existing install replaces the load balancer and its address; the database is not touched.

## Upgrade

Change `gateway_version` and apply again: ECS starts a task with the new image and stops the old one when the new one is healthy. The gateway migrates its database when it starts.

## The Terraform state holds secrets

`terraform.tfstate` in this folder holds the database password, the keys and the token hashes in clear text, and it is the only record of the install. Keep it private, or configure a [remote backend](https://developer.hashicorp.com/terraform/language/backend/s3) you control before the first apply.

## Remove everything

The database refuses deletion by default. Turn the protection off, destroy, then check that nothing is left:

```bash
terraform apply -var deletion_protection=false
terraform destroy -var deletion_protection=false
sh audit.sh
```

**Expected:** `Nothing of m7gtw is left in us-east-1.` and exit status 0. `audit.sh` only reads; it lists what still exists and exits 1 when there is something. Pass `REGION=<region>` and `NAME=<name>` when you changed them.

With `deletion_protection=false` destroy deletes the database without a final snapshot; export what you need first.
