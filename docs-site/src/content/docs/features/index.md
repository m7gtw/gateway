---
title: "All features"
description: "Every feature of m7gtw, grouped as in the sidebar. Each page says what the feature does, its flag and default, and how to turn it on."
---

Every feature of m7gtw, grouped as in the sidebar. Each page says what the feature does, its flag and default, and how to turn it on.

Every feature flag on one page, with its defaults: [All variables](/docs/reference/variables/).

## Providers and models

- [Providers and models](/docs/features/feature-providers/): Switching providers, or using several at once, shouldn't require changing your apps' code.
- [Model registry and public Hub](/docs/features/model-registry/): The registry distinguishes published external facts from your installation's routable aliases.
- [Public hub: MCP servers, agents and skills](/docs/features/public-hub/): The public hub at /hub lists what the operator explicitly shares: model aliases (see publish a safe alias card) and, with this feature, MCP servers, A2A agents and skills.
- [Model aliases](/docs/features/model-aliases/): Model aliases let clients keep the model names they were written with: an alias is another client name for one canonical model, and it owns nothing of its own.
- [Public model research catalog](/docs/features/public-model-research/): Open /registry to research original public model listings and their provider offers.
- [Public provider research](/docs/features/provider-research/): Use /registry/providers to browse original public providers, published model endpoints and their model/service rate listings.
- [Compare public model listings](/docs/features/model-comparison/): Open /registry/compare to select up to six original public model/service groups and inspect their offers side by side.
- [Compare workload base costs](/docs/features/workload-comparison/): Use /registry/calculator to compare the same billable-unit workload across original public offers.
- [Public general capability research](/docs/features/general-quality/): The public page /registry/quality presents the complete original general Epoch Capabilities Index (ECI) snapshot without an administrative login.
- [Coding and reported value benchmarks](/docs/features/coding-value-benchmarks/): The public research registry distinguishes general capability, task resolution and source-reported value.
- [Model lifecycle, source history and RSS](/docs/features/model-history/): The public registry can show source-declared deprecations/replacements and changes between original catalog revisions, with an RSS feed of those changes.
- [Attributed model rankings](/docs/features/model-rankings/): The Model catalog contains a separate external benchmark view.
- [Providers](/docs/features/providers/): A provider is a connection to an AI service: OpenAI, Anthropic, Bedrock in your AWS account, a vLLM on your network.
- [Maritaca AI](/docs/features/maritaca/): Maritaca AI serves the Sabiá models S5, S5 Nano, Sabiá 4, Sabiá 4 Thinking and Sabiazinho 4 through an OpenAI-compatible API.
- [Local inference](/docs/features/local-inference/): Local inference puts model servers you host behind the gateway as pools of replicas.
- [Local inference with llama.cpp](/docs/features/local-inference-llama-cpp/): llama.cpp serves GGUF models through llama-server.
- [Local inference with MLX](/docs/features/local-inference-mlx/): MLX is Apple's array framework for Apple Silicon; mlx_lm.server serves MLX models with an OpenAI-compatible API.
- [Local inference with Ollama](/docs/features/local-inference-ollama/): Ollama serves models from its own model store with an OpenAI-compatible API under /v1.
- [Local inference with vLLM on NVIDIA](/docs/features/local-inference-vllm/): vLLM serves models on NVIDIA GPUs from the image vllm/vllm-openai.
- [Network policy per provider](/docs/features/provider-network/): Use providers.network when one connection needs a different CA, client certificate or proxy from the global upstream network.
- [Native provider passthrough](/docs/features/passthrough/): A passthrough alias exposes an operator-selected native provider action through the gateway.
- [Supported clients](/docs/features/supported-clients/): Which coding clients, agents and bots work through the gateway, and how.
- [Subscription passthrough](/docs/features/subscription-passthrough/): Subscription passthrough lets a person who is signed in to their own provider plan, in the provider's official coding client, use that plan through the gateway.
- [Bots and agent apps](/docs/features/bots-and-agent-apps/): Personal agents, self-hosted bots and desktop AI teammates reach a model in one of two ways.
- [Provider credential pools](/docs/features/provider-credentials/): A provider can retain one legacy API key or declare a pool of named static credentials.
- [Capabilities and routes](/docs/features/capabilities/): A capability is something a model (alias) can do: chat, generate an image, transcribe audio.
- [Speech](/docs/features/speech/): The speech route, POST /v1/audio/speech, turns text into audio.
- [File inputs and file slicing](/docs/features/file-inputs/): Gemini reads documents, spreadsheets, images, audio and video as part of a request, and bills only the part of a file it is told to read: a page range of a PDF, one sheet of a…
- [Protocol translation](/docs/features/protocol-translation/): The gateway lets any of the four client routes reach any of the six provider protocols, so a Messages client (Claude Code, the Anthropic SDKs) can use a GPT, Gemini or Bedrock…
- [Prompt caching for Claude](/docs/features/prompt-caching/): Claude reads a prompt prefix from its cache only up to a point the request marks with cache_control, and the gateway carries those marks to every Claude target or places them…
- [Decisions](/docs/features/decisions/): Decision models answer typed questions about a text, with probabilities and validated labels instead of JSON you hope a chat model got right.

