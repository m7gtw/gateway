---
title: "Names"
description: "The product is called m7gtw. This page lists what is named how."
---

The product is called **m7gtw**. This page lists what is named how.

[Operations](/docs/operate/operations/) · [Deployment modes](/docs/operate/deployment-modes/) · [Support](/docs/start/support/)

## What is named what

| Thing | Name |
|---|---|
| Product | m7gtw |
| Container image | `ghcr.io/m7gtw/gateway:<version>` (a local build: `gateway:local`) |
| Helm chart | `gateway`, published by every release as `oci://ghcr.io/m7gtw/charts/gateway` at the release version, pointing at the release image by default |
| Terraform local install | folder `deploy/terraform/local`, published as `https://m7gtw.com/docs/downloads/m7gtw-terraform-local.zip` |
| Example Kubernetes namespace | `m7gtw` |
| npm launcher | package `m7gtw`, command `m7gtw` |
| Client libraries | `m7gtw-prompts` (npm), `m7gtw-prompts` / `import m7gtw_prompts` (Python), `github.com/m7gtw/gateway/clients/go` (Go) |
| Source | `https://github.com/m7gtw/gateway` |
| Executable | `gateway` |
| Contact | `contact@m7gtw.com` |

The source address, the image path and the signing identity shown in [Operations](/docs/operate/operations/#verifying-a-release-image) are those of the product's own repository. Releases cut before the source moved there were published from, and name, the earlier location; [RELEASED.md](https://github.com/m7gtw/gateway/blob/main/RELEASED.md) records each one as it was published.

## Names that do not say m7gtw

The `gateway` executable and its commands, the `GATEWAY_*` environment variables, the configuration keys, the metric names, the `X-Gateway-*` headers, the `gw_` key prefixes and the database tables are named for what they are, not for the product.
