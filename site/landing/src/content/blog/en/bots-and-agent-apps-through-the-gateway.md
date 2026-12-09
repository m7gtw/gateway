---
title: "Bots and agent apps through the gateway"
description: "OpenClaw, Hermes Agent, nanobot, Nod, Tucano and OpenBot each ran a real task through m7gtw. Three gateway changes came out of the runs."
date: 2026-12-07
author: team
category: article
tags: [agents, providers, configuration]
docs:
  - title: Bots and agent apps
    href: /docs/features/bots-and-agent-apps/
  - title: OpenAI output limit
    href: /docs/features/providers/#openai-output-limit
  - title: Agent apps in agent recognition
    href: /docs/features/agent-recognition/#agent-apps-openclaw-hermes-agent-and-nod
  - title: A refused model in the request log
    href: /docs/features/observability/#a-refused-model-in-the-request-log
  - title: Usage in Chat Completions streams
    href: /docs/features/stream-usage/#usage-in-chat-completions-streams
draft: false
---

Personal agents, self-hosted bots and desktop AI teammates all need a model, and most of them let you say where it lives. We ran six of them through m7gtw, each in its own Linux container, with one task that uses a tool. This post says what each needed and what we changed in the gateway.

## Two ways an app reaches a model

- **It calls the model itself.** OpenClaw, Hermes Agent, nanobot and Nod have a setting for an OpenAI-compatible base URL and a key. The gateway's address and a gateway key go there.
- **It drives a coding client.** Tucano and OpenBot run Claude Code on their machine and read Claude Code's own settings file, so the settings are the ones Claude Code already takes.

The [docs page](https://m7gtw.com/docs/features/bots-and-agent-apps/) has the exact file or command for each one.

## What the runs found

| App | What happened first | What fixed it |
| --- | --- | --- |
| Nod | OpenAI answered 400: `max_tokens` is not supported by the model | A gateway change (below) |
| OpenClaw | The task ran, but its streamed calls had no tokens in the request log | `stream_usage: inject` on the alias |
| Hermes Agent | OpenAI answered 400 to `reasoning_effort` with tools; the app retried without the effort | `api: auto` on the target |
| Tucano | `403 model_forbidden`: a new agent asked for a model name the key may not call | The alias chosen in the agent's settings |
| OpenBot | `403 model_forbidden`, like Tucano | An alias for the model name its agent asked for |
| nanobot | Nothing: it ran as configured | |

Most of them worked with settings the gateway already had. They are now written down in one place.

## The gateway sends OpenAI the limit it accepts

Many OpenAI-compatible clients send `max_tokens`, because other servers read only that name. OpenAI's current chat models refuse it and ask for `max_completion_tokens`.

On a connection to OpenAI itself, the gateway now sends the limit as `max_completion_tokens`, the smaller value when a request names both. Any other OpenAI-compatible connection keeps the field as the client wrote it. There is nothing to configure.

## Three more apps in agent runs

Agent recognition groups the model calls of one task into a run, with nothing installed on the client. It now ships rules for `openclaw`, `hermes-agent` and `nod`, each built from requests the app really sent. Tucano's runs appear as `claude-code`, because that is what calls the gateway.

A turn is also recognized when the app adds a message of its own context after the one you typed, as OpenClaw and Nod do.

## A refused model says which one

Tucano's first agent asked for a model name the key could not call, and the request log row had no model at all. A `403 model_forbidden` row now keeps the name the client asked for, and the console shows it as "Asked for *name*". You see at once which alias to grant, or which name an app picked on its own.

## OpenBot, and what we could not run

Two apps are named OpenBot. The one from nightly-labs drives Claude Code like Tucano does, and ran a task through the gateway once the key could call the model name its agent asked for. It wants an account at first start; we used its own account service from its source, run locally, and made none at its cloud.

The one from CopilotKit needs a CopilotKit account before its server starts, so no task was run. The docs page records what it documents and says plainly that it is not verified.

Shipped in [m7gtw 0.1.0](https://github.com/m7gtw/gateway/releases/tag/v0.1.0).
