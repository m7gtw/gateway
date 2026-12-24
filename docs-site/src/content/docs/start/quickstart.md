---
title: "Quickstart"
description: "Feature flags default on in both editions during validation. Optional integrations with missing settings stay idle. In the console, Settings & sources shows..."
---

Feature flags default on in both editions during validation. Optional integrations with missing settings stay idle. In the console, **Settings & sources** shows the missing setting or Enterprise licence and links to its setup guide.

<!-- Editors: CI runs this page with scripts/run-quickstart.py. The line right above each bash fence is a comment holding run: ID (it runs, in order) or no-run: REASON (shown only); `python3 scripts/run-quickstart.py check` lists problems. -->

In about ten minutes you run m7gtw on your machine with Docker Compose and make a first call through it. You then sign in to the console, create a key for an app and find the API reference.

- On a Kubernetes cluster on your machine instead, Terraform installs it in three commands and ends with the console answering: see [local Kubernetes with Terraform](#local-kubernetes-with-terraform).
- Without Docker, on Linux, macOS or Windows: download the gateway as one executable from the release page, verify it and start it against your PostgreSQL: see [install from a release binary](/docs/start/install-binary/).
- At the end, [choose your deploy](#choose-your-deploy) for a real environment, and keep the [tips](#tips) at hand.
- Every command on this page runs from the root of the source tree.

:::note[These commands are tested]
Continuous integration runs every command on this page, in this order, whenever this page, the Compose files or the image's build files change, and before every version.
:::

Both editions enable the community price catalogs by default. Use [automatic pricing](/docs/features/automatic-pricing/) to see the published rates and the ceiling used for estimated costs.

Before using a custom or offline upstream, add its [price book rate](/docs/features/pricing/) and give each YAML key a `team`.

## What you need

- **Docker** with the Compose plugin (`docker compose version` answers): Docker Engine on Linux, or Docker Desktop or OrbStack on macOS and Windows. The gateway image is built for `linux/amd64` and `linux/arm64`.
- **Git**, to get the files; a local build also records the commit it came from.
- **Python 3** for the secrets script (standard library only).
- **The deployment files**: the Compose file, the example configuration and the secrets script live at the root of the source tree.
- **Port 8080 free on 127.0.0.1**, or another one through `GATEWAY_PORT` ([tips](#ports)).
- **An OpenAI API key** for the example model. Without one the gateway still starts and everything but the call to OpenAI works; other providers come later, through the console.

Each step below gives the command, what you should see, and what to do when it fails.

## 1. Get the deployment files

Check out the version you deploy, so that the Compose file and the configuration match the image:

<!-- no-run: the version is a placeholder -->
```bash
git clone https://github.com/m7gtw/gateway.git m7gtw
cd m7gtw
git checkout v<version>    # the release you deploy; skip it to follow the latest source
```

**You should see:** a `m7gtw` directory that holds `deploy/docker/compose.yaml`, `config/gateway.yaml` and `scripts/bootstrap-local-secrets.py`. Run every later command from inside it.

**If it fails:** when `git checkout` does not know the version, list the release tags with `git tag --list 'v*'` and pick one of them.

## 2. Get the gateway image

Compose runs the image that the variable **`GATEWAY_IMAGE`** names, `gateway:local` when it is unset. Set it once in the shell you run Compose from.

**The published image.** Each release publishes the image to the GitHub Container Registry as `ghcr.io/m7gtw/gateway:<version>`, for linux/amd64 and linux/arm64, under its own version tag only: there is no `latest`, and a version is never rebuilt in place. For the first release, `0.0.1`:

<!-- no-run: pulls the published image; the steps below build and run the local one -->
```bash
export GATEWAY_IMAGE=ghcr.io/m7gtw/gateway:0.1.9
docker pull "$GATEWAY_IMAGE"
```

Pulling first shows a sign-in or name error on its own, before anything starts. The start command below never builds:

- when the image is not on the machine, Compose pulls it (its default `pull_policy: missing`);
- when it cannot, the start fails instead of building something you did not choose under that name.

In production pin the digest that [RELEASED.md](https://github.com/m7gtw/gateway/blob/main/RELEASED.md) records for the version (`ghcr.io/m7gtw/gateway@sha256:...`).

**Build it locally.** This runs the code of your checkout, released or not; it needs only Docker and the checkout:

<!-- run: build -->
```bash
export GATEWAY_IMAGE=gateway:local
scripts/build-image.sh "$GATEWAY_IMAGE"
```

The first build downloads the build images and the dependencies and takes a few minutes; later builds reuse the cache.

**You should see:** Docker's build output, ending with the image tagged under the name in `GATEWAY_IMAGE`. To verify, `docker image inspect "$GATEWAY_IMAGE"` exits 0.

**If it fails:**

- The script reads the commit with `git rev-parse HEAD` and the tree state with `git status`, so it must run inside the Git checkout; a failing `git status` stops the build instead of reading as clean.
- Give it at most two arguments, the tag and an optional platform: more prints `usage: scripts/build-image.sh [tag] [platform]` and exits 2.
- Any other error comes from `docker build` itself, often a full disk or Docker not running.

:::tip[Keeping an existing `gateway:local`]
If the machine already has a `gateway:local` image, the build moves that tag to the new image and the old one stays behind untagged (`<none>` in `docker images`). To keep it, pick another name before building, such as `export GATEWAY_IMAGE=gateway:quickstart`.
:::

Either way, the image says what it is:

<!-- run: image-version -->
```bash
docker run --rm "$GATEWAY_IMAGE" version
```

**You should see:** one JSON line with the `product`, the `version`, the source `revision`, whether the tree had uncommitted changes (`modified`), the Go version (`go`) and the `platform`. For a local build of this source it looks like this:

```json
{"product":"m7gtw","version":"0.1.9","revision":"<the commit>","modified":false,"go":"go1.x","platform":"linux/arm64"}
```

To verify that it is your build, compare `revision` with `git rev-parse HEAD`. More on the image's contents in [building the image](/docs/operate/deployment-modes/#building-the-image).

**If it fails:** when Docker cannot find the image, `GATEWAY_IMAGE` is unset in this shell or names an image you neither built nor pulled. Set it again as in the block you used above.

## 3. Generate the local secrets

Put your OpenAI key in the environment first; the script copies it into an ignored local file, and nothing else keeps it:

<!-- no-run: placeholder for the reader's own key -->
```bash
export OPENAI_API_KEY=sk-...
```

<!-- run: secrets -->
```bash
python3 scripts/bootstrap-local-secrets.py --target docker
```

The script creates `deploy/docker/.env.local` and three tokens in `deploy/docker/`, all with `0600` permissions and ignored by Git:

- `admin-token.env.local`: the console administrator's sign-in;
- `viewer-token.env.local`: a read-only sign-in;
- `client-token.env.local`: a client key ready for the first call.

The gateway stores only the SHA-256 of these tokens, never the value. `.env.local` also holds:

- `GATEWAY_DATABASE_PASSWORD`, the password of the Compose PostgreSQL, and the `GATEWAY_DATABASE_URL` that uses it;
- the console session and provider encryption keys;
- `GATEWAY_ANALYTICS_STORE_PASSWORD`, used only by the optional analytics store.

Without `OPENAI_API_KEY` in the environment it writes a placeholder.

**You should see:**

```text
Local Secret prepared at deploy/docker/.env.local (mode 0600).
Admin token is in deploy/docker/admin-token.env.local (mode 0600).
Viewer token is in deploy/docker/viewer-token.env.local (mode 0600).
Client token is in deploy/docker/client-token.env.local (mode 0600).
```

To verify, `ls -l deploy/docker/*.env.local` lists the four files, readable by you only (`-rw-------`).

**If it fails:** a last line `Set OPENAI_API_KEY in the ignored Secret before calling OpenAI.` means the placeholder was written. Running the script again keeps it, so put your key in `OPENAI_API_KEY` in `deploy/docker/.env.local` by hand.

Running the script again keeps every value already there, so it never changes a password a volume was created with.

## 4. Start the gateway

<!-- run: up -->
```bash
docker compose --env-file deploy/docker/.env.local -f deploy/docker/compose.yaml up --no-build -d --wait
```

Two services start:

- the gateway;
- a PostgreSQL with its data in the `gateway_db` volume.

No collector starts, and the gateway sends no telemetry until you turn it on ([send telemetry to your collector](/docs/features/observability/#send-telemetry-to-your-collector)). Logs go to stdout as JSON.

To send signed lifecycle or budget events to your receiver, enable [event webhooks](/docs/features/alerting/#event-webhooks) and add an endpoint under **Settings → Webhooks**.

`--wait` returns once the gateway's health check passes, which took about 40 seconds on the validation machine (the database migrations run on the first start). `--no-build` runs the image `GATEWAY_IMAGE` names, pulling it if it is not on the machine, and never builds one.

**You should see:** Compose report the three containers of the `m7gtw` project as started, and the gateway as healthy, before the command returns with exit code 0.

**If it fails:**

- **The port is taken.** Another program listens on `127.0.0.1:8080`: start again with `GATEWAY_PORT=9090` in front of the command ([ports](#ports)).
- **The gateway never becomes healthy.** Compose checks it every 10 seconds and gives up after 6 failed checks once its 60-second start period is over. Read the first lines of `docker compose --env-file deploy/docker/.env.local -f deploy/docker/compose.yaml logs gateway`: a configuration problem appears as `invalid configuration: ...` or as a `startup_failed` log line that names the stage and the error.
- **The image cannot be pulled.** `GATEWAY_IMAGE` names an image that is neither on the machine nor reachable: build it ([step 2](#2-get-the-gateway-image)) or sign in to the registry.

Check that it is ready:

<!-- run: health -->
```bash
curl -s -o /dev/null -w "%{http_code}\n" http://localhost:8080/health/ready
```

**You should see:** `200`. `curl -s http://localhost:8080/health/live` answers `200` as well. The bundled configuration also serves Prometheus metrics at `http://localhost:8080/metrics` ([observability](/docs/features/observability/#metrics-prometheus)).

**If it fails:** `000` means nothing answers on that port (the gateway is not running, or you moved it with `GATEWAY_PORT`); `503` means the replica is shutting down. See [health checks](#health-checks).

An optional analytics store (ClickHouse) for large deployments starts only when you add `--profile analytics-store` to the start command; you do not need it here ([analytics store](/docs/features/analytics-store/)).

### Start with an empty model catalog

To set up inference in the console, replace the four example lists in your gateway YAML with empty lists.

```yaml
providers: []
models: []
keys: []
team_policies: []
```

Keep `features.ui`, `features.provider_catalog`, `features.provider_management` and `features.admin_model_editor` enabled. Supply the PostgreSQL URL, the console sign-in settings and the 32-byte provider encryption key from step 3. Both health endpoints return `200` before a provider is configured.

1. [Open the console](#6-open-the-console) and select **Providers → Add provider**. If the connection lists models, select one and check **Enable the aliases right away** before Review and Save.
2. If you saved only the connection, select **Model catalog → Add model** and point the alias at a model on that connection. If the target requires a manual price, set it in the [Price book](/docs/features/pricing/). Saved providers and aliases take effect without a restart.
3. Open **Playground** or Home's **Test request**. Create a team and, when enforcement is enabled, use **Edit access policy** to grant the alias and inference scopes. Send a test request with your session, then [create a virtual key](#7-create-a-key-for-an-app) for the client call below.

Feature plans are optional during first setup. The team access policy grants the alias and route before you bind a plan. Once a binding exists, each team also needs the rights in its [feature plan](/docs/features/entitlements/#when-enforcement-starts).

With a valid key and the required scopes, the initial `GET /v1/models` returns `{"object":"list","data":[]}`. Inference returns `404 no_models_configured` with `X-Request-Id` and `traceparent` until an alias is configured. Those IDs identify the refusal in Request logs with `request_logs` enabled and in Traces with `span_store` enabled.

## 5. Make your first call

The example configuration (`config/gateway.yaml`) routes the model alias `chat-default` to `gpt-4o-mini` on OpenAI, and accepts the client key from step 3:

<!-- run: first-call -->
```bash
export TOKEN=$(cut -d= -f2- deploy/docker/client-token.env.local)
curl -s http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"model":"chat-default","messages":[{"role":"user","content":"Hello!"}]}'
```

**You should see:** an OpenAI Chat Completions object, with `"object":"chat.completion"` and the model's reply in `choices[0].message.content`.

**If it fails:** the gateway's own errors are a JSON object `{"error":{"code":...,"message":...}}`.

| Answer | Meaning | What to do |
| --- | --- | --- |
| `401` `unauthorized`, `Valid bearer key required` | The key is missing or not accepted | Check that `TOKEN` is set in this shell: `echo ${#TOKEN}` prints its length, not `0` |
| `403` `model_forbidden`, `Model is not allowed for this key` | The key may not call this alias (the client key of step 3 allows only `chat-default`) | Use `chat-default`, the alias of the example configuration |
| `404` `model_not_found`, `Unknown model` | The alias does not exist or is disabled | Check the spelling against `models` in `config/gateway.yaml` |
| `401` with `"code":"invalid_api_key"` | OpenAI refused the placeholder key | See the caution below |

:::caution[Placeholder key]
With the placeholder key, OpenAI refuses the call and the gateway passes its answer on: `401` with `{"error":{"message":"Incorrect API key provided: [redacted]. You can find your API key at https://platform.openai.com/account/api-keys.","type":"invalid_request_error","code":"invalid_api_key","param":null},"status":401}` (measured on 2026-11-29 with `sk-local-placeholder` and `gpt-4o-mini`; the gateway writes `[redacted]` where OpenAI echoes part of the key). Put your key in `OPENAI_API_KEY` in `deploy/docker/.env.local` and run the start command again, which recreates the gateway with it.
:::

Any OpenAI-compatible SDK works by changing the base URL:

```python
import os
from openai import OpenAI
client = OpenAI(base_url="http://localhost:8080/v1", api_key=os.environ["TOKEN"])
print(client.chat.completions.create(model="chat-default", messages=[{"role": "user", "content": "Hello!"}]).choices[0].message.content)
```

The Anthropic and Google SDKs work the same way; see [official SDKs](/docs/reference/sdk-compatibility/).

## 6. Open the console

The console is served by the gateway itself:

<!-- run: console -->
```bash
curl -s -o /dev/null -w "%{http_code}\n" http://localhost:8080/ui/
```

Then sign in. This command never prints the administrator token: it says where the console is and where the token lives, and offers to copy the token and open the console:

<!-- run: sign-in -->
```bash
python3 scripts/console-sign-in.py --target docker
```

**You should see:** `200` from the first command, then a box with the console's address and the file that holds the token, and two choices:

```text
+---------------------------------------------------------------+
| m7gtw is running                                              |
|                                                               |
| Console:      http://localhost:8080/ui/                       |
| Admin token:  deploy/docker/admin-token.env.local (mode 0600) |
+---------------------------------------------------------------+

  1) Copy the admin token to the clipboard
  2) Open the console in your browser
Choose 1/2, or press Enter to finish:
```

Type `1`, then `2`, and paste the token in the console's sign-in page. The copy hands the token to your clipboard tool on its input (`pbcopy`, `wl-copy`, `xclip`, `xsel` or `clip.exe`, the first one found), so it never appears on the screen, in the process list or in a log.

- **Over SSH, or without a clipboard tool,** the copy is not offered: the token is the value after `TOKEN=` in `deploy/docker/admin-token.env.local`. Over SSH the browser is not opened either: open the address from your own machine, through your SSH tunnel.
- **Without a terminal** (a script, CI, a pipe) the command prints the box and ends.

Until you create a named administrator, the console shows a warning: the shared admin token is meant for the first sign-in and for recovery ([turn off the shared token sign-in](/docs/features/console/#turn-off-the-shared-token-sign-in)).

**If it fails:**

- `404` with `feature_disabled` means the `ui` flag is off in the configuration you run; the example configuration turns it on.
- `deploy/docker/admin-token.env.local does not exist` means step 3 did not run in this directory: run it, then this command again.
- The shipped configuration locks a client address out of token sign-in for 15 minutes after 10 wrong tokens within 10 minutes (`admin.login_lockout`), the right token included. Copy the token again rather than retyping it.
- The page says **Set up your gateway.** instead of asking for a token: this gateway was started with `GATEWAY_SETUP_TOKEN` and no admin token. Follow [first administrator with a setup token](/docs/features/setup-token/).

In the console you:

- see the call you just made in **Logs → Requests**, with tokens, latency and the team;
- inspect collected spans in **Traces** and open **Alerts** to configure rule evaluation and delivery;
- filter **Request logs** by session ID and open the agent graph, or browse recognized coding-agent traffic in **Agent runs**;
- connect a provider and select its first aliases in [Providers](/docs/features/providers/#add-a-provider). The **Integrations** tab lists the ready-made presets;
- try models, A2A agents and MCP tools in the [**Playground**](/docs/features/playground/). The endpoint picker shows enabled routes with targets the selected team can use;
- follow usage and cost on the home page, **Usage**. To fill missing estimates after adding a price, see [Recalculate costs](/docs/features/usage-valuation/#recalculate-costs).

The [console guide](/docs/features/console/) describes every page.

## 7. Create a key for an app

1. In **Virtual keys**, create a key for the `platform` team, with the `chat-default` model and the chat route.
2. Store the value in your vault or in the app's secret store: it is shown **only once**.
3. Make the call from step 5 with it, putting the new value in `TOKEN` first. Under the new key, **Use it from an app** also gives the first call from curl, the OpenAI SDK, Claude Code or Codex with this gateway's address, the key and a model that serves each client's route filled in, for the clients the key's routes allow; the key is read from `GATEWAY_KEY`, never passed in a program's arguments.

**You should see:** the same chat completion as in step 5, and the call in **Logs → Requests** under the app's name.

**If it fails:** `403` `model_forbidden` means the key was created without `chat-default`; `401` `unauthorized` means `TOKEN` does not hold the new value ([step 5](#5-make-your-first-call)).

Expiry is optional: the key never expires unless you choose a date or a duration ([key lifecycle](/docs/features/key-policy/)).

## 8. Explore the API reference

The interactive API reference (Swagger UI) and the OpenAPI contract are served by the gateway too:

<!-- run: swagger -->
```bash
curl -s -o /dev/null -w "%{http_code}\n" http://localhost:8080/docs/swagger/
curl -s -o /dev/null -w "%{http_code}\n" http://localhost:8080/openapi.yaml
```

**You should see:** `200` twice. Then open **http://localhost:8080/docs/swagger/**.

**If it fails:** `404` with `feature_disabled` on the first address means the `ui` or `docs_site` flag is off; the Swagger UI needs both.

This documentation site is published apart from the gateway; see [where the documentation site lives](/docs/operate/deployment-modes/#documentation-site).

## 9. Look after it

The commands you will use day to day:

<!-- run: status -->
```bash
docker compose --env-file deploy/docker/.env.local -f deploy/docker/compose.yaml ps
```

<!-- run: logs -->
```bash
docker compose --env-file deploy/docker/.env.local -f deploy/docker/compose.yaml logs --tail 20 gateway
```

**You should see:** `ps` lists the `gateway` and `db` services, with the gateway `healthy`. `logs` prints JSON lines, each with a `"level"` field.

The gateway logs one JSON object per line and never logs prompts, responses or credentials; add `-f` to follow them.

Check a configuration change before you restart with it:

<!-- run: validate -->
```bash
docker compose --env-file deploy/docker/.env.local -f deploy/docker/compose.yaml exec gateway /gateway validate
```

**You should see:** `configuration valid`.

**If it fails:** it prints the problem, such as `invalid configuration: ...`, and exits 1. Fix the YAML or the variable it names and validate again before restarting.

Back up the database, above all before an upgrade:

<!-- run: backup -->
```bash
docker compose --env-file deploy/docker/.env.local -f deploy/docker/compose.yaml exec -T db pg_dump -U gateway gateway > gateway-backup.sql
```

**You should see:** no output, and a `gateway-backup.sql` file whose first lines say `PostgreSQL database dump`. To verify, `head -5 gateway-backup.sql`.

Keep `deploy/docker/.env.local` with the backup: without its `GATEWAY_PROVIDER_ENCRYPTION_KEY`, the provider credentials stored in the database cannot be opened.

## 10. Shut it down

<!-- run: down -->
```bash
docker compose --env-file deploy/docker/.env.local -f deploy/docker/compose.yaml down
```

`down` keeps the database volume: the next start finds your keys, providers and logs.

**You should see:** no container left for the project, while `docker volume ls` still lists `m7gtw_gateway_db`.

To delete everything, data included:

<!-- run: down-volumes -->
```bash
docker compose --env-file deploy/docker/.env.local -f deploy/docker/compose.yaml down -v
```

**You should see:** neither the containers nor the `m7gtw_gateway_db` volume nor the project's network left.

`down -v` cannot be undone; never use it as a rollback.

## Local Kubernetes with Terraform

**In short:** download one folder, run `terraform init` and `terraform apply`, and the gateway runs on the Kubernetes cluster on your machine, with its PostgreSQL, its console and a client key ready. When `apply` ends, the console already answers at `http://localhost:8080/ui/`. Use it instead of steps 1 to 10 when you would rather run Kubernetes than Compose.

The folder is a Terraform module. It generates the console tokens, a client key and the database password, writes them into the Secret the Helm chart reads, and installs the chart with its bundled PostgreSQL and every shipped default, feature flags included. Then it starts a `kubectl port-forward` from your machine to the gateway and keeps it running. The commands of this section run inside the downloaded folder, not from the source tree.

### What you need for Kubernetes

| Need | Check it with | Note |
| --- | --- | --- |
| macOS or Linux | | On Windows the background port-forward does not run: see [reach the gateway](#reach-the-gateway) |
| Terraform 1.5 or later | `terraform version` | Helm is not needed: Terraform installs the chart itself |
| kubectl | `kubectl version --client` | It runs the port-forward that makes the URLs answer |
| curl and ps | `curl --version`, `ps -p $$` | Shipped with macOS and most Linux systems; the port-forward script checks the port and its processes with them |
| A local cluster: minikube, k3s, k3d, kind, or the Kubernetes of Docker Desktop or OrbStack | `kubectl get nodes` lists a `Ready` node | It must be the current context of `~/.kube/config`, or see the variables below |
| Port 8080 free on your machine | `curl localhost:8080` fails with `Failed to connect` | Another port: `-var local_port=8081` |
| About 1 GiB of memory and 2 GiB of disk free in the cluster | | For the gateway and its PostgreSQL |
| An OpenAI API key (optional) | | Without it everything but the call to OpenAI works |

### Step 1: download the folder

<!-- no-run: needs a local Kubernetes cluster; scripts/check-terraform-local.py proves this section in k3d -->
```bash
curl -fLO https://m7gtw.com/docs/downloads/m7gtw-terraform-local.zip
unzip m7gtw-terraform-local.zip
cd m7gtw-terraform-local
```

**Expected:** the folder holds `main.tf`, `expose.tf`, `variables.tf`, `outputs.tf`, `versions.tf`, `port-forward.sh`, `.terraform.lock.hcl`, a `.gitignore` that keeps the state out of Git, and a `README.md`. They are the files of `deploy/terraform/local/` in the source ([download](https://m7gtw.com/docs/downloads/m7gtw-terraform-local.zip)).

### Step 2: install the gateway

The OpenAI key is optional. Terraform reads it from the environment and keeps it only in the Secret and in its state.

<!-- no-run: needs a local Kubernetes cluster; scripts/check-terraform-local.py proves this section in k3d -->
```bash
export TF_VAR_openai_api_key=sk-...   # optional
terraform init
terraform apply
```

`apply` shows the plan and asks for `yes`. Then it:

1. creates the namespace, the Secret and the Helm release, and waits until every Pod is ready;
2. starts `kubectl port-forward` from port 8080 on your machine to the gateway Service, in the background;
3. waits until the gateway answers `/health/ready` through it, so the URLs work when it ends.

**Expected:** a line `m7gtw port-forward: the gateway answers at http://localhost:8080`, then `Apply complete! Resources: 11 added, 0 changed, 0 destroyed.` It took about 30 seconds on the validation machine with the images already in the cluster; the first time, the cluster also pulls them.

What it created:

- the namespace `m7gtw`;
- the Secret `gateway-secrets`, with the same keys as `scripts/bootstrap-local-secrets.py --target kubernetes`;
- the Helm release `gateway`: the image `ghcr.io/m7gtw/gateway:0.1.9`, the chart `oci://ghcr.io/m7gtw/charts/gateway` 0.1.9, the Deployment and Service `gateway-gateway`, and the PostgreSQL `gateway-postgres` with a 2 GiB volume. The chart's example OpenTelemetry Collector runs only with `-var collector=true`;
- the port-forward, `terraform_data.port_forward`: its PID files and log are in `.port-forward/` in the folder.

The Terraform state, `terraform.tfstate` in the folder, holds the tokens and the database password. Keep it as private as the tokens.

### Step 3: open the console

The URLs are outputs:

<!-- no-run: needs a local Kubernetes cluster; scripts/check-terraform-local.py proves this section in k3d -->
```bash
terraform output console_url
terraform output api_base_url
```

**Expected:** `"http://localhost:8080/ui/"` and `"http://localhost:8080/v1"`.

Terraform keeps the administrator token out of the plan and of the `apply` output. Copy it to the clipboard without printing it:

<!-- no-run: needs a local Kubernetes cluster; scripts/check-terraform-local.py proves this section in k3d -->
```bash
eval "$(terraform output -raw admin_token_copy_command)"
```

Then open **http://localhost:8080/ui/** and paste it. The line pipes `terraform output -raw admin_token` into the first clipboard tool found (`pbcopy`, `wl-copy`, `xclip`, `xsel` or `clip.exe`), so the token never shows on the screen or in the process list.

- Terraform runs its steps without a terminal, so `apply` cannot offer the copy itself as the Compose path does; this line is that step.
- Over SSH, without a clipboard tool, or when `terraform output` reads an empty token, the line copies nothing and says why; in another folder, or with a state from before this output, `terraform output` itself names the problem: read the token with `terraform output -raw admin_token`.
- On Windows PowerShell, `terraform output -raw admin_token | Set-Clipboard` does the same.

`terraform output -raw viewer_token` gives the read-only sign-in. `terraform output next_steps` repeats steps 3 and 4.

### Step 4: make your first call

The same call as step 5, through `api_base_url`, with the client key Terraform made:

<!-- no-run: needs a local Kubernetes cluster; scripts/check-terraform-local.py proves this section in k3d -->
```bash
curl -s http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer $(terraform output -raw client_token)" \
  -H "Content-Type: application/json" \
  -d '{"model":"chat-default","messages":[{"role":"user","content":"Hello!"}]}'
```

**Expected:** an OpenAI Chat Completions object. Without an OpenAI key, OpenAI refuses the call and the gateway answers with an error instead.

### Step 5: remove everything

<!-- no-run: needs a local Kubernetes cluster; scripts/check-terraform-local.py proves this section in k3d -->
```bash
terraform destroy
```

**Expected:** `m7gtw port-forward: stopped the forward of local port 8080`, then `Destroy complete! Resources: 11 destroyed.` Port 8080 is free again. The release, the Secret and the namespace are gone, and with the namespace the database volume and its data. It cannot be undone.

### Reach the gateway

**In short:** keep the default, `expose = "port-forward"`: it works the same on every local cluster. The other modes need one step that depends on the cluster.

`expose` sets how your machine reaches the gateway. Set it with `-var expose=<mode>` or in `terraform.tfvars`. Changing it with `terraform apply` removes the old mode's forward or Service.

| `expose` | What `apply` does | When the URLs answer |
| --- | --- | --- |
| `port-forward` (default) | Starts `kubectl port-forward` on `local_port` (8080) in the background and keeps it running | When `apply` ends |
| `nodeport` | Creates the Service `gateway-gateway-nodeport` on the node port `node_port` (30080) | After the cluster's step below |
| `loadbalancer` | Creates the Service `gateway-gateway-loadbalancer` on `load_balancer_port` (8080) | After the cluster's step below |
| `none` | Nothing | After you run, in a terminal of its own, the command `terraform output -raw port_forward_command` prints |

With `nodeport` and `loadbalancer` the module reads the first node to tell which cluster it is (the `local_cluster` output), and prints the matching URLs and step in `next_steps`:

| Cluster | `nodeport` step and URL | `loadbalancer` step and URL |
| --- | --- | --- |
| k3d | Create the cluster with the port: `k3d cluster create <name> -p "30080:30080@server:0"`. Then `http://localhost:30080` | Create the cluster with the port: `k3d cluster create <name> -p "8080:8080@loadbalancer"`. Then `http://localhost:8080` |
| kind | Create the cluster from a config whose control-plane node has `extraPortMappings: [{containerPort: 30080, hostPort: 30080}]`. Then `http://localhost:30080` | kind has no load balancer: run [cloud-provider-kind](https://github.com/kubernetes-sigs/cloud-provider-kind), then use the `EXTERNAL-IP` of `kubectl -n m7gtw get svc gateway-gateway-loadbalancer` |
| minikube | `http://<minikube ip>:30080`. With the docker driver on macOS or Windows that address is not reachable: use the URL `minikube service gateway-gateway-nodeport -n m7gtw --url` prints | Keep `minikube tunnel` running in a terminal of its own, then use the `EXTERNAL-IP` of `kubectl -n m7gtw get svc gateway-gateway-loadbalancer` |
| k3s | `http://<node address>:30080`, or `http://localhost:30080` on the node | `http://<node address>:8080`, answered by ServiceLB, built into k3s |
| Docker Desktop, OrbStack | `http://localhost:30080` | `http://localhost:8080` |

A k3d or kind port mapping is fixed when the cluster is created: for an existing cluster without it, keep `port-forward`. The k3d rows are validated by `scripts/check-terraform-local.py`; the others follow each cluster's documentation.

On Windows, use `expose = "none"`: the background port-forward needs a POSIX shell, and with the default, `plan` stops with `The managed port-forward needs a POSIX shell`. Print the command, then run it in a terminal of its own and keep that terminal open:

<!-- no-run: needs a local Kubernetes cluster; scripts/check-terraform-local.py proves this section in k3d -->
```bash
terraform apply -var expose=none
terraform output -raw port_forward_command
```

### Restart the port-forward

**In short:** run `terraform apply`. It sees a forward that stopped and starts it again.

The forward is a loop in `port-forward.sh` that starts `kubectl port-forward` again whenever it exits, which happens each time the gateway Pod is replaced (a `rollout restart`, an upgrade). It stops for good only when:

- the machine reboots;
- you kill it or delete the folder;
- kubectl keeps failing: ten exits in a row within 30 seconds of starting, such as a cluster that is gone.

It keeps the kubeconfig context it started with. With `kube_context` empty, switching `kubectl config use-context` makes the next apply install into the new context and restart the forward there, never in between.

At every plan, Terraform asks the script whether the forward of this folder still runs and answers. When it does not, the plan shows `terraform_data.port_forward[0] must be replaced`, and the apply starts it again:

<!-- no-run: needs a local Kubernetes cluster; scripts/check-terraform-local.py proves this section in k3d -->
```bash
terraform apply
```

**Expected:** `Apply complete! Resources: 1 added, 0 changed, 1 destroyed.`, after the line `the gateway answers at http://localhost:8080`. When the forward runs, `apply` changes nothing.

To restart it on purpose, `terraform apply -replace='terraform_data.port_forward[0]'`. Its log is `.port-forward/log` in the folder. The script keeps the PIDs in `.port-forward/` and checks each process's command line before it stops one, so a PID file left by a reboot never stops another program.

### Build your own image

The defaults pull the image and the chart that each release publishes to `ghcr.io/m7gtw`. To run a build of your own instead (an unreleased change, or a cluster that cannot reach the registry), `apply` must not pull them. Build the image from a checkout of the source ([step 1](#1-get-the-deployment-files)) and load it into the cluster. Run the build in the checkout's root, then the one line for your cluster:

<!-- no-run: needs a local Kubernetes cluster; scripts/check-terraform-local.py --prerelease proves these steps in k3d -->
```bash
scripts/build-image.sh gateway:local
k3d image import gateway:local -c <cluster>               # k3d
minikube image load gateway:local                         # minikube
kind load docker-image gateway:local --name <cluster>     # kind
docker save gateway:local | sudo k3s ctr images import -  # k3s
```

OrbStack and the kubeadm cluster of Docker Desktop already see the images Docker builds: skip the load. Then, in the downloaded folder, point the variables at the image and at the checkout's chart folder (`<checkout>` is the checkout's absolute path):

<!-- no-run: needs a local Kubernetes cluster; scripts/check-terraform-local.py --prerelease proves these steps in k3d -->
```bash
terraform apply -var image_repository=gateway -var image_tag=local \
  -var chart_repository= -var chart=<checkout>/deploy/helm/gateway
```

Pass the same four variables to `terraform destroy`.

### Variables

Every variable has a default, so `terraform apply` alone installs a working gateway. Set one with `-var name=value`, in a `terraform.tfvars` file, or as `TF_VAR_name` in the environment.

| Variable | Default | Effect |
| --- | --- | --- |
| `kubeconfig_path` | `~/.kube/config` | One kubeconfig file. Terraform does not read `KUBECONFIG`: pass its file here (one path, not a `:` list) |
| `kube_context` | `""` | The context to install into; empty is the file's current context |
| `namespace` | `m7gtw` | Namespace of the gateway, its PostgreSQL and its Secret |
| `create_namespace` | `true` | `false` uses an existing namespace; `destroy` then leaves it and the database volume in place |
| `release_name` | `gateway` | Helm release name; the Deployment and Service are `<release_name>-gateway` |
| `image_repository` | `ghcr.io/m7gtw/gateway` | Gateway image |
| `image_tag` | `0.1.9` | Image tag, the release version |
| `image_digest` | `""` | `sha256:...` from [RELEASED.md](https://github.com/m7gtw/gateway/blob/main/RELEASED.md); when set, it wins over the tag |
| `chart_repository` | `oci://ghcr.io/m7gtw/charts` | Chart repository; empty makes `chart` a local folder |
| `chart` | `gateway` | Chart name, or the path of a local chart folder |
| `chart_version` | `0.1.9` | Chart version; ignored for a local folder |
| `secret_name` | `gateway-secrets` | Name of the Secret the module writes and the chart reads |
| `openai_api_key` | `""` | Sensitive; set it as `TF_VAR_openai_api_key`. Empty writes a placeholder |
| `expose` | `port-forward` | How your machine reaches the gateway: `port-forward`, `nodeport`, `loadbalancer` or `none` ([reach the gateway](#reach-the-gateway)) |
| `local_port` | `8080` | Port on your machine of the port-forward, and of the printed `port_forward_command` |
| `port_forward_timeout_seconds` | `60` | How long `apply` waits for `/health/ready` through the forward before it fails |
| `node_port` | `30080` | With `expose = "nodeport"`: the node port, 30000 to 32767; fixed, so a k3d or kind mapping can name it before the install |
| `load_balancer_port` | `8080` | With `expose = "loadbalancer"`: the port of the LoadBalancer Service |
| `service_port` | `8080` | Port of the gateway Service inside the cluster |
| `helm_timeout_seconds` | `600` | How long `apply` waits for the Pods before it rolls the install back |
| `extra_values` | `[]` | More chart values as YAML documents, such as `[file("my-values.yaml")]`, applied after the module's own. The module sets `image.*`, `gateway.existingSecret` and `service.type`/`service.port`, and its URL and printed commands assume the default names: leave `nameOverride`, `fullnameOverride` and `database.bundled.*` names alone. Other values of [installing with Helm](/docs/operate/operations/#installing-with-helm) work |

The outputs are `console_url`, `api_base_url`, `next_steps`, `admin_token_copy_command`, `port_forward_command`, `expose`, `local_cluster` (with `nodeport` or `loadbalancer`), `namespace`, and the sensitive `admin_token`, `viewer_token` and `client_token`.

### Common failures

| What you see | Why | What to do |
| --- | --- | --- |
| `Error creating namespace` with `connection refused`, or `'config_path' refers to an invalid path` | No running cluster in the current context, or no kubeconfig file there | `kubectl get nodes`; set `kubeconfig_path` or `kube_context` |
| `namespaces "m7gtw" already exists` | The namespace was made by hand or by an earlier Helm install | Pick another `namespace`, or keep it with `create_namespace=false` |
| `apply` waits up to `helm_timeout_seconds` (10 minutes), then fails and rolls the install back; the Pod shows `ImagePullBackOff` | The image cannot be pulled: the tag is not a published version, or a local build was not loaded into the cluster | Follow [build your own image](#build-your-own-image); `kubectl -n m7gtw describe pod` names the image |
| `Unable to locate chart oci://ghcr.io/m7gtw/charts/gateway`, before anything is created | The chart version is not a published release (each release pushes it beside the image), or the machine is offline | The same local-build steps, with `chart_repository=` and the checkout's chart folder |
| `local port 8080 is already in use on this machine` | Something else listens on port 8080 | Stop it, or use another port: `terraform apply -var local_port=8081`, then `http://localhost:8081` |
| `kubectl is not on PATH` (or `curl`, or `ps`) | The port-forward needs them | [Install kubectl](https://kubernetes.io/docs/tasks/tools/) (or the missing tool) and run `terraform apply` again, or use `expose=none` |
| `the gateway did not answer on http://127.0.0.1:8080/health/ready within 60 s` | The forward started but the gateway did not answer through it | The last lines of `.port-forward/log` are printed above it; check `kubectl -n m7gtw get pods`, then `terraform apply` again |
| The console stopped answering after a reboot, or after the forward was killed | The background forward does not survive them | `terraform apply`: it starts the forward again ([restart the port-forward](#restart-the-port-forward)) |
| On Windows, `The managed port-forward needs a POSIX shell` | The background forward needs a POSIX shell | `terraform apply -var expose=none`, then run the command `terraform output -raw port_forward_command` prints |
| With `nodeport` or `loadbalancer`, the URL does not answer | The cluster needs its step: a k3d or kind port mapping, `minikube tunnel` | `terraform output next_steps` gives the step for the detected cluster ([reach the gateway](#reach-the-gateway)) |
| The first call answers an OpenAI error | No key, or a wrong one | `export TF_VAR_openai_api_key=sk-...`, `terraform apply`, then `kubectl -n m7gtw rollout restart deployment/gateway-gateway` (with the `--kubeconfig`, and the `--context` when you set one, of the printed command): the gateway reads the Secret when it starts, and the forward reconnects by itself |
| `apply` after `create_namespace=false` and a `destroy` starts a database that refuses its password | The old volume stayed with the old password; `apply` made a new one | Delete the claim (`kubectl -n <namespace> delete pvc data-gateway-postgres-0`) before `apply`, which deletes its data |

## Choose your deploy

The same gateway, configuration format and console run in every mode; what changes is how the configuration, the secrets and PostgreSQL reach it.

| Mode | When | Start here |
| --- | --- | --- |
| **Docker Compose** | one machine, evaluation, a small team | this page; [Docker Compose](/docs/operate/deployment-modes/#docker-compose) for the variables |
| **Compose with your own infrastructure** | the gateway in a container, your PostgreSQL and Collector | [external infrastructure](/docs/operate/deployment-modes/#external-infrastructure) |
| **Local Kubernetes with Terraform** | minikube, k3s, k3d, kind or Docker Desktop on your machine, in three commands | [local Kubernetes with Terraform](#local-kubernetes-with-terraform) |
| **Helm** | Kubernetes, with values, a bundled or external PostgreSQL, Ingress and ServiceMonitor | [installing with Helm](/docs/operate/operations/#installing-with-helm) |
| **Kustomize** | Kubernetes from plain manifests and your overlays | [installing with Kustomize](/docs/operate/operations/#installing-with-kustomize) |
| **Native binary** | a VM or a host without containers; no Node or Docker needed. Each release attaches it for Linux, macOS and Windows, signed | [install from a release binary](/docs/start/install-binary/); [binary and NPX](/docs/operate/deployment-modes/#binary-and-npx) to build it yourself; [CLI](/docs/reference/cli/) |
| **NPX** | the same binary, launched through Node | [binary and NPX](/docs/operate/deployment-modes/#binary-and-npx) |
| **Offline bundle** | an environment without internet access | [offline bundle](/docs/operate/offline-bundle/) |
| **A hosted platform** | the published image on Render, Railway, DigitalOcean App Platform or similar, with the platform's PostgreSQL | set `GATEWAY_SETUP_TOKEN` to a generated secret and create the first administrator in the console: [setup token](/docs/features/setup-token/) |

Every mode needs a PostgreSQL. Compose, the Helm chart, the Kustomization and the offline bundle bring one; the binary and NPX use yours ([managed PostgreSQL](/docs/operate/managed-postgres/)).

Before production, read [security and trust](/docs/security/trust/) and [operations](/docs/operate/operations/). On Kubernetes, then follow [run on Kubernetes in production](/docs/operate/kubernetes-production/), from several zones to several regions.

## Tips

### Ports

- The gateway listens on `127.0.0.1:8080` only, so nothing outside your machine reaches it. `GATEWAY_PORT=9090` before the start command moves it to another port.
- To reach it from other machines, publish it on every interface with `GATEWAY_BIND_ADDRESS=0.0.0.0` before the start command (or one address of the machine, such as `GATEWAY_BIND_ADDRESS=192.0.2.10`). Do it only once a named administrator exists and shared-token sign-in is off ([turn off the shared token sign-in](/docs/features/console/#turn-off-the-shared-token-sign-in)), behind HTTPS ([hardening](/docs/security/hardening/)): until then, anyone who reaches the port can try the admin token.
- PostgreSQL publishes no port to the host.
- Behind a reverse proxy or on another machine, serve HTTPS at the edge and set `admin.allow_insecure_http: false` ([hardening](/docs/security/hardening/)).

### Health checks

- `GET /health/live` answers `200` while the process runs.
- `GET /health/ready` answers `200` once the configuration is loaded and the server is up (the port opens only after the database is reached and migrated), and `503` as soon as the replica starts shutting down.
- The Helm chart's probes use the same two paths.
- The image's own health check is `/gateway healthcheck` (no shell in the image); Compose runs it every 10 seconds ([healthcheck](/docs/reference/cli/#healthcheck)).
- `docker compose ... ps` shows `healthy` once the check passes. A gateway stuck in `starting` or restarting usually names its problem in the first lines of its logs, such as a missing variable.

### Logs and telemetry

- Logs go to stdout as JSON. Nothing is exported until you turn on the OTLP flags and name your receiver: an OpenTelemetry Collector, Vector or any OTLP endpoint. Prometheus scrapes `/metrics`. To see the data flow first, `--profile collector` starts an example Collector ([send telemetry to your collector](/docs/features/observability/#send-telemetry-to-your-collector)).
- Every answer carries `X-Request-Id`; give it to whoever reads the logs, and find the call in **Logs → Requests**.

### Your configuration

- `config/gateway.yaml` is mounted read-only into the container. To use your own, copy it and point `GATEWAY_CONFIG_FILE` at the copy (an absolute path) before the start command; run the start command again to apply a change.
- Many settings can also change from the console without a restart; [what to configure where](/docs/reference/configuration-parity/) says which, and which need one.
- Secrets never go in the YAML: the YAML names the variable (`api_key_env: OPENAI_API_KEY`) and `.env.local` or your secret store holds the value.

### Upgrades

1. Read the [changelog](https://github.com/m7gtw/gateway/blob/main/CHANGELOG.md) of the new version, and its release story in the [blog's release category](https://m7gtw.com/blog/category/release/) when it has one.
2. Back up the database ([step 9](#9-look-after-it)).
3. Check out the new version's files, set `GATEWAY_IMAGE` to its image and pull it (or build it), then run the start command again: Compose recreates the gateway, which applies the new migrations on start.

<!-- no-run: needs a newer version than the one running -->
```bash
export GATEWAY_IMAGE=ghcr.io/m7gtw/gateway:<new version>
docker pull "$GATEWAY_IMAGE"
docker compose --env-file deploy/docker/.env.local -f deploy/docker/compose.yaml up --no-build -d --wait
```

A rollback does not undo migrations: going back means restoring the backup taken before the upgrade ([upgrading and rolling back](/docs/operate/operations/#upgrading-and-rolling-back)).

### Where the parameters are documented

- [Parameter registry](/docs/reference/parameter-registry/): every setting, with its default, bounds, YAML key, environment variable and console place.
- [What to configure where](/docs/reference/configuration-parity/): the YAML, the API and the console, and which one wins.
- [Inference flags](/docs/reference/inference-flags/) and [edition defaults](/docs/operate/edition-defaults/): the feature flags and their defaults.
- [CLI](/docs/reference/cli/): the commands and the process variables (`GATEWAY_CONFIG`, `GATEWAY_DATABASE_URL`, ...).
- [Deployment modes](/docs/operate/deployment-modes/): the variables of each mode (`GATEWAY_IMAGE`, `GATEWAY_PORT`, `GATEWAY_BIND_ADDRESS`, `GATEWAY_CONFIG_FILE`, `GATEWAY_ENV_FILE`).

## Next steps

The shipped profile enables [guardrails and Compliance](/docs/features/guardrails/), the [Prompt registry](/docs/features/prompt-registry/) and [Vector stores](/docs/features/vector-stores/). Add guardrails, publish a prompt revision or create a vector store to start using them.

To call tools with a gateway key, [enable MCP execution, register a server and grant tools to the key’s team](/docs/features/mcp-execution/#from-the-console).

- [Concepts](/docs/start/concepts/): providers, models, keys, teams and flags.
- [Providers and models](/docs/features/feature-providers/): connect other providers and create aliases.
- [Access and governance](/docs/features/feature-access/): teams, roles, SSO and budgets.
- [Security and trust](/docs/security/trust/): before you go to production.