## Routing and resilience

- [Routing and resilience](/docs/features/feature-routing/): Providers go down, slow down and change their prices.
- [Weights and per-target capacity](/docs/features/routing-and-admission/): Two tools for when you have more than one target for the same model.
- [Cost, occupancy, tags and semantic fallbacks](/docs/features/routing-strategies/): Four ways to decide which target serves a request, beyond the declared order and weights.
- [Conditional target routing](/docs/features/conditional-routing/): Use targets.when to restrict which upstream connections may serve an alias for an authenticated key, its team and admitted usage tags, and, with request attributes, for what the…
- [Context window check before dispatch](/docs/features/context-window-check/): The gateway can skip a target whose context window a prompt clearly exceeds, before calling it.
- [Automatic routing](/docs/features/auto-routing/): An "auto" alias decides, for each request, which model serves it.
- [Latency routing](/docs/features/latency-routing/): With two targets for the same model, the gateway can prefer the one that is responding faster right now.
- [Adaptive routing](/docs/features/adaptive-routing/): With two or more targets for one alias, the gateway can order them by how healthy each provider connection and its keys have been on its own recent traffic.
- [Canary routing](/docs/features/canary-routing/): A canary sends a share of an alias's traffic to one new target while the rest stays on the targets you trust.
- [Destination health and circuit breakers](/docs/features/resilience/): Use passive circuits to stop repeatedly calling a failing destination.
- [Circuit breaker policy management](/docs/features/resilience-management/): Adjust the circuit breaker threshold and duration from the console or the API, without editing YAML or restarting.
- [Stream timeouts](/docs/features/stream-timeouts/): Bound a streaming operation without cutting a healthy answer at the ordinary request timeout.
- [Inference retries](/docs/features/inference-retries/): A transient 429 or 503 does not have to become an error for the client.
- [Request parameter policy](/docs/features/request-parameter-policy/): The request parameter policy sets request parameters per target, in the gateway, so applications stay unchanged and each fallback target gets the parameters it needs.

## Costs and pricing

