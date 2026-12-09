---
title: "Subscription passthrough"
description: "Subscription passthrough lets a person who is signed in to their own provider plan, in the provider's official coding client, use that plan through the gatew..."
---

Subscription passthrough lets a person who is signed in to their own provider plan, in the provider's official coding client, use that plan through the gateway. The provider bills the plan, as before. The gateway adds what it adds to every request: who made it, token counts, token limits, guardrails, sessions and traces.

It covers three clients: Claude Code signed in with a Claude plan, Codex signed in with a ChatGPT plan, and the Antigravity CLI (`agy`) signed in with a Google Antigravity plan.

[Providers](/docs/features/providers/) · [Usage valuation](/docs/features/usage-valuation/) · [Budgets and token limits](/docs/features/budgets-and-tpm/) · [Agent runs](/docs/features/agent-recognition/)

:::caution[Your own subscription only]
One subscription is one person's. Each person signs in to the official client with their own plan, and the gateway relays that person's own requests. Serving one subscription to several people is forbidden by the providers' terms, and the gateway does not support it. Following the provider's terms is the responsibility of the person who signs in and of whoever operates the gateway.
:::

## How it works

1. The person points the official client at the gateway and stays signed in to their plan.
2. The client sends its own credential, as always, in `Authorization`. The person's gateway key travels in a separate header, `X-Gateway-Key`.
3. The gateway authenticates the person by the gateway key and applies its policies.
4. An alias served by a connection of type `client_subscription` relays the client's request to the provider's official host, once, with the client's own credential.
5. The provider's answer goes back to the client as the provider sent it.

Whether a request is relayed with the client's credential is decided by the alias's connection alone, never by the client's name or the look of a token. Nothing in the request can turn a connection with a key into a passthrough, or the other way round.

## What the gateway never does with the credential

- It does not store it: not in the database, a cache, a captured body or a replayable record.
- It does not log it or put it in a span. It lives in memory for the one request.
- It does not send it to any host but the provider's official one, which you cannot change.
- It does not use it for another request, another person or a call the gateway makes by itself.
- It does not retry with it, fall back from it or answer from a cache.

## Turn it on

```yaml
features:
  subscription_passthrough: true   # default false; operator control
  anthropic_messages: true         # the route Claude Code calls
  openai_responses: true           # the route Codex calls

providers:
  - id: claude-plan
    protocol: anthropic
    base_url: https://api.anthropic.com
    auth:
      type: client_subscription
  - id: chatgpt-plan
    protocol: openai
    base_url: https://chatgpt.com/backend-api/codex
    auth:
      type: client_subscription

models:
  - id: claude-sonnet-4-5
    capabilities: [messages]
    targets:
      - provider: claude-plan
        model: claude-sonnet-4-5
  - id: gpt-5-codex
    capabilities: [responses]
    targets:
      - provider: chatgpt-plan
        model: gpt-5-codex
```

Name each alias as the provider names the model. The client's body then reaches the provider byte for byte; with another alias name, the gateway rewrites the `model` field and nothing else.

### `subscription_passthrough` flag

| Field | Value |
| --- | --- |
| What it does | Admits connections with `auth.type: client_subscription`, reads the gateway key from `X-Gateway-Key` on the routes the official clients call, and relays those clients' own requests with their own credential |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | `X-Gateway-Key` is read on `/v1/messages`, `/v1/messages/count_tokens`, `/v1/responses` and `/v1/models`; aliases on a `client_subscription` connection are served; their usage is counted in tokens and valued as covered by the subscription; `HEAD /api/hello` answers 200 |
| When off | `X-Gateway-Key` is ignored; a configuration with a `client_subscription` connection does not load; every other request behaves as before |
| Requires | Nothing of its own. Each client's route has its flag: `anthropic_messages` for Claude Code, `openai_responses` for Codex |
| Change it | YAML; at run time from the console (**Settings & sources → Feature flags**) or `PUT /api/v1/admin/features/subscription_passthrough` when `feature_management` is on; no restart |

```yaml
features:
  subscription_passthrough: true
```

