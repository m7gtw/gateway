---
title: "Automatic routing"
description: "An \"auto\" alias decides, for each request, which model serves it. A coding question goes to the coding model, math goes to the reasoning model, simple conver..."
---

An "auto" alias decides, for each request, which model serves it. A coding question goes to the coding model, math goes to the reasoning model, simple conversation goes to the cheap one, and an agent that keeps failing moves to a stronger model until it recovers. The client always calls the same alias, and you control the criteria. Flag: `auto_routing`.

There are three strategies:

| Strategy | How it decides | Extra cost |
| --- | --- | --- |
| Semantic (default) | Compares the user's last message with example phrases for each route, using embeddings | One embeddings call per request |
| `complexity` | Scores the text's complexity locally and picks a tier; optionally asks a classifier model | No call; about 0.15 ms for 2,000 characters. With a classifier, one chat call when it runs |
| `trajectory` | Reads what the agent's tools have been returning and moves the session one tier up or down; optionally asks a judge model about an undecided turn. Own flag: `tool_aware_routing` | No call; about 0.1 ms for a 50-message conversation ([measured](/docs/performance/trajectory-routing/)). With a judge, one chat call on an undecided turn |

Choose `semantic` when the topics are known in advance, `complexity` when the opening prompt says how hard the work is, and `trajectory` for coding agents and other tool loops, where the first prompt says little and the difficulty shows up during the run.

## `auto_routing` flag

| Field | Value |
| --- | --- |
| What it does | Lets an alias with `auto_route` choose the model per request: semantic matching or complexity tiers, with an optional caller-authorized classifier and bounded stall escalation |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Requests to an auto alias are routed by its strategy; a strategy that calls a model (embeddings, classifier, judge) makes that call as the calling key, metered |
| When off | Requests to an auto alias answer `404 feature_disabled` ("Auto routing is disabled"); the `auto_route` policy stays in the configuration |
| Requires | Nothing else. With [plans](/docs/features/entitlements/), the team's `auto_routing` entitlement. The trajectory strategy also needs [`tool_aware_routing`](#tool_aware_routing-flag) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/auto_routing` when `feature_management` is on |

```yaml
features:
  auto_routing: true
```

## Which APIs an auto alias serves

An auto alias serves Chat Completions (`/v1/chat/completions`), Messages (`/v1/messages`) and Responses (`/v1/responses`), the last two being what coding agents speak. It serves the capabilities it declares, and chat alone when it declares none:

```yaml
models:
  - id: agent
    capabilities: [chat, messages, responses]   # the surfaces this router answers on
    auto_route:
      strategy: complexity
      default: small
      tiers: {simple: small, complex: big}
  - id: small
    capabilities: [chat, messages, responses]   # every routed alias serves them too
    targets: [{provider: openai, model: gpt-4o-mini}]
  - id: big
    capabilities: [chat, messages, responses]
    targets: [{provider: openai, model: gpt-4o}]
```

- **Every routed alias serves every capability of the router.** The `default`, each route target and each tier alias must declare them all; otherwise the configuration is refused at boot and by the API, so a request is never routed to an alias that cannot answer it. A routed alias whose provider does not speak the dialect natively is translated, as it would be when called directly ([protocol translation](/docs/features/protocol-translation/)).
- **A surface the router does not declare** answers 422 `capability_unsupported`, before any helper call.
- **What the strategies read.** On each surface the router reads the same things: the text of the last user turn that has text (a turn made only of tool results is skipped), the assistant's tool calls and the tool results.
- **Stored Responses state is refused.** A request with `previous_response_id` or `conversation` answers 422 `stateful_route_unsupported`: that state lives at one provider under one model, the router cannot read it, and another tier could not continue it. Send the conversation in `input`, as coding agents do.
- **Everything else is the routed alias's.** Its rate limits, body limit, feature rights, retries, fallbacks, cache and prices apply; the router alias's own request rate limit is counted first.

## Semantic strategy

```yaml
models:
  - id: auto
    auto_route:
      embedding_model: embed      # alias with the embeddings capability
      default: general            # when no route passes the threshold
      max_input_chars: 2000       # optional
      routes:
        - name: code
          target: coder           # ordinary chat alias
          threshold: 0.55         # optional, 0.5 by default
          utterances:
            - write a python function
            - explain this stack trace
        - name: math
          target: mathy
          utterances: [solve this equation for x, what is the derivative of x squared]
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `auto_route.strategy` | `semantic` | `semantic`, `complexity`, `trajectory` | `semantic` compares embeddings with each route's examples; `complexity` scores the text locally; `trajectory` reads the agent's tool results (both below) |
| `auto_route.embedding_model` | required for `semantic` | An embeddings alias | Alias with the embeddings capability that embeds the examples and each prompt |
| `auto_route.default` | required | An alias that is not auto-routed or a wildcard and serves every capability of the router | Alias that serves a prompt no route matches |
| `auto_route.max_input_chars` | `2000` | Up to 20,000 | Longest prompt text, in characters, sent to the embedding or classifier model |
| `auto_route.routes` | required for `semantic` | 1 to 32 routes | The candidate routes |
| `auto_route.routes[].name` | required | Unique, not empty, long or reserved | Route name, returned in `X-Gateway-Auto-Route` and recorded in the logs |
| `auto_route.routes[].target` | required | An alias that is not auto-routed or a wildcard and serves every capability of the router | Ordinary chat alias that serves the prompts this route wins |
| `auto_route.routes[].description` | empty | At most 500 bytes of UTF-8 | Free text for the console |
| `auto_route.routes[].utterances` | required | 1 to 100 examples, each 1 to 500 characters | Example prompts; each prompt is compared with them |
| `auto_route.routes[].threshold` | `0.5` | Between 0 and 1 | Minimum cosine similarity for the route to win; tune it per embedding model (see calibration) |

- **Access:** the key must be allowed to call `auto`. Only routes whose target the key can also call compete. With no allowed target, the response is 403.
- **Cost:** the embedding runs as the same key, with quota, ledger and RPM, and keeps the key's owner, so with identity ownership its spend is attributed to the same user or workload as the request it serves (the classifier call does the same). The examples are embedded once per version of the routes.
- **Team policy:** the key does not need the embedding alias in its own allowlist, but its team policy and organization ceiling must allow it, plus the `route:embeddings` scope, because the call sends the prompt to that provider. Without that check every request would silently go to `default`. A team policy or organization that allows the `auto` alias without them is refused:
  - at boot, for the YAML;
  - with 400 in the team policy editor and in the organization editor;
  - with 422 when an alias edit would open the gap against a stored policy.
- **Response:** `X-Gateway-Auto-Route` carries the route name or `default`. The ledger and the logs record the chosen alias.
- **Embeddings model failure:** falls back to `default`, with no error for the client.
- **Tuning from traffic:** [Tune from logged prompts](#tune-from-logged-prompts) proposes examples from the prompts that fell just under a route's threshold and replays a draft on them.
- **Calibration:** in the console, the model editor has **Test routing**. Through the API, `POST /api/v1/admin/auto-routes/test` with `{"model":"auto","text":"..."}` returns each route's score. With nomic-embed, off-topic prompts scored between 0.33 and 0.44 and on-topic ones between 0.50 and 0.71. With Amazon Titan Text Embeddings V2 on Bedrock the scale is much lower: off-topic prompts scored between 0.06 and 0.20 and on-topic ones between 0.21 and 0.37, so the 0.5 default routes nothing and a threshold near 0.2 leaves little margin; give each route more examples. A different model calls for different thresholds.
- **Scope:** Chat Completions, Messages and Responses, as declared in the alias's `capabilities` (above). Embeddings and every other operation on an `auto_route` alias respond 422.

## How much the router saved

Each routed request records the requested alias (`auto_route`), the most expensive candidate the key could use (`auto_route_baseline`), at the automatic price at that moment, and what the router chose and why (`auto_route_choice`, `auto_route_reason`). The **Auto-router usage** tab in the key detail compares the real cost with the baseline cost, per alias and per session, and shows the provider's prompt cache hit rate depending on whether the router kept, switched or went back to the model. Turns routed before the first price update after a restart have no baseline.

## Complexity strategy

With `strategy: complexity`, the alias scores the last message locally, without calling a model, and picks a tier.

```yaml
models:
  - id: smart
    auto_route:
      strategy: complexity
      default: small
      tiers: {simple: small, medium: mid, reasoning: big}   # complex missing → next most capable
      keyword_rules:
        - {keywords: [contrato, jurídico], tier: reasoning}
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `auto_route.tiers` | required | Map of `simple`, `medium`, `complex` and `reasoning` to aliases that are not auto-routed or wildcards and serve every capability of the router | A missing tier uses the next more capable one |
| `auto_route.boundaries.simple_medium` | `0.15` | Within (0, 1], below `medium_complex` | Score above which a prompt is at least `medium` |
| `auto_route.boundaries.medium_complex` | `0.35` | Within (0, 1], below `complex_reasoning` | Score above which a prompt is at least `complex` |
| `auto_route.boundaries.complex_reasoning` | `0.60` | Within (0, 1] | Score above which a prompt is `reasoning` |
| `auto_route.keyword_rules` | none | At most 32 rules | Keyword shortcuts, checked before scoring |
| `auto_route.keyword_rules[].keywords` | required | 1 to 100 keywords, each 1 to 100 characters | Words or expressions; a prompt containing any of them goes straight to the rule's tier, before scoring |
| `auto_route.keyword_rules[].tier` | required | `simple`, `medium`, `complex` or `reasoning` | The tier the rule selects |