- [Costs and pricing](/docs/features/feature-costs/): Without controls, AI cost only shows up on the next month's invoice.
- [Advisory cost calculator](/docs/features/cost-calculator/): Estimate the base model rate for a stated quantity before sending a request.
- [Automatic pricing](/docs/features/automatic-pricing/): You don't need to enter the price of every model.
- [Service-tier pricing](/docs/features/service-tier-pricing/): The gateway prices each answer at the service tier the provider reports in it, from the same identified price sources as the standard rate.
- [Valuation: the cost of each call](/docs/features/usage-valuation/): Each recorded request gets an estimated cost in dollars, calculated with the price at that moment and the tokens the provider reported.
- [Display currency](/docs/features/display-currency/): The gateway counts, budgets and enforces in USD, always; display currency only changes how amounts are shown.
- [Prompt compression](/docs/features/prompt-compression/): An alias can compact the Chat prompts it receives before they reach the provider, conservatively: extra empty lines in prose and exact repeated messages.
- [Budgets and TPM](/docs/features/budgets-and-tpm/): Budgets and TPM reserve capacity before a call reaches the provider, then settle against the usage it reports.
- [Attribution, TPD and budget alerts](/docs/features/quota-governance/): These are additions to budgets and TPM, under the same flags.
- [Protected budget and TPM profiles](/docs/features/quota-protocols/): A budget is only reliable if the gateway can measure what the call consumed, so each type of call has a protected profile: what the request must carry for the reservation to be…
- [Financial reconciliation](/docs/features/quota-finance/): Financial reconciliation resolves budget reservations whose settlement never happened, with proofs, and compares what the gateway estimated with what the provider actually charged.
- [Provider cost connectors](/docs/features/billing-connectors/): A cost connector reads a provider's organization cost report directly, with an administrative credential you supply, and imports it into the financial reconciliation ledger.
- [Optimization insights](/docs/features/optimization-insights/): Optimization insights explain what the gateway's cost features did and where more could be saved, with evidence you can check: the sample, the window, the exact approved rate…
- [Native billing imports](/docs/features/native-billing-imports/): Compare what the gateway estimated with what the provider charged.
- [Video with a budget (Runway)](/docs/features/quota-video/): Generating video takes minutes and is billed per second.
- [Manual price book](/docs/features/pricing/): The manual price book records by hand the prices that automatic pricing does not cover.
- [Price book management](/docs/features/price-book-management/): Price book management lets you edit the manual price book from the console or the API, with a revision history and a revert to the YAML at any time.
- [Catalog review and price archive](/docs/features/catalog-review/): With catalog_review, nothing the gateway reads from a public catalog or a provider's model list takes effect by itself.

## Access and governance

- [Access and governance](/docs/features/feature-access/): Every app needs its own credential, every team its own ceiling, and every change an author.
- [Keys, teams and roles](/docs/features/access-control/): This page covers who may call the API and who may administer the gateway: virtual keys, teams and their policies, access groups, request and concurrency limits, and console roles…
- [Custom permission ceilings](/docs/features/custom-roles/): Give a named console user a smaller, explicit set of actions while preserving the user's existing built-in role and team boundaries.
- [Request rate limits](/docs/features/rate-limits/): Rate policies cap the requests a key sends: every request of a key counts, whatever the route, unless this page lists it as exempt.
- [Request ceilings](/docs/features/request-ceilings/): Request ceilings limit what one request may ask for, per organization, team, key and end user: the output tokens, the reasoning effort, and the model a request gets when it names…
- [External authorization](/docs/features/external-authorization/): With external_authorization on, the gateway asks a service you run for one decision about every client request it has already admitted.
- [SSO login (OIDC)](/docs/features/oidc/): Console users sign in with their corporate account (Google, Keycloak, Okta, authentik, Auth0, or any OpenID Connect provider), with no new password to manage.
- [Multiple OIDC login providers](/docs/features/oidc-providers/): Offer several corporate sign-in buttons on the console login screen.
- [Google and Microsoft console login](/docs/features/oidc-vendors/): Use named OIDC providers to offer Google and Microsoft Entra ID beside other corporate login buttons.
- [Require MFA proof from a federated identity provider](/docs/features/federated-mfa/): Use an explicit assurance policy to require stronger authentication on a configured OIDC or SAML console login.
- [Native console MFA](/docs/features/native-mfa/): Native MFA adds a second factor after the console's first factor: an authenticator-app code (TOTP, RFC 6238), a passkey (WebAuthn), or a one-time recovery code.
- [Group-restricted OIDC login](/docs/features/oidc-groups/): Only people in the right IdP groups get into the console.
- [Logout with SSO](/docs/features/oidc-logout/): Two logout directions for those who sign in to the console through SSO.
- [SSO login (SAML)](/docs/features/saml/): Console users sign in with a corporate SAML 2.0 identity provider (Keycloak, Microsoft Entra ID, Okta, ADFS, or any IdP that signs its responses).
- [Just-in-time user provisioning](/docs/features/jit-provisioning/): With federated_jit, the first OIDC or SAML login of a person who has no local user creates one, as long as the identity is on an allowlist.
- [Invitations by e-mail](/docs/features/invitation-email/): With invitation_email, a console invitation can go straight to the invitee over SMTP.
- [IdP groups to team membership](/docs/features/idp-team-sync/): With idp_team_sync, exact group IDs from your identity provider decide part of each user's team memberships: an OIDC claim, a SAML attribute or SCIM groups.
- [LDAP and Active Directory groups](/docs/features/ldap-groups/): Sync LDAP or Active Directory groups to team memberships through the identity provider that already reads your directory: the provider passes the groups on, and idp_team_sync maps…
- [Provisioning with SCIM](/docs/features/scim/): The IdP (Entra ID, Okta, authentik, Keycloak with an extension) creates and deactivates console users on its own.
- [Organizations](/docs/features/organizations/): An organization sits above teams: a business unit, a customer, a subsidiary.
- [Organization admins](/docs/features/organization-admins/): With organization_admins, the gateway runs in a multi-tenant mode: the org_admin console role administers exactly one organization and nothing outside it.
- [Feature plans for teams and organizations](/docs/features/entitlements/): Plans add a feature ceiling to authorization.
- [Key expiry, tags and lifecycle policy](/docs/features/key-policy/): A key can have no expiration, an explicitly selected duration or an absolute UTC deadline.
- [Key rotation](/docs/features/key-rotation/): Change a virtual key's secret without taking applications down.
- [Disable and trash](/docs/features/disable-and-trash/): Disabling is the everyday, reversible action for managed keys, teams and console users: the object stops working at once and comes back unchanged when you enable it.
- [Managed credential cache](/docs/features/managed-key-cache/): The optional managed credential cache reduces repeated authentication lookups for previously verified managed bearer keys.
- [Key owners and workloads](/docs/features/identity-ownership/): Every key can have an owner: a console user or a workload (agent, job, service) on the same team.
- [JWT for inference](/docs/features/jwt-inference/): Instead of distributing virtual keys, your applications can call the gateway with a JWT access token issued by your identity provider.
- [Usage tags](/docs/features/usage-tags/): Tag each request with an environment, application, or cost center, and then filter and group usage and cost by those tags.
- [Attribution groups](/docs/features/attribution-groups/): An attribution group is a financial grouping of one team's traffic: an application, a harness (a coding agent or batch runner), a repository or any custom grouping.
- [Customer portal](/docs/features/customer-portal/): The customer portal lets an operator that sells AI usage to its own customers budget, enforce and report that usage per customer.
- [Content capture](/docs/features/content-capture/): Content capture stores the request and response bodies of a team's inference requests in PostgreSQL, encrypted, for a bounded time.
- [Data governance: legal holds, audit retention, tamper evidence and end-user deletion](/docs/features/data-governance/): These controls decide how long the gateway keeps evidence, and what it erases on request.

