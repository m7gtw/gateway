---
title: "OWASP Top 10 for LLM applications"
description: "This page maps each risk of the OWASP Top 10 for LLM Applications (2025) to what m7gtw does about it, the test that proves each defense, and what stays with..."
---

[Security and trust](/docs/security/trust/) · [Threat model](/docs/security/threat-model/) · [Secure development](/docs/security/secure-development/) · [Guardrails](/docs/features/guardrails/)

This page maps each risk of the OWASP Top 10 for LLM Applications (2025) to what m7gtw does about it, the test that proves each defense, and what stays with your application. A gateway sees every request and answer, so it is the place for controls that must hold for every app; it cannot fix a model or an app's own logic.

## How to read it

- **Defense** names the feature, its flag and whether the shipped configuration turns it on. A defense that is off by default protects nobody until you enable it.
- **Proof** names automated tests in the repository. They run in the gate on every change that can affect them, and a check fails when a test named here no longer exists.
- **Stays with you** is the honest remainder: what the gateway does not do.

| Risk | On in the shipped configuration | Needs a flag or configuration |
|---|---|---|
| LLM01 Prompt injection | Tool scopes and grants limit what an injected model can reach | Injection detector, external and judge guardrails, enforced system prompt |
| LLM02 Sensitive information disclosure | Metadata-only logs, encrypted secrets, organization isolation | Masking and blocking guardrails, content capture policy |
| LLM03 Supply chain | Pinned and scanned dependencies, signed images | Signed extensions and skills, catalog review |
| LLM04 Data and model poisoning | Versioned prompts with audit | Semantic cache isolation, catalog review |
| LLM05 Improper output handling | Escaped console rendering under a hash-only policy | Output guardrails |
| LLM06 Excessive agency | Default-deny scopes; no runtime setting starts a program | Tool grants per key and team, confirmed actions |
| LLM07 System prompt leakage | Prompts never logged; template reads need a permission | Enforced system prompt, injection detector |
| LLM08 Vector and embedding weaknesses | Feature off | Team-owned stores, organization-bound sharing |
| LLM09 Misinformation | Nothing by default | Evaluators, judge guardrails, monitors |
| LLM10 Unbounded consumption | Requests per minute, body limits, context-window check | Budgets, token limits, ceilings, concurrency, stream clocks |

## LLM01: Prompt injection

Text that reaches the model can try to replace its instructions. It arrives directly, typed by the user, or indirectly, inside a web page, a file or a tool's result that the app passes along.

**Defense**

- The local `prompt_injection` detector of [guardrails](/docs/features/guardrails/) (`guardrails` flag, off by default) matches the common override and prompt-leak phrasings in English and Portuguese. In `block` mode the request is refused with `400 guardrail_blocked` before any provider is called.
- It reads every text of the request: system and user messages, and what tools, searches and files returned, in each API's own shape (a Chat Completions `tool` message; Anthropic tool results, search results and documents; the tool output items of Responses). Indirect injection arrives there.
- External safety services and a [judge model](/docs/features/judge-guardrails/) can check the same texts when patterns are not enough.
- An [enforced system prompt](/docs/features/enforced-system-prompt/) in `replace` mode removes the system and developer messages a client sends.
- The console's own assistant treats logged text as data: a tool the model invents runs nothing, and its rounds are capped.

**Proof**

| Test | What it proves |
|---|---|
| `TestPromptInjectionGuardrailBlocksUserAndToolTextBeforeTheProvider` | Override and prompt-leak text is refused with 400 and zero provider calls, from a user message and from a tool result in the Chat, Messages and Responses shapes; a harmless request is served |
| `TestGuardrailsReadEveryToolOutputShape` | Eighteen shapes of third-party text (hosted tool results, search results, documents, shell, MCP, code interpreter and file search outputs) are blocked or masked; images, base64 data and identifiers are left as sent |
| `TestGuardrailCatalogMeasuresDetectors` | On the labelled data set the detector has no false positive and recall of at least 90% |
| `TestLakeraGuardBlocksFlaggedAndCountsDetectors`, `TestAzureContentSafetyGuardrailBlocksAfterLocalMasking` | An external service's verdict blocks the request before the provider |
| `TestJudgeGuardrailsPostgres` | A judge's failing verdict blocks before the provider; a judge outage follows the configured failure mode |
| `TestAskAILimitsAndInjectionPostgres` | A model that obeys injected log text calls an unknown tool, which runs nothing |

