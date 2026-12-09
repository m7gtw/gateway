---
title: "Every call counts in the key's limits."
description: "Agent calls, MCP tools, files and vector stores now spend the same request and concurrency limits as inference, and an organization gets a concurrency ceiling."
date: 2026-12-07
author: team
category: article
tags: [agents, mcp, security]
docs:
  - title: Request rate limits
    href: /docs/features/rate-limits/
  - title: Access control
    href: /docs/features/access-control/
  - title: A2A agents
    href: /docs/features/a2a-agents/
draft: false
---

A rate policy on a key used to mean "this many inference requests a minute". A key that also called agents or MCP tools could do that without limit. Now a rate policy means what it says: this many requests a minute, whatever the key calls.

## What was missing

The gateway decided whether to count a request by the name of the permission its route asks for. Routes that asked for an inference permission were counted. Routes that asked for any other one were not:

- agent calls, on `/a2a/` and `/ag-ui/`;
- MCP tool lists and calls, the MCP endpoint, code mode and tool search;
- files, batches and vector stores;
- prompts, the skill marketplace, datasets, evaluation runs and scores.

An audit of every route a key can call found 67 that skipped the requests-per-minute counter and 84 that skipped the concurrency caps. An agent client in a loop is exactly the traffic a limit is for, and it was outside every limit.

## What counts now

Every request of a key takes one slot in the requests-per-minute policies of the key, its team and its organization, and holds one slot of each `max_concurrent` cap until its answer or its stream ends. Over a limit the request answers `429` before anything is done for it: the agent is not called, the tool does not run.

Three routes do not count, each for a reason written next to the rule in the code:

| Route | Why it does not count |
| --- | --- |
| The model list | SDKs and coding agents read it when they start; counting it would spend the minute before the first request |
| The MCP server list | The same kind of list, read from configuration |
| The metrics scrape | It is the operator's own traffic |

A message that stops your own work takes no concurrency slot: an A2A `tasks/cancel`, an MCP cancellation, the end of an MCP session, or the cancellation of a background response. A key at its cap must always be able to cancel the call that holds the slot. It still counts in the minute.

A request is counted once. A tool call that arrives through the MCP endpoint is checked twice on its way in, and a code-mode program checks the key again at every step; neither counts twice. The embeddings call a vector store search makes with your key is part of the search, so a key with `max_concurrent: 1` can still search. The same holds for the calls the gateway makes for your request with your key, such as a semantic cache lookup or a context summary: under a tight limit they used to count as extra requests and could be refused.

## How it stays true

A rule like this decays one route at a time, so two tests hold it:

- One walks every route of the API contract and of the source, with a key whose minute is spent and then with its only concurrency slot taken. Each route must answer `429`, or be on a short list that says why it does not.
- One reads the source and fails when a handler authenticates a key by itself instead of going through the one function that counts.

A permission nobody classified is refused, so a new route cannot go live before someone decides whether it counts.

## A concurrency ceiling for an organization

A rate policy with the `tenant` subject already gave an organization one requests-per-minute counter for all its teams. It now takes `max_concurrent` too:

```yaml
features:
  organizations: true
  concurrency_limits: true
rate_policies:
  - {id: acme-ceiling, subject: tenant, subject_id: acme, rpm: 6000, max_concurrent: 200}
```

Left out, an organization has no ceiling, as before.

## Agent streams stay open

An agent that thinks for a minute sends nothing for a minute, and a load balancer's idle timeout cuts the connection. With `network.client_keepalive_interval` set, silent A2A and AG-UI streams now carry the same SSE comment inference streams already had.

## If you are upgrading

A key with no rate policy is unaffected. A key with one now spends it on everything it sends. Before you upgrade, look at the keys that have a policy and also call agents or tools, and raise the policy by that traffic, or keep it as the ceiling of the whole key.

:::reproduce
Give a key a policy of one request a minute, then call an agent twice:

```yaml
rate_policies:
  - {id: one-a-minute, subject: key, subject_id: local-app, rpm: 1}
```

The second call answers `429 rate_limit_exceeded` with `Retry-After`, and names the policy. `GET /v1/models` keeps answering.
:::

Shipped in [m7gtw 0.1.0](https://github.com/m7gtw/gateway/releases/tag/v0.1.0).
