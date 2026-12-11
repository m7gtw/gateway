---
title: "Antigravity on your own plan, through the gateway."
description: "The Antigravity CLI signed in to your own Google plan can run through the gateway, with a local forwarder. Read what Google's terms forbid first."
date: 2026-12-11
author: team
category: article
tags: [providers, agents, security, feature-flags]
docs:
  - title: Set up Antigravity
    href: /docs/features/subscription-passthrough/#set-up-antigravity
  - title: Supported clients
    href: /docs/features/supported-clients/
  - title: CLI
    href: /docs/reference/cli/
draft: false
---

Claude Code on a Claude plan and Codex on a ChatGPT plan already run [through the gateway](https://m7gtw.com/blog/your-own-subscription-through-the-gateway/). The Antigravity CLI, `agy`, signed in to a Google Antigravity plan, can now too: the plan keeps paying, and the gateway records who used which model and how many tokens, under the same token ceilings.

It is off by default, and you should read the next section before turning it on.

:::danger[Google's terms come first]
Google's [Antigravity terms](https://antigravity.google/terms) forbid using the service's credentials, such as its OAuth tokens, in third-party software outside the official runtime; modifying the runtime or using it as a raw model proxy; and sharing, pooling or reselling a plan. The gateway leaves `agy` unmodified and relays only the calls `agy` makes itself; it never makes a call of its own with your sign-in, and sharing one plan between people is forbidden and not supported. `agy` reaches the gateway through `CLOUD_CODE_URL`, which Google does not document and a future release may drop. The consequence Google names is the suspension of the account's Antigravity access. Whoever turns this on takes that risk. This is a description, not legal advice.
:::

## Why a forwarder.

Claude Code and Codex can send a header of their own, so the gateway key travels beside the client's sign-in. `agy` cannot. What it does read is `CLOUD_CODE_URL`, the Code Assist host it calls (read in the 1.5.26 release, and used with 1.5.27 on a real plan).

So the gateway's own executable runs a small forwarder on your machine:

```sh
gateway antigravity
```

It listens on `127.0.0.1` only, at a random port and path, starts `agy` with `CLOUD_CODE_URL` pointing at itself, and sends each call to the gateway's `/code-assist/` route with your gateway key added. Your Google sign-in stays in `Authorization`, untouched. The key comes from `M7GTW_ANTIGRAVITY_KEY` or a file only you can read, never from an argument or a URL.

## What the gateway serves.

Generation calls (`generateContent`, `streamGenerateContent`) go through an alias named as Google names the model, so an administrator still decides which models a key may call. `agy` calls more than one model, the one that answers and a smaller one for background calls, so it needs an alias for each; a call to a model without one is refused with its name. They are counted in tokens from the answer's `usageMetadata` and valued as covered by the plan. The calls `agy` makes to set itself up are relayed unmetered; anything else answers 404 with the method's name, which the gateway's request log also records. Agent recognition knows `agy` as `antigravity`, so its calls are grouped into runs. Only Google's two production Code Assist hosts are accepted.

## From the console.

**Virtual keys → Connect a coding client → Antigravity** shows the terms first, creates a key with the `route:code_assist` scope, and gives one command for macOS and Linux and one for Windows. The command saves the gateway's address and the key, and installs the gateway executable of the same release, checked against the release's `SHA256SUMS`.

:::reproduce
Turn on `subscription_passthrough` and `google_code_assist`, add the `code_assist` connection and an alias as the [setup](https://m7gtw.com/docs/features/subscription-passthrough/#set-up-antigravity) shows, sign in to `agy`, run `gateway antigravity` and send a message. The request log shows the provider `antigravity-plan` and the valuation **Covered by subscription**.
:::

Shipped in [m7gtw 0.1.4](https://github.com/m7gtw/gateway/releases/tag/v0.1.4).
