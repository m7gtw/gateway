# m7gtw

<p align="center"><a href="https://m7gtw.com"><img src=".github/readme/logo-animated.svg" width="128" alt="m7, the m7gtw mascot"></a></p>

<p align="center"><strong>A self-hosted AI gateway with its own console.</strong></p>

> [!NOTE]
> **In active development.** m7gtw runs today, and its console, defaults and APIs still change between releases. Pin a version and read the [change log](CHANGELOG.md) before you upgrade.

<p align="center"><a href="https://github.com/m7gtw/gateway/actions/workflows/ci.yml"><img src="https://github.com/m7gtw/gateway/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a> <a href="https://github.com/m7gtw/gateway/actions/workflows/codeql.yml"><img src="https://github.com/m7gtw/gateway/actions/workflows/codeql.yml/badge.svg?branch=main" alt="CodeQL"></a> <a href="https://scorecard.dev/viewer/?uri=github.com/m7gtw/gateway"><img src="https://api.scorecard.dev/projects/github.com/m7gtw/gateway/badge" alt="OpenSSF Scorecard"></a></p>

m7gtw is written in Go and runs on your own infrastructure. Your apps and agents call one gateway, in the OpenAI, Anthropic or Gemini format or over MCP, A2A and AG-UI, and m7gtw routes each call to a model provider, a tool server or an agent. It handles cost, budgets, guardrails, evals and traces along the way, and keeps its records in your PostgreSQL. No request passes through our servers.

<p align="center"><a href="https://m7gtw.com">Website</a> · <a href="https://m7gtw.com/docs/">Docs</a> · <a href="https://m7gtw.com/docs/start/quickstart/">Quickstart</a> · <a href="https://m7gtw.com/docs/features/">All features</a> · <a href="https://m7gtw.com/docs/features/supported-clients/">Supported clients</a> · <a href="https://m7gtw.com/docs/api/">API reference</a> · <a href="https://m7gtw.com/docs/benchmarks/reproduction/">Benchmarks</a> · <a href="https://m7gtw.com/llms.txt">llms.txt</a></p>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset=".github/readme/request-path-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset=".github/readme/request-path-light.svg">
  <img src=".github/readme/request-path-light.svg" width="960" alt="The request path. Your apps and agents call m7gtw, one Go binary with routing and fallback, cost and budgets, guardrails, built-in evals, multi-tenancy, the console, analytics, the catalog, the API and more. m7gtw routes to AI models, MCP, agents, IDEs, bots and more, with observability across the path over OpenTelemetry: metrics, logs, traces, replay and end-to-end request journeys.">
</picture>

<p align="center"><strong>The console at <code>/ui</code>: requests, tokens and their trend over time, read from the gateway's own records.</strong></p>

<p align="center"><img src=".github/readme/console-usage-dark.webp" width="960" alt="The console's Usage page in the dark theme: requests, reported tokens and token coverage for the last seven days, with demand and token charts. Synthetic data."></p>

<p align="center"><sub>The Usage page over seven days, dark theme. Synthetic data.</sub></p>

## Quickstart

This runs the published `0.1.9` image and PostgreSQL on one machine with Docker Compose. You need Docker with the Compose plugin, Git and Python 3. The OpenAI key is for the example model; without it, everything but the call to OpenAI works.

```sh
git clone https://github.com/m7gtw/gateway.git m7gtw && cd m7gtw
git checkout v0.1.9
export GATEWAY_IMAGE=ghcr.io/m7gtw/gateway:0.1.9
export OPENAI_API_KEY=sk-...
python3 scripts/bootstrap-local-secrets.py --target docker
docker compose --env-file deploy/docker/.env.local \
  -f deploy/docker/compose.yaml up --no-build -d --wait
```