## Guardrails

- [Guardrails](/docs/features/feature-guardrails/): Guardrails inspect text before it goes to the provider and, if you want, the response before it goes back to the app, and they mask what is sensitive or block the request.
- [Guardrails](/docs/features/guardrails/): Guardrails inspect text before it goes to the provider and, if you want, the answer before it goes back to the app.
- [Judge guardrails](/docs/features/judge-guardrails/): A judge guardrail uses one of your evaluators as a guardrail: before the request reaches the provider (input) or before the answer reaches the app (output), the gateway asks the…
- [Extensions](/docs/features/extensions/): Extensions let an operator add small pieces of logic to the gateway - today a custom guardrail - without changing the gateway itself and without giving that logic access to the…

## Cache

- [Cache](/docs/features/feature-cache/): Repeated questions cost the same every time.
- [Exact cache for embeddings and moderation](/docs/features/exact-cache/): Indexing the same documents again, or moderating the same text twice, doesn't have to cost another call.
- [Chat answer cache](/docs/features/semantic-cache/): A chat question that was already answered can come back from the cache, without calling the provider.

## Observability

- [Observability](/docs/features/feature-observability/): The gateway records every request with its request_id and W3C trace, shows aggregate usage, and warns you when a limit is getting close.
- [Logs, traces and metrics](/docs/features/observability/): The gateway gives every request an ID, propagates the W3C trace to the provider, records the metadata in the console and exports logs, traces and metrics to the tools you already…
- [Traces and the span store](/docs/features/traces/): The span store keeps every step of a request as a timed, costed span in the gateway's own PostgreSQL database, next to the request log, so you can open any request as a tree…
- [Trace explorer](/docs/features/trace-explorer/): The Traces screen answers two questions about the traffic the gateway serves: which requests behaved a certain way, and what happened inside one of them.
- [Sessions and end users](/docs/features/sessions-and-users/): Two more scopes of the Traces screen group the traffic the way people think about a product: by conversation and by customer.
- [Agent usage](/docs/features/agent-usage/): The Agent usage page shows the agents that call models through the gateway: how much each is used, how fast it answers, what it costs and how often it fails, and how its versions…
- [Query language and saved views](/docs/features/query-language/): The gateway has one query language.
- [Application spans over OTLP](/docs/features/otlp-ingest/): Your application can send its own OpenTelemetry spans to the gateway, which joins them with the gateway's spans of the same request into one trace.
- [Public trace, evaluation and evaluator API](/docs/features/public-trace-api/): This page explains how code outside the console reads a team's traces, evaluation results and evaluators with a key of that team.
- [Agent runs recognized from traffic](/docs/features/agent-recognition/): Agent recognition groups the dozens of model calls a coding agent makes for one user request into runs, with nothing installed on the client.
- [Request audit events](/docs/features/request-events/): Request audit events give an audit or billing pipeline one JSON line per finished inference request on the gateway's standard output, with a versioned shape.
- [Response headers for clients](/docs/features/response-headers/): This page lists the response headers the gateway can add to inference answers and how to turn each one on.
- [Provider request labels](/docs/features/provider-request-labels/): Provider request labels put the caller's organization, team and key ID on every generateContent call the gateway sends to a Vertex AI target, so the Google Cloud bill can be…
- [Analytics](/docs/features/analytics-experience/): Analytics shows who consumed what, how much, how it changed and what needs investigating, right in the console, without Grafana.
- [Analytics store](/docs/features/analytics-store/): The analytics store is an optional read store for long-window usage analytics and sparse request-log filters: the gateway copies the usage events from PostgreSQL into it, and each…
- [Saved analytics views and dashboards](/docs/features/analytics-saved-views/): A saved view keeps a set of analytics filters, a time range and up to eight dashboard widgets under your own console identity, so you can reopen the same slice later or share it…
- [Custom dashboards](/docs/features/dashboards/): A dashboard is a page you build yourself: charts of the gateway's metrics over time, single figures and notes, laid out in the order you choose.
- [External usage connectors](/docs/features/external-usage/): An external usage connector reads a provider's own usage report, which includes traffic that did not pass through this gateway: a coding tool billed to an API organization, a…
- [m7 ai](/docs/features/ask-ai/): m7 ai answers questions about the gateway in plain language from the console, in any language you ask in, with the data you are allowed to see and nothing else.
- [Analytics export](/docs/features/analytics-export/): Analytics export takes the usage summary into a spreadsheet or your monthly report: the same view you see in Analytics, as CSV.
- [Alerts](/docs/features/alerting/): Alert channels send alerts when a team crosses a budget threshold, a guardrail blocks a request, an MCP server fails its health check, or someone creates or revokes a key.
- [Alert rules](/docs/features/alert-rules/): Alert rules watch the request log and the stored spans for the conditions you call critical, such as a burst of 5xx answers on one model, a guardrail blocking a team, p95 latency…
- [Durable receipts](/docs/features/durable-usage/): Durable receipts make the gateway write a receipt to PostgreSQL before calling the provider, so every call that went out to the provider has a record.
- [Durable queues and dead letters](/docs/features/durable-queues/): Durable queues hold background work that must survive a restart, a crash or a failing destination.
- [Usage in streams](/docs/features/stream-usage/): Stream usage records the input and output tokens of streamed (SSE) answers by reading the bounded stream while the gateway relays it to the client, without changing a single byte.
- [Metadata retention](/docs/features/metadata-retention/): Metadata retention removes usage events older than the period you set, along with the valuations and finalized receipts that depend on them.

