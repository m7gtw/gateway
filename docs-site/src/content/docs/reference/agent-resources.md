---
title: "Resources for agents"
description: "This documentation is also meant to be read by coding agents, such as Claude Code and Codex, that use or evolve the platform. Everything on the site exists i..."
---

This documentation is also meant to be read by coding agents, such as Claude Code and Codex, that use or evolve the platform. Everything on the site exists in a format an agent can read without scraping HTML.

| Resource | Where | What it has |
|---|---|---|
| **llms.txt** | `/llms.txt` and `/docs/llms.txt` | Index of every page, in reading order, with a summary of each ([llmstxt.org](https://llmstxt.org)) |
| **llms-full.txt** | `/llms-full.txt` and `/docs/llms-full.txt` | The entire documentation in one file |
| **Markdown for each page** | Replace the route's trailing slash with `.md`: `/docs/start/quickstart.md` | The page's text, without navigation |
| **API contract** | `/docs/openapi.yaml` on the site, `/openapi.yaml` on a gateway | Complete OpenAPI 3.1 for every route |
| **API reference** | `/docs/api/`, and `/docs/api.md` as Markdown | The same contract as pages, one per area plus the schemas, each with its Markdown twin |
| **Interactive reference** | `/docs/swagger/` on a gateway | The same contract in Swagger UI |

The files are regenerated at every release gate from `docs/`, so they keep up with the code. They are published with the documentation site; a gateway that serves a site build (`docs_site.dir`) also answers them at its own address. To give an agent context, point it to https://m7gtw.com/llms.txt, or to `http://<your-gateway>/llms.txt` on such a gateway. Every HTML page also names its Markdown twin in a `<link rel="alternate" type="text/markdown">`.

## Using the gateway from agents

- **Claude Code:** point `ANTHROPIC_BASE_URL` at the gateway and use a virtual key with the `messages` capability ([providers](/docs/features/providers/)).
- **Codex CLI and OpenAI SDKs:** base URL `http://<your-gateway>/v1` and the virtual key.
- **MCP tools:** the gateway exposes the approved MCP servers with the same access control ([MCP](/docs/features/mcp-execution/)).
