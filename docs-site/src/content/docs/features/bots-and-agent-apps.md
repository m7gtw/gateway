---
title: "Bots and agent apps"
description: "Personal agents, self-hosted bots and desktop AI teammates reach a model in one of two ways. Both work through the gateway, with a gateway key in place of th..."
---

Personal agents, self-hosted bots and desktop AI teammates reach a model in one of two ways. Both work through the gateway, with a gateway key in place of the provider key:

- **The app calls the model itself.** It has a setting for an OpenAI-compatible (or Anthropic) base URL and a key. Point it at the gateway.
- **The app drives a coding client** (Claude Code, Codex) that you set up as usual. The gateway then sees that client, as described in [coding tools](/docs/features/providers/#coding-tools-behind-the-gateway).

Every setting on this page was run for real on 2026-12-06 and 2026-12-07, each app in its own Linux container (arm64) against a gateway serving OpenAI and Anthropic models, with one task that uses a tool. Apps that could not be run are listed at the end with the reason.

| App | Version run | How it reaches models | Recognized as |
| --- | --- | --- | --- |
| [OpenClaw](#openclaw) | 2026.12.4 | Its own calls: Chat Completions, Responses or Messages | `openclaw` |
| [Hermes Agent](#hermes-agent) | 0.23.6 | Its own calls: Chat Completions | `hermes-agent` |
| [nanobot](#nanobot) | 0.4.2 | Its own calls: Chat Completions | not recognized |
| [Nod](#nod) | server at revision `3f8fcd76` (desktop 0.10.9) | Its own calls: Chat Completions | `nod` |
| [Tucano](#tucano) | 0.3.5 | Claude Code 2.1.337 inside the app | `claude-code` |
| [OpenBot (nightly-labs)](#openbot-nightly-labs) | 0.85.0 | Claude Code 2.1.337, downloaded by the app | `claude-code` |

## What the gateway needs

**A key and aliases.** Create a virtual key for the app with the routes it calls: `route:chat`, `route:responses` or `route:messages`, plus `route:models` (most apps list the models first). The app sends the key as `Authorization: Bearer` or, on the Messages route, as `x-api-key`; both are accepted.

**Model names.** The app asks for a model by name, and the name must be an alias the key may call. An app that picks a name on its own gets `403 model_forbidden`, and the request log shows the name it asked for ([a refused model](/docs/features/observability/#a-refused-model-in-the-request-log)). Choose the alias in the app, or serve an alias under that name ([model aliases](/docs/features/model-aliases/)).

Three settings on the alias cover what these apps send:

```yaml
models:
  - id: gpt-5.4-mini
    capabilities: [chat, responses]
    stream_usage: inject          # count tokens when the app does not ask for usage
    targets:
      - {provider: openai, model: gpt-5.4-mini, api: auto}
```

- **`stream_usage: inject`.** OpenClaw streams Chat Completions without asking for usage, so its calls had no tokens in the request log until the alias asked for it ([usage in streams](/docs/features/stream-usage/#usage-in-chat-completions-streams)).
- **`api: auto`.** Hermes Agent sends `reasoning_effort` with tools, which OpenAI's current models accept only on the Responses API. With `api: auto` the gateway sends such a request there; without it OpenAI answers 400 and Hermes Agent repeats the call without the effort ([`api: auto`](/docs/features/protocol-translation/#api-auto-the-api-chosen-per-request)).
- **`max_tokens` needs no setting.** Nod sends `max_tokens`, which OpenAI's current chat models refuse. On a connection to OpenAI itself the gateway sends the limit as `max_completion_tokens` ([OpenAI output limit](/docs/features/providers/#openai-output-limit)).

**Agent runs.** With [`agent_recognition`](/docs/features/agent-recognition/) on, the **Agent runs** screen groups each task's model calls and tool steps under the app's name, with nothing set up in the app.

## OpenClaw

[OpenClaw](https://github.com/openclaw/openclaw) takes a custom provider at onboarding. Give the key in the `CUSTOM_API_KEY` environment variable; with `--secret-input-mode ref` the configuration file keeps only a reference to it.

```bash
export CUSTOM_API_KEY=<gateway key>
openclaw onboard --non-interactive --accept-risk --skip-health --no-install-daemon \
  --agent-name robby --auth-choice custom-api-key --secret-input-mode ref \
  --custom-provider-id m7gtw --custom-base-url https://gateway.example.com/v1 \
  --custom-model-id gpt-5.4-mini --custom-compatibility openai
openclaw agent --local --agent robby --message "Read README.md and reply with its title."
```

`--custom-compatibility` chooses the route. All three ran the same task:

| Value | Base URL | Route | Alias needs |
| --- | --- | --- | --- |
| `openai` | `https://gateway.example.com/v1` | `/v1/chat/completions` | `chat`, and `stream_usage: inject` for token counts |
| `openai-responses` | `https://gateway.example.com/v1` | `/v1/responses` | `responses` |
| `anthropic` | `https://gateway.example.com` (no `/v1`) | `/v1/messages` | `messages` |

The result is in `~/.openclaw/openclaw.json`, under `models.providers.m7gtw` (`baseUrl`, `api`, `apiKey`) and `agents.defaults.model.primary`. OpenClaw sends a W3C `traceparent` header, so the calls of one run share one trace in the gateway.

## Hermes Agent

[Hermes Agent](https://github.com/NousResearch/hermes-agent) reads the endpoint from `~/.hermes/config.yaml` (`/opt/data/config.yaml` in its container image) and the key from the environment variable that `key_env` names:

```yaml
model:
  default: gpt-5.4-mini
  provider: custom
  base_url: https://gateway.example.com/v1
  key_env: M7GTW_GATEWAY_KEY
```

```bash
M7GTW_GATEWAY_KEY=<gateway key> hermes -z "Read README.md and reply with its title."
```

- The alias needs `chat`. Set `api: auto` on an OpenAI target (see [above](#what-the-gateway-needs)).
- At start Hermes Agent probes the endpoint for other servers' paths (`/api/tags`, `/props`, `/version`, `/api/show`). The gateway answers 404 to them, which Hermes Agent expects; it then reads `/v1/models`.

## nanobot

[nanobot](https://github.com/HKUDS/nanobot) reads `~/.nanobot/config.json`. A value written as `${NAME}` is read from the environment, so the key stays out of the file:

```json
{
  "providers": {"custom": {"apiKey": "${M7GTW_GATEWAY_KEY}", "apiBase": "https://gateway.example.com/v1"}},
  "modelPresets": {"m7gtw": {"provider": "custom", "model": "gpt-5.4-mini"}},
  "agents": {"defaults": {"modelPreset": "m7gtw"}}
}
```

```bash
M7GTW_GATEWAY_KEY=<gateway key> nanobot agent -m "Read NOTES.md and reply with its title."
```

The alias needs `chat`. nanobot asks for usage in its streams, so tokens are recorded without `stream_usage: inject`. Its requests carry no fixed text that names it (its system prompt is built from files you edit), so no rule is shipped for it; you can [add your own](/docs/features/agent-recognition/#add-your-own-client-rule).

## Nod

[Nod](https://github.com/n8n-io/nod) has an **OpenAI-compatible** connection: in the app under **Settings → Models → Add connection** (server address and API key), or for a self-hosted server in its `.env`:

```bash
LLM_PROVIDER=compatible
LLM_MODEL=gpt-5.4-mini
OPENAI_COMPATIBLE_BASE_URL=https://gateway.example.com/v1
OPENAI_COMPATIBLE_API_KEY=<gateway key>
```

Apply a change with `docker compose up -d --wait`. The `.env` settings were run; the form in the app was not.

- The alias needs `chat`. Nod's server reads the models of the key from `/v1/models` and lists all of them as choices.
- The server tests the connection when it starts, with one small call. It must reach the gateway then: when it cannot, it reports no model until the next start.
- Nod's documentation gives its own OpenAI, Anthropic and Gemini connections no base URL setting, so the OpenAI-compatible connection is the one that goes through the gateway.

## Tucano

[Tucano](https://tucano.sh) runs coding clients on the machine where it is installed. It reads the `env` block of Claude Code's `~/.claude/settings.json`, so the [Claude Code settings](/docs/features/providers/#claude-code) apply as they are, on the machine (or in the container) where Tucano runs:

```json
{
  "env": {
    "ANTHROPIC_BASE_URL": "https://gateway.example.com",
    "ANTHROPIC_AUTH_TOKEN": "<gateway key>",
    "ANTHROPIC_MODEL": "claude-haiku-4-5",
    "ANTHROPIC_SMALL_FAST_MODEL": "claude-haiku-4-5"
  }
}
```

Tucano's model setup then shows Claude Code as on a gateway, with the address ("from your settings.json"), and lists the models of the key. Its test of `claude-haiku-4-5` answered, and an agent ran a task with four tool steps.

- **Choose the model of each agent.** A new agent starts on Claude Code's default model name, not on `ANTHROPIC_MODEL`, and the gateway answers `403 model_forbidden` when the key may not call that name. Pick an alias in the agent's settings (**Where it runs and model**), and for the router and memory models at setup.
- Tucano lists every model of the key, whatever its routes. An alias without the `messages` capability cannot answer Claude Code.
- The gateway sees Claude Code itself: the runs are listed as `claude-code`.

Not run: Tucano's **Your own endpoint** form (an OpenAI-compatible address and key typed into the app), its other clients, and a Claude plan in place of a key. The plan sign-in stays in the client and cannot be moved into a test container; for the settings see [subscription passthrough](/docs/features/subscription-passthrough/).

## OpenBot (nightly-labs)

[OpenBot](https://github.com/nightly-labs/openbot) (openbot.run; source-available under PolyForm Noncommercial) drives coding clients it downloads itself. It reads the `env` block of Claude Code's `~/.claude/settings.json`, so the [Claude Code settings](/docs/features/providers/#claude-code) apply on the machine where OpenBot runs:

```json
{
  "env": {
    "ANTHROPIC_BASE_URL": "https://gateway.example.com",
    "ANTHROPIC_AUTH_TOKEN": "<gateway key>",
    "ANTHROPIC_MODEL": "claude-haiku-5-5",
    "ANTHROPIC_SMALL_FAST_MODEL": "claude-haiku-5-5"
  }
}
```

With that file in place, OpenBot's setup showed Claude as **Connected** with no Claude sign-in, and an agent ran a shell command and answered with its output.

- **Serve the models OpenBot lists, under their real names.** A new agent asked for `claude-haiku-5-5` (its picker's "Claude Haiku 5.5"), whatever `ANTHROPIC_MODEL` said. The key got `403 model_forbidden` until an alias of that name existed.
- **Do not point a newer name at an older model.** With `claude-haiku-5-5` served by `claude-haiku-4-5`, Claude Code sent what the newer model takes and Anthropic answered `400 role 'system' is not supported on this model`. The alias must reach the model it names.
- OpenBot starts Claude Code once and keeps it: after a change to the settings file, restart OpenBot.
- The gateway sees Claude Code itself: the runs are listed as `claude-code`.

OpenBot asks for an OpenBot account at first start, in server mode and as a desktop app. This run made no account at openbot.run: it used OpenBot's own account service from its source, run locally in development mode (`OPENBOT_AUTH_API_URL=http://127.0.0.1:3100`), which shows the sign-in code on screen. With an openbot.run account the settings above are the same.

Not run: the **Environment** section of OpenBot's provider settings (the same variables typed into the app), Codex, and its form for an OpenAI-compatible endpoint.

## Apps that could not be run

- **OpenBot (CopilotKit), 1.2.12** (open.bot; MIT). The server refuses to start without a CopilotKit licence or project key ("OpenBot can't start without a licence"), with the model settings already pointing at the gateway. Its documentation requires a CopilotKit account for both, also for the free plan, and none was created. It names `OPENAI_BASE_URL`, `ANTHROPIC_BASE_URL` and `GOOGLE_GENERATIVE_AI_BASE_URL` for the model; not verified.

Any other app with a setting for an OpenAI-compatible base URL and a key connects the same way: the gateway's address with `/v1`, a gateway key, and an alias as the model name.

## See also

- [Coding tools behind the gateway](/docs/features/providers/#coding-tools-behind-the-gateway): Claude Code, Codex and Orca.
- [Agent recognition](/docs/features/agent-recognition/): the shipped rules and how to add one.
- [Access control](/docs/features/access-control/): the routes and models of a key.
