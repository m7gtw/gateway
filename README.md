# m7gtw

<p align="center"><a href="https://m7gtw.com"><img src="https://m7gtw.com/docs/images/brand/logo-animated.svg" width="128" alt="m7, the m7gtw mascot"></a></p>

<p align="center"><a href="https://github.com/m7gtw/gateway/actions/workflows/ci.yml"><img src="https://github.com/m7gtw/gateway/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a> <a href="https://github.com/m7gtw/gateway/actions/workflows/codeql.yml"><img src="https://github.com/m7gtw/gateway/actions/workflows/codeql.yml/badge.svg?branch=main" alt="CodeQL"></a> <a href="https://scorecard.dev/viewer/?uri=github.com/m7gtw/gateway"><img src="https://api.scorecard.dev/projects/github.com/m7gtw/gateway/badge" alt="OpenSSF Scorecard"></a></p>

A self-hosted AI gateway written in Go, with its own console. Your apps call one OpenAI-compatible API, and m7gtw routes each request to a provider. It handles cost, budgets, guardrails, evals and traces along the way. No request passes through our servers.

| | |
| --- | --- |
| **Website** | [m7gtw.com](https://m7gtw.com) |
| **Documentation** | [m7gtw.com/docs](https://m7gtw.com/docs/) |
| **Quickstart** | [Running in about ten minutes](https://m7gtw.com/docs/start/quickstart/) |
| **All features** | [m7gtw.com/docs/features](https://m7gtw.com/docs/features/) |
| **Benchmarks** | [Measured against other gateways](https://m7gtw.com/docs/benchmarks/reproduction/) |
| **API reference** | [m7gtw.com/docs/api](https://m7gtw.com/docs/api/), from [api/openapi.yaml](api/openapi.yaml) (OpenAPI 3.1) |
| **For agents and LLMs** | [llms.txt](https://m7gtw.com/llms.txt); every docs page also has a Markdown twin |
| **Contact** | `contact@m7gtw.com` · [support](https://m7gtw.com/docs/start/support/) |
| **Security** | [SECURITY.md](SECURITY.md): supported versions and private vulnerability reporting |

The current version is `0.0.1`, the first public release. [RELEASED.md](RELEASED.md) records what it published: the image digests, the chart and the signature to verify.

## What it does

- **One endpoint for every app:** Chat Completions, Responses, Anthropic Messages and Gemini, plus embeddings, images, audio, video, Realtime, Batches and MCP. Formats are translated explicitly, and anything that cannot be converted is refused before the call. See [capabilities](https://m7gtw.com/docs/features/capabilities/).
- **134 provider presets:** OpenAI, Anthropic, Gemini, Vertex AI, Bedrock, Azure, Mistral, Groq, Cohere and more. Provider keys stay in the gateway. See [providers](https://m7gtw.com/docs/features/feature-providers/).
- **Routing and resilience:** fallback, weights, latency, cost, tags, automatic routing, circuit breaker, retries and an emergency stop. See [routing](https://m7gtw.com/docs/features/feature-routing/).
- **Cost without a manual price table:** prices come from public catalogs. Budgets and token limits per team, key and end user are checked before the provider is called. See [costs](https://m7gtw.com/docs/features/feature-costs/).
- **Guardrails and privacy:** masking, blocking, enforced system prompts, and logs that keep metadata only, unless you turn on a policy. See [guardrails](https://m7gtw.com/docs/features/feature-guardrails/).
- **Evals and observability:** datasets, experiments, LLM judges, span trees in the gateway's own PostgreSQL, OTLP and Prometheus. See [evals](https://m7gtw.com/docs/features/feature-evals/) and [observability](https://m7gtw.com/docs/features/feature-observability/).
- **Teams and organizations:** virtual keys, roles, OIDC, SCIM and secret managers. See [access](https://m7gtw.com/docs/features/feature-access/).
- **Console** at `/ui`: analytics, logs, Playground, providers, models, budgets, guardrails, evals and administration.

Every feature is listed with its flag and default in [All features](https://m7gtw.com/docs/features/).

## Deploy

Every mode runs the same binary, configuration and console. They differ in how the configuration, the secrets and **PostgreSQL**, which is mandatory, reach the gateway.

| Mode | When to use it | Quickstart | Deploy guide |
| --- | --- | --- | --- |
| [Docker Compose](#docker-compose) | One machine, evaluation, a small team | [Quickstart](https://m7gtw.com/docs/start/quickstart/) | [Docker Compose](https://m7gtw.com/docs/operate/deployment-modes/#docker-compose) |
| [Local Kubernetes with Terraform](#local-kubernetes-with-terraform) | minikube, k3s, k3d, kind or Docker Desktop on your machine | [Three commands](https://m7gtw.com/docs/start/quickstart/#local-kubernetes-with-terraform) | [Reach the gateway](https://m7gtw.com/docs/start/quickstart/#reach-the-gateway) |
| [Helm](#helm) | Kubernetes with values, bundled or external PostgreSQL, Ingress | [Installing with Helm](https://m7gtw.com/docs/operate/operations/#installing-with-helm) | [Kubernetes in production](https://m7gtw.com/docs/operate/kubernetes-production/) |
| [Kustomize](#kustomize) | Kubernetes from plain manifests and your overlays | [Installing with Kustomize](https://m7gtw.com/docs/operate/operations/#installing-with-kustomize) | [Kubernetes in production](https://m7gtw.com/docs/operate/kubernetes-production/) |
| [Native binary and NPX](#native-binary-and-npx) | A VM or host without containers | [Binary and NPX](https://m7gtw.com/docs/operate/deployment-modes/#binary-and-npx) | [Managed PostgreSQL](https://m7gtw.com/docs/operate/managed-postgres/) |
| [Offline bundle](#offline-bundle) | An environment without internet access | [Prepare](https://m7gtw.com/docs/operate/offline-bundle/#prepare) | [Offline bundle](https://m7gtw.com/docs/operate/offline-bundle/) |

Before production, read [security and trust](https://m7gtw.com/docs/security/trust/) and [operations](https://m7gtw.com/docs/operate/operations/).

### Docker Compose

This brings up the gateway and PostgreSQL on one machine. No collector starts; telemetry export is off until you [turn it on](https://m7gtw.com/docs/features/observability/#send-telemetry-to-your-collector). The example builds the image from source. To run a published release instead, set `GATEWAY_IMAGE=ghcr.io/m7gtw/gateway:0.0.1` and skip the build.

```sh
git clone https://github.com/m7gtw/gateway.git m7gtw && cd m7gtw
export GATEWAY_IMAGE=gateway:local
scripts/build-image.sh "$GATEWAY_IMAGE"
python3 scripts/bootstrap-local-secrets.py --target docker
docker compose --env-file deploy/docker/.env.local \
  -f deploy/docker/compose.yaml up --no-build -d --wait
```

**Expected:** every service is healthy, the console answers at `http://localhost:8080/ui/`, and the tokens are in `deploy/docker/`. The [Quickstart](https://m7gtw.com/docs/start/quickstart/) continues with the first call, the console and shutting down. The [Docker Compose](https://m7gtw.com/docs/operate/deployment-modes/#docker-compose) guide covers the variables and [your own infrastructure](https://m7gtw.com/docs/operate/deployment-modes/#external-infrastructure).

### Local Kubernetes with Terraform

This installs into the cluster your current `kubectl` context points at. Terraform creates the namespace, the Secret and the Helm release, then keeps a port-forward running, so the printed URLs work as soon as `apply` ends.

```sh
curl -fLO https://m7gtw.com/docs/downloads/m7gtw-terraform-local.zip
unzip m7gtw-terraform-local.zip && cd m7gtw-terraform-local
terraform init
terraform apply
terraform output -raw admin_token   # sign in to the console with it
```

**Expected:** `Apply complete!`, then the console at `http://localhost:8080/ui/`. `terraform destroy` removes everything. The steps, the variables and the `nodeport` and `loadbalancer` options are in [local Kubernetes with Terraform](https://m7gtw.com/docs/start/quickstart/#local-kubernetes-with-terraform).

### Helm

The chart installs the gateway and its PostgreSQL. It can also render an Ingress, and an example Collector with `collector.enabled=true`. Create the `gateway-secrets` Secret first (`scripts/bootstrap-local-secrets.py --target kubernetes` writes its values), then install the release:

```sh
helm upgrade --install gateway oci://ghcr.io/m7gtw/charts/gateway \
  --version <version> -n m7gtw --create-namespace --atomic --wait
kubectl -n m7gtw rollout status deployment/gateway-gateway
```

Install from the checkout with `deploy/helm/gateway` in place of the OCI address. The values table, the external database, Ingress and upgrades are in [installing with Helm](https://m7gtw.com/docs/operate/operations/#installing-with-helm). Several zones and regions are in [Kubernetes in production](https://m7gtw.com/docs/operate/kubernetes-production/).

### Kustomize

This uses plain manifests and your overlays, with PostgreSQL included. Use server-side apply, because the OpenAPI contract in the ConfigMap is larger than the client-side annotation allows. The namespace, the Secret and the field manager to use are in [installing with Kustomize](https://m7gtw.com/docs/operate/operations/#installing-with-kustomize).

```sh
kubectl apply --server-side -k .
kubectl -n m7gtw rollout status statefulset/gateway-postgres
```

### Native binary and NPX

One Go binary with the console built in; NPX launches the same binary through Node. Bring your own PostgreSQL ([managed PostgreSQL](https://m7gtw.com/docs/operate/managed-postgres/)).

```sh
python3 scripts/bootstrap-local-secrets.py --target local
set -a; . deploy/local/.env.local; set +a
# GATEWAY_DATABASE_URL points at 127.0.0.1:5432 with the generated password;
# change it for your own PostgreSQL, or start the pinned one from the guide.
go run ./cmd/gateway validate
go run ./cmd/gateway
```

Building from source needs the console assets first ([Development](#development)). The package, PostgreSQL in a container, Windows, and stopping a gateway started through NPX are in [binary and NPX](https://m7gtw.com/docs/operate/deployment-modes/#binary-and-npx). The commands are in the [CLI](https://m7gtw.com/docs/reference/cli/) reference.

### Offline bundle

This packs the images, the chart and the configuration for a network with no internet access, and proves the install with the network blocked. See [offline bundle](https://m7gtw.com/docs/operate/offline-bundle/).

## Development

You need Go 1.26+, Node 22+ and PostgreSQL 16+. Build the console before the first `go run` from a fresh checkout, because the binary embeds it:

```sh
npm --prefix web ci && npm --prefix web run build
```

Then run the checks with `sh scripts/quality-gate.sh public`. It builds the gateway and the console, runs the Go tests (the PostgreSQL ones against a database it starts and removes), the console and client tests, and the static checks. CI runs the same gate on every push and pull request. Never commit a token or a provider key.


| Read | For |
| --- | --- |
| [AGENTS.md](AGENTS.md) | The standing engineering rules for anyone changing this repository |
| [CHANGELOG](CHANGELOG.md) · [RELEASED.md](RELEASED.md) | What changed, and what each version published |
| [Documentation](https://m7gtw.com/docs/) | How every feature works, with its flags and defaults |

## Editions and licence

m7gtw is one binary in two editions. The Community Edition is free under the [Apache License, Version 2.0](LICENSE); the Enterprise Edition, the code under `ee/`, is under the [m7gtw Enterprise License](ee/LICENSE) and needs a licence key in production. Which edition each feature belongs to, and the three promises (a free feature never becomes paid, security fixes reach both editions at once, an expired key falls back to Community), are in [editions and licences](https://m7gtw.com/docs/operate/editions/). Contributions follow the [contributor licence agreement](CLA.md).

## Security and conduct

Report vulnerabilities by the [disclosure policy](https://m7gtw.com/docs/security/vulnerability-disclosure/), not in a public issue. Everyone taking part follows the [code of conduct](CODE_OF_CONDUCT.md). Cost estimates are advisory and do not replace a reconciled invoice.
