---
title: "Running m7gtw on a hosted platform."
description: "Templates for Render, DigitalOcean, Railway, Fly.io, Cloud Run, Azure Container Apps and AWS start the published image with PostgreSQL."
date: 2026-12-07
author: team
category: article
tags: [deploy, configuration, security]
docs:
  - title: Deploy on a hosted platform
    href: /docs/operate/hosted-platforms/
  - title: Deployment modes
    href: /docs/operate/deployment-modes/
  - title: Hardening
    href: /docs/security/hardening/
draft: false
---

Until now, running m7gtw meant Docker Compose, Kubernetes or the binary. This post is about a fourth way: a hosted platform that starts the published image next to a PostgreSQL it manages.

## What is in the repository

The folder `deploy/platforms/` holds one template per platform:

- **Render:** two Blueprints, one on paid plans and one on the free plans for a trial.
- **DigitalOcean App Platform:** `.do/deploy.template.yaml`, the path its button reads.
- **Railway:** the variables of the template, which Railway keeps in its dashboard.
- **Fly.io:** a `fly.toml` and a script, because Fly.io has no button. It is the one template the project has not deployed yet.
- **Google Cloud Run, Azure Container Apps and AWS:** one Terraform folder each (`gcp/`, `azure/`, `aws/`). An apply creates the container service, a managed PostgreSQL 16 and the secrets, and ends with an HTTPS address.
- **A cluster you already have** on Google Cloud, AWS or Azure: a script for the cloud's own shell that installs the Helm chart.

No template carries a credential, and none ships a default password. Render and Railway generate every secret themselves, including a one-use **setup token**: you open the console, paste that token, choose a name, and the gateway creates the first administrator and shows its personal access token once. After that the setup token is refused forever. DigitalOcean generates no secrets, so its form asks for three random values you type. The cloud folders generate theirs inside Terraform. See [the setup token](https://m7gtw.com/docs/features/setup-token/).

## What the three clouds taught us

Render, Railway, DigitalOcean and each cloud folder were deployed for real, checked from outside and destroyed, with an audit script confirming that nothing was left. Each one corrected an assumption:

- **Cloud Run does not pull from `ghcr.io`.** The folder creates an Artifact Registry repository that proxies it. The database is reached through the Unix socket Cloud Run mounts, so no database port is open.
- **AWS App Runner is closed to accounts that never used it.** The AWS folder runs the image on ECS with Fargate, behind CloudFront for the HTTPS address. CloudFront's private connection keeps CloudFront's own addresses as the source, so the load balancer allows AWS's managed prefix list, not the network's range. CloudFront also ends a call that stays silent for 60 seconds; with your own certificate the folder skips CloudFront and a public load balancer keeps such a call for five minutes.
- **An Azure region can refuse the database** on some subscriptions even when it lists the size as available. The folder takes the region as a variable.
- **The first start is the slow one.** The gateway creates its schema in one minute at most. That took 10 seconds on RDS, 31 on Azure and 46 on the smallest Cloud SQL machine.

`deploy/platforms/verify.sh` runs the same nine checks against any address: health, the console, the client key and the console sign-in, with no call to a provider.

## What changed in the gateway

Three things kept a hosted platform from being a comfortable home, and each is fixed:

- **The port.** Platforms tell a process where to listen through `PORT`. The gateway now replaces the port of its `listen` address with it.
- **Cookies behind a TLS edge.** The console cookie carries `Secure` when the request arrived over HTTPS at a trusted proxy, and `GATEWAY_ADMIN_ALLOW_INSECURE_HTTP=false` requires it always.
- **Starting without a provider key.** A provider whose key variable is empty no longer stops the start; the console lists it as missing its credential.

## How the templates are kept honest

A test loads the image's built-in configuration with the variables each template sets, filled the way that platform fills them. A template that drifts from what the gateway needs fails that test, and so does a release that forgets to move the pinned version.

Shipped in [m7gtw 0.1.0](https://github.com/m7gtw/gateway/releases/tag/v0.1.0).
