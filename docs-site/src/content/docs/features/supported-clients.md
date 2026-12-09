---
title: "Supported clients"
description: "Which coding clients, agents and bots work through the gateway, and how. Every client below calls the gateway with a gateway key in place of a provider key;..."
---

Which coding clients, agents and bots work through the gateway, and how. Every client below calls the gateway with a gateway key in place of a provider key; what changes from one to the next is whether it can bring the person's own provider plan, whether the gateway recognizes its runs, and where its setup is described.

- **Own plan through the gateway:** the person keeps using the plan they signed in to in the official client, and the provider bills that plan ([subscription passthrough](/docs/features/subscription-passthrough/)). One plan is one person's; the gateway never shares a plan across people.
- **Recognized as:** the name [agent recognition](/docs/features/agent-recognition/) gives the client's requests, which groups them into runs, turns and tool steps on the Agent runs screen and in [budgets by client](/docs/features/budgets-and-tpm/).

## Coding clients

| Client | How it reaches models | Own plan through the gateway | Recognized as | Set it up |
| --- | --- | --- | --- | --- |
| Claude Code | Anthropic Messages | Yes, a Claude plan | `claude-code` | [Claude Code](/docs/features/providers/#claude-code) |
| Codex CLI | OpenAI Responses | Yes, a ChatGPT plan | `codex` | [Codex CLI](/docs/features/providers/#codex-cli) |
| Antigravity CLI (`agy`) | Google Code Assist, through the gateway's local forwarder (`gateway antigravity`) | Yes, a Google Antigravity plan, at the risk of Google's terms ([read them first](/docs/features/subscription-passthrough/#set-up-antigravity)) | `antigravity` ([how](/docs/features/agent-recognition/#antigravity-cli-rule-antigravity)) | [Antigravity](/docs/features/subscription-passthrough/#set-up-antigravity) |
| Orca | Runs Claude Code and Codex | Yes, through those two clients | as the client it runs | [Orca](/docs/features/providers/#orca) |
| Gemini CLI | Gemini API | No: models the gateway serves | `gemini-cli` | [Gemini CLI](/docs/features/quota-protocols/#gemini-cli) |
| OpenCode | Anthropic Messages or OpenAI-compatible API | No: models the gateway serves | `opencode` | [OpenCode](/docs/features/quota-protocols/#opencode) |
| pi | Anthropic Messages, OpenAI Responses or Chat Completions | No: models the gateway serves | `pi` | [pi](/docs/features/quota-protocols/#pi) |
| Grok CLI | Anthropic Messages, OpenAI Responses or Chat Completions | No: models the gateway serves | `grok-cli` | [Grok CLI](/docs/features/quota-protocols/#grok-cli) |
| Aider | OpenAI-compatible API | No: models the gateway serves | not recognized: its requests carry nothing that names it | [what is not recognized](/docs/features/agent-recognition/#what-the-shipped-rules-do-not-recognize) |

## Agent apps and bots

Every app here was run for real against the gateway; the [bots and agent apps](/docs/features/bots-and-agent-apps/) page has the version run and the setting for each.

| App | How it reaches models | Own plan through the gateway | Recognized as | Set it up |
| --- | --- | --- | --- | --- |
| OpenClaw | Calls the gateway itself | No | `openclaw` | [OpenClaw](/docs/features/bots-and-agent-apps/#openclaw) |
| Hermes Agent | Calls the gateway itself | No | `hermes-agent` | [Hermes Agent](/docs/features/bots-and-agent-apps/#hermes-agent) |
| Nod | Calls the gateway itself | No | `nod` | [Nod](/docs/features/bots-and-agent-apps/#nod) |
| nanobot | Calls the gateway itself | No | not recognized: its prompt is the owner's own | [nanobot](/docs/features/bots-and-agent-apps/#nanobot) |
| Tucano | Runs Claude Code | Yes, through Claude Code | `claude-code` | [Tucano](/docs/features/bots-and-agent-apps/#tucano) |
| OpenBot (nightly-labs) | Runs Claude Code, which it downloads | Yes, through Claude Code | `claude-code` | [OpenBot](/docs/features/bots-and-agent-apps/#openbot-nightly-labs) |

## Not supported

| Client | Why |
| --- | --- |
| Cursor | The editor calls the model from Cursor's own servers, and reaches a custom endpoint only on a paid Cursor plan; its command-line agent talks only to Cursor's API ([details](/docs/features/quota-protocols/#cursor-and-antigravity)). |

An app that is not listed may still work: any client with a setting for an OpenAI-compatible or Anthropic base URL and a key reaches the models the gateway serves. The gateway then records its requests without a client name, and you can add a [recognition rule](/docs/features/agent-recognition/) of your own.