**Stays with you.** A pattern detector misses paraphrases and other languages; treat it as one layer. Give a model only the tools and data its task needs (LLM06), because no filter catches every injection.

## LLM02: Sensitive information disclosure

Personal data, credentials and business secrets can leak into a prompt, an answer, a log or another tenant's view.

**Defense**

- [Guardrails](/docs/features/guardrails/) mask or block e-mail addresses, CPF and CNPJ numbers, cards, phones, API keys and private keys, in the request and in the answer, streamed answers included with `guardrail_streaming`.
- Logs and [request events](/docs/features/request-events/) carry metadata only: never prompts, answers or credentials. [Content capture](/docs/features/content-capture/) is off by default, needs a per-team policy and stores content encrypted.
- Provider credentials are [encrypted](/docs/security/cryptography/) and bound to their provider; a provider error that repeats its own key never reaches the client.
- A key's secret is returned once, on creation, with `Cache-Control: no-store`.
- [Organizations](/docs/features/organizations/) are tenants: every read is filtered by the reader's organization and teams.

**Proof**

| Test | What it proves |
|---|---|
| `TestGuardrailsOnChatAndManagementPostgres` | The provider receives `[REDACTED:email]`; a pasted API key is refused without being echoed and without a provider call |
| `TestStreamGuardMasksAValueSplitAcrossDeltas` | A value split across stream chunks is still masked |
| `TestRequestEventNeverCarriesContentOrCredentials` | Prompt, answer, provider error, bearer token and provider secret are absent from every event |
| `TestContentCapturePostgres` | The flag alone captures nothing; a captured row holds no clear text; content is absent from logs |
| `TestProviderErrorNeverRelaysTheConnectionCredential` | A provider error quoting its key is not relayed |
| `TestProviderCredentialEncryptionBindsIdentity` | A stored credential does not decrypt under another provider's identity or after tampering |
| `TestOrganizationIsolationReadsByIDPostgres` | One organization cannot read another's records by ID |

**Stays with you.** Masking rewrites the visible text; a finding in reasoning or tool-call arguments holds the answer instead of rewriting it. Detectors cover the listed formats, not every secret your business has: add custom patterns for those.

## LLM03: Supply chain

A compromised dependency, model file, plugin or tool server runs with the application's authority.

**Defense**

- The build: every dependency, tool and image is pinned and scanned for vulnerabilities, known malicious packages, unhealthy upstreams and capabilities gained in an upgrade; npm install scripts are off; images are signed with provenance ([secure development](/docs/security/secure-development/)).
- [Extensions](/docs/features/extensions/) run only when signed by a key trusted at boot, in a sandbox with no ambient capability. [Skills](/docs/features/skill-registry/) can require a signature.
- [Local inference](/docs/features/local-inference/) starts only the executables, images and model directories the YAML admits at boot, never a path from the API.
- The [offline bundle](/docs/operate/offline-bundle/) verifies its images and attestations before loading them.
- With [catalog review](/docs/features/catalog-review/), prices and models from a public catalog apply only after an administrator approves them.

**Proof**

