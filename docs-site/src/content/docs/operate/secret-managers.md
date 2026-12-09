---
title: "Secret managers"
description: "The gateway reads every credential by name: database URL, token hashes, session and encryption keys, provider keys. By default the name is an environment var..."
---

The gateway reads every credential by name: database URL, token hashes, session and encryption keys, provider keys. By default the name is an environment variable. A secret manager lets those values live in your vault instead, so the gateway's own environment holds only the credential it uses to reach the vault.

Each credential is resolved in this order:

1. **The environment variable itself.**
2. **`<NAME>_FILE`:** a mounted file, with the [`secret_files` flag](#secret_files-flag). This covers Kubernetes and Docker secrets and the Vault Agent.
3. **The secret manager:** with the [`secret_manager` flag](#secret_manager-flag), for the names in `secret_manager.names`.

## Feature flags

Both flags are read at startup only: changing either needs a restart, and neither can be changed from the console or the feature API.

### `secret_files` flag

| Field | Value |
| --- | --- |
| What it does | Reads a credential environment variable that is empty from the file named by `<NAME>_FILE` (Kubernetes and Docker secrets, Vault Agent, CSI) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | For an empty `<NAME>`, the gateway reads the file `<NAME>_FILE` names, at most 64 KiB, drops one trailing line ending and re-reads it every 10 seconds. A declared file is the operator's choice: that name is not asked of the secret manager |
| When off | `<NAME>_FILE` is ignored: the credential comes from the environment variable or, with `secret_manager`, from the manager |
| Requires | Nothing else |
| Change it | Restart only (startup flag) |

```yaml
features:
  secret_files: true
```

### `secret_manager` flag

| Field | Value |
| --- | --- |
| What it does | Reads a credential whose environment variable and `<NAME>_FILE` are both empty from HashiCorp Vault (KV v2), CyberArk Conjur, AWS Secrets Manager, Google Secret Manager or Azure Key Vault, by name, refreshed in the background |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | The `secret_manager` block is validated at startup. Values stay in the process's memory only; the first read of a name waits for the manager, later reads use the cached value, refreshed after `refresh_seconds` (default 300), and the last good value survives an outage ([behavior](#behavior)) |
| When off | The `secret_manager` block is not used. `GET /api/v1/admin/secret-manager` and its refresh route answer `404 feature_disabled` (`Secret manager is disabled`) |
| Requires | A valid `secret_manager` block ([parameters](#parameters-for-every-kind)) and the manager's own login material in the environment |
| Change it | Restart only (startup flag) |

```yaml
features:
  secret_manager: true
```

## Supported managers

The `secret_manager` block picks its store with `kind`:

| `kind` | Store | Gateway credential |
| --- | --- | --- |
| `hashicorp_vault` | KV v2 | `auth: approle` (`role_id_env`, `secret_id_env`) or `auth: token` (`token_env`) |
| `cyberark_conjur` | Conjur variables | `account`, `login`, `api_key_env` |
| `aws_secrets_manager` | AWS Secrets Manager (`region` required) | `credential` (see below), or `profile` |
| `gcp_secret_manager` | Google Secret Manager (`project` required) | `credential` (see below) |
| `azure_key_vault` | Azure Key Vault (`address` is `https://<name>.vault.azure.net`) | `credential` (see below) |

### Parameters for every kind

All keys sit in the `secret_manager` block of the behavior YAML and are read at startup.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `secret_manager.kind` | required | `hashicorp_vault`, `cyberark_conjur`, `aws_secrets_manager`, `gcp_secret_manager`, `azure_key_vault` | Picks the store |
| `secret_manager.address` | required for Vault, Conjur and Azure; AWS and Google derive their endpoint | A bare `https://` origin (no path, query, fragment or user); `http://` only to a loopback address with `allow_insecure_http` | The store's address. For AWS and Google it overrides the derived endpoint (a VPC endpoint, or a local stand-in for tests) |
| `secret_manager.ca_file` | system roots | Path of a PEM file | The CA that signed the store's certificate |
| `secret_manager.allow_insecure_http` | `false` | `true`, `false` | Allows `http://` to a loopback address, for local testing only |
| `secret_manager.names` | empty: every name the gateway asks for | Environment variable names (a letter or `_`, then letters, digits or `_`, up to 128 characters) | When set, only these names and the keys of `paths` are read from the manager; any other name keeps coming from the environment |
| `secret_manager.paths` | empty | Map of name to `path#field` ([several values in one secret](#several-values-in-one-secret)) | Places a name at its own path instead of `path_prefix/<NAME>` |
| `secret_manager.path_prefix` | empty | Slash-separated letters, digits, dot, dash or underscore; one segment for Google and Azure | Folder where each name is a secret |
| `secret_manager.field` | `key` in Vault; empty in the cloud stores (the whole value) | A plain field name | The field of the secret that holds the value: a key of the Vault data, or of a JSON secret in AWS, Google and Azure |
| `secret_manager.refresh_seconds` | `300` | `10`–`86400` | How often each name is read again |

The manager's own login material (`role_id_env`, `secret_id_env`, `token_env`, `api_key_env`) is always read from the environment: a manager cannot hold the key that opens it.

### CyberArk Conjur parameters

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `secret_manager.account` | required | A name without `/`, `?` or `#` | The Conjur account (organization) the variables belong to |
| `secret_manager.login` | required | A Conjur host or user identity, such as `host/gateway` | The identity the gateway authenticates as |
| `secret_manager.api_key_env` | required | An environment variable name | Variable holding that identity's Conjur API key |

### Cloud store parameters

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `secret_manager.region` | required for `aws_secrets_manager` | An AWS region, for example `us-east-1` | AWS region of the Secrets Manager store |
| `secret_manager.profile` | empty | A plain AWS profile name | AWS shared-configuration profile the gateway's identity comes from, instead of `credential` |
| `secret_manager.project` | required for `gcp_secret_manager` | A Google Cloud project ID (6–30 lowercase letters, digits or dashes, starting with a letter) | Google Cloud project of the Secret Manager store |
| `secret_manager.credential` | empty, which is `auto` | `auto`, `env`, `web_identity`, `container`, `cli`, `client_secret`, `workload_identity`, `managed_identity` | Where the gateway's own cloud identity comes from |

For the three cloud stores, `credential` picks where the gateway's own identity comes from: `auto` (the default chain) or one named source. That identity is never read from the store itself. `field` picks one key from a JSON secret.

## HashiCorp Vault

This example was run end to end on 2026-11-07 with the Quickstart stack and Vault 2.2.1, with TLS and AppRole:

```yaml
features:
  secret_manager: true
secret_manager:
  kind: hashicorp_vault
  address: https://vault:8200            # https; http only on loopback with allow_insecure_http
  ca_file: /var/run/gateway/vault-ca.pem # your private CA, if Vault's certificate is not public
  auth: approle
  role_id_env: VAULT_ROLE_ID
  secret_id_env: VAULT_SECRET_ID
  mount: secret                          # the KV v2 mount (default secret)
  path_prefix: gateway                   # read secret/data/gateway/<NAME>
  field: key                             # the field holding the value (default key)
  refresh_seconds: 60                    # 10 to 86400
  names: [GATEWAY_DATABASE_URL, GATEWAY_UI_ADMIN_SHA256, GATEWAY_UI_VIEWER_SHA256, GATEWAY_UI_SESSION_KEY,
          GATEWAY_PROVIDER_ENCRYPTION_KEY, GATEWAY_CLIENT_KEY_SHA256, OPENAI_API_KEY]
```

### Vault parameters

These keys apply to `kind: hashicorp_vault`, next to the [parameters for every kind](#parameters-for-every-kind).

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `secret_manager.address` | required | A bare `https://` origin | Vault's address; HTTPS |
| `secret_manager.auth` | required | `approle`, `token` | How the gateway logs in to Vault |
| `secret_manager.role_id_env` | required with `approle` | An environment variable name | Variable holding the AppRole role ID |
| `secret_manager.secret_id_env` | required with `approle` | An environment variable name | Variable holding the AppRole secret ID |
| `secret_manager.approle_mount` | `approle` | One plain path segment | Mount path of the AppRole auth method |
| `secret_manager.token_env` | required with `token` | An environment variable name | Variable holding a Vault token, for `auth: token` |
| `secret_manager.mount` | `secret` | One plain path segment | The KV v2 mount |
| `secret_manager.namespace` | empty | A plain path | Vault Enterprise namespace the reads and the login go to |
| `secret_manager.path_prefix` | empty | A plain path | Folder under the mount where each name is a secret |
| `secret_manager.field` | `key` | A plain field name | Field of the secret that holds the value |
| `secret_manager.refresh_seconds` | `300` | `10`–`86400` | How often each name is read again |
| `secret_manager.names` | empty: every name the gateway asks for | Environment variable names | The variable names the manager supplies; any other name keeps coming from the environment |

### Set up Vault and the gateway

Store one secret per name, with the value in `key`, and give the AppRole a read-only policy on that path.

1. Store each credential, with the value read from stdin, never on the command line:

   ```sh
   vault kv put -mount=secret gateway/OPENAI_API_KEY key=-
   ```

2. Write a read-only policy on the gateway's path and an AppRole that uses it:

   ```sh
   printf 'path "secret/data/gateway/*" { capabilities = ["read"] }' | vault policy write gateway-read -
   vault auth enable approle
   vault write auth/approle/role/gateway token_policies=gateway-read token_ttl=10m
   ```

3. Read the role ID and create a secret ID:

   ```sh
   vault read -field=role_id auth/approle/role/gateway/role-id
   vault write -f -field=secret_id auth/approle/role/gateway/secret-id
   ```

   Each command prints only the value asked for.

4. Put only `VAULT_ROLE_ID` and `VAULT_SECRET_ID` in the gateway's environment, in the Compose env file or the Kubernetes Secret. With Compose, mount the CA next to the configuration; with Helm, use `gateway.existingTrustSecret`, which mounts files at `/var/run/gateway/trust`.

5. Turn on `secret_manager` with the YAML above and start the gateway.

   You should see: the gateway starts and serves. **Settings & sources → Secret manager**, or `GET /api/v1/admin/secret-manager`, lists each name the gateway asked for with `resolved: true` and its `fetched_at` time, never a value.

   If it fails: the gateway does not start, and the error names the store and each name it could not read, for example `secret manager hashicorp_vault at https://vault:8200 could not provide GATEWAY_UI_ADMIN_SHA256 (timeout)`.

   - `denied`: the AppRole's policy does not cover the path.
   - `not_found`: the secret is not at `<mount>/<path_prefix>/<NAME>`, or its value is not in `field`.
   - `timeout` or `unreachable`: check `address` and the network path to Vault.
   - A configuration error before any read names the key, for example `secret_manager.role_id_env and secret_id_env are required with auth approle` or `secret_manager.address must use https (http only on loopback with allow_insecure_http)`.

The gateway logs in again by itself when its token expires.

### Several values in one secret

When the store already keeps several values in one secret, `paths` points each name at a `path#field`, instead of one secret per name:

```yaml
secret_manager:
  kind: hashicorp_vault
  # ... address and auth as above
  paths:
    OPENAI_API_KEY: "app#openai_token"   # field openai_token of secret/data/app
    GEMINI_API_KEY: "app#gemini_token"   # same secret, another field
    GATEWAY_DATABASE_URL: "shared/db"    # no #field: the field setting (default key)
```

- **Path:** taken as written, without `path_prefix`. It follows each store's naming: slash paths for Vault and Conjur, a secret name or full ARN for AWS, a bare secret ID for Google, a secret name (letters, digits and dashes) for Azure. In Vault it is relative to the mount, as `vault kv get -mount=secret app` takes it: write `app`, not `secret/data/app`, which would read `/v1/secret/data/secret/data/app` and report `not_found`.
- **Field:** a key of the secret's data (Vault) or of its JSON value (AWS, Google, Azure). A Conjur variable holds a single value, so it takes no `#field`.
- **Names:** every name in `paths` is allowed, even when `names` lists others; names outside both keep the per-name layout. **Settings & sources → Secret manager** and the startup error show each name's `path#field`.
- **Reads:** each name is cached and refreshed on its own, so two names on one path are two reads per refresh interval. Rotating one field applies to that name only. Measured on 2026-11-08 with Vault and real OpenAI and Gemini keys in one secret: both providers answered; a rotated OpenAI field was refused 12 s later (`refresh_seconds: 10`) while Gemini kept answering.

An invalid entry is refused at startup with a message that names it, for example `secret_manager.paths.OPENAI_API_KEY: "../app" is not a valid secret path for hashicorp_vault`, or `secret_manager.paths.OPENAI_API_KEY: a Conjur variable holds one value, so it takes no #field`.

### On a multi-node Kubernetes cluster

Run on 2026-11-20 on GKE 1.36.4, three replicas in three zones, with Vault 2.2.1 in the cluster in **server mode** (official chart 0.34.1, integrated storage on a persistent volume, TLS from a private CA mounted through `gateway.existingTrustSecret`, AppRole).

Every credential the gateway reads came from Vault: the admin and viewer token digests, the session and provider encryption keys, the client key digest and 16 provider keys. The Kubernetes Secret held only the database URL and password and the AppRole `VAULT_ROLE_ID`/`VAULT_SECRET_ID`. With `refresh_seconds: 10`:

- **Client key digest rotated in Vault:** the new token was accepted by the three replicas after 11.6, 13.0 and 14.4 s, and the old one refused; no restart.
- **A provider key replaced by an invalid value, then restored:** every replica returned the provider's 401 within 6–7 s, then 200 again within 6–10 s.
- **Vault Pod restarted:** it came back sealed with its data (Raft), the replicas kept answering 200 with their last good values and logged `secret_refresh_failed` (`error_class: unreachable`, `serving_last_good_value: true`) once; after the unseal the refresh recovered.
- **A refresh is lazy.** A value is fetched again on its first use after `refresh_seconds`, in the background, and that first request still uses the cached value. After a quiet period longer than the interval, a rotated credential is therefore honored from the second use on; send any request (or use **Fetch all now**) right after a rotation to make it apply at once.

## Behavior

- **Startup:** the first read of each name waits for the manager, up to 3 seconds per read. When a required credential cannot be read, the gateway does not start, and the error names the manager and the cause, for example `secret manager hashicorp_vault at https://vault:8200 could not provide GATEWAY_UI_ADMIN_SHA256 (timeout)`. With Compose's `restart` policy or Kubernetes, it starts as soon as the manager answers.
- **Refresh:** a value older than `refresh_seconds` is fetched again in the background on its next use. Requests never wait for the manager after the first read. A failed read is retried in the background after 5 seconds; a name the store does not hold (`not_found`) only after the refresh interval. To apply a rotation immediately, use **Fetch all now** in **Settings & sources → Secret manager**, or `POST /api/v1/admin/secret-manager/refresh`.
- **Rotation:** a rotated value applies without a restart. That includes the client key digests of the YAML (`sha256_env`); measured, a digest rotated in Vault was honored within one refresh interval, and the old token was refused.
- **Outage:** a value that cannot be refreshed keeps its last good value, so requests keep working. Measured, every call returned 200 with Vault paused. A name never read successfully resolves to nothing, and its feature fails closed.
- **Size:** an answer from the store larger than 64 KiB is refused.

## Watching it

| Signal | What it says |
| --- | --- |
| Log `secret_refresh_failed` (Warn) | A name's refresh started failing: `name`, `kind`, `error_class` and `serving_last_good_value`. Logged once per outage, not per retry |
| Log `secret_refresh_recovered` (Info) | The name refreshed again |
| `gateway_secret_manager_failing_secrets` | How many names currently fail to refresh; alert when it stays above 0 |
| `gateway_secret_manager_secrets` | How many names the gateway has read |
| **Settings & sources → Secret manager** | Each name with its last fetch, last failure and error class |

The error classes are:

| Error class | Meaning |
| --- | --- |
| `not_found` | The store does not hold the name or its field (HTTP 404) |
| `credential_unavailable` | The gateway could not obtain its own cloud credential; retried like an outage while the last good value is served |
| `denied` | The store refused the gateway's identity (HTTP 401 or 403), or the `token_env` variable is empty with `auth: token` |
| `unavailable` | The store answered with a server error (HTTP 5xx) |
| `timeout` | The read took longer than 3 seconds |
| `unreachable` | A network error other than a timeout |
| `invalid_response` | Any other answer, such as another status or an answer over 64 KiB |

No value, token, role ID or secret ID appears in logs, metrics, telemetry or API answers; the status shows names and times only.

## Deploying with Argo CD

With Argo CD, Vault values reach the gateway in one of two ways, and the two combine:

| | argocd-vault-plugin | `secret_manager` |
| --- | --- | --- |
| Who reads Vault | Argo CD's repo server, when it renders the manifests | The gateway, while it runs |
| What the cluster holds | A Kubernetes Secret with the values | Only the gateway's Vault credential |
| A rotated value | Reaches the Secret only after a hard refresh and a sync: the repo server caches rendered manifests per commit, so a normal refresh does not run the plugin again. Pods read the Secret at start, so restart them | Applies about `refresh_seconds` after the rotation, on the next use, with no sync and no restart |

Both were run end to end on 2026-11-07 with Argo CD v3.5.7, argocd-vault-plugin v1.18.1 and Vault 2.2.1. Measured:

- **Plugin path:** a rotated value reached the Secret 7 seconds after a hard refresh. The running Pods kept the old value until `kubectl rollout restart`.
- **`secret_manager` path:** a rotated provider key applied in 10 to 13 seconds with `refresh_seconds: 10`, with no restart.

No value appeared in the Application, the events or the Argo CD logs.

### The placeholders

The gateway's YAML never holds a credential: it names variables (`api_key_env`, `sha256_env`, `database_url_env`). The placeholders therefore go in the Secret those variables come from, not in `config/gateway.yaml`. One Vault secret can hold every field:

```yaml
apiVersion: v1
kind: Secret
metadata: {name: gateway-secrets}
type: Opaque
stringData:
  GATEWAY_DATABASE_URL: <path:secret/data/gateway#GATEWAY_DATABASE_URL>
  GATEWAY_DATABASE_PASSWORD: <path:secret/data/gateway#GATEWAY_DATABASE_PASSWORD>
  GATEWAY_UI_ADMIN_SHA256: <path:secret/data/gateway#GATEWAY_UI_ADMIN_SHA256>
  GATEWAY_UI_VIEWER_SHA256: <path:secret/data/gateway#GATEWAY_UI_VIEWER_SHA256>
  GATEWAY_UI_SESSION_KEY: <path:secret/data/gateway#GATEWAY_UI_SESSION_KEY>
  GATEWAY_PROVIDER_ENCRYPTION_KEY: <path:secret/data/gateway#GATEWAY_PROVIDER_ENCRYPTION_KEY>
  GATEWAY_CLIENT_KEY_SHA256: <path:secret/data/gateway#GATEWAY_CLIENT_KEY_SHA256>
  OPENAI_API_KEY: <path:secret/data/gateway#OPENAI_API_KEY>
```

With the chart's bundled analytics store (`analyticsStore.bundled.enabled`), add `GATEWAY_ANALYTICS_STORE_PASSWORD` the same way.

A file such as a CA certificate goes in `data` with the plugin's `base64encode` modifier:

```yaml
data:
  vault-ca.pem: <path:secret/data/gateway#VAULT_CA | base64encode>
```

The chart mounts `gateway.existingTrustSecret` at `/var/run/gateway/trust`, so `secret_manager.ca_file` is then `/var/run/gateway/trust/vault-ca.pem`. The Kustomize base has no such mount; add one in your overlay.

### Kustomize

Run the plugin as a config management plugin sidecar of the repo server that pipes Kustomize into it.

The sidecar authenticates to Vault with the plugin's `AVP_*` variables (for AppRole: `AVP_TYPE=vault`, `AVP_AUTH_TYPE=approle`, `AVP_ROLE_ID`, `AVP_SECRET_ID`, plus `VAULT_ADDR`), from a Secret given to the sidecar with `envFrom`. Give that role read access to the gateway's secret only.

```yaml
apiVersion: argoproj.io/v1alpha1
kind: ConfigManagementPlugin
metadata: {name: argocd-vault-plugin-kustomize}
spec:
  discover:
    find:
      command: [sh, -c, "find . -name kustomization.yaml"]
  generate:
    command: [sh, -c, "kustomize build . | argocd-vault-plugin generate -"]
```

Your environment's `kustomization.yaml` lists this repository's root and the Secret file. Apply `deploy/base/namespace.yaml` first, or let Argo CD create the namespace (`CreateNamespace=true`).

### Helm

The chart holds no credential either: it reads `gateway.existingSecret`, and files from `gateway.existingTrustSecret`. Let Argo CD render the chart with its own Helm, and pass only the Secrets through the plugin, in one multi-source Application:

```yaml
spec:
  sources:
    - repoURL: <your repository>
      path: deploy/helm/gateway
      helm:
        releaseName: m7gtw
        valueFiles: [$repo/envs/production/values.yaml]
    - repoURL: <your repository>
      ref: repo
    - repoURL: <your repository>
      path: envs/production          # kustomization.yaml listing secret.yaml
      plugin: {name: argocd-vault-plugin-kustomize}
  syncPolicy:
    automated: {prune: true, selfHeal: true}
    syncOptions: [CreateNamespace=true, ServerSideApply=true]
```

### Both together

The plugin can deliver what the gateway needs to start, such as the database URL and the AppRole `VAULT_ROLE_ID`/`VAULT_SECRET_ID`. `secret_manager` then reads the keys you rotate often, such as `OPENAI_API_KEY`, which then never appears in a Kubernetes Secret.

Leave those names out of the Secret, unlike the full example above: a non-empty variable wins over the manager.

## Admin API routes

Every route below needs a console session or an [admin Bearer token](/docs/features/console/#automation-with-token_bearer) (the console's session check admits both), the role's permission and, for a write from a console session, the `X-CSRF-Token` header (a Bearer token needs none); the full contract is in the [API reference](/docs/api/). Both routes answer `404 feature_disabled` while `secret_manager` is off.

| Route | Permission | What it does |
| --- | --- | --- |
| `GET /api/v1/admin/secret-manager` | `providers:read` | The manager's status: kind, address, refresh period, the selectors the kind uses under their YAML names (`names`, `paths`, `mount`, `namespace`, `field`, `auth`, `approle_mount`, `account`, `login`, `region`, `profile`, `project`, `credential`; `names` was `allowlist`) and the state of each name it supplies, never a value, an environment variable name or `ca_file`. Settings & sources → Secret manager shows them read-only |
| `POST /api/v1/admin/secret-manager/refresh` | `providers:manage` | Reads every known name from the manager now and waits, then returns the same status as GET; a failed read keeps the last good value and is reported. This is **Fetch all now** in the console |