- **Dimensions**, with their built-in weights and the tier limits (0.15 / 0.35 / 0.60):
  - code (0.30);
  - reasoning (0.25);
  - technical terms (0.25);
  - length (0.10);
  - simple-question indicators (−0.05);
  - multiple steps (0.03);
  - many questions (0.02).

  The word lists cover English and Portuguese. Weights, word lists and the length thresholds can be changed per alias (see "Tune the score" below).
- **Whole words:** a single word counts only as a whole word ("api" does not match "capital"). Multi-word expressions match as a substring of the text.
- **Reasoning override:** two reasoning markers lead to the `reasoning` tier once the score passes the first limit.
- **Keyword rules:** `keyword_rules` decide before scoring.
- **Access:** a tier whose alias the key cannot call goes to `default`, never to a more capable tier.
- **Testing:** the endpoint and the console show the tier, the score, the signals and what each dimension added to the score.

### Tune the score

The built-in weights and word lists suit general English and Portuguese traffic. When your prompts use their own vocabulary (product names, a domain's jargon) or you want one dimension to count more, tune the score per alias. Everything is optional; what you leave out keeps its built-in value.

```yaml
models:
  - id: smart
    auto_route:
      strategy: complexity
      default: small
      tiers: {simple: small, complex: big}
      complexity:
        weights: {code: 0.40, simple: 0.10}      # the other five keep their defaults
        keywords:
          mode: extend                          # add to the built-in words (default)
          technical: [kafka, debezium, consumer lag]
        token_thresholds: {simple: 20, complex: 600}
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `auto_route.complexity.weights.tokens` | `0.10` | 0 to 1 | Weight of the length dimension |
| `auto_route.complexity.weights.code` | `0.30` | 0 to 1 | Weight of the code words |
| `auto_route.complexity.weights.reasoning` | `0.25` | 0 to 1 | Weight of the reasoning markers |
| `auto_route.complexity.weights.technical` | `0.25` | 0 to 1 | Weight of the technical terms |
| `auto_route.complexity.weights.simple` | `0.05` | 0 to 1 | Weight of the simple-question words, subtracted from the score |
| `auto_route.complexity.weights.multi_step` | `0.03` | 0 to 1 | Weight of multi-step patterns (first … then, numbered steps) |
| `auto_route.complexity.weights.questions` | `0.02` | 0 to 1 | Weight of more than three question marks |
| `auto_route.complexity.keywords.mode` | `extend` | `extend`, `replace` | `extend` adds each list you give to the built-in one; `replace` uses your list instead of it |
| `auto_route.complexity.keywords.code` | built-in list | 1 to 500 words, each 1 to 100 characters, no duplicates | Words that count as code |
| `auto_route.complexity.keywords.reasoning` | built-in list | Same | Words that count as reasoning markers; two or more still force the `reasoning` tier past the first limit |
| `auto_route.complexity.keywords.technical` | built-in list | Same | Words that count as technical terms |
| `auto_route.complexity.keywords.simple` | built-in list | Same | Words that mark a simple question |
| `auto_route.complexity.token_thresholds.simple` | `15` | 1 up to `complex` − 1 | Estimated tokens (characters ÷ 4) below which a prompt counts as short (length −1) |
| `auto_route.complexity.token_thresholds.complex` | `400` | Above `simple`, up to 5,000 | Estimated tokens above which a prompt counts as long (length +1) |

- **Weights are not renormalized.** The score is the weighted sum of the dimensions, and the tier limits read that sum. Raising one weight moves prompts that hit that dimension up; it does not lower the others. A weight of 0 turns a dimension off: it adds nothing, shows no signal and does not count as evidence for the classifier; with `reasoning` at 0, two reasoning markers no longer force the `reasoning` tier.
- **A list left out keeps the built-in list,** also with `mode: replace`; `mode` applies to every list you give. To turn a dimension off, set its weight to 0 rather than sending an empty list, which is refused.
- **Matching is the same as for the built-in words:** a single word counts only as a whole word, case-insensitive, and an expression of several words matches as a substring.
- **The length is estimated** from the prompt text the router reads, at most `max_input_chars` characters, so a threshold above 5,000 estimated tokens could never fire and is refused.
- **Check a change before saving it:** **Test routing** (and `POST /api/v1/admin/auto-routes/test`) lists, for each dimension, its value from −1 to 1, its weight and what it added; the terms add up to the score. A keyword rule decides before the score, so it shows no dimensions.
- **Cost:** none. The tuning is read from the configuration; with nothing set the scorer runs exactly as before.
- **Where to set it:** YAML, the model API (`PUT /api/v1/admin/models/{id}`) or the console's model editor (**Score weights**), applied on the next request.

### Build tiers from rankings

Choosing which alias serves which tier is easier with a public capability index beside you. With [`model_rankings`](/docs/features/model-rankings/#model_rankings-flag) on, the editor of a complexity or trajectory router shows **Build tiers from rankings**:

1. Click **Build tiers from rankings**. The console reads the attributed index the **Model catalog** already shows.
2. For each alias to use, name the published model it stands for. An alias whose upstream model ID is exactly a published one is prefilled; every other match is yours to make.
3. Choose two to four aliases. The lowest score gets `simple`; two aliases fill `simple` and `complex`, three add `medium`, four use every tier.
4. Click **Fill the tiers**, then save the model.

- **It fills the draft and nothing else.** There is no new setting and no run-time behaviour: the saved policy is an ordinary `tiers` map, and a router without a `default` gets the lowest alias as its default.
- **The index is general.** It does not measure your workload. When the published intervals of two neighbours overlap, the helper says the source does not establish their order. Check the result with **Test routing** and on your traffic.
- **Requires** `model_rankings` with `external_model_catalog`, and `catalog:read` for the reader. Without them the helper is absent or says why it cannot read the index.

## Classifier model

The local score reads keywords, so it can misjudge a short but hard question, or a long but routine one. A classifier model reads the request and names the tier instead. It can run on every request, or only where the local score is not confident, so you pay for it only on the traffic that needs it.

```yaml
models:
  - id: smart
    auto_route:
      strategy: complexity
      default: small
      tiers: {simple: small, medium: mid, complex: big, reasoning: deep}
      classifier:
        mode: local_first        # or model, near_boundary
        model: judge             # ordinary chat alias, ideally small and fast
        max_local_tier: simple   # local_first: the local score decides up to this tier
        timeout_ms: 3000         # optional, 3000 by default
        fallback: local          # optional: local (default) or default
```

| `mode` | When the classifier runs |
| --- | --- |
| `model` | On every request |
| `local_first` | When the local score lands above `max_local_tier` (`simple`, `medium` or `complex`) |
| `near_boundary` | When the score is within `boundary_margin` (0.05 by default, up to 0.5) of a tier limit, at any tier |

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `auto_route.classifier.mode` | required | `model`, `local_first` or `near_boundary` (table above) | When the classifier runs |
| `auto_route.classifier.model` | required | A chat alias that is not auto-routed or a wildcard | Chat alias that names the tier |
| `auto_route.classifier.timeout_ms` | `3000` | 100 to 30,000 | Deadline of the classifier call; past it the local score (or `default`) decides |
| `auto_route.classifier.max_local_tier` | required for `local_first` | `simple`, `medium` or `complex`; `local_first` only | Highest tier the local score settles on its own |
| `auto_route.classifier.boundary_margin` | `0.05` | 0 to 0.5; `near_boundary` only | Distance from a tier limit within which the classifier decides |
| `auto_route.classifier.fallback` | `local` | `local` or `default` | What decides when the classifier fails: `local` (the scored tier) or `default` (the default alias) |

- **No evidence, no shortcut:** the local tier settles a request only when a keyword rule or a content dimension (code, reasoning, technical terms, simple-question indicators, multiple steps, many questions) fired. Length alone is not evidence: a short prompt such as `Solve for x: 3x^2 - 12x + 9 = 0` scores as `simple` only because it is short, so it goes to the classifier like a prompt where nothing fired.
- **Access and cost:** the classifier runs through the gateway as the calling key, restricted to the classifier alias, so quota, RPM and the ledger count it, with the request ID `<request_id>.classify`. The key does not need the classifier alias in its allowlist, but its team policy and organization ceiling must allow it, and a ceiling that allows the router without it is refused, as for the embedding alias.
- **What it sees:** a fixed rubric and the last user message, quoted and bounded by `max_input_chars`. The system prompt and earlier turns are not sent.
- **What counts as an answer:** only `{"tier": "<tier>"}` or the bare tier name. Anything else is a failure. No `response_format` is sent, so any chat model works.
- **Never widens access:** the chosen tier goes through the same check as a scored one. A tier the key cannot call goes to `default`. A prompt that asks the classifier for a higher tier can at most reach a tier the key may already use.
- **Failure:** a timeout, an error status or an unreadable answer falls back to the local score, or to `default` with `fallback: default`. A timeout or a 5xx also skips the classifier on that replica for 30 seconds; then one request tries it again. The chat request itself never fails because of the classifier.
- **Keyword rules** still decide first, without a call.
- **Testing:** the routing test shows whether the classifier decided (and its tier), was skipped because the local score was confident, or failed (and why). The test runs the classifier for real, so it is metered.

## Stall escalation

An agent working with a small model can get stuck calling the same tool with the same arguments. With `stall_escalation`, the router notices and sends the request one tier up.

```yaml
      stall_escalation:
        window: 6             # optional: tool calls to look at
        repeat_threshold: 3   # optional: repeats of the newest call that count as stuck
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `auto_route.stall_escalation.window` | `6` | 2 to 50 calls | How many of the newest tool calls are looked at |
| `auto_route.stall_escalation.repeat_threshold` | `3` | 2 up to `window` | Repeats of the newest call that count as stuck |

- The router looks at the assistant's tool calls in the request's own messages. It is stalled when the **newest** call, by name and arguments, appears `repeat_threshold` times among the last `window` calls. An agent that repeated a call and then moved on is not escalated.
- The request goes to the next **configured** tier above the one that would serve it, and only one tier. At the top, nothing changes.
- Nothing is stored: the next request is judged on its own messages, so the bump ends when the loop does.
- The decision carries the signal `stalled tool loop`. To see it in the routing test, send a conversation (`messages`) instead of a single prompt.
- It works the same on Chat Completions, Messages and Responses, and the `trajectory` strategy accepts the same block.

## Session hold

The semantic and complexity strategies decide each request on its own. In a conversation that is a problem: after a hard question the follow-up is often "ok, and in Python?", which alone scores `simple`. The session drops to the small model, which has not seen the conversation in its prompt cache, and comes back up a turn later. Every such switch pays for the whole context again, because a provider's prompt cache is per model.

With `auto_route.session` the router holds a session where its earlier requests were served. **A session never routes down while its hold lives.**

```yaml
features:
  auto_routing: true
  auto_route_session_hold: true
models:
  - id: auto
    auto_route:
      strategy: complexity
      default: small
      tiers: {simple: small, complex: mid, reasoning: big}
      session: {}                 # every field has a default
```

Have the client send a session identifier in `X-Gateway-Session-Id`, one value per conversation.

| Mode | Strategy | What the session gets |
| --- | --- | --- |
| `hold_highest` | `complexity` (its default) | The highest tier any of its requests reached. A request that scores higher moves the session up, and it stays there |
| `pin_first` | `complexity`, `semantic` (its default and only mode) | The first tier or route decided for it. Nothing moves it afterwards, and a pinned request runs no scoring, no embedding call and no classifier call |

Semantic routes have no order, so `hold_highest` is refused on a semantic router.

**What starts a hold.** On a complexity router, the first request that a tier serves. On a semantic router, the first request that matches a route: a greeting that falls to `default` pins nothing, and the next request is compared again.

**What a hold never does:**

- **It never widens access.** A held tier or route whose alias the key may not call is not served: the request is decided on its own, as without a hold.
- **It never keeps an input move.** With [modality routing](#image-audio-and-file-input), an image sent to a session held on a text-only alias is moved for that request only; the hold stays where it was.
- **It never crosses a boundary.** A hold belongs to one session: the value of the session header under one key, one team and one organization. The same value sent by another key, team or organization is another session.
- **It never outlives its router.** A hold on a tier or route removed from the configuration is dropped, and the request decides again.

**Without the session header there is no hold**: the request is judged alone, and the status page counts those requests so you can tell. A request with several values in the header, or a value that is not 1 to 256 visible ASCII characters, counts as having none.

### `auto_route_session_hold` flag

| Field | Value |
| --- | --- |
| What it does | Lets a semantic or complexity auto route hold a session on the tier or route that served it (`auto_route.session`), so it never routes down while the hold lives |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | An alias with `auto_route.session` holds sessions; routing status adds the `session_holds` field |
| When off | An alias with `auto_route.session` is refused at load (`auto-routed model "auto": session requires the auto_route_session_hold feature`) and by the API; aliases without the block are unchanged |
| Requires | `auto_routing` (the configuration fails to load with `auto_route_session_hold requires auto_routing`). With [plans](/docs/features/entitlements/), the team's `auto_route_session_hold` entitlement. [`shared_routing_state`](/docs/features/routing-and-admission/#shared_routing_state-flag) to share holds across replicas |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/auto_route_session_hold` when `feature_management` is on |

### Session hold settings

Each alias sets them in YAML, through the models API or in the console's model editor, under **Session hold**.

| Field | Default | Bounds | What it does |
| --- | --- | --- | --- |
| `auto_route.session.mode` | `hold_highest` on `complexity`, `pin_first` on `semantic` | `hold_highest` (complexity only) or `pin_first` | How the session is held (table above) |
| `auto_route.session.header` | `X-Gateway-Session-Id` | Letters, digits and dashes, never a credential header | Request header that carries the session identifier |
| `auto_route.session.ttl` | `1h` | `1m` to `24h` | How long a hold lives after the session's last request; each request renews it |
| `auto_route.session.max_entries` | `10000` | 100 to 100000 per alias; session and trajectory holds of all aliases together at most 200000 | Sessions tracked per replica for this alias; past it the least recently used is dropped |

The `trajectory` strategy refuses the block: it holds sessions with [`trajectory.hold`](#holds).

### Where a hold is kept

The state is kept per replica, bounded by `max_entries` and `ttl`. With [`shared_routing_state`](/docs/features/routing-and-admission/) on it is shared across replicas and survives restarts, through the same tables as routing affinity. A row is a keyed digest (HMAC) of the session's scope and 32 opaque bytes: it names no session, key or model.

- **Requests that arrive together.** A request records what it decided before it reads what the session holds, so of two requests of one session sent at the same moment, the second is served as the first left the session.
- **Several replicas.** A hold written on one replica reaches the others on their next sync (`routing_state.sync_interval`). Until then a replica that has not seen the session judges the request alone. After the sync, replicas that each saw part of a session agree: on the higher tier under `hold_highest`, on one of their pins under `pin_first`.

### What the response says

| Where | What |
| --- | --- |
| `X-Gateway-Auto-Route` | The tier or route that served |
| `X-Gateway-Auto-Route-Reason` | `session_hold` when the hold, not the request's own decision, chose the alias |
| Request log and request events | `auto_route_choice` and `auto_route_reason` (`session_hold`) |
| Request span | `gateway.auto_route.reason` |
| Metrics | `gateway_auto_route_decisions_total{reason="session_hold"}`, by alias and route |

None of them carries the session value.

**Status:** Providers → Routing shows, per alias with a session block, the sessions held on the answering replica and how many requests came without a session. API: `GET /api/v1/admin/routing-status`, field `session_holds`.

**Test it:** in the model editor, **Test routing** has **As a session holding**: pick a tier or route and the test shows what a request of that session would get, and whether the hold or the request's own decision chose it. Through the API, `POST /api/v1/admin/auto-routes/test` with `{"model":"auto","text":"ok, and in Python?","session_hold":"reasoning"}`. The test writes no session state.

## Tune from logged prompts

The examples of a semantic route and the keyword rules of a complexity route are guesses until real traffic arrives. With `auto_route_tuning` the console reads the requests an alias already routed, proposes changes, and shows what a draft would change before you save it:

1. **Suggest** reads the newest captured requests the alias routed and proposes changes to the saved policy.
2. **Add to draft** puts a suggestion in the editor. Nothing is saved.
3. **Replay** decides the same requests again under the saved policy and under your draft, and lists the requests another alias would serve, with the cost of each side.
4. **Save model** applies the draft, as any edit: versioned and audited.

It needs [content capture](/docs/features/content-capture/): only requests a team's capture policy recorded can be read, and only by someone whose content permissions cover them.

### Turn it on

```yaml
features:
  auto_routing: true
  console_users: true        # content capture needs named console users
  content_capture: true
  auto_route_tuning: true
content_capture:
  policies:
    - team: support
      capture: request       # the prompt is enough for tuning
      retention_days: 30
      models: [auto]         # optional: only the router alias
```

Then open **Model catalog → Edit routing** on the router: **Tune from logged prompts** appears under the routes. The trajectory strategy has no tuning: it decides on tool results, not on the prompt.

### `auto_route_tuning` flag

| Field | Value |
| --- | --- |
| What it does | Suggestions for a semantic or complexity auto route from its logged prompts, and a replay of the same sample under a draft that calls no provider |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | `POST /api/v1/admin/auto-routes/tuning/suggest` and `POST /api/v1/admin/auto-routes/tuning/replay` answer, and the model editor shows **Tune from logged prompts**; each read of the sample is audited as a content read |
| When off | Both routes answer `404 feature_disabled` (`Auto route tuning is disabled`) and the editor hides the panel; routing is unchanged either way |
| Requires | `auto_routing` and [`content_capture`](/docs/features/content-capture/#content_capture-flag) (the configuration fails to load with `auto_route_tuning requires auto_routing and content_capture`), PostgreSQL, `models:manage`, and `content_sent:read` or `content_received:read` of the teams whose requests are read |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/auto_route_tuning` when `feature_management` is on |

### What is read

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `model` | required | A semantic or complexity auto alias | The router whose requests are read |
| `from`, `to` | The last 7 days | RFC 3339 times, at most 31 days apart | The window of requests |
| `limit` | `200` | 1 to 500 | How many requests are read, newest first |
| `team` | empty | A team that exists and that your session may spend as (a team of yours, one of your organization as its admin, or any as the global administrator); semantic suggest only | The team the embeddings of a semantic suggest run are metered to. Another team answers `403 team_forbidden` before any record is read |
| `margin` | `0.1` | 0.01 to 0.5; semantic suggest only | How far under a route's threshold a prompt may score and still be proposed for it |
| `min_support` | `3` when left out | 2 to 50, an explicit `0` or `1` is refused; suggest only | How many requests must back a suggestion. One request is never enough: the suggestion would be that request's own text |
| `draft` | required for the replay | A complete `auto_route` object of the saved strategy | The policy to replay the sample under; checked as a save would check it |

These are parameters of the two API routes, sent as one JSON object with the console session and its CSRF token; the console sets the window, the number of requests and the team.

| Route | What it does |
| --- | --- |
| `POST /api/v1/admin/auto-routes/tuning/suggest` | Reads the sample and returns the suggestions for the saved policy. Takes `model`, `from`, `to`, `limit`, `team`, `margin` and `min_support` |
| `POST /api/v1/admin/auto-routes/tuning/replay` | Replays the sample under the saved policy and under `draft`, and returns the moves and the cost of each side. Takes `model`, `from`, `to`, `limit` and `draft` |

- **Only what was captured.** A request counts when the team's capture policy recorded its request side and its request log row says the alias routed it and it was answered. Sampling in the capture policy samples the tuning too.
- **Only what you may read.** Each record is read in the copy your permissions cover for its team: the request as received for a reader of the whole record, else the copy sent after guardrail masking when the record keeps one. The answer says how many records it could not read.
- **Organizations and teams.** The sample comes through the content capture reader scope: a session scoped to teams or to an organization never reads another's requests.
- **Audit.** Each run writes one `content_capture.route_tuning` row: who, which alias, which teams, the widest copy the reader may be handed and how many records. A suggestion shows you text of real requests (a whole prompt as an example, or one word of several prompts as a keyword), so each record behind a returned suggestion also gets a `content_capture.read` row ending in `via:route_tuning`. No prompt is written anywhere.
- **One read at a time per organization.** A replica runs one tuning read per organization at a time (sessions that belong to no organization share one slot) and holds one record in memory at a time. A second read of the same organization meanwhile answers `429 tuning_busy` with `Retry-After`; another organization's read is never made to wait.
- **Time bound.** The list of records is read and audited first, in one database step. Then each record is read and decrypted on its own, each within `storage.database.admin_timeout`, and all of them within 60 seconds. Past that the answer is `503 tuning_read_timeout`: ask for fewer requests or a shorter window.
- **Nothing is kept.** The gateway keeps the last user message and the tool call signatures of each request while it answers, then drops them. A suggested example is a logged prompt shown to you; it is stored only if you save it in a route.

### What it suggests

| Strategy | Suggestion | Where it comes from |
| --- | --- | --- |
| Semantic | A logged prompt as a new example of a route (`weak_match`) | Prompts that fell to `default` within `margin` under a route's threshold are grouped by similarity (0.85 or more). A group of at least `min_support` requests proposes one of its prompts, of at most 500 characters |
| Complexity | A keyword rule for a tier (`different_tier`) | Requests where the classifier's recorded answer differed from the local score. A word of 4 to 40 characters that at least `min_support` of them carry, that the policy does not read yet, and that goes with that tier in at least 90% of the sample's requests carrying it |

- **A semantic run calls the embedding alias** for the sampled prompts, through the gateway and metered, like **Test routing**. A complexity run calls nothing.
- **A complexity route without a classifier gets no suggestion.** The local score has nothing to be compared with. The summary still counts the requests where no content dimension fired (`no_evidence`), which is where a classifier or your own keywords help.
- **Stalled tool loops are left out.** With [stall escalation](#stall-escalation), a request the router moved a tier up backs no keyword: its recorded tier says nothing about its prompt. The summary counts them as `stalled`.
- **The embedding alias must be unconditional.** A router whose embedding alias has [conditional targets](/docs/features/conditional-routing/) answers `422 embedding_alias_conditional`: which model embeds would depend on the caller.
- **At most 20 suggestions,** the ones backed by the most requests first.
- **Read each one.** A suggested example is a real prompt and may hold personal data: edit it before saving, or write your own.

### What the replay shows

The replay answers three questions: how many requests another alias would serve, which ones, and what that costs.

- **No provider call.** A complexity draft is scored locally. A semantic draft is scored from the vectors your own last suggest run left on the answering replica. They are kept for 30 minutes, within 96 MiB per replica, and no other reader's replay can use them.
- **Classifier.** A request the policy sends to the classifier keeps the classifier's recorded answer. When the log has none, the request is shown with its local score and counted under `classifier_not_called`.
- **Examples nobody embedded.** An example you typed yourself has no vector yet. The replay lists it under `utterances_not_embedded` and scores the draft without it.
- **Suggest first.** A semantic replay needs the vectors of the saved examples. Without a suggest run of yours on the answering replica in the last 30 minutes it answers `409 tuning_vectors_missing` and reads no record: run **Suggest**, then the replay. A sampled prompt without a vector is counted under `prompts_not_embedded` and left out.
- **Cost.** Each side is priced with the logged input and output tokens at the price of the alias that would serve: the same automatic prices that `auto_route_baseline` is chosen with, read from the gateway's price cache. A request without tokens, or an alias without a price, is counted as unpriced and left out of both sums.
- **Which price.** An alias is priced as its first target, as in the savings report, whichever of its targets would serve. With [automatic pricing](/docs/features/automatic-pricing/) the replay reads the prices the gateway already holds and starts no catalog fetch: right after a start it may hold none, and the answer then says `prices_unavailable` and prices nothing.
- **Fidelity.** `agrees_with_log` says how many requests the saved policy replays as the log recorded. A low number means the policy changed since, or that holds decided those requests.

The replay judges each request alone and as a key that may call every routed alias. It applies no [session hold](#session-hold) and no [modality move](#image-audio-and-file-input), and it assumes the same token counts on another model.

## Trajectory strategy

A coding agent sends its task once and then works for dozens of turns. What tells you whether the small model is coping is not that first prompt: it is what the tools return. With `strategy: trajectory` the router reads the newest tool results of each request and moves the session between the tiers:

- **up one tier** when the same failure comes back, on a critical error, right after the client compacted the conversation, or when the recent results are mostly failures;
- **down one tier** when the recent results are writes and passing checks;
- **to `default`** when nothing decides: no tool results yet, tools it does not know, a mixed picture.

Nothing is sent anywhere to decide this. The router reads the request it already has.

### Turn it on

```yaml
features:
  auto_routing: true
  tool_aware_routing: true        # off by default
  session_tracking: true          # optional: also records the session in the request log
models:
  - id: agent
    capabilities: [chat, messages, responses]
    auto_route:
      strategy: trajectory
      default: small              # where a session starts and where an undecided turn lands
      tiers: {simple: small, complex: big}
```

That is a complete configuration: every setting below has a default. `tiers` takes two to four of `simple`, `medium`, `complex` and `reasoning`, and `default` must be the alias of one of them, because "one tier up" is counted from it. With `tool_aware_routing` off, an alias with this strategy is refused at boot and by the API, and nothing else changes.

#### `tool_aware_routing` flag

| Field | Value |
| --- | --- |
| What it does | Turns on the `trajectory` strategy: an agent's tool results move its session one tier up or down across `auto_route.tiers`, with holds kept per key in the routing state |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Decided locally from the request, with an optional judge for undecided turns; routing status adds the `trajectory` field |
| When off | An alias with `strategy: trajectory` is refused at load (`auto-routed model "agent": the trajectory strategy requires the tool_aware_routing feature`) and by the API; other strategies are unchanged |
| Requires | `auto_routing` (the configuration fails to load with `tool_aware_routing requires auto_routing`). With [plans](/docs/features/entitlements/), the team's `tool_aware_routing` entitlement. [`shared_routing_state`](/docs/features/routing-and-admission/#shared_routing_state-flag) to share holds across replicas |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/tool_aware_routing` when `feature_management` is on |

```yaml
features:
  auto_routing: true
  tool_aware_routing: true
```

Have the client send a session identifier in `X-Gateway-Session-Id` (one value per agent run). Without it the router still works, but each request is judged alone and nothing is held (see Holds).

### What it reads

The router looks at the last `window` tool results, each with the call that produced it:

| It reads | Used for |
| --- | --- |
| The tool name | Its class: reads (`Read`, `Grep`, `Glob`, `LS`, web fetch and search), writes (`Edit`, `Write`, `MultiEdit`, `apply_patch`, the text editor tool) or planning (`TodoWrite`, `update_plan`, `Task`). The built-in list covers the common coding agents; add your own tools with `tool_classes` |
| The shell command inside a shell call (`Bash`, `shell`, `exec_command`, `local_shell`) | Whether it checks the work (`pytest`, `go test`, `npm test`, `cargo test`, `make` and `make test`, `npm run lint`, linters and compilers), writes (`sed -i`, `git commit`, `mv`, `rm`, any output redirected to a file) or reads (`ls`, `cat`, `grep`, `git diff`). `2>&1` and pipes are understood; a script or target whose name does not say it checks something (`make clean`, `npm run dev`) is left unclassified |
| The error flag | `is_error` of a Messages tool result, the exit code of a Responses shell output, a failed patch |
| The result text | Only where it is the tool's own verdict: the output of a shell command that is not a plain read (`exit code 1`, a traceback, a line starting with `FAILED` or `error:`), or any result that opens with `Error:`. A file the agent reads may contain the word "error" and is not a failure |

It does not read tool schemas or the `tools` array. Images and other non-text results cannot be read: a window with one is undecided.

### How it decides

1. **A hold is active** (below): the session stays where it is.
2. **Overrides, one tier up:** the newest result is a failure that already appears in the window, from the same call with the same message apart from numbers such as timings (`repeated_failure`; a test that now fails for another reason is progress, not a repeat), the newest result is a critical error such as a panic or out of memory (`critical_error`), the last user message carries one of your `compaction_markers` and no tool ran since, or `stall_escalation` is set and the agent repeats the same call.
3. **Otherwise the score.** Each failure in the window pushes up (a warning a little, an error more, a critical error most; a failure that a later passing check resolved counts half). Each write and each passing check pushes down. A full window of only looking around, with no write, no check and no failure, pushes up a little. The sum is squashed to a confidence between -1 and 1. At or above `confidence_threshold` the session goes one tier up; at or below its negative, one tier down.
4. **Inside the band** the turn is undecided: the judge decides if you configured one, else `default` serves.

So one failed test run alone changes nothing (confidence 0.46), and neither does a file that is not there while the agent looks around; the same failure twice escalates, two different failures in the window escalate through the score, and an edit followed by a passing run brings the session back.

**A turn sent twice counts once.** A client retry or a parallel request carries the same conversation as the request before it. The router recognizes it (same length, same newest tool call and result, same last user text), serves it as the first one was served, and does not move the tier or use a turn of a hold. The response says `repeat`.

Moves are one tier at a time, to the next **configured** tier. At the top or the bottom the session stays. An undecided turn outside a hold is served by `default`, and the session is back on the default's tier.

| Turn | Tool results so far | Served (tiers `simple: small`, `complex: big`) | Why |
| --- | --- | --- | --- |
| 1 | reads a file | `small` | no decision |
| 2 | + a failing test run | `small` | one failure is inside the band |
| 3 | + the same failure | `big` | repeated failure |
| 4 | + the same failure again | `big` | held |
| 5 | + an edit | `big` | held |
| 6 | + a passing test run | `small` | writes and a passing check |

### Holds

Every switch of model leaves the provider's prompt cache behind, because that cache is per model. A session that bounces between tiers on every noisy result can cost more than staying on the big model. Holds keep a session still:

- **After moving up**, the session stays on that tier for `hold.escalation_turns` requests (2 by default), whatever their history says, and the one after is scored again.
- **After coming down**, it stays on the cheaper tier for `hold.min_cheaper_turns` requests (0 by default) before a signal may take it up again.

A hold belongs to one session: the value of the session header, under one key, one team and one organization. The same session value sent by another key, another team or another organization is another session, and neither reads nor changes the first.

The state is kept per replica, bounded by `hold.max_entries` and `hold.ttl`; with `shared_routing_state` on ([shared routing state](/docs/features/routing-and-admission/)) it is shared across replicas and survives restarts, through the same tables as routing affinity, where a row is a keyed digest and 32 bytes and names no session, key or model. A hold written on one replica reaches the others on their next sync (`routing_state.sync_interval`).

**Without the session header there are no holds**: the request is judged from the default tier on its own history, and the status page counts those requests so you can tell. A request with several values in the header, or a value that is not 1 to 256 visible ASCII characters, counts as having none.

### Settings

Every key is optional except `strategy`, `default` and `tiers`.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `auto_route.trajectory.window` | `3` | 1 to 20 | How many of the newest tool results are read. A larger window remembers failures longer |
| `auto_route.trajectory.confidence_threshold` | `0.5` | Above 0 up to 1 | How far from zero the score must be to move the tier. Higher moves less often and leaves more turns to `default` or to the judge |
| `auto_route.trajectory.overrides.repeated_failure` | `true` | `true`, `false` | Go one tier up when the newest failing result repeats in the window. Set `false` to leave it to the score |
| `auto_route.trajectory.overrides.critical_error` | `true` | `true`, `false` | Go one tier up when the newest result is a critical error. Set `false` to leave it to the score |
| `auto_route.trajectory.overrides.compaction_markers` | empty (off) | Up to 16 strings of 8 to 200 characters | Strings your client writes in the user message that replaces a compacted conversation, for example the opening words of its summary. On the request right after one, the tier goes up, since the model now works from a summary |
| `auto_route.trajectory.tool_classes.observe` | empty | Up to 100 tool names | Names of your tools that read state (search, list, fetch) |
| `auto_route.trajectory.tool_classes.mutate` | empty | Tool names | Names of your tools that change state (create, update, delete); a successful call counts like a write |
| `auto_route.trajectory.tool_classes.plan` | empty | Tool names | Names of your tools that organize the work without touching state |
| `auto_route.trajectory.tool_classes.neutral` | empty | Tool names | Names of tools to ignore, also when the built-in list knows them |
| `auto_route.trajectory.hold.escalation_turns` | `2` | 0 to 50; `0` turns the hold off | Requests the session stays on the tier it moved up to |
| `auto_route.trajectory.hold.min_cheaper_turns` | `0` | 0 to 50 | Requests the session stays on a cheaper tier after coming down |
| `auto_route.trajectory.hold.header` | `X-Gateway-Session-Id` | Letters, digits and dashes, never a credential header | Request header that carries the session identifier |
| `auto_route.trajectory.hold.ttl` | `1h` | `1m` to `24h` | How long a session's state lives after its last request |
| `auto_route.trajectory.hold.max_entries` | `10000` | 100 to 100000 per alias; all trajectory aliases together at most 200000 | Sessions tracked per replica for this alias; past it the least recently used is dropped |
| `auto_route.classifier` | none | `mode: ambiguous`, `model`, `timeout_ms` | The judge for undecided turns (below) |
| `auto_route.stall_escalation` | none | Same block as in `complexity` | A repeated tool call counts as an override |

Tool names in `tool_classes` match exactly, ignoring case, with or without an `mcp__server__` prefix (`update_inventory` also matches `mcp__warehouse__update_inventory`). A name may appear once across the four lists; a duplicate or an empty name is refused. A full example for a non-coding agent:

```yaml
    auto_route:
      strategy: trajectory
      default: mid
      tiers: {simple: small, medium: mid, complex: big}
      trajectory:
        window: 5
        tool_classes:
          observe: [kb_search, get_order]
          mutate: [update_inventory, refund_order]
        hold: {escalation_turns: 3, min_cheaper_turns: 1}
```

With these lists, three successful `update_inventory` calls take the session from `mid` down to `small`; without them the router does not know the tool and `mid` serves.

### Judge for undecided turns

By default an undecided turn goes to `default`, with no model call. You can have a small chat model decide those turns instead:

```yaml
      classifier:
        mode: ambiguous          # the only mode of this strategy
        model: judge             # ordinary chat alias, ideally small and fast
        timeout_ms: 3000         # optional
```

- **When it runs:** only on a request with tool results whose score is inside the band, outside a hold. A request without tool results, a decided turn and a held turn never call it.
- **What it sees:** the last user message, bounded by `max_input_chars`, and the kind and outcome of the recent tool results (for example `1. check: error`, `2. write: ok`). Tool output, tool arguments and tool names are never sent.
- **What its answer does:** it names a tier, and the session moves **one** tier towards it, or stays when the judge names the tier the session is on.
- **Failure:** a timeout, an error or an unreadable answer leaves the turn undecided, so `default` serves. The request never fails because of the judge.
- **Access and cost:** as for the complexity classifier, it runs as the calling key restricted to the judge alias, with request ID `<request_id>.classify`; the team policy and organization ceiling must allow the judge alias and the `route:chat` scope.

### Access

- A tier the key cannot call is served by `default`, never by that tier or another one, also under an override or a hold. The response says `tier_not_permitted`.
- With no permitted `default`, the response is 403.
- The conversation is client data: a client that invents failures can at most reach an alias its key may already call, and budgets, rate limits and the ledger count the request as usual.
- `tool_aware_routing` is a model-policy right of the team plan, like `auto_routing`.

### What the response and the telemetry say

| Where | What |
| --- | --- |
| `X-Gateway-Auto-Route` | The tier that served (`simple`, `medium`, `complex`, `reasoning`) or `default` |
| `X-Gateway-Auto-Route-Reason` | `signals` (the score), `override`, `hold`, `judge`, `default` (nothing decided), `repeat` (the same turn sent again), `tier_not_permitted` or `modality_escalation` (see [Image, audio and file input](#image-audio-and-file-input)) |
| `X-Gateway-Auto-Route-Transition` | With a session: `first` (first routed request of the session), `kept` (same model as the previous request), `switched` (a model the session had not used) or `back` (a model it used earlier). `kept` is the only one where the provider's prompt cache can still be warm |
| Request log and request events | `auto_route_choice`, `auto_route_reason` and `auto_route_transition`, beside `auto_route` and `auto_route_baseline`; shown in the request journey |
| Request span | `gateway.auto_route.strategy`, `.tier` (`.route` for a semantic route name), `.reason`, `.baseline`, `.detail`, `.override`, `.direction`, `.transition`, `.confidence`, `.hold_remaining`, `.window_results` and `.stateless`, stored and exported over OTLP with the span |
| Metrics | Below |

None of them carries tool output, a tool argument, a tool name or the session value.

| Metric | Labels | What it counts |
| --- | --- | --- |
| `gateway_auto_route_decisions_total` | `alias`, `strategy`, `route`, `reason` | Decisions of every strategy |
| `gateway_auto_route_decision_duration_seconds` | `strategy` | Time of the decision (histogram); a strategy that calls a model includes the call |
| `gateway_auto_route_switches_total` | `alias`, `direction` (`up`, `down`) | Requests on which a session moved to another tier |
| `gateway_auto_route_cache_turns_total` | `alias`, `transition`, `cache` (`hit`, `miss`, `unreported`) | Answered trajectory requests by what they did to the prompt cache and whether the provider reported a cache read; `transition` is `unknown` without a session |
| `gateway_auto_route_tokens_total` | `alias`, `transition`, `kind` (`input`, `cached_input`, `output`) | Tokens of those requests |
| `gateway_auto_route_cost_usd_total` | `alias`, `transition`, `kind` (`actual`, `baseline`) | Estimated cost at the current automatic price: what was paid and what the most expensive candidate would have cost |
| `gateway_auto_route_sessions`, `gateway_auto_route_holds_active` | `alias` | Sessions tracked and sessions currently held, on this replica |
| `gateway_auto_route_stateless_total` | `alias` | Requests judged without a session, so without holds |

To see whether switching pays, compare the cache hit rate of `kept` with `switched` and `back`, and `actual` with `baseline`:

```promql
sum by (transition) (rate(gateway_auto_route_cache_turns_total{alias="agent",cache="hit"}[1h]))
  / sum by (transition) (rate(gateway_auto_route_cache_turns_total{alias="agent",cache!="unreported"}[1h]))
```

The **Auto-router usage** tab of a key shows the same comparison per session from the request log (see "How much the router saved"). If `back` and `switched` rarely hit the cache and the saving is small, raise `hold.escalation_turns` or `hold.min_cheaper_turns`, or raise `confidence_threshold`.

### Status and testing

- **Status:** Providers → Routing shows, per trajectory alias, the sessions tracked on the answering replica, how many stand on each tier, how many are held and how many requests came without a session. API: `GET /api/v1/admin/routing-status`, field `trajectory`.
- **Test a conversation:** in the model editor, **Test routing** takes a Chat Completions conversation as JSON. Through the API, `POST /api/v1/admin/auto-routes/test` with `{"model":"agent","messages":[...]}` returns the tier, the confidence, the signals (counts such as `errors ×2`, never tool names or output), the override or the reason nothing was decided. Add `"position":"complex","hold":1` to test a turn as a held session would see it. The test writes no session state; a judge, when it runs, is metered.

### Limits

- The rules are fixed and readable, not learned. Whether a routed pair gives the quality you need at a lower cost depends on your agents and models: measure it on your traffic with the metrics above before relying on it. The gateway publishes no saving figure for it.
- The state is advanced when the request is routed, so a turn that is then refused or fails at the provider still counted. Sending that same turn again does not count a second time.
- A canary shadow copy of a routed request goes to the alias that served the original; it is not decided again and counts no turn.
- Two replicas serving the same session between two syncs each see the hold as of the last sync; a hold can therefore last a request or two longer, never shorter than on one replica.
- Text heuristics are in English, like the tools' own output.

## Image, audio and file input

The strategies read text. A request that also carries an image, a recording or a document can score `simple` and land on a text-only model, which then fails at the provider. With `modality_routing`, the router checks that the alias it chose takes that input, and moves the request when it does not.

```yaml
models:
  - id: smart
    auto_route:
      strategy: complexity
      default: small
      tiers: {simple: small, complex: big}
      modality_routing: true
  - id: small
    input_modalities: [text]                # declares that this alias takes text only
    targets: [{provider: openai, model: gpt-4.1-nano}]
  - id: big
    input_modalities: [text, image, file]
    targets: [{provider: openai, model: gpt-4.1}]
```

With this configuration a short question goes to `small`; the same question with an image goes to `big`, and the response says `X-Gateway-Auto-Route: complex` and `X-Gateway-Auto-Route-Reason: modality_escalation`. A request with audio is refused with 422, because neither alias takes audio.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `auto_route.modality_routing` | `false` | `true`, `false`; every strategy | Moves a request with image, audio or file input off a routed alias that cannot take it |
| `models[].input_modalities` | not declared | Any of `text`, `image`, `audio`, `file`, each once | The input the alias's models take. Declared on the routed aliases, read before the model catalogs. Not on `alias_of` entries or on the router itself |

### What counts as input

The router looks at every turn of the request and inside tool results, because the whole conversation goes to the routed model:

| Input | Chat Completions | Messages | Responses |
| --- | --- | --- | --- |
| Image | `image_url` part | `image` block | `input_image` item (in `input` or in a stored prompt's `variables`), computer-use screenshot |
| Audio | `input_audio` part | none | `input_audio` item |
| File | `file` part | `document` block | `input_file` item (in `input` or in a stored prompt's `variables`) |

Only the type of each part is read, in one pass over the request's bytes; the image or file itself is not decoded, copied or sent anywhere. The arguments of a tool call are not parts and are not read.

### Which alias takes what

1. **The alias's `input_modalities`.** An alias that declares the list takes exactly what it names.
2. **Otherwise the model catalogs,** with [automatic pricing](/docs/features/automatic-pricing/) on (`automatic_price_catalog`): the input modalities the catalogs publish for each target's upstream model. A kind is ruled out only by a catalog that lists the model's input modalities without it; the community cost map counts only for what it names, because a field it leaves out says nothing. An alias with several targets takes a kind only if none of its targets is ruled out.
3. **Neither says:** the alias is kept. Modality routing never turns away a model nothing describes; declare `input_modalities` on such an alias to make the choice explicit.

The catalogs are read from the copy the price refresh keeps in memory, every five minutes, never on the request path; a configuration change keeps using the last copy until the next refresh. Until the first refresh after a start, only declarations count.

### Where the request goes

- **`complexity` and `trajectory`:** up the configured tiers, starting from the tier of the alias that would serve, to the first whose alias takes the input and the key may call. The walk never goes down a tier. When no tier above takes it, `default` is the last resort, wherever it sits.
- **`semantic`:** to the next route that passed its threshold, best score first, whose target takes the input; then `default`.
- **None can:** 422 `modality_unsupported`, naming the kinds of input, before the request reaches a provider. When no alias of the router takes the input at all, the refusal comes before the embedding or classifier call too.
- **Only aliases the key may not call take it:** 403 `model_forbidden`. The move never widens access.
- **A trajectory session is not moved.** The escalation serves that request only: the session keeps the tier its tool results gave it, and the next text-only turn goes back to that tier. The cache transition (`X-Gateway-Auto-Route-Transition`) names the alias that really served.
- **Reason:** `modality_escalation` in `X-Gateway-Auto-Route-Reason` (on every strategy when the request moved) and in the request log's `auto_route_reason`; `X-Gateway-Auto-Route` names the tier, route or `default` that served.

### Test it

In the model editor, **Test routing** shows **As if the request carried** with image, audio and file boxes once `modality_routing` is saved. Through the API, add `"modalities": ["image"]` to `POST /api/v1/admin/auto-routes/test`; content parts inside `messages` count as well. The answer's `modality` field lists every alias the router looked at, whether it takes the input, where that answer came from (`declared`, `registry` or `unknown`) and whether the key may call it.

### Cost and limits

- **Off by default.** With `modality_routing` off nothing is read and nothing changes.
- **When on,** the router reads the type of each content part once per request; it makes no call.
- **Video** and other kinds are not checked.
- **Upgrade:** existing routers keep routing as before until you set `modality_routing: true`; declare `input_modalities` on the aliases whose models you know, then turn it on.

## Limits

- Chat Completions, Messages and Responses only, as the alias declares. Embeddings and other operations on an `auto_route` alias respond 422, and so does a Responses request with stored state.
- The router never promotes the key to a model it cannot use: a route or tier without permission falls back to `default`.

## See also

- [Cost, occupancy, tags and fallbacks](/docs/features/routing-strategies/).
- [Usage valuation](/docs/features/usage-valuation/): where the cost compared with the baseline comes from.

## Complete console policy editing

The existing model routing editor also exposes prompt-character limits (default 2,000, up to 20,000), semantic route descriptions (up to 500 UTF-8 bytes), complexity boundaries, keyword rules, classifier options and stall escalation. They use the same typed `auto_route` contract and model override transaction as YAML/API; this adds no routing strategy or automatic classifier/provider call. Existing helper aliases and caller permissions are still validated.

Complexity boundary defaults are `0.15`, `0.35` and `0.60`, strictly increasing. Keyword rules select the minimum tier when a configured word is present. One-per-line controls retain a typed newline while sending only nonempty entries, and rebuilding the strategy clears the previous strategy's draft boxes. Invalid snapshots are refused before publishing; explicit preview/testing retains its existing authorization and upstream-call behavior.


## Shared policy definitions

The automatic router retains its typed strategy, tier, reference and cross-field rules. Required aliases and examples belong to the routing policy. Thresholds keep their existing field-specific defaults; an omitted or zero semantic route threshold selects `0.5`. These policy values are not credentials or a universal routing default. Shared [parameter definitions](/docs/reference/parameter-registry/) describe consumed constraints without authorizing a helper model, changing the scoring formula or bypassing the team and organization ceilings. A form creation preset remains separate from the effective backend default.

Semantic route thresholds and near-boundary classifier margins must be finite numbers. YAML `NaN` and infinities are rejected, retaining the existing finite ranges and zero-to-default behavior.

The console accepts continuous finite threshold/margin/boundary values without rounding to an input step. Complexity boundaries must still increase strictly within `(0, 1]`. Raw zero remains available for existing default selectors: prompt characters, classifier timeout and stall window/repetition threshold. The backend still rejects invalid nonzero timeout ranges and inconsistent stall settings.