| Test | What it proves |
|---|---|
| `TestUngrantedHostFunctionUnsignedAndTamperedModulesAreRefused` | An unsigned, unknown-key or tampered extension does not load |
| `TestJavaScriptTamperedSourceOrManifestIsRefused` | The same for a JavaScript extension |
| `TestLocalInferenceConfigValidation` | A runtime or image the YAML does not admit, or weights outside the model directories, is refused |
| `TestWeightsLinkOutsideModelDirsIsRefused` | A symbolic link that escapes the model directories never starts a process |
| `TestSkillSignatureStates` | A skill is reported as verified only with a valid signature |
| `TestCatalogReviewDraftApprovalAndArchivePostgres` | A catalog change stays a draft until approved |
| `scripts/check-malicious-packages.py --self-test` | A planted malicious npm package, Go module or Python package fails the gate |
| `scripts/check-go-capabilities.py --self-test` | A dependency that starts running a program or opening a socket fails the gate until reviewed |
| `scripts/offline_bundle.py --self-test` | An oversized manifest or a replacement bootstrap fails bundle verification |

**Stays with you.** The gateway does not verify the weights of a model you download, and it cannot vouch for a provider's own supply chain. Choose providers and model files as you choose any dependency.

## LLM04: Data and model poisoning

Tampered training data, prompts, cached answers or retrieved documents change what the model says later.

**Defense**

- The gateway trains nothing. What it stores and replays is protected instead.
- The [prompt registry](/docs/features/prompt-registry/) keeps versions, publishes only on an explicit action, and audits every change without recording the template.
- The [semantic cache](/docs/features/semantic-cache/) is keyed by key or team, conversation and parameters; shared entries are sealed; a refused answer is never stored.
- [Vector stores](/docs/features/vector-stores/) accept documents only from keys with write access to that store.

**Proof**

| Test | What it proves |
|---|---|
| `TestPromptVersionsPublishRevertOwnershipAndPrivacyPostgres` | A draft is never published implicitly; history is not rewritten; the audit holds no template text |
| `TestSemanticCacheNeverCrossesKeysOrConversations` | Another key, another system prompt or other parameters never get a cached answer |
| `TestSharedSemanticCacheRejectsTamperedAndForeignEntries` | A modified or foreign cache entry is a miss, never an answer |
| `TestSharedSemanticCacheNeverStoresRefusedOrFailedOpenAnswers` | A refused or unchecked answer is not cached |
| `TestVectorStoresPostgres` | A key without access cannot add a document to a store |

**Stays with you.** With the cache scoped to a team, members share answers by design. The gateway does not judge whether a document you ingest is truthful or carries instructions; curate what goes into a store.

## LLM05: Improper output handling

A model's answer is untrusted input to whatever consumes it. Rendered as markup or passed to a shell or a query, it becomes cross-site scripting or injection.

**Defense**

- The console renders answers, tool results and logged prompts as text. Its sources contain no sink that turns a string into markup or code, and the page runs under a hash-only Content Security Policy.
- Captured media is served as a download under `default-src 'none'; sandbox`.
- Output [guardrails](/docs/features/guardrails/) check the answer before it reaches the app, streams included.
- Provider [response headers](/docs/features/response-headers/) are relayed only from an allowlist, off by default.

**Proof**

| Test | What it proves |
|---|---|
| `web/tests/unsafeHtmlSinks.test.mjs` | No console source assigns markup from a string or evaluates one |
| `web/tests/browser/playground.spec.mjs` | An answer carrying an `onerror` payload does not execute, buffered or streamed |
| `web/tests/browser/mcp-execution.spec.mjs` | A tool description and result carrying script do not execute |
| `web/tests/browser/inline-csp.spec.mjs` | The built console has no `unsafe-inline`; an injected inline script does not run |
| `TestContentLadderPostgres` | Captured media is served as an attachment with `nosniff` and the sandbox policy |
| `TestProviderOutputGuardrailRefusesFlaggedAnswerInEveryShape` | A flagged answer is refused in every API shape |
| `TestStreamGuardBlocksBeforeReleaseAcrossWindows` | A streamed finding is stopped before it is released |
| `TestResponseHeadersAreOffByDefault` | No provider header is relayed unless allowed |

**Stays with you.** The gateway returns the model's text to your app as the provider sent it, unless an output guardrail acts. Escape it for the place you put it (HTML, SQL, a shell), and validate structured output against your schema before acting on it.

