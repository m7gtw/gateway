# Supported clients

Which coding clients, agents and bots work through the gateway, and how. Every client below calls the gateway with a gateway key in place of a provider key; what changes from one to the next is whether it can bring the person's own provider plan, whether the gateway recognizes its runs, and where its setup is described.

- **Own plan through the gateway:** the person keeps using the plan they signed in to in the official client, and the provider bills that plan ([subscription passthrough](subscription-passthrough.md)). One plan is one person's; the gateway never shares a plan across people.
- **Recognized as:** the name [agent recognition](agent-recognition.md) gives the client's requests, which groups them into runs, turns and tool steps on the Agent runs screen and in [budgets by client](budgets-and-tpm.md).

## Coding clients

| Client | How it reaches models | Own plan through the gateway | Recognized as | Set it up |
| --- | --- | --- | --- | --- |
| Claude Code | Anthropic Messages | Yes, a Claude plan | `claude-code` | [Claude Code](providers.md#claude-code) |
| Codex CLI | OpenAI Responses | Yes, a ChatGPT plan | `codex` | [Codex CLI](providers.md#codex-cli) |
| Antigravity CLI (`agy`) | Google Code Assist, through the gateway's local forwarder (`gateway antigravity`) | Yes, a Google Antigravity plan, at the risk of Google's terms ([read them first](subscription-passthrough.md#set-up-antigravity)) | `antigravity` ([how](agent-recognition.md#antigravity-cli-rule-antigravity)) | [Antigravity](subscription-passthrough.md#set-up-antigravity) |
| Orca | Runs Claude Code and Codex | Yes, through those two clients | as the client it runs | [Orca](providers.md#orca) |
| Gemini CLI | Gemini API | No: models the gateway serves | `gemini-cli` | [Gemini CLI](quota-protocols.md#gemini-cli) |
| OpenCode | Anthropic Messages or OpenAI-compatible API | No: models the gateway serves | `opencode` | [OpenCode](quota-protocols.md#opencode) |
| pi | Anthropic Messages, OpenAI Responses or Chat Completions | No: models the gateway serves | `pi` | [pi](quota-protocols.md#pi) |
| Grok CLI | Anthropic Messages, OpenAI Responses or Chat Completions | No: models the gateway serves | `grok-cli` | [Grok CLI](quota-protocols.md#grok-cli) |
| Aider | OpenAI-compatible API | No: models the gateway serves | not recognized: its requests carry nothing that names it | [what is not recognized](agent-recognition.md#what-the-shipped-rules-do-not-recognize) |

## Agent apps and bots

Every app here was run for real against the gateway; the [bots and agent apps](bots-and-agent-apps.md) page has the version run and the setting for each.

| App | How it reaches models | Own plan through the gateway | Recognized as | Set it up |
| --- | --- | --- | --- | --- |
| OpenClaw | Calls the gateway itself | No | `openclaw` | [OpenClaw](bots-and-agent-apps.md#openclaw) |
| Hermes Agent | Calls the gateway itself | No | `hermes-agent` | [Hermes Agent](bots-and-agent-apps.md#hermes-agent) |
| Nod | Calls the gateway itself | No | `nod` | [Nod](bots-and-agent-apps.md#nod) |
| nanobot | Calls the gateway itself | No | not recognized: its prompt is the owner's own | [nanobot](bots-and-agent-apps.md#nanobot) |
| Tucano | Runs Claude Code | Yes, through Claude Code | `claude-code` | [Tucano](bots-and-agent-apps.md#tucano) |
| OpenBot (nightly-labs) | Runs Claude Code, which it downloads | Yes, through Claude Code | `claude-code` | [OpenBot](bots-and-agent-apps.md#openbot-nightly-labs) |

## Not supported

| Client | Why |
| --- | --- |
| Cursor | The editor calls the model from Cursor's own servers, and reaches a custom endpoint only on a paid Cursor plan; its command-line agent talks only to Cursor's API ([details](quota-protocols.md#cursor-and-antigravity)). |

An app that is not listed may still work: any client with a setting for an OpenAI-compatible or Anthropic base URL and a key reaches the models the gateway serves. The gateway then records its requests without a client name, and you can add a [recognition rule](agent-recognition.md) of your own.
