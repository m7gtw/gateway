---
title: "Console"
description: "The console is the gateway's web interface, at /ui, served by the binary itself on the same origin as the API."
---

The console is the gateway's web interface, at `/ui`, served by the binary itself on the same origin as the API.

- It does not depend on Grafana, Prometheus or any other frontend service.
- Everything it does goes through the `/api/v1/admin` administrative API, with the same permissions, so any screen can be automated.
- Each menu item appears only if its flag is on **and** the role has permission.

This page covers signing in, the menu, how console edits relate to the YAML, and the **Settings & sources** panels.

## `ui` flag

| Field | Value |
| --- | --- |
| What it does | Serves the native management console at `/ui` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | the console and its sign-in screen are served; most console features also require it |
| When off | `/ui` answers `404 feature_disabled` |
| Requires | nothing else; console edits and named users need PostgreSQL |
| Change it | restart only (a startup flag) |

```yaml
features:
  ui: true
```

## How the console page is delivered

The console is one page with its script and stylesheet inside it, 3.9 MB as built. Two flags, both on by default, keep a visit from downloading all of it:

- `console_compression` sends the page compressed: 0.82 MB with Brotli, 1.04 MB with gzip.
- `console_revalidation` lets the browser keep the page and ask again on each visit, so a repeat visit downloads about 600 bytes while the gateway's version is the same.

Measured on a slow phone (Chromium, CPU slowed 4x, 1.6 Mbps, 150 ms round trip, median of three loads, 2026-11-29): the first paint of a first visit went from 19.2 s to 4.2 s, and a repeat visit paints in 0.4 s. Turn a flag off only when something in front of the gateway does the same job, such as a proxy that compresses.

The same page also serves the public model hub (`/hub`), the public registry and the customer view, so the two flags apply there too.

### `console_compression` flag