## Evals, prompts and Playground

- [Evals, prompts and Playground](/docs/features/feature-evals/): The gateway includes the full evaluation cycle: datasets, experiments, judges and human annotation on real traffic.
- [Evals](/docs/features/evals/): Before you switch models or prompts, prove that the change is an improvement.
- [Evaluators](/docs/features/evaluators/): An evaluator is a judge the gateway runs for you on a span, a trace or a session, and it writes an evaluation result on what it judged.
- [Evaluation results on spans, traces and sessions](/docs/features/evaluation-results/): With evaluation results on, every score the gateway stores becomes an evaluation result attached to what it judged: a span, a whole trace or a session.
- [Judge calls as linked, labelled traffic](/docs/features/evaluation-tracing/): A judge is a model call the gateway makes for you.
- [Experiments as traces and regression suites](/docs/features/experiment-traces/): An experiment item is one trace: the item's model call and every judge that scored it, nested, with the cost of each from the request log.
- [Agent evaluations](/docs/features/agent-evaluations/): An agent evaluation answers one question with numbers: which agent configuration or model solves your tasks most often, and at what cost per solved task.
- [Agent simulation](/docs/features/agent-simulation/): An agent simulation tests a conversational agent before real users do.
- [Evaluation metrics and the Quality view](/docs/features/evaluation-metrics/): With features.evaluation_metrics on, every evaluation result is also a metric.
- [Evaluation monitors](/docs/features/evaluation-monitors/): A monitor watches one number about a team's evaluations and tells a channel when it crosses a threshold and when it recovers.
- [Route experiments](/docs/features/route-experiments/): A route experiment scores the two sides of a canary alias with one of your evaluators, and can roll the canary back when its quality falls.
- [Wasted spend and failure insights](/docs/features/failure-insights/): Usage → Insights answers two questions about a time range: what did we pay for nothing, and what keeps failing.
- [Topics](/docs/features/topics/): Topics answers the question a request log cannot: what is all this traffic about?
- [Human review](/docs/features/human-review/): People are the reference a judge is measured against.
- [Prompt registry](/docs/features/prompt-registry/): Keep your product's prompts in one place, with versions, explicit publishing and history.
- [Delegate prompt authoring and publication](/docs/features/prompt-delegation/): Give an existing team's named members explicit rights to author drafts, publish reviewed revisions or revert/delete prompts.
- [Enforced system prompt](/docs/features/enforced-system-prompt/): An enforced system prompt attaches a reviewed prompt registry publication to a Chat alias with models.system_prompt, and the gateway applies it even when the client does not…
- [Playground](/docs/features/playground/): The Playground lets you try a model right in the console: chat, compare up to three models side by side with the same question, generate an image or audio, ask a decision model…