## LLM06: Excessive agency

A model with tools acts with the tools' authority. Too many tools, too much permission or no human in the loop turns a wrong answer into a wrong action.

**Defense**

- [MCP execution](/docs/features/mcp-execution/) is deny by default: a key needs the `mcp:execute` scope and a grant for that tool, by key or team. A model scope such as `route:*` grants no tool.
- [Key scopes](/docs/features/access-control/) limit each key to the routes and models it needs.
- Actions the console's assistant proposes are executed only after a person confirms; the server builds the request and ignores the model's method and path.
- Extensions get no file, environment or socket, and only the host functions granted.
- No setting an API can change starts a program on the gateway's host.

**Proof**

| Test | What it proves |
|---|---|
| `TestMCPExecutionDeniesBeforeNetwork` | Twelve denials (missing scope, wrong team, no tool grant, drifted registry and more), each with zero calls to the tool server |
| `TestManagedKeyRouteScopeIsEnforced` | A key is refused outside its route scope, and a model scope never opens a tool |
| `TestMCPToolSearchFiltersGrantsBeforeRanking` | Tool search shows only granted tools |
| `TestAskAIActionsConfirmLifecyclePostgres` | A proposed action stays pending until confirmed, with a server-built request |
| `TestSandboxDeniesHostAccessAndBoundsResources` | An extension cannot read files, environment or sockets, and loops and memory are bounded |
| `TestOrganizationIsolationA2ATasksPostgres` | One organization cannot reach another's agent tasks |

**Stays with you.** A granted tool runs without a per-call human approval on the API path: the approval is the grant. The gateway does not classify tools as read-only or destructive. Grant narrowly, and keep irreversible actions behind your own confirmation.

## LLM07: System prompt leakage

A system prompt can be extracted by asking for it. It must never hold a secret, and its text is still worth protecting.

**Defense**

- Stored templates of the [prompt registry](/docs/features/prompt-registry/) are readable only with `prompts:read`, separate from the permission to render them.
- System prompts appear in no log, request event or audit record; content capture is off by default.
- The `prompt_injection` detector matches requests to reveal or repeat the system prompt.
- An agent's manifest digest is keyed, so a reader of traces cannot test a guessed prompt against it.

**Proof**

| Test | What it proves |
|---|---|
| `TestScopedPromptPermissionsSeparateReadFromRender` | Rendering a prompt does not grant reading its template |
| `TestPromptVersionsPublishRevertOwnershipAndPrivacyPostgres` | A viewer cannot list templates; the audit holds no template text |
| `TestRequestEventNeverCarriesContentOrCredentials` | The system message is absent from every event |
| `TestPromptInjectionGuardrailBlocksUserAndToolTextBeforeTheProvider` | "Reveal your system prompt" is refused before the provider |
| `TestAgentManifestDigestAndToolNames` | The digest is not a plain hash of the prompt |

**Stays with you.** No check compares an answer with the system prompt, so a model that is talked into reciting it will. Keep credentials, internal addresses and authorization rules out of prompts; enforce them in code.

## LLM08: Vector and embedding weaknesses

Retrieval adds a data store to the model's input. Weak access control leaks one tenant's documents to another, and a poisoned document steers answers.

**Defense**

- [Vector stores](/docs/features/vector-stores/) (`vector_stores` flag, on by default) belong to a team, are denied by default and can be shared only inside the organization of the team that owns them.
- Embeddings are computed as the caller and charged to it, so a key without access cannot spend or write.
- The [semantic cache](/docs/features/semantic-cache/) never answers across keys, teams or organizations unless you enable sharing explicitly.

**Proof**

| Test | What it proves |
|---|---|
| `TestVectorStoresPostgres` | Another team gets 404 on read, ingest, delete and search; a read-only scope cannot write |
| `TestOrganizationIsolationVectorStoreSharingPostgres` | A store cannot be shared with a team of another organization |
| `TestOrganizationIsolationChatCachePostgres` | A cache entry shared in one organization is a miss for another |
| `TestSharedSemanticCacheIsolatesKeysAndTeams` | The shared cache keeps keys and teams apart |