Instead of an API key, you can use your own provider plan: Claude Code signed in with a Claude plan, Codex signed in with a ChatGPT plan, or the Antigravity CLI signed in with a Google Antigravity plan (flag `google_code_assist` too, at the risk of Google's terms, which the docs spell out), through [subscription passthrough](https://m7gtw.com/docs/features/subscription-passthrough/) (flag `subscription_passthrough`, off by default). The client keeps its own sign-in and sends your gateway key in `X-Gateway-Key`. A plan serves only the person who owns it, never a team.

Then make the first call with the client key the script wrote:

```sh
export TOKEN=$(cut -d= -f2- deploy/docker/client-token.env.local)
curl -s http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"model":"chat-default","messages":[{"role":"user","content":"Hello!"}]}'
```

**Expected:** a Chat Completions object with the model's reply. Then `python3 scripts/console-sign-in.py --target docker` prints the console's address (`http://localhost:8080/ui/`) and offers to copy the admin token to the clipboard and open the console; it never prints the token, which stays in `deploy/docker/admin-token.env.local`. An existing app only changes its base URL to `http://localhost:8080/v1`. The [Quickstart](https://m7gtw.com/docs/start/quickstart/) explains each step, what to do when one fails, and how to shut down.

The same binary also runs with [Terraform on a local Kubernetes](https://m7gtw.com/docs/start/quickstart/#local-kubernetes-with-terraform), [Helm](https://m7gtw.com/docs/operate/operations/#installing-with-helm), [Kustomize](https://m7gtw.com/docs/operate/operations/#installing-with-kustomize), [as a native binary or through NPX](https://m7gtw.com/docs/operate/deployment-modes/#binary-and-npx), from a [release binary](https://m7gtw.com/docs/start/install-binary/) (releases after 0.0.1), and from an [offline bundle](https://m7gtw.com/docs/operate/offline-bundle/). [Deployment modes](https://m7gtw.com/docs/operate/deployment-modes/) compares them. Before production, read [security and trust](https://m7gtw.com/docs/security/trust/) and [operations](https://m7gtw.com/docs/operate/operations/).

### Deploy on a hosted platform

Each template starts the published image next to a managed PostgreSQL, with no credential in the template; the console's first visit creates the administrator from a one-use setup token the platform generated.

[![Deploy to Render](https://render.com/images/deploy-to-render-button.svg)](https://render.com/deploy?repo=https://github.com/m7gtw/gateway&blueprintPath=deploy/platforms/render/render.yaml)
[![Deploy on Railway](https://railway.com/button.svg)](https://railway.com/deploy/m7gtw)
[![Deploy to DigitalOcean](https://www.deploytodo.com/do-btn-blue.svg)](https://cloud.digitalocean.com/apps/new?repo=https://github.com/m7gtw/gateway/tree/main)

Google Cloud Run, Azure Container Apps and AWS have one Terraform folder each: Cloud Shell opens the Google Cloud folder with Terraform ready, and the other two badges lead to their steps.

[![Open in Cloud Shell](https://gstatic.com/cloudssh/images/open-btn.svg)](https://shell.cloud.google.com/cloudshell/editor?cloudshell_git_repo=https://github.com/m7gtw/gateway&cloudshell_workspace=deploy/platforms/gcp)
[![Deploy on Azure](https://img.shields.io/badge/Deploy_on-Azure-0078D4?logo=microsoftazure&logoColor=white)](https://m7gtw.com/docs/operate/hosted-platforms/#azure-container-apps)
[![Deploy on AWS](https://img.shields.io/badge/Deploy_on-AWS-232F3E?logo=amazonwebservices&logoColor=white)](https://m7gtw.com/docs/operate/hosted-platforms/#aws-with-ecs-on-fargate)

[Deploy on a hosted platform](https://m7gtw.com/docs/operate/hosted-platforms/) covers every option, its cost and the first sign-in.

## What it does

- **One endpoint for every app:** Chat Completions, Responses, Anthropic Messages and Gemini, plus embeddings, images, speech, transcription, video, OCR, Realtime, batches, files and vector stores. See [capabilities](https://m7gtw.com/docs/features/capabilities/).
- **134 provider presets:** provider keys stay in the gateway. See [providers](https://m7gtw.com/docs/features/feature-providers/).
- **Tools and agents:** MCP servers, A2A agents and AG-UI agents behind the same keys, team permissions and logs as models; credentials stay in the gateway. See [MCP and agents](https://m7gtw.com/docs/features/feature-mcp-agents/).
- **Coding agents:** Claude Code and Codex through the gateway; the console gives a ready command for a key whose routes allow them. See [coding tools](https://m7gtw.com/docs/features/providers/#coding-tools-behind-the-gateway).
- **Bots and agent apps:** OpenClaw, Hermes Agent, nanobot, Nod, Tucano and OpenBot through the gateway, each with settings checked in a real run. See [bots and agent apps](https://m7gtw.com/docs/features/bots-and-agent-apps/).
- **Routing and resilience:** fallback, weights, latency, cost, tags, circuit breaker and retries. See [routing](https://m7gtw.com/docs/features/feature-routing/).
- **Cost and budgets:** prices from public catalogs, with budgets and token limits checked before the provider is called. See [costs](https://m7gtw.com/docs/features/feature-costs/).
- **Guardrails and privacy:** masking, blocking and enforced system prompts; logs keep metadata only unless a policy says otherwise. See [guardrails](https://m7gtw.com/docs/features/feature-guardrails/).
- **Evals and observability:** datasets, experiments, LLM judges and span trees, with OTLP and Prometheus export. See [evals](https://m7gtw.com/docs/features/feature-evals/) and [observability](https://m7gtw.com/docs/features/feature-observability/).
- **Teams and access:** virtual keys, roles, OIDC, SCIM and secret managers. See [access](https://m7gtw.com/docs/features/feature-access/).
- **Console at `/ui`:** analytics, logs, Playground, providers, budgets, guardrails, evals and administration. See [the console](https://m7gtw.com/docs/features/console/).

Every feature is listed with its flag and default in [All features](https://m7gtw.com/docs/features/).

## Performance

| Measure | m7gtw |
| --- | --- |
| Latency added per request, p50, concurrency 1 | +2.5 ms |
| Throughput, concurrency 32 | 2,300 req/s |
| CPU per request, concurrency 1 | 0.37 ms |
| Peak memory, concurrency 1 | 28 MB |

Production mode (PostgreSQL written on every request) against an instant simulated upstream. A development build before 0.0.1, measured on 2026-11-15 on a 12-core Apple Silicon desktop with the gateway in a container limited to 2 CPUs. The [results](https://m7gtw.com/docs/performance/overview/) list every scenario and the [method](https://m7gtw.com/docs/performance/method/) shows how to reproduce them.

## Community and Enterprise

m7gtw is one binary in two editions. The Enterprise features ship in the same binary, configuration and console: they run when their flags are on and a licence key or trial is active, with nothing else to install.

| | Community | Enterprise |
| --- | --- | --- |
| **Licence** | [Apache License, Version 2.0](LICENSE) | [m7gtw Enterprise License](ee/LICENSE), the code under `ee/`; production use needs a licence key |
| **What it covers** | The whole gateway: providers, routing, fallbacks, retries, caching, budgets and token limits, keys and teams, usage and cost analytics, logs and traces, basic guardrails, MCP, alert rules, the console and the Playground | Single sign-on (OIDC, SAML) and SCIM, organizations and custom roles, key rotation and external secret managers, guardrail policies, evaluations, experiments and agent simulation, audit export and tamper evidence, redaction of stored content, topics, request replay |
| **Cost** | Free | A fourteen-day trial, then a subscription |

Three promises hold for both: a free feature never becomes paid, security fixes reach both editions at the same time, and an expired key falls back to Community while the gateway keeps serving. A licence key is verified locally, with no network call.

[Editions and licences](https://m7gtw.com/docs/operate/editions/) · [The fourteen-day trial](https://m7gtw.com/docs/operate/licensing/#fourteen-day-trial) · [Contact](https://m7gtw.com/docs/start/support/#contact) (`contact@m7gtw.com`)

## Contributing

You need Go 1.26+, Node 22+ and PostgreSQL 16+. Build the console before the first `go run` from a fresh checkout, because the binary embeds it:

```sh
npm --prefix web ci && npm --prefix web run build
```

The checks are `scripts/quality-gate.sh public`, which CI runs on every push and pull request. It builds the gateway and the console, runs the Go tests (the PostgreSQL ones against a database it starts and removes), the console and client tests, and the static checks. Never commit a token or a provider key.

The gate runs in CI only: on a workstation the script refuses and names the one path, a branch, then `python3 scripts/integration-pipeline.py --title TITLE --body-file FILE` (FILE is the pull request's description, with its verification section; it runs the tests of what the change touches in the isolated runner and opens the pull request), then the pull request's CI. That run also holds the release gate and the release build; the race round, the fuzzing and the browser suite run daily on `main`.

The [validation runner](docs/validation-isolation.md) supplies isolated PostgreSQL and cache fixtures. Maintainers also read the [architecture](docs/architecture.md). The docs site build is `npm --prefix docs-site ci && npm --prefix docs-site run build`.

[AGENTS.md](AGENTS.md) holds the engineering rules for anyone changing this repository. Contributions follow the [contributor licence agreement](CLA.md): sign each commit with `git commit -s`. [CHANGELOG](CHANGELOG.md) and [RELEASED.md](RELEASED.md) record what changed and what each version published.

## Security

Report a vulnerability by the [disclosure policy](https://m7gtw.com/docs/security/vulnerability-disclosure/), not in a public issue; [SECURITY.md](SECURITY.md) lists the supported versions. Each release image is signed and attested: [verifying a release image](https://m7gtw.com/docs/operate/operations/#verifying-a-release-image) shows how to check it. Everyone taking part follows the [code of conduct](CODE_OF_CONDUCT.md). Cost estimates are advisory and do not replace a reconciled invoice.

## Licence

The Community Edition is under the [Apache License, Version 2.0](LICENSE). The Enterprise Edition, the code under `ee/`, is under the [m7gtw Enterprise License](ee/LICENSE).
