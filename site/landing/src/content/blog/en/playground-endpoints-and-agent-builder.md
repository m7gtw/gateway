---
title: "More Playground endpoints and an Agent builder"
description: "Test image edits, A2A agents, direct MCP tool calls and Gemini Interactions from the Playground, and turn a system prompt into a callable agent alias."
date: 2026-12-19
author: team
category: article
tags: [agents, mcp, frontend]
docs:
  - title: Edit images, message agents and call tools
    href: /docs/features/playground/#edit-images-message-agents-and-call-tools
  - title: Agent builder
    href: /docs/features/playground/#agent-builder
draft: true
---

The Playground composer now has an endpoint picker. Besides chat, you can send multipart image edits to `/v1/images/edits`, JSON-RPC messages and streams to an A2A agent, a single `tools/call` to an MCP server, and text to Gemini Interactions at `/v1beta/interactions`. Each request runs as the team you selected, under its model policy, limits and budget, and lands in the request logs with its request ID, so you can open and replay it later.

The Agent builder, behind the Community flag `playground_agent_builder`, turns a name, a system prompt and a Chat base alias into a published prompt revision and a new Chat alias bound to it. From there you can test it in Chat, run a dataset batch in Compliance, or issue a key scoped to that alias for your application.
