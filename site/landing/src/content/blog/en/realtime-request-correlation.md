---
title: "Find a realtime session in Request logs"
description: "Realtime WebSocket events now carry the gateway's request and trace IDs, so a voice or text session links to its request journey."
date: 2026-12-19
author: team
category: article
tags: [observability, frontend]
docs:
  - title: Find a realtime session in Request logs
    href: /docs/features/realtime/#find-a-realtime-session-in-request-logs
draft: true
---

A browser cannot read the response headers of a WebSocket upgrade, so a realtime client never saw the `X-Request-Id` the gateway recorded for its session. The gateway now adds `gateway_request_id` and `gateway_trace_id` to the `session.created` and `response.done` events. The provider's own fields stay as they were.

Those are the same IDs stored on the session's usage and response records. In the Playground, each finished turn shows its request ID with **Open in logs**, which opens the request journey. Any other client can read the two fields and search for them in **Request logs**.
