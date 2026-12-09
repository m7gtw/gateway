---
title: "Coding-agent runs recognized from traffic"
description: "The gateway names the coding agent behind a request and groups its model calls into runs with turns, tool steps and subagents, with nothing installed."
date: 2026-12-04
author: team
category: article
tags: [agents, observability]
docs:
  - title: Agent runs recognized from traffic
    href: /docs/features/agent-recognition/
  - title: Add your own client rule
    href: /docs/features/agent-recognition/#add-your-own-client-rule
  - title: Transcript ingest
    href: /docs/features/agent-recognition/#transcript-ingest
  - title: Traces and the span store
    href: /docs/features/traces/
draft: false
---

A coding agent makes dozens of model calls for one thing a person typed. In the request log those are dozens of unrelated rows. With `agent_recognition` on, the gateway groups them into runs: which agent made the calls, how many turns the run took, which tools the agent ran in between, which subagents it started and where it compacted its context.

## Nothing on the client

A coding agent sends its whole conversation with every model call, under headers of its own. The gateway reads the run from that. It never changes a request and never refuses one because of what it read.

Rules ship for six clients: Claude Code, Codex CLI, Gemini CLI, OpenCode, pi and the Grok CLI. Each rule was checked against the requests the client really sends, and 47 captured requests are fixtures of the gateway's tests. For an in-house agent you add a rule:

```yaml
agent_recognition:
  clients:
    - name: acme-agent
      user_agent_prefixes: ["acme-agent/"]
      run_headers: [x-acme-session-id]
      spawn_tools: [spawn_agent]
```

A request with `User-Agent: acme-agent/2.3.0` is then recorded as agent `acme-agent`, in the run its `x-acme-session-id` names. `X-Gateway-Session-Id` always wins when the client sends it, and a run without any ID gets a derived one.

## What a run keeps

Labels and counts: the agent's name, IDs, times, counters and a keyed hash of the task. A tool step keeps the tool's name and call ID, never its arguments or result. The text the person typed is kept only under `agent_recognition.task_capture`, which is `off` by default and needs content capture and the team's capture policy.

**Observability → Agent runs** lists runs by agent, task and owner and opens one as a thread. `GET /api/v1/admin/agent-runs` serves the same list. Runs also reach the request log, the stored spans and the exported OTLP spans. The name the gateway gives a client is what [a budget for each AI coding tool](https://m7gtw.com/blog/a-budget-for-each-ai-coding-tool/) counts by.

## The agent's own transcript

Traffic shows what passed through the gateway. The agent's transcript knows more: tools whose result never came back, and which subagent a step belongs to. With `agent_transcript_ingest`, a client plugin uploads it as OTLP/HTTP JSON spans in the OpenTelemetry GenAI conventions:

```text
POST /v1/traces
Authorization: Bearer <key with traces:write>
Content-Type: application/json
```

The gateway files the spans under the run named by `gen_ai.conversation.id`, in the key's team. Message content, tool arguments and results are discarded unread, and a repeated upload stores each span once. One upload holds at most 4 MiB and 1,000 spans by default.

## Turn it on

```yaml
features:
  usage_analytics: true
  request_logs: true
  session_tracking: true
  agent_sessions: true
  span_store: true
  agent_recognition: true
  agent_transcript_ingest: true
```

Both flags are off by default and belong to the Community edition. `agent_recognition` requires `agent_sessions` (which needs `session_tracking` and `request_logs`) and `span_store` (which needs `usage_analytics`); `agent_transcript_ingest` requires `agent_recognition`. Both switch with no restart.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