## MCP and agents

- [MCP and agents](/docs/features/feature-mcp-agents/): The gateway puts MCP servers, A2A agents and AG-UI agents behind the same access control as models.
- [MCP tools](/docs/features/mcp-execution/): The gateway lists and calls MCP tools for API keys under the same access control as models.
- [MCP ingress](/docs/features/mcp-ingress/): The MCP ingress makes the gateway an MCP server, so any MCP client connects to /v1/mcp/servers/{id}/mcp with a gateway key and uses the tools that key may run on that server.
- [MCP protocol revision 2026-07-28](/docs/features/mcp-protocol-2026-07-28/): The gateway can speak MCP revision 2026-07-28, the stateless revision, beside 2025-11-25, behind one operator flag.
- [MCP composition](/docs/features/mcp-composition/): Composition publishes one governed MCP endpoint, /v1/mcp, over several upstream MCP servers.
- [Management MCP](/docs/features/management-mcp/): Management MCP lets an MCP client such as Claude Code or Cursor read the gateway's own administration: models, providers, flags, keys, teams, usage, request logs, MCP servers,…
- [Artifacts](/docs/features/artifacts/): Artifacts let an agent publish a page: a self-contained HTML report, a dashboard or a Markdown document.
- [MCP execution trail](/docs/features/mcp-execution-audit/): The execution trail keeps one durable PostgreSQL record for every authorized MCP operation: each tool listing and each tool call, through the REST tool facade or the MCP ingress.
- [Scheduled MCP health and discovery](/docs/features/mcp-scheduled-health/): Scheduled checks run the MCP health check (reachability and tool discovery) in the background for the servers that opt in.
- [MCP discovery history](/docs/features/mcp-discovery-history/): Discovery history makes the recorded tool lists of an MCP server reviewable, so an administrator can see what changed before approving tools again.
- [MCP delegation](/docs/features/mcp-delegation/): Two delegated workflows let teams take part in MCP administration without gaining trust or grants.
- [MCP credential reuse](/docs/features/mcp-credential-reuse/): Credential reuse lets an MCP server use a user's per-user OAuth grant of another server, so the user does not connect the same account twice.
- [Per-user static MCP credentials](/docs/features/mcp-user-credentials/): Per-user static credentials let a console user store their own API key for an MCP server that authenticates each person with an API key rather than an OAuth grant.
- [MCP token exchange](/docs/features/mcp-token-exchange/): Token exchange (RFC 8693) lets an agent or other workload call MCP tools for an end user: the tool's server sees the user, with only the rights the call needs, and knows the call…
- [MCP tool search](/docs/features/mcp-tool-search/): Tool search answers one question: which of the MCP tools this key may run fit a short description of the task.
- [MCP code mode](/docs/features/mcp-code-mode/): Code mode lets an agent use many MCP tools without putting every tool definition in the model's context.
- [OpenAPI tools](/docs/features/mcp-openapi-tools/): The gateway can turn the operations of an OpenAPI document into tools that agents call through the same execution routes as MCP tools, with the same per-team review, grants,…
- [Asset discovery](/docs/features/asset-discovery/): Asset discovery tells an agent or developer what a gateway key can use, in one private listing for the calling key only: model aliases, MCP servers and API sources, tools and…
- [A2A agents](/docs/features/a2a-agents/): The gateway publishes your agents (A2A protocol) behind one access control.
- [AG-UI agents](/docs/features/ag-ui-agents/): The gateway puts your AG-UI agents, the agents that stream their work to a user interface, behind the same access control as models.
- [Skill registry](/docs/features/skill-registry/): The skill registry distributes skills (instruction packages with a SKILL.md, like Claude Code's) to the right teams, with immutable revisions, explicit publishing, and a hash of…
- [Skill submissions and review](/docs/features/skill-submissions/): Team members can propose skills for the skill registry without publishing them.
- [Installable skills feed](/docs/features/skill-marketplace/): A coding-agent client can install the skills of the skill registry straight from the gateway, which serves a plugin marketplace.
- [Provider-native skills](/docs/features/native-skills/): The gateway can pass Anthropic Messages requests that name provider-native skills (container.skills) through to the provider, under an explicit switch.

## Other APIs

- [Other APIs](/docs/features/feature-apis/): Besides chat, the gateway serves the other API families that SDKs expect, with the same controls: key, team, quotas, logs and trace.
- [Image generation and edits](/docs/features/image-generation/): The gateway serves the OpenAI Images API on two routes.
- [Realtime](/docs/features/realtime/): Real-time voice conversations (the OpenAI and Azure Realtime API) go through the gateway like any other model, over WebSocket at /v1/realtime.
- [Batches](/docs/features/batches/): Batches let a client send thousands of requests in one file and get the results later, in the OpenAI Batch API format.
- [Fine-tuning](/docs/features/fine-tuning/): The gateway creates and monitors fine-tuning jobs on the OpenAI API, with files and jobs isolated per team.
- [Containers](/docs/features/containers/): The gateway serves the OpenAI Containers API with each container owned by a team: a key never sees, uses, or deletes another team's container, not even by its raw ID.
- [Vector stores](/docs/features/vector-stores/): Vector stores let a client store documents and search them by similarity for RAG, with the OpenAI vector stores API pointed at the gateway.
- [OCR](/docs/features/ocr/): The gateway extracts the text of PDFs and images as markdown, page by page, with Mistral OCR (directly or on Azure AI Foundry).
- [Moderation](/docs/features/moderations/): The gateway serves POST /v1/moderations in the OpenAI Moderation API format: send text, a list of texts or text with images, and get back, per input, whether it is flagged and a…

## Console

- [Console](/docs/features/console/): The console is the gateway's web interface, at /ui, served by the binary itself on the same origin as the API.
- [First administrator with a setup token](/docs/features/setup-token/): With setup_token, a new gateway gets its first administrator from the console, with nothing prepared on your machine.
- [Console branding](/docs/features/console-branding/): Console branding puts your company's brand on the console: product name, accent color, logo and support link, applied to the login screen, the sidebar and the tab title.