| Field | Value |
| --- | --- |
| What it does | Sends the console page Brotli- or gzip-encoded, by the browser's `Accept-Encoding`, from copies compressed once per process |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A browser that accepts `br` gets the Brotli copy (0.82 MB today), one that accepts only `gzip` the gzip copy (1.04 MB), any other the page as built (3.9 MB); every answer carries `Vary: Accept-Encoding` and its exact `Content-Length`. At startup the gateway makes the gzip copy (about 80 ms of one core) and then the Brotli copy in the background (about 4.4 s of one core on a 12-core Apple Silicon machine; until it is ready, Brotli clients get gzip). Both copies stay in memory, about 1.9 MB per process. The page, its CSP and its hashes are unchanged: the browser decodes the same bytes |
| When off | The page goes out as built, uncompressed, on every visit; nothing is compressed or kept in memory |
| Requires | Nothing; it acts only while the [`ui` flag](#ui-flag) is on |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/console_compression` when `feature_management` is on. Switched on at run time, the first request makes the copies |

```yaml
features:
  ui: true
  console_compression: true
```

The page carries no session, user or request data, so compressing it cannot reveal a secret through its size. A range request for a compressed copy gets the whole copy (`Accept-Ranges: none`).

### `console_revalidation` flag

| Field | Value |
| --- | --- |
| What it does | Lets a browser keep the console page and revalidate it on each visit, instead of downloading it again |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The page goes out with `Cache-Control: no-cache` and an `ETag` made from its bytes (one per encoding). A browser asks again on every visit with `If-None-Match` and gets `304 Not Modified`, with no body, while the gateway runs the same build; a gateway of another version has another `ETag`, so a rolling upgrade sends the new page. A console page restored by the browser's Back button reloads, so it never shows a screen from a session that ended meanwhile |
| When off | The page goes out with `Cache-Control: no-store` and no `ETag`: every visit downloads it whole |
| Requires | Nothing; it acts only while the [`ui` flag](#ui-flag) is on |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/console_revalidation` when `feature_management` is on |

```yaml
features:
  ui: true
  console_revalidation: true
```

The administrative API's answers, which hold the data, stay `no-store` either way. The `ETag` names the build, not the user; a shared cache in front of the gateway may keep the page, since it is the same for everyone.

## Signing in

- **Admin token**, whose SHA-256 is kept in a Secret (and, with `admin_viewer`, a second read-only viewer token). It also serves for recovery.
- **First visit**, with `setup_token` and no admin token: the console asks once for the secret your deploy platform generated (`GATEWAY_SETUP_TOKEN`) and creates the first named administrator. See [first administrator with a setup token](/docs/features/setup-token/).
- **Named user**, with `console_users`: each person has their own token and role. Invitations (`user_invitations`) deliver the token to whoever accepts, only once, on the **Accept invitation** screen.
- **SSO**, with `oidc_login` or `saml_login`: your provider's button appears on the login screen. See [OIDC](/docs/features/oidc/) and [SAML](/docs/features/saml/).
- **Named SSO providers** use separate buttons and explicit local-user links. Their review panel shows [Google/Microsoft](/docs/features/oidc-vendors/) callbacks, `openid`, tenant and named-admission switches as configuration facts; it does not claim successful cloud login. Disabling one vendor preserves the others; the legacy OIDC singleton has its own controls.

The shared tokens are never in the YAML: the YAML names the variables that hold their SHA-256 digests, read at startup.

| Field | Shipped value | What it does |
| --- | --- | --- |
| `admin.token_sha256_env` | `GATEWAY_UI_ADMIN_SHA256` | Variable holding the hex SHA-256 of the admin token, which opens the console as `bootstrap_admin` |
| `admin.viewer_token_sha256_env` | `GATEWAY_UI_VIEWER_SHA256` | Variable holding the hex SHA-256 of the read-only viewer token (`bootstrap_viewer`), used with `admin_viewer` |
| `admin.setup_token_env` | `GATEWAY_SETUP_TOKEN` | Variable holding the one-use [setup token](/docs/features/setup-token/) that creates the first administrator when no admin token is configured; with it set, the admin token's variable may stay empty |

The session is an `HttpOnly`, `SameSite=Strict` cookie lasting up to eight hours, `Secure` over HTTPS. The token is never stored in the browser. Every write requires the role's permission, the `X-CSRF-Token` header and the same origin.

### First sign-in

Every install path that generates the first administrator's token for you (Docker Compose, Terraform, Helm with `gateway.adminToken.generate`, the release binary's page) never prints it. Each ends with the console's address and where the token lives, and offers to copy the token to the clipboard and to open the console:

| Install path | How it ends |
| --- | --- |
| Docker Compose | `python3 scripts/console-sign-in.py --target docker` prints a box with the console URL and the token's file, then, in a terminal, two choices: **1** copies the token, **2** opens the console ([Quickstart, step 6](/docs/start/quickstart/#6-open-the-console)) |
| Terraform on a local Kubernetes | `eval "$(terraform output -raw admin_token_copy_command)"` copies the token; `next_steps` prints that line ([Quickstart](/docs/start/quickstart/#step-3-open-the-console)) |
| Helm, with `gateway.adminToken.generate=true` | The chart's notes print a `kubectl` line that copies the token from its Secret ([let the chart generate the admin token](/docs/operate/operations/#let-the-chart-generate-the-admin-token)) |
| Release binary | A copy line for `admin.token`, for Linux and macOS and for PowerShell ([install from a release binary](/docs/start/install-binary/#6-start-the-gateway-and-sign-in)) |

- **The copy never shows the token.** It goes to the first clipboard tool found (`pbcopy` on macOS, `wl-copy` on Wayland, `xclip` or `xsel` on X11, `clip.exe` on Windows and WSL) on its standard input: never on the screen, in a process's arguments or in a log.
- **Over SSH, without a terminal, or without a clipboard tool**, nothing is copied: the installer names the file or the command that holds the token. `wl-copy` counts only in a Wayland session, `xclip` and `xsel` only with an X display. A run without a terminal (CI, a script, a pipe) skips the choices, and a copy line that reads an empty token copies nothing and says so.
- **The browser opens** with `open` (macOS), `xdg-open` (Linux) or `start` (Windows), never over SSH.

Then paste the token in the sign-in page. While you are signed in with it, every page of the console shows a warning: the shared token is for the first sign-in and for recovery. The warning names the next two steps, **Console users → Add user** for a named administrator, then `admin.token_login: false` ([below](#turn-off-the-shared-token-sign-in)), and links to that section.

The warning has no dismiss button: it goes away when you sign in as a named user, and no session of the shared token survives `token_login: false`. A named administrator and the read-only viewer token never see it.

The console knows the session from `GET /api/v1/admin/session` and `GET /api/v1/admin/config`: the shared admin token's session is the administrator role with an empty `user_id` (`admin_user_id`), which the audit records as `bootstrap_admin`.

### `admin_viewer` flag

| Field | Value |
| --- | --- |
| What it does | Allows the global read-only console viewer session, opened with the viewer token as `bootstrap_viewer` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The token whose SHA-256 is in the variable named by `admin.viewer_token_sha256_env` opens a read-only viewer session; with `admin.token_bearer: true` it also works as a Bearer credential |
| When off | The viewer token signs in to nothing, and a viewer session opened with it is no longer accepted; named users with a viewer role are not affected |
| Requires | `ui` and `admin.viewer_token_sha256_env` naming a variable that holds a hex SHA-256 different from the admin token's; otherwise startup fails with `admin_viewer requires ui and viewer token hash env name` or `admin_viewer requires a distinct SHA-256 viewer token` |
| Change it | Restart only (a startup flag): set it in the YAML and roll the gateway out. The console's **Settings & sources** list shows its state and source, without a switch |

```yaml
features:
  ui: true
  admin_viewer: true
admin:
  viewer_token_sha256_env: GATEWAY_UI_VIEWER_SHA256
```

### Turn off the shared token sign-in

The admin and viewer tokens are shared: everyone who opens the console with them appears in the audit as `bootstrap_admin` (or `bootstrap_viewer`), and anyone holding the Secret can sign in. Once people have their own named users or SSO, set:

```yaml
admin:
  token_login: false # default true
  token_bearer: false # default false; true lets automation use the token as a Bearer credential
```

| Field | Default | Values | Applies |
| --- | --- | --- | --- |
| `admin.token_login` | `true` | `true`, `false` | At startup; a change needs a restart (rollout) |
| `admin.token_bearer` | `false` | `true`, `false` | At startup; a change needs a restart (rollout) |

With `token_login: false`:

- **The console refuses both shared tokens.** `POST /api/v1/admin/login` answers **401** `unauthorized` with *Invalid console token. Shared admin and viewer tokens cannot sign in to this console; use your personal access token or single sign-on*.
  - A wrong token gets exactly the same answer, so the login endpoint never confirms that a shared token was valid.
  - With `token_bearer: true`, the Bearer path below does tell a valid token from a wrong one; it is rate-limited for that reason.
- **Sessions the shared tokens opened are revoked.** After the restart, their cookies get 401 and the browser returns to the login screen. Named-user and SSO sessions are not affected.
- **The login screen changes.** The *Console access token* field becomes *Personal access token*, with a note that the shared admin token cannot open the console, next to any SSO buttons. The page learns this from the public `GET /api/v1/admin/auth/providers` (`token_login`, `personal_tokens`).
- **Settings & sources → Infrastructure → Console sign-in** shows both settings with their source (Default or YAML) and the remaining methods; the same object is `infrastructure.admin` (the `admin` block of the YAML) in `GET /api/v1/admin/config`.

A shared-token cookie is bound to the hash of the token that opened it: **rotating the admin (or viewer) token ends the console sessions it opened**, whatever `token_login` says. Turning `token_login` back on with the same token, within eight hours, makes its unexpired cookies valid again; rotate the token if they must stay dead.

#### Automation with `token_bearer`

The token is not an API credential by default. With `admin.token_bearer: true`, every `/api/v1/admin/*` operation (and the old `/api/admin/*` alias) also accepts the admin token, or the viewer token with `admin_viewer`, as `Authorization: Bearer <token>`, whatever `token_login` says:

- the call has the token's role, sends no cookie and needs no CSRF token; a cross-site `Origin` is still refused; when a console cookie is present, the cookie decides and the header is ignored;
- the token must have **at least 32 characters** (`gateway keygen` makes 64); a shorter one keeps opening the console but never authenticates as Bearer;
- **10 failed Bearer attempts from one client address within a minute** make further wrong tokens from that address answer **429** `too_many_attempts` with `Retry-After` until that minute ends:
  - the right token is always admitted, so a client sharing the address (every caller behind an ingress) or an attacker with many addresses cannot lock the automation out; the protection against guessing is the 32-character floor;
  - the address is the direct peer: behind a proxy, all clients share the proxy's limit for wrong tokens;
  - each failure logs `admin_bearer_rejected` at Warn with the request ID, the client address and the reason, never the token, and counts in `gateway_admin_bearer_failures_total{reason}` (`invalid`, `too_short`, `rate_limited`);
- the request log line carries `admin_auth: bearer` (or `cookie`); audit rows record `bootstrap_admin` or `bootstrap_viewer` and correlate with that line by request ID;
- named-user tokens are not accepted as Bearer, and the inference API (`/v1/*`) never accepts the admin token: it takes virtual keys only.

Leave it `false` when nothing automates the admin API with the shared token: the token then works only at the console login, which is bounded and can be blocked at the edge.

#### Startup check and recovery

The gateway **refuses to start** with `token_login: false` and `console_users` off, because nobody could open the console:

```text
invalid configuration: admin.token_login: false leaves no way to sign in to the console: enable console_users (named users with personal tokens, optionally with oidc_login and admin.oidc or saml_login and admin.saml), or set admin.token_login: true
```

OIDC and SAML sign in existing named users, so `console_users` is the prerequisite of every other method. The check is on the configuration, not on the users table: **create the first named administrator before switching**, while the shared token still opens the console (**Console users → Add user**; the personal token is shown once). With `token_bearer: true` the API works too:

```bash
# The header comes from stdin, so the token never appears in the process list.
printf 'Authorization: Bearer %s\n' "$(cat admin-token)" |
  curl -sS -X POST https://gateway.example.com/api/v1/admin/users \
    -H @- -H 'Content-Type: application/json' \
    -d '{"name":"Platform admin","role":"admin"}'
```

The answer carries the personal token (`secret`) once, with `Cache-Control: no-store`. Scripts that log in with the shared token and keep the cookie stop working with `token_login: false`; move them to Bearer (with `token_bearer: true`) first.

**Recovery:** if no named user can sign in (for example the IdP is down and nobody has a personal token), set `token_login: true` and restart, then sign in with the token. With `token_bearer: true` you can instead create a user through the API.

### Lockout after failed sign-ins

The console token sign-in (shared admin or viewer token, or a personal access token) locks a client address out after repeated wrong tokens. It is on by default:

```yaml
admin:
  login_lockout:
    max_failures: 10   # 0 turns the lockout off; otherwise 3-1000
    window: 10m        # 1m-24h
    lockout: 15m       # 1m-24h
```

| Field | Default | Contract |
| --- | --- | --- |
| `admin.login_lockout.max_failures` | `10` | Wrong tokens from one client address within `window` that start a lockout; `0` turns the lockout off; otherwise 3–1000 |
| `admin.login_lockout.window` | `10m` | How long failures count, from the first one; a failure after the window starts a new count. 1m–24h |
| `admin.login_lockout.lockout` | `15m` | How long the address stays locked out. 1m–24h |

All three are read at startup (restart to change them), like every `admin.*` field; a field left out keeps its default. **Settings & sources → Infrastructure → Console sign-in** shows the effective values and their source, and `GET /api/v1/admin/config` returns them as `infrastructure.admin.login_lockout`.

What happens:

- A wrong token answers 401, as before, logs `console_login_rejected` at Warn (request ID, client address, reason `invalid`, never the token) and counts against the address. Only wrong tokens count: a malformed request (400), a right token whose role or team membership is disabled, or a storage error does not.
- The failure that reaches `max_failures` logs `console_login_locked_out` at Warn (client address, limit, window and lockout seconds) instead.
- During the lockout, every sign-in from that address answers **429** `login_locked_out` with `Retry-After` (seconds until the end) and the message *Too many failed sign-ins from this address. Try again in N minutes, or use single sign-on*, which the login screen shows.
  - **The right token is refused too**, and no token is compared at all.
  - Refusals during the lockout are not logged one by one and do not extend it. When it ends, the count starts from zero.
- The check and the count happen together: sign-ins from one address whose tokens are still being checked hold their place, so concurrent requests cannot make more than `max_failures` guesses between them.
  - While the attempts already in flight could reach the limit by themselves, a further sign-in from that address gets the same 429 with `Retry-After: 1`.
  - A right token whose check overlapped the failure that started a lockout opens no session either.
- A successful sign-in does not clear earlier failures, so someone with one valid token (a viewer, for instance) cannot interleave guesses at another.
- Metrics: `gateway_console_login_rejections_total{reason}` (`invalid`, `locked_out`) and `gateway_console_login_lockouts_total` (lockouts started).

:::note[Why the right token is refused]
This is a sign-in for people. Admitting the right token during a lockout would tell a guesser that the guess was right, so the lockout would not stop online guessing of a weak shared token.

Automation uses the [Bearer path](#automation-with-token_bearer), which never refuses the right token and has its own per-address limit for wrong ones; it is not affected by this lockout. Neither is single sign-on (OIDC and SAML), which has its own protections.
:::

**The trade-off is availability.** The console login sends only a token, with no user name, so a wrong token matches nobody and a failure cannot be attributed to a user or account. The lockout can only be per client address (a whole `/64` for IPv6, since one host commonly holds one). Everyone who shares that address shares the lockout:

- **Behind a reverse proxy, ingress or address-translating load balancer** (a Kubernetes Service with `externalTrafficPolicy: Cluster`, many cloud load balancers) the address is the proxy's or the node's (forwarding headers are not trusted until source IP controls arrive).
  - Ten wrong tokens through the proxy lock every token sign-in through it for the lockout period. Single sign-on and the Bearer API keep working.
  - If anyone who can reach the login could abuse that, raise `max_failures`, rate-limit the login path at the proxy and set `max_failures: 0`, or rely on single sign-on.
- **The state is per gateway process and in memory**: with several replicas, each counts its own failures (a guesser gets up to `max_failures` per replica per window), and a restart clears it.
- At most 4,096 addresses are tracked per process. When all are live, new addresses are not tracked until entries expire, rather than sharing one entry that would lock out everyone; a source controlling that many addresses is not slowed by a per-address limit anyway.

Tested on 2026-11-08 with the native binary and PostgreSQL 16.15, `max_failures: 3`, `window: 1m`, `lockout: 2m`:

| Step | Observed |
| --- | --- |
| Three wrong tokens | 401 each |
| The right admin token, then a fourth wrong token | 429 `login_locked_out` with `Retry-After: 120` and no cookie |
| `/metrics` | `invalid` 3, `locked_out` 2 and one lockout |
| Log | Two `console_login_rejected` and one `console_login_locked_out` lines at Warn with the client address; neither token appeared in it |

## Gateway status indicator

The card above **Sign out** and the badge at the top right show whether the gateway process that answered is accepting work (`GET /health/ready`), checked when the page opens and every 30 seconds while the tab is visible:

| State | Meaning |
| --- | --- |
| **Ready** | The process answered ready at the last check |
| **Traffic stopped** | The process is up but the [emergency stop](/docs/operate/operations/#emergency-stop-panic) is engaged, so inference is refused |
| **Draining** | The process is shutting down and refuses new work (503) |
| **Unavailable** | The check failed: no answer, a network error or an unexpected status |
| **Checking** | The first check, or the one made on returning to a tab hidden for more than 30 seconds, has not answered yet |
| **Stale** | The last answer is older than two intervals while the tab stayed visible, for example after the computer slept. Returning to a hidden tab shows **Checking** until a fresh answer |

Ready does not check PostgreSQL or providers, and behind a load balancer the answer may come from another replica than the one serving the page. Hover (or a screen reader) gives the time of the last check. The indicator does not refresh the data on the page.

## Layout

On a window 851 px wide or wider the console fills the window and the page itself never scrolls:

- The menu on the left and the page on the right are both as tall as the window. A menu longer than the window scrolls on its own, with faded edges.
- The top bar stays in place, and only the page area under it scrolls, so nothing on the page is ever drawn behind the bar or above it.
- Page Up, Page Down, Home, End, Space and the arrow keys scroll the page when nothing is focused. Changing page starts at its top.

At 850 px and below the menu is a drawer and the whole page scrolls. Every button, tab and field is at least 44 px tall, and an error looks the same on every page.

## How the menu is organized

Each item appears only if its flag is on **and** the role has permission. Each page has its own URL (`#/logs`, `#/providers`), so reloading, sharing the link and the Back button all work.

When pages are hidden, **And more…** at the end of the side menu lists them by group. It explains which features, licence, role or account requirements affect access. If a runtime flag is off and you can open the feature settings, follow the link to **Settings & sources**. Startup flags require a YAML change and restart.

In **Settings & sources**, expand the same menu group to find the flag. Each group shows how many flags are on and off. Search by flag name to open the matching groups.

### Observability

| Page | What it does | Guide |
| --- | --- | --- |
| **Usage** | Home page: usage summary and the Analytics tabs (Usage, Performance, Consumers, Cost estimates, and Quality with [`evaluation_metrics`](/docs/features/evaluation-metrics/#the-quality-tab)) | [Analytics](/docs/features/analytics-experience/) |
| **Dashboards** | With `custom_dashboards`: your own pages of charts, figures and notes, private or shared with a team or an organization, with a builder and versions (`#/dashboards`, `#/dashboards/<id>`) | [Custom dashboards](/docs/features/dashboards/) |
| **Logs** | **Requests** (metadata for each request), **Delivery receipts** (durable receipts) and **Admin audit** (administrative changes) tabs | [Logs, traces and metrics](/docs/features/observability/), [receipts](/docs/features/durable-usage/) |
| **Evals** | Datasets, evaluators, experiments, comparison, traffic capture and annotation queues, and with [`evaluation_monitors`](/docs/features/evaluation-monitors/) the Monitors tab | [Evals](/docs/features/evals/) |
| **Alerts** | With `alert_rules`: open, acknowledged and resolved alerts with links to what matched, and the rules (create, backtest, mute, built-in rules) | [Alert rules](/docs/features/alert-rules/) |

### Gateway

#### First chat request from Home

On **Home**, open **Test request** and choose a chat alias. The selector pairs each alias with its upstream model name. **Send** makes one short chat request as the selected team through the Playground session and shows the answer, elapsed time and recorded cost. A dash means the cost is unavailable.

The card links to the first missing setup step when the console can identify it. When session inference is unavailable, use the curl or Python snippet. Replace `YOUR_GATEWAY_KEY` with a virtual key that can call the alias. If your role cannot browse model names, replace `YOUR_CHAT_ALIAS` with an alias your key can call.

If you can manage teams, **Create team** opens the creation form when no active teams are available. If your selected team lacks an access policy, switch teams or select **Edit access policy** when your session can manage team policies.

| Page | What it does | Guide |
| --- | --- | --- |
| **Virtual keys** | Creates, lists and revokes virtual keys and service accounts; rotation, owner and JWT bindings. Each row has one **Manage** menu (source restrictions, metadata tags, owner, attribution, credentials, enable or disable); **Revoke** and **Delete** stay beside it | [Keys, teams and roles](/docs/features/access-control/) |
| **Model catalog** | Routable aliases (**Configured routes**), published discovery, source freshness/partial failures, lifecycle/parameters and advisory prices, with a warning when community catalogs disagree | [Providers](/docs/features/providers/), [automatic pricing](/docs/features/automatic-pricing/) |
| **Local inference** | Pools of self-hosted model server replicas: state, health, GPU or slice, load and restarts, with start/stop for operators and the pool editor for the global admin | [Local inference](/docs/features/local-inference/) |
| **Providers** | **Connections**, **Integrations** (the presets, by group), **Resilience** and **Cache** tabs | [Providers](/docs/features/providers/), [circuit breaker](/docs/features/resilience/), [cache](/docs/features/exact-cache/) |
| **Guardrails** | Guardrails, policies, a catalog with metrics and a simulator | [Guardrails](/docs/features/guardrails/) |
| **Rate policies** | Requests-per-minute limits per key, team or end user, with consumption in the current window, and concurrency caps per key or team with what this replica holds | [Keys, teams and roles](/docs/features/access-control/#request-limits-rpm) |
| **Prompt registry** | Versioned prompts, publishing and preview | [Prompts](/docs/features/prompt-registry/) |
| **Skill registry** | Skills distributed per team | [Skills](/docs/features/skill-registry/) |
| **MCP registry**, **MCP servers** | Catalog of MCP servers; registration, testing and tool approval | [MCP tools](/docs/features/mcp-execution/) |
| **Agents** | A2A and AG-UI agents behind the gateway: register, test, turn off, and copy the client setup | [A2A agents](/docs/features/a2a-agents/), [AG-UI agents](/docs/features/ag-ui-agents/) |
| **Vector stores** | Per-team document stores | [Vector stores](/docs/features/vector-stores/) |

### Developer

| Page | What it does | Guide |
| --- | --- | --- |
| **Playground** | Run requests as your team against callable models, A2A agents or MCP servers. Compare responses, run Compliance cases or use Agent builder to publish and connect a prompt-backed Chat alias. | [Playground](/docs/features/playground/) |
| **API reference** | Every API operation, with scope, flag and a ready-to-use `curl` | below |
| **MCP connections** | Each user connects their own OAuth account to MCP servers | [MCP tools](/docs/features/mcp-execution/#per-user-oauth) |
| **Batches**, **Fine-tuning**, **Containers** | Per-team jobs | [Batches](/docs/features/batches/), [fine-tuning](/docs/features/fine-tuning/), [containers](/docs/features/containers/) |

### Access control

| Page | What it does | Guide |
| --- | --- | --- |
| **Teams** | Teams, and each team's model policy and routes | [Keys, teams and roles](/docs/features/access-control/#teams-and-team-policy) |
| **Workloads** | Agents, jobs and services that own keys, with a kill switch | [Owners](/docs/features/identity-ownership/) |
| **Console users** | Users, roles, invitations, bulk import and SCIM groups | [Keys, teams and roles](/docs/features/access-control/#console-users-and-roles), [SCIM](/docs/features/scim/) |
| **Organizations** | Organizations and model ceiling | [Organizations](/docs/features/organizations/) |
| **Access groups** | Reusable sets of models (`group:<id>`) | [Groups](/docs/features/access-control/#access-groups) |
| **Budget & TPM** | Policies, approved rates, balance, ledger, reconciliation and video jobs | [Budgets and TPM](/docs/features/budgets-and-tpm/) |
| **Plans & entitlements** | Searchable feature applicability, tenant rights and optional organization ceilings, with licensing availability, source/version and conflict-preserving assignment/revert | [Plans](/docs/features/entitlements/) |
| **Usage tags** | Allowed values and per-team defaults | [Usage tags](/docs/features/usage-tags/) |

### Settings

| Page | What it does | Guide |
| --- | --- | --- |
| **Settings & sources** | Every flag, with source and value; prices and sources; cache backend; log destinations | below |
| **Alert channels** | Slack, Teams, email, PagerDuty and webhooks | [Alerts](/docs/features/alerting/) |
| **Metadata retention** | Retention period and preview | [Retention](/docs/features/metadata-retention/) |
| **Data governance** | Legal holds, contractual audit retention and end-user deletion (global admin) | [Data governance](/docs/features/data-governance/) |
| **Recycle bin** | Deleted keys, teams and workloads, with author and request ID (read-only) | — |

The top of the side menu shows the base URL for clients, the configuration version and shortcuts to API reference, Swagger and Settings.

## YAML and console

The versioned YAML is the **baseline**. What you edit in the console becomes an **override** in PostgreSQL, validated against the whole configuration. Each replica applies the shared persisted version on refresh, so convergence is asynchronous. **Revert to YAML** removes the override and goes back to the baseline.

- Every edit carries the version you read; if someone saved first, you get a conflict and your draft is kept.
- Items declared in the YAML are shown as such and, in some cases (keys, organizations, workloads), cannot be edited from the console.
- Helm values only configure the deployment: they are not merged with console edits.
- What can be edited where is in [configuration parity](/docs/reference/configuration-parity/).

### Flags in Settings & sources

**Settings & sources** shows each flag’s effective state, its source and the base value. A requested flag that is waiting for settings or a licence shows **Needs configuration**, with the missing prerequisite and a link to the setup guide.

Each `feature_catalog` entry returned by `GET /api/v1/admin/config` includes `edition`, either `community` or `enterprise`. The edition describes the flag's licence requirement. The catalog's `enabled` field gives its effective state.

- Explicit false declarations in the shipped base document the same disabled choice; key presence grants no capability or permission.
- Existing console overrides and reversion remain unchanged.
- With `feature_management`, runtime flags can be changed there, with versioning and audit; boot flags show **Rollout** (they change with a restart).

#### `feature_management` flag

| Field | Value |
| --- | --- |
| What it does | Turns on versioned run-time overrides of feature flags: **Settings & sources** and `PUT /api/v1/admin/features/{id}`, reverted with `DELETE /api/v1/admin/features/{id}` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A run-time flag changes without a restart; the override is stored in PostgreSQL with versioning and audit and reaches every replica. A startup flag or an unknown ID answers `422 immutable_feature` ("Unknown or startup-only feature") |
| When off | `PUT` and `DELETE /api/v1/admin/features/{id}` answer `404 feature_disabled` ("Feature management is disabled"); flags change only in the YAML |
| Requires | `ui` (otherwise `control plane editing requires ui`) and PostgreSQL (otherwise startup fails with `PostgreSQL is required: ...`); without the store the writes answer `503 storage_unavailable` |
| Change it | Restart only (a startup flag) |

```yaml
features:
  ui: true
  feature_management: true
```

### Applied boot settings

**Settings & sources → Applied boot settings** shows the three HTTP input budgets when `boot_settings_view` and the existing page permissions allow it. Each row has its actual applied value, default, captured source and rollout requirement; unavailable capture is explicit.

This view is read-only, and disabling it never changes HTTP protection. Raw endpoints, environment names and secret references are absent. Authentication/permission refusals clear the page snapshots until an authorized refresh succeeds. See [HTTP budgets](/docs/operate/http-input-limits/#inspect-the-applied-settings).

### Stream timeouts and OTLP startup state

**Providers → Resilience** includes the [stream-timeout editor](/docs/features/stream-timeouts/) when its parent/management flags and global resilience permissions allow it. Four clocks inherit from YAML or a versioned console override; changes apply to new streams. Model catalog keeps per-alias overrides.

**Settings & sources → Infrastructure** distinguishes these runtime clocks from admission limits that need a rollout. Its Structured logs card also shows safe per-signal OTLP startup state and configuration source. Destinations stay private; Configured does not imply Collector health. Endpoint/flag changes require a rollout. See [OTLP destinations](/docs/features/observability/#destinations-and-startup).

### Provider connection editing

**Providers → Add provider** can test a draft connection, select aliases and preview the provider and model writes before saving. Use **Review model changes** from a provider's **Manage** menu or from **Model catalog** to compare configured aliases with the provider's listing. See [adding a provider](/docs/features/providers/#add-a-provider) and [reviewing model changes](/docs/features/providers/#review-model-changes).

**Providers → Edit** retains the full supported authentication definition. Per-type fields, derived defaults, key retention and deliberate identity/no-auth switches follow [editing a connection](/docs/features/providers/#editing-a-connection). The form never reads a stored key back; unsupported snapshots stay read-only rather than losing options.

### Model routing editing

**Model catalog → Edit routing** writes an alias through `PUT /api/v1/admin/models/{id}`, which takes the full model and the reviewed global version ([conditional routing](/docs/features/conditional-routing/) shows a full call).

Use **Manage → Enable** or **Manage → Disable** on an editable alias to change whether the data plane can serve it. Both actions use the same versioned, audited save as **Edit routing**.

Use **Preview** next to Save in either the provider or model editor. Copy the live API request body or the corresponding `providers` or `models` YAML block. Credential values are masked. Replace any masked `api_key_env` placeholder in the YAML with the name of your secret environment variable before using it.

Use [Test targets](/docs/features/providers/#test-targets-in-bulk) on the catalog or Providers page to check saved targets individually, including fallback targets.

#### `admin_model_editor` flag

| Field | Value |
| --- | --- |
| What it does | Turns on the versioned model routing editor: **Model catalog → Edit routing** and `PUT /api/v1/admin/models/{id}` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | An administrator with `models:manage` edits aliases from the console or the API; each edit is a versioned override stored in PostgreSQL. Other editors build on it: `catalog_onboarding`, `routing_versions`, Hub publication and the conditional target editor |
| When off | `PUT /api/v1/admin/models/{id}` answers `404 feature_disabled` ("Model editor is disabled"); aliases come only from the YAML |
| Requires | `ui` (otherwise `control plane editing requires ui`) and PostgreSQL (otherwise startup fails with `PostgreSQL is required: ...`); without the store the write answers `503 storage_unavailable`. `catalog_onboarding` and `routing_versions` require this flag |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/admin_model_editor` when `feature_management` is on |

```yaml
features:
  ui: true
  admin_model_editor: true
```

## Startup healthcheck selection

**Settings & sources → Startup healthcheck selection** uses the existing `boot_settings_view` flag and configuration-read permissions. It shows only **Configured · YAML**, **Configured · Environment**, **Derived from listen**, or **Unavailable**, with the rollout requirement. It never exposes the target URL, host, path or environment-variable name and is not a health test.

The API returns a separate `infrastructure.healthcheck_target` summary: `selection` (`configured`, `derived` or null), `source` (`yaml`, `environment`, `derived` or null) and `restart_required: true`. Valid pairs are configured/YAML, configured/environment, derived/derived or null/null.

Missing or malformed data is unavailable; it does not change the three HTTP budget rows. Turning the visibility flag off hides both views without disabling probes or HTTP protection. Access-loss clearing and authorized recovery follow the page's existing rules.

This is the gateway process's captured startup selection. The standalone healthcheck resolves its own inputs when invoked; changing those inputs does not update the running process's summary. See [CLI rules](/docs/reference/cli/#healthcheck).

## Managed credential cache

**Settings & sources → Managed credential cache** exposes the optional authentication policy, effective source, eligibility/bypass reasons and per-process counters. Global administrators can stage or revert a guarded policy even while its flag is off; global viewers/operators read only. See [defaults, permissions and revocation limits](/docs/features/managed-key-cache/).

## Custom role ceilings

Named users can be restricted in **Console users → Custom role ceilings**. Administrators create finite permission profiles, bind compatible users, review declared/console sources and resolve version conflicts.

Enforcement and management have separate default-off flags; a missing, disabled or unresolved binding never restores built-in rights. See [custom roles](/docs/features/custom-roles/) for staging, revocation, recovery and upgrade.

## Keys and teams

- A new key is generated on the server, stored only as a SHA-256 hash and shown **only once**. It expires in 90 days by default (up to one year).
- Every key belongs to a team. The access presets show the routes they cover; `route:*` covers future routes and comes with a warning.
- A team's name can change without changing its ID. Deleting a team revokes its keys and preserves history.
- Revocation takes effect on the next authentication, on all replicas.
- A managed key's **Overview** shows **Updated** beside **Created**. In the list, add **Updated** from **Columns** to sort by the last recorded change. See [Virtual keys](/docs/features/access-control/#virtual-keys).

## API reference

With `endpoint_catalog` (requires `ui`), **API reference** lists the operations in the OpenAPI contract, with state by flag and capability, the required scope and a `curl` for each one. The interactive reference (Swagger) is at `/docs/swagger/`.

The administrative examples log in, store the cookie and the CSRF token, and read the current version before changing anything. Secrets (admin token, provider key) are passed through stdin, never as a command-line argument.

With `api_access_catalog` (requires `ui`), the console's **Keys** page lists keys and service accounts with their routes and scopes as read-only metadata, even without `identity_management`; secrets and hashes are never shown.

### `endpoint_catalog` flag

| Field | Value |
| --- | --- |
| What it does | Shows the endpoint explorer: the console's **API reference**, with `curl` examples |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **API reference** lists the operations of the OpenAPI contract, with state by flag and capability and the required scope |
| When off | **API reference** shows "API endpoint catalog is disabled by configuration"; the API itself is unchanged |
| Requires | `ui` (otherwise `identity, team and endpoint features require ui`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/endpoint_catalog` when `feature_management` is on |

```yaml
features:
  endpoint_catalog: true
```

### `api_access_catalog` flag

| Field | Value |
| --- | --- |
| What it does | Adds the key and service account metadata inventory to `GET /api/v1/admin/config`, which the **Keys** page lists |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each key appears with its ID, principal, team, kind, allowed models, scopes, source CIDRs and expiry, read-only; secrets and hashes are never included |
| When off | The key list in the configuration is empty, and the **Keys** page is available only with `identity_management` |
| Requires | `ui` (otherwise `console catalogs require ui`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/api_access_catalog` when `feature_management` is on |

```yaml
features:
  api_access_catalog: true
```

## Request logs

- Periods from 15 minutes to 30 days, or a custom period of up to 90 days.
- Filter by request ID, trace ID, team, principal, key, model, provider, operation, or outcome. With `request_log_status_code`, you can enter an exact HTTP status.
- The form shows time range, status, team, model, provider and request ID. Open **More filters** to enter a project ID or, for an authorized organization reader with organizations enabled, an organization ID. The menu also holds the sort order and shows its active filter count.
- Organization appears by default. With `request_log_columns`, open **Columns** to show Project, Owner and Created by. The console shows names when it can resolve them and keeps the captured IDs in their tooltips.
- With `request_log_export`, **Export CSV** and **Export JSON** download up to 10,000 rows matching the applied filters. Both include the captured identity and available names.
- Open a request to see its organization, team, project, key, owner, creator and principal. Its request and trace IDs correlate with your OTLP backend. If spans are stored, open the trace to see the root request's identity and the trace's cost state.
- With `usage_valuation` and `analytics:read`, request details and exports include the recorded USD amount, its state and basis, and the frozen price snapshot ID when available. If a request was revalued, the details show which price version was applied later and the original snapshot ID when recorded.
- Each event carries the gateway's own error code (`error_code`, such as `rate_limited` or `guardrail_blocked`; empty for a provider's own error) and the guardrail that blocked it (`guardrail_blocked`), recorded from migration 111 on.
- An answer that started and did not reach its end keeps the status the client received and an error code that says how it was cut (see [Cut answers](#cut-answers) below).
- Without `durable_usage`, writing is best effort: the absence of an event does not prove the call did not happen.

### Cut answers

| Error code | Who cut it | Shown in the log as |
| --- | --- | --- |
| `stream_interrupted` | The provider | `200 · interrupted` |
| `stream_aborted` | The gateway: an administrative stop, an output guardrail or an internal failure | `200 · aborted` |
| `client_closed_stream` | The client stopped reading | `200 · client closed` |

The log shows these rows as failures, in the error color, and the **error** filter returns them. Their token counts are absent, because nothing proves what was delivered. Analytics errors and error rates, daily rollups and the session summary count these rows as errors too.

## m7 ai

With `ask_ai`, the m7 ai launcher in the corner opens a chat that answers questions about this gateway's traffic, cost, errors, configuration, audit and documentation. It works with your session's permissions and team scope, and lists the steps it took (including the structured query it ran).

With `ask_ai_actions`, it can also propose these changes, each shown as a card with the current and new values, which runs only when you click **Confirm change**:

- creating or revoking a key;
- creating a team;
- setting a team or key budget;
- adding or removing a team member.

See [m7 ai](/docs/features/ask-ai/).

## Appearance

The console has a dark and a light theme. With nothing chosen it is light, whatever your system uses; the half-disc button in the top bar (and on the sign-in screen) offers **System** (follow your system), **Light** and **Dark**. The choice is kept in this browser and is the same one the documentation site at `/docs` uses, so both change together.

- Surfaces are translucent glass over a quiet, static background; they turn opaque when the system asks for reduced transparency.
- Nothing animates under `prefers-reduced-motion` except m7's blinks.
- The navigation rail stays dark in both themes.
- A status is always a word or a code with a mark of its own shape (dot, triangle, square), never colour alone.
- Buttons and the fields of filters and editors are at least 44 px tall.

The look is described in the [design system](/docs/design/overview/). With `console_branding`, you can change the name, logo and color: see [branding](/docs/features/console-branding/#console_branding-flag).

## Page security

- The CSP allows only the embedded scripts and styles (by hash) and connections to the same origin; no `unsafe-inline` or `unsafe-eval`.
- The console loads nothing from another domain.
- The configuration response never includes key hashes, secret variable names or credentials.
- Use HTTPS at the ingress; `allow_insecure_http: true` exists only for local development.

## Admin API routes

These routes serve the console's own screens; each needs the session or flow cookie and the same origin. The full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `POST /api/v1/admin/logout` | Ends the console session; with `oidc_rp_logout`, also returns the identity provider's logout URL for the browser |
| `POST /api/v1/admin/invitations/accept` | Accepts an invitation link: creates the invited console user and returns its personal token once |

## See also

- [Overview](/docs/start/overview/) and [Quickstart](/docs/start/quickstart/).
- [Keys, teams and roles](/docs/features/access-control/).
- [Security](/docs/security/security/).

## Lifecycle settings

**Settings & sources → Lifecycle settings** shows two separate applied/default/source/rollout rows under the existing boot settings visibility flag and permissions. It is read-only; an unavailable capture or malformed summary remains explicit. Hiding this card never disables shutdown behavior. The existing HTTP table and healthcheck selection remain independent. See [durations, precedence and deployment grace](/docs/operate/shutdown/).

Admission and Go-runtime consumers use the same trusted generated constraints as their backend policies. The existing Infrastructure summary retains its visibility and derived source semantics; it does not become a six-row editable settings form.

- Raw automatic selectors are distinct from applied values, including zero detached capacity from pool headroom.
- The Go runtime card keeps its three configured rows and separate observed values, with exact-byte precision and no fabricated capture.
- Malformed present definition metadata cannot relax bounds or be echoed into these views.
- Existing boot-view/role/restart rules remain.

## Go runtime settings

**Settings & sources → Go runtime settings** shows configured policy separately from observed startup values. Exact byte strings retain precision; share activity is explicit, and uncaptured data is unavailable. The existing boot view flag, page permissions and denial clearing apply. No runtime hot writer is added. See [parameters, defaults and Go environment semantics](/docs/operate/runtime-configuration/).

## Consumed pool limits

**Settings & sources → Infrastructure** adds the HTTP per-host connection ceiling and source/default metadata alongside the existing PostgreSQL pool rows. It distinguishes **No extra connection ceiling** from unavailable capture, and keeps PostgreSQL configured limits separate from current live counts.

The existing boot view flag and page permissions gate the new metadata; disabling the view preserves the older summary. This is read-only and requires a rollout for changes. See [HTTP limits](/docs/operate/network-configuration/#inspect-the-consumed-pool-limits) and [PostgreSQL sizing](/docs/operate/managed-postgres/#inspect-and-size-the-client-pool).

## Startup network inspector

### Upstream network settings

**Settings & sources → Infrastructure → Upstream network → Inspect startup settings** opens a read-only dialog for nine existing network settings, including defaults, captured source and rollout requirements. It separates the global operation default and queue policy from transport construction options.

- Unknown capture is unavailable; other settings cards and the collapsed infrastructure layout stay independent.
- When an existing refresh observes a disabled view or denied access, the dialog is removed; reauthorization requires opening it again.
- No new polling, provider probe or writer is added.

See [field semantics and provenance](/docs/operate/network-configuration/#inspect-startup-network-settings).

### Database startup settings

**Settings & sources → Infrastructure → Database → Inspect startup settings** separates twelve configured boot-policy rows from two selected client session defaults.

- **Apply migrations at startup** is `storage.database.auto_migrate`; the last row, **Request admission timeout**, is `storage.database.admission_timeout`.
- The database line above it also shows the applied connect, acquire and admission timeouts, the console, background and lock-wait bounds, and the pool's connection shares.
- When the step bounds came from a value saved in the console, the **Request admission timeout** row reads unavailable: the **Database step bounds** panel shows each source, what the next restart applies and the startup cross-checks, and saves the three step bounds for the next restart ([step bounds](/docs/operate/managed-postgres/#step-bounds-and-the-connection-pool)).
- Defaults, captured sources, unavailable values and rollout requirements are explicit.

The existing view flag and configuration-read permissions apply; observed denial removes the dialog and reauthorization leaves it closed. Connection-selected parameters do not expose raw DSN/session text and are not current server settings; TLS mode is policy, not negotiated security. See [PostgreSQL field semantics](/docs/operate/managed-postgres/#inspect-postgresql-startup-policy-and-selected-session-defaults).

### Structured logs, cache backend and resilience defaults

**Settings & sources → Infrastructure → Structured logs** displays the captured minimum severity, source, default `info` and rollout requirement inline when the existing boot settings view is allowed. Unknown construction is **Unavailable**; it is never inferred from the legacy configuration summary. OTLP destination status and all existing inspectors remain separate. The chosen threshold still filters Info startup announcements, and database Request logs have their own controls. See [startup log filtering](/docs/features/observability/#inspect-the-startup-minimum-log-level).

**Settings & sources → Response cache backend** separates a safe read-only policy summary from the existing privileged connection editor.

- Global configuration readers can inspect five desired/installed limits when the boot metadata view is enabled; this never triggers a private connection GET or reveals a namespace, endpoint or trust reference.
- Administrators retain the same versioned writer, now including the existing entry/byte/response limits for memory and remote backends.
- Management denial clears private state and pending replies; a validation/conflict error keeps the authorized draft for correction.

See [cache backends](/docs/operate/cache-backends/).

The existing circuit policy and stream-timeout editors show backend-supplied default/source metadata under the boot view. Circuit policy is configuration for future attempts, not live circuit health; stream changes retain each operation's clock snapshot. Console overrides use the existing hot writer; YAML file changes still require a rollout. Model retry presets are not implicit runtime policies. See [managed resilience](/docs/features/resilience-management/).

## Session, vector and integration policies

In **Settings & sources**, expand **Inspect session, vector and integration policies** to read the existing [Realtime limits](/docs/features/realtime/#inspect-the-boot-policy), [vector capacity/chunking policy](/docs/features/vector-stores/#inspect-capacity-and-chunking-policy) and bounded integration declarations. The panel is controlled by `boot_settings_view` and existing global configuration-read permissions.

- It shows defaults, explicit YAML origins or **Unavailable**, with restart requirements; it does not edit an existing session or test a connection.
- Per-key limits appear as a count, and integrations expose only allowlisted types/counts and safe batching/refresh policy.
- No key identifiers, destinations, credential references or health status are exposed.
- Turning off the view removes the panel and its optional API summaries while preserving enforcement.

### Accepted ranges of infrastructure settings

For five existing HTTP/lifecycle and nine network settings, **Settings & sources → Infrastructure** shows the accepted range from shared [parameter definitions](/docs/reference/parameter-registry/). The three HTTP/PostgreSQL pool rows and nine PostgreSQL duration rows use the same trusted generated definitions to validate limits and display defaults.

- The PostgreSQL dialog keeps its separate TLS policy row and selected client-session layer.
- Only the statement and idle-transaction fallback policies accept zero as unlimited; positive values below `1ms` remain invalid.
- These rows stay read-only and distinguish applied value/source from the definition.
- Missing captures or a malformed/mismatched optional catalog show **Unavailable**; neither metadata nor the visibility flag grants a configuration writer.

The network inspector separates global operation/admission policy from transport construction. It shows typed bounds, the deliberate raw-zero/default rule for idle counts and boolean values, while keeping captured startup values separate. Every existing shared configuration refresh uses the same explicit V2 request; old V1 responses retain trusted local constraints. The API remains v1 and its default catalog remains V1five for older consoles.

## Stream and resilience policy constraints

The model-routing forms and the existing stream-timeout and circuit-breaker editors use the [shared parameter definitions](/docs/reference/parameter-registry/) for implemented policy constraints.

- A form’s creation preset is distinct from a backend default; empty model clocks and deadlines inherit the effective network policy, while required policy members still need valid values.
- File edits require rollout; existing managed edits retain authorization, CSRF, version conflicts, audit and replica refresh.
- These definitions add no page or writer and never grant permissions or replay an already-started response.

Cache forms share their implemented capacity, TTL and semantic policy constraints with the backend. A model-policy creation preset remains a draft suggestion, and private backend connection inputs remain inside the existing privileged editor. Desired settings and installed manager policy have separate meanings; neither proves service health. Catalog metadata grants no permission and does not provision a cache service. See [cache backends](/docs/operate/cache-backends/).

Application-policy inspection uses the shared [parameter definitions](/docs/reference/parameter-registry/) for the existing logging, Realtime, vector and integration summaries. Per-key Realtime policy remains count-only in this view. Boot-only values retain their sources and rollout requirements.

The existing Metadata retention editor accepts zero to preserve, zero batch size to use its default, and an empty interval to use its default; valid raw Go durations are not restricted to thirty-two characters. Positive retention keeps the explicit deletion confirmation and version/fingerprint checks. [Alert channel](/docs/features/alerting/) names follow the server’s Unicode rune limit.

## Bootstrap and provider constraints

The existing Providers editor uses shared [parameter definitions](/docs/reference/parameter-registry/) for supported protocol, conditional authentication options and HTTP selection. A protocol creation preset is distinct from a required backend field; an explicitly chosen preset can supply its own protocol/authentication. The HTTP selector preserves both omitted automatic selection and explicit `auto`. Existing version conflicts, CSRF, permissions and encrypted-key handling remain authoritative.

The PostgreSQL startup inspector uses the same TLS-mode constraint as the backend, while keeping configured policy separate from negotiated security and current service health. JWT TTL/skew and OIDC group-match remain boot-only domain policies; this consolidation adds no trust editor or applied-value summary. No private key, reference, subject mapping or operator endpoint is published in catalog metadata.

### Routing, guardrail and quota forms

The existing routing, guardrail and quota forms use shared [parameter definitions](/docs/reference/parameter-registry/) for consumed choices and numeric constraints. Required policy values and editor presets remain distinct from effective defaults; zero can select a fallback or be an actual value according to its field.

Price identities, approvals, payloads and private references stay in their domain forms and retain server-side validation. Existing permissions, CSRF, version conflicts, audit and reversion remain authoritative.

### Key, MCP, prompt and name forms

Existing key/owner, MCP and prompt forms use the shared [parameter definitions](/docs/reference/parameter-registry/) for their compiled required choices.

- Form presets are separate from YAML/API requirements, and “no owner” means the optional object is absent.
- Malformed present metadata cannot supply a new kind, transport or profile, grant permission or retain affected private drafts after observed denial.
- Branding and organization name inputs preserve the server’s respective forty-eight/eighty Unicode-code-point limits; byte-bounded content fields keep their own units.
- Existing version/CSRF/audit/revert and one-time secret handling remain authoritative.

## Runtime logging control

With `logging_management`, **Settings & sources → Runtime logging** shows effective policy separately from the replica's current applied minimum. Global admin can save/revert `info`, `warn` or `error`; global viewer is read-only, with separate logging permissions. This does not depend on `boot_settings_view`. Startup logging metadata remains unchanged in Infrastructure. Unknown controllers show Unavailable and cannot be edited; malformed responses and private diagnostic bodies are not echoed.

A 409 retains the draft and its version. Reload the latest state, review the draft and explicitly adopt the current version before saving.

Permission/identity/session/flag changes clear drafts and invalidate late replies. A write denial also requires fresh parent authorization: viewer read access cannot resurrect stale admin controls. Writes are versioned, CSRF-protected and audited; replicas converge through existing control refresh. See [behavior, API and rollout](/docs/features/observability/#change-the-minimum-severity-without-restarting).

## Realtime policy editor

With [`realtime_management`](/docs/features/realtime/#realtime_management-flag), **Settings & sources → Realtime policy** shows normalized values, per-field source and the shared version. Global admin can replace all four policy fields and add/remove per-key limits; global viewer can read, including nonsecret IDs.

- Empty duration/zero scalar defaults and an empty map remain explicit.
- Connected sessions keep their policy and leases.
- Drafts survive a version conflict and require explicit review/rebase; invalid or duplicate key rows cannot be sent.
- Observed access loss clears drafts and stale replies.
- Startup inspection stays separate and count-only.

See [policy lifecycle](/docs/features/realtime/#manage-policy-without-reconnecting-existing-sessions).

## Destination configuration

With `log_destination_management`, **Settings & sources → Destination configuration** adds/removes instances of approved connection templates, edits batching/prefix/service, disables the entire list and reverts to YAML.

- Templates show sanitized type/target labels; connection trust is read-only and explicitly requires YAML plus rollout.
- An empty template inventory explains the prerequisite and disables creation.
- Global admin/viewer can read; only admin can save.
- Draft conflicts require explicit version review, and denied authority clears drafts.

The separate **Log destinations** status panel refreshes after a policy version change, shows current-generation counters and process-local handoff drops, and discards stale results across access changes. [Contract and recovery](/docs/features/observability/#manage-approved-destination-instances).

## Restart-required settings

With `boot_settings_management`, **Settings & sources → Restart-required settings** separates the current listener from the next-startup policy for the three [HTTP input budgets](/docs/operate/http-input-limits/#save-changes-for-the-next-startup). It shows the local process instance, version, per-field sources and pending restart. Global admin can save the complete policy or revert; global viewer can inspect. Empty fields select compiled defaults, and environment masking is explicit. No restart button, generic configuration writer or automatic rollout is provided.

Only the persisted override is shared. Desired and applied values are evaluated per instance; source-only adoption can be pending even when values match. Unknown startup ownership disables writes, and console-sourced legacy boot rows remain unavailable instead of being mislabeled YAML. The dedicated panel reports the actual console values. Conflicts retain drafts and require explicit review/rebase; observed permission loss clears drafts and a viewer read cannot restore stale management authority.

## Plan availability and operational state

Plans & entitlements shows every flag's tenant/operator applicability with search, group and scope filters. Only assignable tenant features have right checkboxes; unavailable classified additions are disabled while existing grants can be removed. The additional `feature_plan_entitlements` mode is default off, so new rights can be prepared without changing existing four-right behavior.

Scoped sessions receive a safe `feature_access` projection for their own eligible teams. Navigation, analytics/log controls, exports and presentation combine it explicitly with the operational flag; the `features` map and Enabled/Disabled installation state are not rewritten.

- Missing/malformed projection denies scoped availability.
- Context changes abort held reports and clear details/drafts/exports, including after regrant.
- Server authorization still selects the actual team and applies its own plan ceiling; an availability union cannot grant another team's access.

See [plans](/docs/features/entitlements/).

## Public model Hub

`/hub` is an opt-in public discovery page, separate from the authenticated console. Model catalog's existing model editor manages `hub` publication fields when `public_model_hub` is enabled; the flag is an operator disclosure control.

- Unrelated edits preserve saved metadata while it is disabled, but disabling it discards unsaved publication-only drafts.
- Only safe reviewed alias fields reach the public page; it makes no admin/session calls or inference authorization claim.

See [publication and revocation](/docs/features/model-registry/).

The **AI hub** page (global admin, viewer and operator roles) lists models, MCP servers, agents and skills with per-item publish toggles, the public preview and **Open public hub**; see [public hub](/docs/features/public-hub/).

## Advisory workload quotes

With `advisory_cost_calculator` and global `catalog:read`, Model catalog offers **Estimate cost** on discovered rows and exact configured-price targets. Its scoped panel shows server-owned exact decimals, source/time/staleness and coverage, with per-request/day/30-day planning. No browser float arithmetic, provider invocation or financial mutation occurs. Target/source/identity/permission changes clear held results; a changed reviewed rate basis requires explicit409 review. The empty target placeholder clears selection instead of choosing the first target. See [calculator](/docs/features/cost-calculator/).

## Attributed external rankings

With `model_rankings` and global `catalog:read`, Model catalog shows the external Epoch general ECI snapshot, source/license/method/capture/freshness and published intervals/dates. Search and organization filters keep original ranks; no private usage or aliases are sent to the source. Missing intervals and sample counts are explicit. A separate management switch controls the versioned fetch/cache editor; save/revert needs global authority and CSRF. Identity/role/flag loss clears held data. See [source and policy](/docs/features/model-rankings/).

## Public research portal and source policy

The separate `/registry` page researches original public model offers without publishing private configuration. Model catalog links to it only when enabled and provides a separately flagged global fetch/cache/source policy editor. It shows effective/default/YAML/console values, version and safe new-operation application; save/revert needs global authority and CSRF. The public portal never calls session or administration APIs. `/hub` continues to show only explicitly approved local aliases. See [public model research](/docs/features/public-model-research/).

`model_registry_filters` adds the public research filter form, shareable URLs and sortable rate/limit/date table. All constraints match one offer; unknowns and exact provider-attributed base USD/token columns remain explicit. Advanced controls have no private-session request and do not change the protected explorer. [Filters and columns](/docs/features/public-model-research/#filter-and-sort-research-offers).

`model_registry_providers` adds a public provider research directory and exact-provider offer pages, independently of the private provider manager and advanced model filters. Published endpoint paths, original rate variants and explicit per-column comparable denominators never certify a configured connection or grant inference. Navigation reads safe public availability metadata only. [Provider research](/docs/features/provider-research/).

`model_registry_compare` adds a public selected-model comparison flow with1–6 ordered exact source IDs and shareable URLs. Original provider variation, unknowns and native units remain visible; optional general ECI has its own request opt-in, source method/provenance and exact ID matching. It does not fetch private sessions/catalog APIs or invoke a model. [Comparison behavior](/docs/features/model-comparison/).

`model_registry_cost_comparison` adds the public same-workload calculator and safe navigation metadata. It renders server-exact per-offer request/day/30day base amounts, explicitly separates qualified/unknown/partial rows and requires review after a changed rate basis. It uses no admin/session request, configured/private price book or provider invocation. [Workload planning](/docs/features/workload-comparison/).

The public `/registry/benchmarks` surface publishes original coding and source-reported same-run value with separate operator flags and explicit measurement limitations. It does not require an administrative session; the private catalog/rankings remain separate. See [benchmark controls and method](/docs/features/coding-value-benchmarks/).

Public lifecycle and history pages expose only original source-declared metadata and immutable listing revisions, under independent operator flags; RSS is a dependent read-only subscription. They do not expose administrative audit, private provider edits or actual provider-health claims. See [lifecycle/history controls](/docs/features/model-history/).

The independent public `/registry/quality` page shows complete original general ECI ranks without administrative access, separately from private Model catalog and source-run coding/value. Public navigation obeys publication flags, including documentation and the safe local Hub. See [general research controls](/docs/features/general-quality/).

## Typed prompt editing and preview

**Prompt registry** keeps `flat_strings_v1` as the default draft choice. With `prompt_json_schema` enabled, choose `json_schema_v1` to edit a natural JSON `input_schema` and preview structured values.

- The editor sends the original JSON, preserving numeric lexemes for server validation; it does not silently round them.
- Preview resolves the published revision rather than assuming the latest draft profile.
- Role, flag, prompt or membership changes discard unsaved schema/input/result buffers and abort stale replies.
- Global administrative recovery reads/history remain possible with the typed flag off; this does not authorize typed rendering or scoped content.

See [full schema, limits and upgrade guide](/docs/features/prompt-registry/#typed-json-variables).

## Inspect operator key rotation

**Settings & sources → Infrastructure → Key rotation** displays provider/session flag state, configured current/previous keys, the absolute previous session cutoff and eligibility, source and restart requirement. Maintenance page size, timeout and ciphertext cap describe the next offline command. These safe read-only values never disclose references, key material or derived fingerprints. Existing configuration-read permissions apply; no button runs host maintenance. See [keyring rollout and recovery](/docs/security/keyring-rotation/).

## Inspect and edit source policy

**Virtual keys → Source policy** and the creation form expose a scoped managed-key CIDR ceiling, current policy version and whether enforcement is active. Staging with the flag off is explicit; YAML-owned keys are read-only. Current administrators can replace or clear only the source ceiling, with version review and live team checks.

**Settings & sources → Infrastructure** inspects startup proxy/admin trust and forwarding limits; it does not change host networking. Optional recording is stdout/OTLP only, not a new SQL log-explorer field. See [source policy](/docs/security/source-ip-controls/).

## Provider pool editing

Providers can show/edit the [credential pool](/docs/features/provider-credentials/) through the existing provider writer. The editor separates policy/source, material presence and write-only secret drafts; none indicates observed provider health. The pool descriptor introduced in V13 and preserved in current V14 supplies bounds/defaults, and invalid/missing metadata disables the new writer. Review the explicit primary/account-change warning, weighted text-only profile, inactive flags and semantic-cache bypass. Conflict keeps the reviewed version; authority/provider/auth/flag changes clear sensitive drafts and fence late responses.

## Model request policy editor

**Rate policies** distinguishes legacy minute/concurrency profiles from optional canonical model and API key×model windows. It uses typed metadataV14 and feature-aware write capabilities, requests statusV2 and labels each row by its actual unit/reset. Disabled enforcement stages a configured policy; missing/stale counter evidence is unavailable. A conflicting edit retains its original version until explicit reload/review; it never silently adopts a newer CAS token. See [request limits](/docs/features/rate-limits/) for the scope, flags, default-off profiles and recovery.

## Temporary budget allowance and history

**Budget & TPM** uses the existing quota policy editor to set one additional USD amount and an exclusive absolute expiry. The input explicitly uses UTC; an unedited timestamp retains its precision. Clearing the profile sends explicit null, while an older client's omitted field preserves the current profile under quota-version CAS. Changes require current write capability, CSRF and the current reviewed quota/base versions; a stale edit is409.

Current usage is a database-clockV4 observation: it shows the base, effective ceiling and temporary state (not configured, USD protection disabled, expired, staged or active). With the optional flag off, the base still applies. Underlying disabled calendar/lifetime protection remains a refusal; the temporary label never authorizes traffic. Expiry and edits do not reset spend or release unknown holds.

A bounded temporary-change history shows actor, action, policy, quota version, request/trace IDs and before/after context. `effective` rows describe a composed policy mutation; `yaml` rows describe declared base adoption, which an override may mask. **No temporary context recorded** is not proof that an entire policy was absent or zero. Global quota readers can inspect history even when the temporary flag is off; team roles do not gain this inventory. See [API, defaults and upgrade](/docs/features/budgets-and-tpm/#temporary-budget-increases).

## Shared installation and provider ceilings

In **Budget & TPM**, choose `global` for one installation-wide monetary ceiling, or `provider` for an exact configured connection. The global ID is fixed to `gateway`; provider selection comes from the current reviewed provider catalog. These profiles require USD and do not present token limits. The same periods, optional temporary allowance and soft-alert controls apply; existing balances remain intact.

The current console requests metadataV18/statusV5 and displays independent enforcement/permission state. A configured applicable scope with its flag off is a refusal, not unlimited credit. Read-only and missing capabilities never become writers. Removing a referenced provider is refused; old provider IDs in immutable ledger history remain available for settlement after their policy is cleared. See [activation, defaults, supported traffic and coordinated upgrade](/docs/features/budgets-and-tpm/#global-and-provider-budgets).

## Conditional target editor

**Model catalog → Edit routing** adds optional typed key/team ID and admitted tag/value conditions per target. Unrelated edits preserve the condition; clearing is explicit in the draft. The editor uses exactV19 bounds and current `target_condition_access.write`; read-only inspection never enables Save. Writes use the version captured when the draft opened, with CSRF, role/feature/license fences and cancellation of stale replies. A disabled operational flag allows authorized staging but prevents the alias from dispatching. See [complete matching/API examples](/docs/features/conditional-routing/).

## Mandatory prompt binding

The model editor offers a typed [system-prompt binding](/docs/features/enforced-system-prompt/) from the existing registry. A global administrator can choose published inventory metadata and an explicit replace/prepend mode; the server verifies the live publication/profile. Operators can preserve an existing binding without receiving prompt content or binding-change authority. The effective flag, V20 metadata and current write capability are separate controls.

## Per-provider network policy

The provider editor can inherit global trust/proxy or select an explicit [provider profile](/docs/features/provider-network/). V21 writers see only admitted reference names and bounded bypass patterns; readonly readers receive configured facts without reference inventories. Omission preserves a profile, null restores inheritance and an empty object is an explicit reset. Live permissions, license, CSRF, captured version, candidate validation and stale-result fences remain required.

## Native passthrough aliases

The model editor manages the typed [passthrough action policy](/docs/features/passthrough/), with separate action/usage write authority. It shows an operator-selected method/path and bounded suffix/query choices, not another host or credential. API Access supplies the scoped native endpoint example. A method/path grant covers that native action; it does not rewrite a model inside an opaque body.

## Named OIDC administration

**Console users → Named OIDC providers** is the single administration panel for [multiple OIDC profiles](/docs/features/oidc-providers/). A global administrator can stage complete subject/group policies, review effective versus declared values, adopt a reviewed baseline or revert an existing override. Trust fields remain read-only/restart-required. Each enabled profile gets its own safe login button; malformed public links are filtered individually. Existing local, singleton OIDC and SAML login remain available according to their own settings.

## Federated MFA policy management

**Settings & sources → Federated MFA** manages a separate bounded [assurance policy catalog](/docs/features/federated-mfa/). A built-in global administrator with `federated_mfa:manage` can:

- review configured providers, typed OIDC/SAML requirements, effective source, runtime-switch state and current write authority;
- replace the complete list;
- revert a console override or adopt the reviewed YAML baseline.

Version/base conflicts retain the reviewed input and require reload. Runtime OFF with a configured requirement is shown as a login denial, not a successful protection state.

The panel never displays tokens, OTP secrets or raw authentication claims; configuring a context does not certify that an external IdP requires strong factors.
