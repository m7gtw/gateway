---
title: "Local Kubernetes with Terraform"
description: "One Terraform folder installs m7gtw on the Kubernetes cluster on your machine, and terraform apply ends with the console answering on localhost."
date: 2026-12-04
author: team
category: article
tags: [deploy, configuration]
docs:
  - title: Local Kubernetes with Terraform
    href: /docs/start/quickstart/#local-kubernetes-with-terraform
  - title: Reach the gateway
    href: /docs/start/quickstart/#reach-the-gateway
  - title: Build your own image
    href: /docs/start/quickstart/#build-your-own-image
  - title: Kubernetes deployment
    href: /docs/operate/deployment-modes/#kubernetes
draft: false
---


A Terraform folder now installs m7gtw on the Kubernetes cluster of your current kubeconfig context: minikube, k3s, k3d, kind, Docker Desktop or OrbStack. You download one zip and run two commands, and when `terraform apply` ends the console already answers at `http://localhost:8080/ui/`.

## Install it

You need Terraform 1.5 or later and `kubectl` pointing at a local cluster. Helm is not needed: Terraform installs the chart itself.

```bash
curl -fLO https://m7gtw.com/docs/downloads/m7gtw-terraform-local.zip
unzip m7gtw-terraform-local.zip
cd m7gtw-terraform-local
export TF_VAR_openai_api_key=sk-...   # optional
terraform init
terraform apply
```

The module generates the administrator, read-only and client tokens and the database password, writes them into the Secret the chart reads, and installs the chart with its bundled PostgreSQL and every shipped default. `apply` reports 11 resources. On the validation machine it took about 30 seconds with the images already in the cluster.

The tokens are sensitive outputs:

```bash
terraform output -raw admin_token
```

The Terraform state holds the tokens and the database password, so keep it as private as they are.

## URLs that work when apply ends

`apply` starts a `kubectl port-forward` in the background, keeps it running across gateway Pod restarts, and returns only once `/health/ready` answers through it. If the local port is taken, the apply fails and names the port and the `local_port` variable. After a reboot, `terraform apply` starts the forward again; `terraform destroy` stops it and frees the port.

The `expose` variable chooses another way in: `nodeport`, `loadbalancer` or `none`. For those the module detects the local cluster from its first node and prints the URL and the one step that cluster needs, such as a k3d port mapping or `minikube tunnel`. On Windows, use `expose = "none"` and run the printed command: the background forward needs a POSIX shell.

## The release image and chart

By default the module installs version 0.0.1: the public image `ghcr.io/m7gtw/gateway:0.0.1` and the chart from `oci://ghcr.io/m7gtw/charts`. To run a build of your own, load the image into the cluster, point `image_repository` and `image_tag` at it, and set `chart` to a checkout's chart folder with `chart_repository` empty, as the [Quickstart](https://m7gtw.com/docs/start/quickstart/#build-your-own-image) describes.

Every variable has a default, and the providers are pinned with checksums for five platforms. There is no feature flag: this is a way to install, next to Compose, the chart and the NPX launcher, which did not change. `scripts/check-terraform-local.py` proves the zip end to end in an ephemeral k3d cluster.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