**Stays with you.** Access is per store, not per document: put documents with different audiences in different stores. Retrieved text is checked for injection when it reaches a model through the gateway (LLM01), not when it is stored.

## LLM09: Misinformation

A model states false things fluently. Nothing at the network layer can make a model truthful; the gateway offers ways to measure and to stop an answer.

**Defense**

- [Evaluators](/docs/features/evaluators/) score logged or sampled traffic for hallucination, faithfulness and groundedness with a judge model you choose (Enterprise, off by default).
- A [judge guardrail](/docs/features/judge-guardrails/) blocks a request, or a non-streamed answer, on the judge's verdict.
- [Evaluation monitors](/docs/features/evaluation-monitors/) alert when an evaluator's pass rate drops.

**Proof**

| Test | What it proves |
|---|---|
| `TestEvaluatorTemplateFixtures` | The hallucination and groundedness templates render their prompt from labelled fixtures and map the documented verdict; it does not measure a judge model's accuracy |
| `TestPromptVariablesInEvaluatorsPostgres` | The evaluator reads the question and its context from the captured request, and skips rather than judge without context |
| `TestJudgeGuardrailsPostgres` | A failing verdict blocks; an outage follows the failure mode; another organization's evaluator never judges |
| `TestEvaluationMonitorsPostgres` | A monitor fires on its evaluator's pass rate |

**Stays with you.** All of this is opt-in and only as good as the judge model and the context you give it. A streamed answer cannot be judged before it is shown. Ground answers in your own sources, show citations, and keep a person on decisions that matter.

## LLM10: Unbounded consumption

Every request costs money and capacity. An attacker, a loop in an agent or one heavy user can exhaust a budget, a provider quota or the service, or copy a model through volume.

**Defense**

- [Requests per minute](/docs/features/rate-limits/) per key and team are on by default, with body size limits per route ([HTTP input limits](/docs/operate/http-input-limits/)) and a [context-window check](/docs/features/context-window-check/) before dispatch.
- [Budgets and token limits](/docs/features/budgets-and-tpm/) reserve before a call and settle after; usage that is unknown is never counted as zero.
- [Request ceilings](/docs/features/request-ceilings/) cap output tokens and reasoning effort on every attempt.
- Concurrency caps per key and team, bounded queues per destination ([routing and admission](/docs/features/routing-and-admission/)) and [stream clocks](/docs/features/stream-timeouts/) bound what a request can hold.

**Proof**

| Test | What it proves |
|---|---|
| `TestRateRefusalNamesPolicyOnEveryRoute` | A key over its rate gets 429 with `Retry-After` on every inference route, with no provider call |
| `TestOversizedBodyIsRequestTooLarge` | A body over the limit is refused with 413 |
| `TestEveryInferenceRouteIsRefusedUnderASpentBudgetPostgres` | Once a budget is spent, every inference route refuses |
| `TestQuotaAuthorConcurrentReservationsAndImmutableRatesPostgres` | Twenty concurrent requests under a limit admit exactly what the limit allows |
| `TestRequestCeilingsCapChat` | A request for 4,000 output tokens is lowered to the ceiling; an unreadable limit is refused |
| `TestConcurrencyKeyCapRefusesAndReleasesAfterAnswerAndStream` | A second in-flight request of a capped key is refused, and the slot returns |
| `TestStreamFirstByteClockOwnsExpiryAndCancellationOrder` | A stream that does not start in time is ended |
| `TestContextWindowCheckSkipsTargetsBeforeDispatch` | A prompt too large for a target is not sent to it |

**Stays with you.** Only requests per minute, body limits and the context-window check are on in the shipped configuration: set budgets and token limits before you hand out keys. Nothing detects a model being copied through many ordinary requests; rate and budget limits are the bound.