### `google_code_assist` flag

| Field | Value |
| --- | --- |
| What it does | Serves the Google Code Assist route, `/code-assist/v1internal:{method}`, which the official Antigravity client (`agy`) calls when it is signed in to a person's own Antigravity plan |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | `generateContent` and `streamGenerateContent` are served through an alias with the `code_assist` capability, counted in tokens and valued as covered by the subscription; the client's setup calls are relayed unmetered to the `code_assist` connection the key may use; every other method answers 404 |
| When off | The route answers 404 `feature_disabled`; every other request behaves as before |
| Requires | `subscription_passthrough` |
| Change it | YAML; at run time from the console (**Settings & sources → Feature flags**) or `PUT /api/v1/admin/features/google_code_assist` when `feature_management` is on; no restart |

```yaml
features:
  subscription_passthrough: true
  google_code_assist: true
```

### Parameters

| Parameter | Default | Allowed values | Effect | Where to set it |
| --- | --- | --- | --- | --- |
| `providers[].auth.type` | `bearer` | `client_subscription` on protocol `anthropic`, `openai` or `code_assist` (the only auth `code_assist` takes) | The connection holds no credential; it relays the official client's own | YAML, provider API, console provider form |
| `providers[].base_url` | none | `https://api.anthropic.com` (or with `/v1`) for `anthropic`; `https://chatgpt.com/backend-api/codex` for `openai`; `https://cloudcode-pa.googleapis.com` or `https://daily-cloudcode-pa.googleapis.com` for `code_assist` | The only destinations accepted; anything else stops the configuration from loading | YAML, provider API, console |
| Request header `X-Gateway-Key` | none | A gateway key, bare or as `Bearer <key>` | Identifies the person; replaces `Authorization` and `x-api-key` as the place of the gateway key on these routes | The client's custom headers |

A `client_subscription` connection takes no `api_key_env`, credential pool, fixed headers, `forward_client_headers`, metrics scrape, custom endpoint or provider batch. It also takes no `network` block (`ca_file_env`, client certificate, `proxy_url_env`, `no_proxy`, `proxy_pool`): the person's credential goes over the system trust store, directly to the provider, so no CA or proxy of the operator's can read it. No approved dollar quota rate (`quotas.rates`) may name it either: dollar budgets do not count its requests.

An alias on such a connection has exactly one target and takes no `retry`, cache, fallback alias, canary, auto routing, health check, adaptive, latency or affinity routing, native passthrough or provider batch. Its capabilities are the client's routes: `messages` for Claude Code, `responses` for Codex, `code_assist` for Antigravity. The configuration does not load otherwise, and the error names the rule.

## Connect from the console

The quickest way, for any member who can open **Virtual keys** in the console:

1. Open **Virtual keys** and choose **Connect a coding client**.
2. Pick the client (Claude Code, Codex or Antigravity) and your system (macOS / Linux, or Windows PowerShell).
3. Sign in to your plan in the official client, as the dialog says (`/login` in Claude Code, `codex login`, the Google sign-in `agy` offers when it starts).
4. Copy the command and run it once in a terminal. It writes the client's own configuration with this gateway's address and your key filled in, and keeps everything else you have there. Running it again changes nothing.
5. Start the client (`claude`, `codex --profile m7gtw`, or `~/.config/m7gtw/bin/gateway antigravity` for Antigravity) and send a message. When Codex keeps a [shared background server](#set-up-codex) (remote control), restart it from a new terminal or add `--no-daemon`; the Codex command prints a note when it finds one. The dialog shows **Connected** when the gateway sees the first request of that key through your plan.

A key's secret is shown only once, when it is created, so the dialog uses the key you have just created on the page, or creates one for the client: a key of a team you can create keys in, allowed to call only the models served by your plan, with the client's routes (`route:messages` and `route:models` for Claude Code, `route:responses` and `route:models` for Codex, `route:code_assist` for Antigravity).

A key belongs to a team. When you are in no team you can create keys in, the dialog says so and keeps its button off: an administrator creates a team, or adds you to one with a role that can create keys, on the **Teams** screen (the dialog links an administrator there).

When the gateway is not ready, the dialog says what is missing: the `subscription_passthrough` flag, the client's route flag, or a `client_subscription` connection with an alias. An administrator gets a button to the screen that fixes it; a member is told to ask one.

What the command writes:

| Client and system | Where | What |
| --- | --- | --- |
| Claude Code, macOS / Linux | `~/.claude/settings.json` | `ANTHROPIC_BASE_URL` and `ANTHROPIC_CUSTOM_HEADERS` in the `env` block. A new file is written by the shell; an existing one is merged by the first of `node`, `python3` or `perl` the machine has (macOS always has `perl`), which keeps every other setting and every other header line, and saves the file as it was before the first change as `settings.json.m7gtw-backup`, never overwritten (`perl` writes the keys in sorted order). The file holds the key afterwards, so it is set to be readable by you only. A file that is not a JSON object is left as it is. With none of the three, the command prints the two entries to add by hand. |
| Claude Code, Windows | `%USERPROFILE%\.claude\settings.json` | The same two entries, merged with PowerShell's `ConvertFrom-Json` and `ConvertTo-Json` and written as UTF-8 without a byte order mark. |
| Codex, macOS / Linux | `~/.codex/m7gtw.config.toml` (or under `$CODEX_HOME`) and your shell profile | The profile Codex layers over `config.toml` when started with `--profile m7gtw`: `model_provider = "m7gtw"`, the plan's model and the `[model_providers.m7gtw]` table. The command owns this one file and rewrites it only when it differs, keeping the first one as `m7gtw.config.toml.m7gtw-backup`; your `config.toml` and its default provider are never touched. The key goes in `~/.config/m7gtw/gateway-key`, readable by you only, and your shell profile gets one line that reads it into `M7GTW_GATEWAY_KEY`: `${ZDOTDIR:-~}/.zshrc`, `~/.bashrc` (`~/.bash_profile` on macOS), `~/.config/fish/conf.d/m7gtw.fish` for fish, else `~/.profile`, by your `SHELL`. A new key changes only the key file. |
| Codex, Windows | `%USERPROFILE%\.codex\m7gtw.config.toml` (or under `$env:CODEX_HOME`) | The same profile file; `M7GTW_GATEWAY_KEY` saved for your Windows user (as `setx` does) when it differs, and set in the current window. |
| Antigravity, macOS / Linux | `~/.config/m7gtw/gateway-url`, `~/.config/m7gtw/antigravity-key` and `~/.config/m7gtw/bin/gateway` | The gateway's address and your key, each in its own file readable by you only (not the Codex key file: each client keeps its own key). Then the gateway executable of this gateway's release, which runs the [local forwarder](#set-up-antigravity): downloaded from the release page only when no executable of that release is there, and kept only when it matches the release's `SHA256SUMS`. That checksum proves the download is the file the release lists; to prove the release itself was written by the project's release workflow, verify its signature as [install from a release binary](/docs/start/install-binary/#2-verify-the-download) shows. When the gateway names no release, or the release has no build for your system, the command says where to get it ([install from a release binary](/docs/start/install-binary/)). |
| Antigravity, Windows | `%USERPROFILE%\.config\m7gtw\` | The same two files, and `bin\gateway.exe` from the release's Windows archive, checked the same way. |

The Windows commands run in Windows PowerShell 5.1 and in PowerShell 7, as a standard user, and write the same bytes whether pasted or typed line by line. A terminal you open afterwards (PowerShell or `cmd.exe`) reads `M7GTW_GATEWAY_KEY` from your user environment; a terminal that was already open does not, so start Codex in the window where you ran the command or in a new one.

On macOS and Linux, the files the commands create are readable by you only, and no program the commands start receives the key in its arguments (which other users of the machine can list): the shell writes it with its own builtins. On a gateway reached over plain HTTP from another machine, the dialog warns that the key and the plan's sign-in would cross the network unencrypted.

The Claude Code command prints a note when an API key would replace your plan sign-in (`ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN` or `apiKeyHelper`); the Codex command prints one when `config.toml` still has a `[profiles.m7gtw]` table or `profile = "m7gtw"`, which Codex refuses beside the profile file. The command holds your key, so your shell may keep it in its history.

**Using Orca?** Run the same command on the machine where Orca's agents run; for Codex add `--profile m7gtw` in Orca's agent arguments. See [Use it from Orca](#use-it-from-orca).

The dialog reads `GET /api/v1/admin/client-connect` (`keys:read`). A key or team outside your teams reads as not found. It answers:

- the flags and whether a plan connection with an alias serves each client;
- the plan models a team's keys may be given, or that a key may call;
- whether a key fits a client: its scopes, narrowed by its team ceiling, allow the client's route, and it may call one of the plan's models;
- among the key's latest 50 requests of the last 7 days, its latest request and its latest request through a plan connection. While there is none through the plan, the dialog shows the latest one instead: a refusal with its status, or a request that did not use the plan.

Confirming the connection needs `request_logs` and `logs:read`; without them the dialog says it cannot confirm it.

When you pick Antigravity, the dialog first says what is at stake: see [Antigravity's terms](#antigravitys-terms).

The sections below are the same setup by hand.

## Set up Claude Code

1. Sign in to Claude Code with your Claude plan, as usual (`/login`).
2. Remove gateway or API credentials from the environment. `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN` and an `apiKeyHelper` replace the plan sign-in; check the `env` block of your Claude Code settings too, which wins over the shell.

   ```sh
   unset ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN
   ```

3. Point Claude Code at the gateway and give it your gateway key in the custom header:

   ```sh
   export ANTHROPIC_BASE_URL=https://gateway.example.com
   export ANTHROPIC_CUSTOM_HEADERS="X-Gateway-Key: gw_your_gateway_key"
   ```

4. Start `claude`, send a message and run `/status`. You should see `Anthropic base URL` with the gateway's address and a `Login method` line naming your Claude account.

In the gateway's request log the request shows your key and team, the provider `claude-plan`, its tokens and the valuation **Covered by subscription**.

Two side effects come from Claude Code itself when its base URL is not Anthropic's: it does not fetch its account's managed settings and organization policy, and `/status` may show the login as expired. Inference is not affected. Remote Control is unavailable through any gateway.

## Set up Codex

1. Sign in to Codex with your ChatGPT plan (`codex login`).
2. Add a model provider to `~/.codex/config.toml` and select it:

   ```toml
   model_provider = "gateway"
   model = "gpt-5-codex"

   [model_providers.gateway]
   name = "gateway"
   base_url = "https://gateway.example.com/v1"
   wire_api = "responses"
   requires_openai_auth = true
   env_http_headers = { "X-Gateway-Key" = "GATEWAY_KEY" }
   ```

3. Export the gateway key under the name the provider entry reads, then start Codex:

   ```sh
   export GATEWAY_KEY=gw_your_gateway_key
   codex
   ```

You should get an answer, and the request log should show the provider `chatgpt-plan` with the valuation **Covered by subscription**.

:::note[The plan's own endpoint]
With a ChatGPT sign-in, Codex calls the plan's endpoint, not OpenAI's public API. OpenAI's gateway guide for Codex describes this route: `requires_openai_auth = true`, the gateway key in a custom header, and `Authorization` passed on unchanged. A change of host or path in a later Codex release needs a gateway update.
:::

Codex asks the gateway for its model list at start (`GET /v1/models?client_version=…`). As OpenAI's gateway guide says, the gateway fetches the plan's own catalog for it, once and with your credential, and never caches it.

Codex receives the plan's entry for each alias your key may call on the plan, under the alias's name; an alias the plan's catalog does not list gets the gateway's own entry, and no other alias is listed. A refusal from the plan (an expired sign-in, for one) reaches Codex as sent, and so does a `304 Not Modified` to the `If-None-Match` it sends with a list it already has.

When your key has no alias on the plan, or Codex is signed in with an API key, the list is the gateway's own and nothing is sent to the provider. Codex's token refresh and plugins go straight to OpenAI and never pass through the gateway.

:::note[Codex's shared background server]
Codex can keep one background server (`codex app-server`, the daemon behind remote control), and a `codex` you start then only talks to it. That server makes the requests, with the configuration and the environment it had when it started, not your terminal's. One started before this setup does not have the provider or the variable that holds the gateway key:

- the gateway answers `403 gateway_key_required` (and `401` to the model list), because the request arrives without `X-Gateway-Key`, although the variable is set in your terminal;
- or Codex says the model provider "is no longer configured".

Restart that server from a shell that has the key, or start Codex without it: `codex --no-daemon`. Check which `codex` your shell runs (`type -a codex`): a machine can have two, such as an npm install and the standalone one, in different versions, and `--no-daemon` is not in older ones (it is in 0.174.0, not in 0.154.0).
:::

## Set up Antigravity

The Antigravity CLI (`agy`) cannot add a header of its own, so it cannot carry the gateway key. The gateway's own executable runs a small forwarder on your machine for it: `gateway antigravity` listens on `127.0.0.1` only, at a random port and path, starts `agy` with `CLOUD_CODE_URL` pointing at that address, and sends each of agy's calls to the gateway's `/code-assist/` route with your gateway key added. agy's own Google sign-in stays in `Authorization`, untouched; the forwarder never stores, logs or prints it.

:::danger[Antigravity's terms]
Read this before you turn the route on or connect agy.

- Google's [Antigravity terms](https://antigravity.google/terms) forbid using the service's credentials, such as its OAuth tokens, in third-party software outside the official Antigravity runtime; modifying or bypassing the runtime, or using it as a raw model proxy; and sharing, pooling or reselling an individual plan across users.
- The gateway leaves `agy` unmodified and relays only the calls `agy` makes itself, with agy's own sign-in. It never makes a call of its own with that sign-in: no evaluation, replay or batch.
- One plan is one person's. Sharing a plan through the gateway is forbidden by those terms and not supported.
- `CLOUD_CODE_URL` is not documented by Google. It was read in agy 1.5.26 and works with agy 1.5.27; a future agy release may drop or change it, and the setup then stops working.
- The possible consequence Google names is the suspension of the account's Antigravity access.

The routes are off by default. Whoever turns them on, and whoever connects agy through them, takes that risk. This is a description of the terms, not legal advice.
:::

1. Your administrator turns on `subscription_passthrough` and `google_code_assist`, adds a `client_subscription` connection to a Code Assist host, and one alias per model agy calls, named as Google names it. agy calls more than one model: the one that answers, and in an interactive session a smaller one for background calls. With agy 1.5.27 on a free plan these were `gemini-4-hydrogen-high` and `gemini-3.5-flash-lite`; yours depend on your plan and on the model you pick in agy:

   ```yaml
   features:
     subscription_passthrough: true
     google_code_assist: true

   providers:
     - id: antigravity-plan
       protocol: code_assist
       base_url: https://daily-cloudcode-pa.googleapis.com   # agy's default host
       auth:
         type: client_subscription

   models:
     - id: gemini-4-hydrogen-high   # the model that answers; a 403 model_forbidden names it
       capabilities: [code_assist]
       targets:
         - provider: antigravity-plan
           model: gemini-4-hydrogen-high
     - id: gemini-3.5-flash-lite    # agy's background calls in an interactive session
       capabilities: [code_assist]
       targets:
         - provider: antigravity-plan
           model: gemini-3.5-flash-lite
   ```

   To find the models agy calls, run it once through the gateway: each call to a model with no alias answers `403 model_forbidden` naming the model, in agy and in the request log. agy's own `fetchAvailableModels` call (relayed as Google answers it) lists every model the plan offers. An answer that arrives while a background call is refused means only the background model lacks an alias.

   The gateway cannot ask Google for that list itself: it would need your sign-in, and it never makes a call of its own with it.

   The two hosts are `https://daily-cloudcode-pa.googleapis.com` (agy's default) and `https://cloudcode-pa.googleapis.com`; anything else stops the configuration from loading. agy's setup calls (sign-in checks, quota, settings) go to the connection on the host agy would have used, unmetered; its generation calls go to the alias the body names, and a model with no alias answers `403 model_forbidden` naming it.
2. Install `agy` and sign in with your Google account, as Google documents. A personal Google account has a free Antigravity plan; Workspace accounts get no Antigravity plan.
3. Get a gateway key with the scope `route:code_assist` (the console's dialog creates one). A key the dialog creates may call the plan aliases that existed when it was created; after an alias is added or renamed, create a new key (the refusal says so). Give the forwarder the gateway's address and the key, in the environment or in two files readable by you only:

   | Setting | Environment | File |
   | --- | --- | --- |
   | Gateway address (`https`, or `http` to this machine only) | `M7GTW_GATEWAY_URL` | `~/.config/m7gtw/gateway-url` |
   | Gateway key (never an argument or part of a URL) | `M7GTW_ANTIGRAVITY_KEY` | `~/.config/m7gtw/antigravity-key`; refused when other users can read it |

4. Get the gateway executable of your gateway's release ([install from a release binary](/docs/start/install-binary/); you need only the executable, not a database), then start agy through it:

   ```sh
   gateway antigravity                 # starts agy through the forwarder
   gateway antigravity -- -p "hello"   # passes arguments to agy
   gateway antigravity --serve         # only the forwarder, for an agy started elsewhere
   ```

   The command first asks the gateway, with no key and no sign-in, whether the route is on, and says so when it is not. It then starts `agy` from your `PATH`, with `CLOUD_CODE_URL` set and without any gateway key in its environment, and exits with agy's own status. With `--serve` it prints the `CLOUD_CODE_URL` to set for an agy you start yourself (an editor, another terminal) and runs until you press Ctrl+C.

You should get an answer, and the request log should show the provider `antigravity-plan` with the valuation **Covered by subscription**.

- **Path.** agy 1.5.27 keeps the path of `CLOUD_CODE_URL` when it adds `/v1internal:{method}` (a run with a real plan, 2026-12-08). A later agy that dropped the path would get `404` from the forwarder for every call.
- **`CLOUD_CODE_URL` already set.** When it is set in your shell, it must name one of the two hosts (it tells the gateway which one agy would have used); any other value is refused.
- **What the forwarder accepts.** Only agy's Code Assist calls (`POST /v1internal:{method}` and the onboarding poll) under its own path, from `127.0.0.1` with its own port as `Host` and no `Origin`, with exactly one bearer sign-in and a body of at most 16 MiB. Anything else is refused before it reaches the gateway, in the error shape agy shows.

Which of agy's calls the gateway serves: `generateContent` and `streamGenerateContent` are metered; the setup and account calls agy makes (`loadCodeAssist`, `onboardUser`, `fetchAvailableModels`, `retrieveUserQuota`, settings, `countTokens`, client events, and `writeTrajectoryAcls`, which agy 1.5.27 sends after each answer) are relayed unmetered; remote control, device and mesh calls are refused with `404` naming the method. A later agy release that needs another call gets that answer until the gateway adds it.

The gateway's `request` log line of every `POST /code-assist/v1internal:{method}` call with a well-formed method name carries `code_assist_method`, the method agy named, refused calls included.

## Use it from Orca

[Orca](https://orca.dev) starts the official Claude Code and Codex CLIs, unmodified, each signed in on its own. The gateway therefore sees the official clients, and the setup is the one above, made **on the machine where Orca's agents run**: your computer for a local workspace, the server for a Remote Orca Server or an SSH host. A sign-in or a setting on your laptop does not carry over to a server, and that server must reach the gateway.

1. On that machine, sign in to your own plan in the official client (`/login` in Claude Code, `codex login`). Orca can keep several accounts; each plan stays its owner's.
2. Run the console's command there ([Connect from the console](#connect-from-the-console)), or do the setup by hand. On a machine Orca has prepared, `~/.claude/settings.json` already holds Orca's hooks and status line: the Claude Code command adds its two `env` entries beside them and keeps the rest.
3. Claude Code needs nothing else, in terminals and in chats.
4. Codex in a terminal: add `--profile m7gtw` to the **Arguments** of Orca's launch defaults for Codex (**Settings → Agents**). Orca's terminals read `M7GTW_GATEWAY_KEY` from the line the command added to your shell profile.
5. Codex in Orca's chat view: a chat does not receive the saved arguments, so it does not use the profile. With the profile file alone, a Codex chat uses the provider `config.toml` selects, which by default is OpenAI directly, not the gateway. To cover chats, select the gateway's provider in `config.toml` itself, as in [Set up Codex](#set-up-codex). While `config.toml` selects a custom provider, Orca does not add further Codex sign-ins to its account switcher; the system default account keeps working.

Orca names a new chat with a separate short call through the same CLI, with a model Orca picks. When your key may not call that model, the gateway refuses it (`403 model_forbidden` in the request log) and the chat keeps its default name.

A Codex chat in Orca is a Codex server (`codex app-server`) that Orca starts: like [Codex's shared background server](#set-up-codex), it uses the configuration and the environment it started with, so start the chat after the setup.

Checked with Orca 1.4.293 (the headless Linux server), Claude Code 2.1.332 and Codex CLI 0.174.0: the console's two commands on a machine Orca had prepared, and the arguments, environment and shell profile reaching both clients in terminals and in chats, with requests served through a gateway key.

Checked with plan sign-ins on a Remote Orca Server (Orca 1.4.268, the desktop app as its client): Claude Code 2.1.291 in a terminal on the server and 2.1.337 in an Orca terminal, and Codex CLI 0.174.0 in a terminal on the server with `--no-daemon`, each recorded with its gateway key as covered by the subscription. Not checked with a plan: Codex started by Orca. To use a provider key instead of a plan, see [Orca](/docs/features/providers/#orca).

## What the provider receives

The official client's request:

- its credential, and the headers the client itself sends, by name, in the client's own spelling and order of values, `anthropic-beta` and `User-Agent` included;
- its query string;
- its body, byte for byte, unless a rule you configured changes the request (a request ceiling, a parameter policy, an alias named differently from the model).

Each client's headers are a list in its profile, taken from captured releases of the client:

| Client | Headers relayed |
| --- | --- |
| Claude Code | `anthropic-*` (`anthropic-beta`, `anthropic-version`, `anthropic-dangerous-direct-browser-access`), `x-stainless-*`, `x-claude-code-*`, `x-app`, `user-agent`, `content-type`, `accept`, `accept-*` |
| Codex | `x-codex-*`, `originator`, `chatgpt-account-id`, `session-id`, `session_id`, `thread-id`, `conversation_id`, `x-client-request-id`, `openai-beta`, `x-openai-subagent`, `version`, `user-agent`, `content-type`, `accept`, `accept-*`, `if-none-match` |

Every other header stays at the gateway: what a proxy in front of the gateway adds about the person (an identity token, an e-mail, the client's address), the gateway key and every `X-Gateway-*` header, cookies, `Forwarded`, `X-Forwarded-*`, `X-Real-Ip` and other network path headers, connection and framing headers, and `Accept-Encoding`. A header a later client release adds outside these lists is not relayed until the profile names it. The gateway adds its own `traceparent` and `X-Request-Id`.

## What the client receives

The provider's status, body and headers, as sent: `Retry-After`, the provider's request ID and the plan's limit headers included. The client runs its own token refresh and backoff from them. Cookies and framing headers are removed. A provider error that quotes the credential has that quote removed.

Errors the gateway produces have its own error shape and codes, below.

## What is recorded

| Recorded | Value |
| --- | --- |
| Identity | The gateway key, principal, team and organization |
| Tokens | Input and output, and the cache read and write split when the provider's answer reports it |
| Valuation | State `covered`, reason `covered_by_subscription`, no amount |
| List price | What the request would have cost per token, when you have a price for that connection and model: a separate field, added to no total |
| Pricing coverage | Status `covered`, in analytics (`pricing_status`) and on `gateway_pricing_coverage_total` |
| Plan limits | The provider's plan usage headers (`anthropic-ratelimit-unified-*`, Codex's `x-codex-*-used-percent` and resets), when it sends them: in one `subscription_plan_usage` log line per answer and on the request's span (attribute `subscription_plan_usage`, as `name=value` pairs); nothing is derived when it sends none. `x-codex-turn-state` is relayed to the client and not recorded |
| Client | The plan's client (`claude_code` or `codex`), on the request's span (attribute `subscription_client`) |
| Session | The session the client names, when [agent recognition](/docs/features/agent-recognition/) is on |

Not recorded: the credential and cookies. Prompts and answers follow your existing [content capture](/docs/features/content-capture/) policy, like every request; a captured body is the client's body with the device, account and installation identifiers masked (`device_id` and `account_uuid` in Claude Code's `metadata.user_id`, `installation_id` in Codex's body); its session ID stays. The provider still receives the body as sent.

Streamed answers are metered when `stream_usage` is on, as for every streamed request.

## Budgets and limits

- **Dollar budgets do not count these requests.** A person's plan pays, so there is no amount to count. A team that has spent its dollar budget still uses its plans. The catch-up pass that charges budgets for requests served while every quota flag was off does not charge them either.
- **Token limits count them.** `tpm` and `tpd` policies reserve and settle these requests like any other.
- **Request rate limits, model access, guardrails and request ceilings apply unchanged.**

## What the gateway answers by itself

| Request | Answer | Why |
| --- | --- | --- |
| `HEAD /api/hello` | `200`, empty | Claude Code's connection-warming probe |
| `GET /api/claude_cli/bootstrap` | `404 subscription_path_not_forwarded` | An account path the provider does not document for gateways; it is neither forwarded nor imitated |

## Refusals

| Status and code | Meaning | What to do |
| --- | --- | --- |
| `401 unauthorized` | No gateway key, or an unknown one | Send your gateway key in `X-Gateway-Key` |
| `403 gateway_key_required` | The same, for Codex: it reads every 401 as its ChatGPT sign-in expiring and would start a refresh | Send your gateway key in `X-Gateway-Key`; your sign-in is fine |
| `401 subscription_credential_required` | The alias is paid by your plan and the request carries no plan credential | Sign in to the official client; remove API key variables |
| `403 subscription_sign_in_required` | The client is signed in with an API key, not a plan: Claude Code sent no OAuth value in `anthropic-beta`, or Codex's credential is not a ChatGPT access token | Sign in with your plan, or use an alias served with a key |
| `422 subscription_credential_unexpected` | The request carries your provider credential and names an alias the gateway's key pays for: beside `X-Gateway-Key`, or in `x-api-key` beside a gateway key in `Authorization` | Name an alias served by your plan, or send the gateway key alone |
| `422 subscription_route_changed` | A routing or budget rule tried to move the request between a plan alias and a keyed alias | Remove the rule for that alias |
| `422 subscription_client_required` | The gateway itself tried to call the alias (an evaluation, a replay, a batch) | Call the alias from your own client only |
| `404 feature_disabled` | The flag is off | Turn `subscription_passthrough` on (and `google_code_assist` for Antigravity) |
| `404 subscription_path_not_forwarded` | Antigravity: a Code Assist method the gateway does not serve (remote control, device, mesh, or one a later agy added) | None from the client; the message and the `request` log line's `code_assist_method` name the method |

A refused request is never sent, and never served with a connection's key instead.

## Limits

- The gateway does not check which program sent a request: a client's name changes between releases and anyone can send one. It relays a plan sign-in to the provider, which decides. The provider's terms cover its official client; they bind the person who signs in.
- There is no fallback when the plan's limit is reached: the client receives the provider's own answer.
- Managed settings and organization policy that Claude Code fetches from its account are not available through a gateway.
- A replay of a stored request refuses: there is no credential to replay it with.
- An API key of the person's own is not accepted on these aliases. It bills per token and would not be "covered".
