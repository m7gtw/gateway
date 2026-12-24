---
title: "Operating on Kubernetes"
description: "How to install, verify, upgrade, and stop the gateway on a Kubernetes cluster. The manifests are standard Kubernetes: they do not depend on a distribution, d..."
---

How to install, verify, upgrade, and stop the gateway on a Kubernetes cluster. The manifests are standard Kubernetes: they do not depend on a distribution, driver, or ingress controller, and they work on a local or managed cluster, with Helm or Kustomize.

- **Install:** check the [prerequisites](#before-you-start), then use [Helm](#installing-with-helm) or [Kustomize](#installing-with-kustomize).
- **Upgrade:** back up PostgreSQL first, because a rollback does not undo the schema ([upgrading and rolling back](#upgrading-and-rolling-back)).
- **Stop:** the [emergency stop](#emergency-stop-panic) halts inference on all replicas within 5 s.
- **Roll out a feature:** the sections after the emergency stop list what to do before enabling each managed feature.

## Before you start

- Kubernetes 1.27 or newer, and `kubectl` (and `helm`, if you will use the chart).
- The gateway image where the nodes can reach it ([below](#the-image)). Prefer a reference by **digest**.
- PostgreSQL 16 or newer. It is mandatory: the root Kustomization and the chart run one by default (a StatefulSet with a PVC on the default StorageClass), or you point `GATEWAY_DATABASE_URL` at your own database ([deployment modes](/docs/operate/deployment-modes/#kubernetes)).
- The `gateway-secrets` Secret, created before the gateway.

For a local environment, `python3 scripts/bootstrap-local-secrets.py` generates the Secret's files (ignored by Git, mode `0600`, without printing tokens) and the login tokens in `deploy/kubernetes/admin-token.env.local` and `viewer-token.env.local` (the viewer token signs in only with `admin_viewer` on).

The Secret contains:

```text
GATEWAY_CLIENT_KEY_SHA256=<hash of the client token>
GATEWAY_UI_ADMIN_SHA256=<hash of the admin token>
GATEWAY_UI_SESSION_KEY=<32+ random bytes>
GATEWAY_PROVIDER_ENCRYPTION_KEY=<32 random bytes in hex>
GATEWAY_DATABASE_URL=postgres://gateway:<password>@gateway-postgres:5432/gateway?sslmode=disable
GATEWAY_DATABASE_PASSWORD=<local PostgreSQL password>
OPENAI_API_KEY=<provider key>
```

| Key | What it holds |
| --- | --- |
| `GATEWAY_CLIENT_KEY_SHA256` | Optional: hex SHA-256 of the client token of the shipped YAML key `local-app` (`keys[].sha256_env`); applications send the token itself as `Authorization: Bearer`. Left unset, that key authenticates nothing and you create client keys in the console |
| `GATEWAY_UI_ADMIN_SHA256` | Hex SHA-256 of the admin token that opens the console ([console](/docs/features/console/)) |
| `GATEWAY_SETUP_TOKEN` | Optional, instead of the admin token's hash: a random secret of 32 characters or more that creates the first administrator once, on the console's first visit ([setup token](/docs/features/setup-token/)) |
| `GATEWAY_UI_VIEWER_SHA256` | Optional: hex SHA-256 of the read-only viewer token, read only with [`admin_viewer`](/docs/features/console/#admin_viewer-flag) (off by default) |
| `GATEWAY_UI_SESSION_KEY` | Key that signs console session cookies, at least 32 random bytes |
| `GATEWAY_PROVIDER_ENCRYPTION_KEY` | 32 random bytes, in hex (64 characters) or base64, that encrypt the provider credentials stored in PostgreSQL |
| `GATEWAY_DATABASE_URL` | The PostgreSQL connection URL the gateway uses |

Without `OPENAI_API_KEY`, the script uses a placeholder: the gateway starts, but calls to the provider fail.

## The image

Releases publish the image as `ghcr.io/m7gtw/gateway:<version>` (linux/amd64 and linux/arm64, one tag per version, no `latest`), and [RELEASED.md](https://github.com/m7gtw/gateway/blob/main/RELEASED.md) records each digest.

You can also build it from the repository, as the [Quickstart](/docs/start/quickstart/#2-get-the-gateway-image) does.

The chart and the Kustomize base both default to `gateway:local`, the tag `scripts/build-image.sh` produces; with a published image, set the repository and the digest as below.

```sh
scripts/build-image.sh                        # gateway:local, for this machine's platform
minikube image load gateway:local          # a local cluster: minikube, or `kind load docker-image`
```

A shared cluster pulls from a registry instead:

```sh
scripts/build-image.sh registry.example.com/gateway:1.0 linux/amd64
docker push registry.example.com/gateway:1.0
# Helm: --set image.repository=registry.example.com/gateway --set image.digest=sha256:<pushed digest>
# Kustomize: kustomize edit set image gateway:local=registry.example.com/gateway@sha256:<pushed digest>
```

:::caution[No image in the cluster]
With the default tag and no image in the cluster, the Pod stays in `ImagePullBackOff`, and `helm upgrade --atomic` rolls the release back when its timeout ends.
:::

## Verifying a release image

The release's executables are verified the same way, with the same identity, from their checksum file: see [install from a release binary](/docs/start/install-binary/#2-verify-the-download).

The release workflow signs every published image keyless with [Sigstore](https://docs.sigstore.dev/) and attaches, as signed attestations, the CycloneDX SBOM of each platform and GitHub's build provenance (how the workflow does it).

### What a valid signature proves

A valid signature for v0.1.10 or later proves that `deliver.yml` on `main` in `m7gtw/gateway` signed this image digest and logged the signature in Sigstore.

`RELEASED.md` gives the exact verification command for releases v0.1.9 and earlier, which `release.yml` signed at their release tag.

What it does not prove:

- **That the runner was GitHub-hosted.** The identity alone does not say so; `gh attestation verify --deny-self-hosted-runners` checks that on the provenance.
- **That the image is free of vulnerabilities.** The release scans are a separate check, recorded with the release.
- **Anything about an image you built yourself.**

### Verify with cosign

Use cosign 3.0.1 or later (or 2.6.0 or later). The release writes Sigstore bundles and, from 0.1.4, logs its signatures in Rekor v2 with the time signed by Sigstore's timestamp authority; older verifiers do not read them. Run `cosign initialize` once if your cosign has an old copy of Sigstore's trusted root.

For v0.1.10 and later, pin the exact workflow identity on `main` and the version annotation. Take the digests from `RELEASED.md`.

```sh
VERSION=0.1.10
IDENTITY="https://github.com/m7gtw/gateway/.github/workflows/deliver.yml@refs/heads/main"
ISSUER=https://token.actions.githubusercontent.com

# The image: the index digest RELEASED records for $VERSION.
cosign verify --certificate-identity "$IDENTITY" --certificate-oidc-issuer "$ISSUER" \
  -a org.opencontainers.image.version="$VERSION" \
  ghcr.io/m7gtw/gateway@sha256:<index digest>

# Each platform's SBOM (linux/amd64 and linux/arm64 manifest digests).
cosign verify-attestation --type cyclonedx \
  --certificate-identity "$IDENTITY" --certificate-oidc-issuer "$ISSUER" \
  ghcr.io/m7gtw/gateway@sha256:<platform manifest digest>

# The build provenance, with the GitHub CLI.
gh attestation verify oci://ghcr.io/m7gtw/gateway@sha256:<index digest> \
  --repo m7gtw/gateway --signer-workflow m7gtw/gateway/.github/workflows/deliver.yml \
  --source-ref refs/heads/main --deny-self-hosted-runners
```

**Why pin the version annotation?** The workflow identity is the same across releases. The signed version annotation catches a tag moved to an older signed image. Verifying the recorded digest also protects against moved tags.

An admission policy for v0.1.10 and later can match this exact identity with an anchored expression:

```text
^https://github\.com/m7gtw/gateway/\.github/workflows/deliver\.yml@refs/heads/main$
```

For the team-project ownership upgrade, recreate projects under teams and reassign their keys and quota policies before reopening traffic. The migration drops the old financial accounts and key bindings. Rolling back requires the pre-upgrade database backup. See [projects and budget alerts](/docs/features/quota-governance/).

After `helm install` or `helm upgrade`, the chart prints the verification commands and warns when the deployment uses a tag. `imageVerification.releaseWorkflow` defaults to the project's `deliver.yml` URL. Set a GitHub workflow URL without a ref. The chart pins it to `refs/heads/main`.

### Enforce it with an admission policy (optional)

With [Kyverno](https://kyverno.io/) 1.13 or later in the cluster, `imageVerification.policy: kyverno` renders a `ClusterPolicy` that:

- admits the gateway image in the release's namespace only when its build provenance was signed by that workflow on `main`;
- rewrites a tag to the verified digest.

With `imageVerification.failureAction: Audit` the policy only reports. The install fails without Kyverno's CRDs.

```sh
helm upgrade --install gateway deploy/helm/gateway -n m7gtw \
  --set image.repository=ghcr.io/m7gtw/gateway --set image.digest=sha256:<index digest> \
  --set imageVerification.policy=kyverno
```

:::caution[Apply the policy before the install it guards]
Kyverno enforces the policy only once it has registered it, and the chart's migration Job is a pre-install hook, so a first install with the policy runs that Job unverified.
:::

To apply the policy before the install it guards:

1. Install Kyverno and the policy with a first release, or render the policy with `helm template --show-only templates/imageverification.yaml` and apply it.
2. Then install or upgrade the gateway.

What the policy needs and admits:

- It admits final versions only (`vX.Y.Z`), never a release candidate.
- The cluster must reach the registry and Sigstore (Rekor and TUF).
- A registry mirror works when the image was copied with `cosign copy`, which keeps the signatures and attestations.

**With the Sigstore policy-controller instead.** For the [Sigstore policy-controller](https://docs.sigstore.dev/policy-controller/overview/), the equivalent is a `ClusterImagePolicy`; the chart does not render it. It has:

- `images: [{glob: "ghcr.io/m7gtw/gateway:**"}, {glob: "ghcr.io/m7gtw/gateway@**"}]` (a bare `m7gtw**` would also match `m7gtw-anything`);
- a `keyless` authority with `url: https://fulcio.sigstore.dev`, issuer `https://token.actions.githubusercontent.com` and the anchored `subjectRegExp` above;
- the label `policy.sigstore.dev/include=true`, which enables it per namespace.

**Air-gapped clusters** cannot reach Sigstore: verify with the commands above on a connected machine before importing the image, then rely on the [offline bundle](/docs/operate/offline-bundle/)'s own checksum verification inside.

## Installing with Helm

The chart installs the gateway and its PostgreSQL; an example OTLP Collector only with `collector.enabled=true` ([send telemetry to your collector](/docs/features/observability/#send-telemetry-to-your-collector)). It can also render an Ingress for a controller the cluster already runs ([below](#ingress)); the controller itself and the secrets manager are outside it.

Create the `gateway-secrets` Secret in the namespace first (as in [Installing with Kustomize](#installing-with-kustomize)): the gateway and its PostgreSQL read it. Then:

1. **Check the chart and your values.**

   ```sh
   helm lint deploy/helm/gateway
   ```

   You should see: no errors. The values schema rejects unknown types and keys, so a mistyped value fails here, before anything reaches the cluster.

2. **Install or upgrade the release.**

   ```sh
   helm upgrade --install gateway deploy/helm/gateway -n m7gtw --create-namespace --atomic --wait
   ```

   Helm 4 names `--atomic` `--rollback-on-failure` and still accepts the old flag with a warning.

   You should see: the release deployed, followed by the chart's notes, which print the [signature checks](#verifying-a-release-image) for the deployed image and warn when it is deployed by tag instead of digest.

   If it fails:
   - The Pod stays in `ImagePullBackOff` when the image is not in the cluster, and `--atomic` rolls the release back when its timeout ends ([the image](#the-image)).
   - An invalid gateway configuration keeps the new Pod from becoming ready; `kubectl -n m7gtw logs deployment/gateway-gateway` shows the reason, either as `<stage>: <error>` on stderr (for example `invalid configuration: ...`) before logging starts, or as a `startup_failed` record with its `stage` after.

3. **Wait for the rollout.**

   ```sh
   kubectl -n m7gtw rollout status deployment/gateway-gateway
   ```

   You should see: the rollout complete, with every gateway Pod Ready. Then run the [checks in Verifying](#verifying).

### Let the chart generate the admin token

To sign in the first time without making a token yourself, install with `--set gateway.adminToken.generate=true`. Your Secret then needs no `GATEWAY_UI_ADMIN_SHA256`:

- The chart writes a random token (`gw_admin_` and 64 hex digits) into the Secret `<release>-gateway-admin-token`, with the keys `token` and `sha256`, and the gateway and the migration Job read the hash from there. It wins over a `GATEWAY_UI_ADMIN_SHA256` in `gateway.existingSecret`, so turning it on for a release that already has a token of yours replaces it.
- The variable that carries the hash is `admin.token_sha256_env` of the chart's YAML (`GATEWAY_UI_ADMIN_SHA256` in the shipped one). With `gateway.existingConfigMap` the chart cannot read the YAML: set `gateway.adminToken.sha256Env` to the name your ConfigMap uses, or the render fails and says so.
- An upgrade keeps the token: the chart reads the Secret already in the cluster (Helm's `lookup`). `helm template`, a client-side dry run and GitOps tools that render without a cluster cannot read it and would make a new token on every render. **Do not use `generate` with Argo CD or any renderer without `lookup`:** every sync would restart the gateway with a new token. With them, bring your own token in `gateway.existingSecret`.
- The Secret is a Helm hook, created before the migration Job. `helm uninstall` leaves it, so a reinstall in the namespace keeps the same token. To start over with a new token, `kubectl -n m7gtw delete secret gateway-gateway-admin-token`, then `helm upgrade`: the Pods roll by themselves (`checksum/admin-token`), since they read the hash only when they start. Between the two commands a restarting gateway Pod cannot start.
- **Who can read it.** The token is never printed by the install, but Helm keeps hook manifests in the release record: anyone who can read the release (`helm get hooks`, or the record's own Secret in the namespace) can read the token. Keep the namespace's Secrets as private as the token, and do not use this option with Helm's `configmap` storage driver.
- **Turning it off**, or a `helm rollback` to a revision from before it was on, removes the variable from the Pods: put `GATEWAY_UI_ADMIN_SHA256` of a token of yours in `gateway.existingSecret` first, or the gateway refuses to start (`ui admin token SHA-256 secret missing or invalid`).
- The chart's notes print a line that copies the token to the clipboard, `kubectl ... -o go-template='{{.data.token | base64decode}}'` piped into the first usable clipboard tool (`pbcopy`, `wl-copy`, `xclip`, `xsel` or `clip.exe`; a PowerShell line uses `Set-Clipboard`), and the port-forward to reach the console. Over SSH, without a clipboard tool, or when `kubectl` reads nothing, the line copies nothing and says why; run the `kubectl` part alone to read the token.

```sh
helm upgrade --install gateway deploy/helm/gateway -n m7gtw --create-namespace --set gateway.adminToken.generate=true
```

The token is the shared administrator sign-in: create a named administrator, then turn token sign-in off ([turn off the shared token sign-in](/docs/features/console/#turn-off-the-shared-token-sign-in)). Until then the console shows a warning.

| Value | What it is for |
| --- | --- |
| `image.repository`, `image.tag`, `image.digest` | The image; the digest takes precedence over the tag |
| `image.pullPolicy`, `database.bundled.pullPolicy` | `IfNotPresent`: the Kubernetes pull policy of the gateway image and of the chart's PostgreSQL image |
| `nameOverride` | Replaces the chart name (`gateway`) in the object names and the `app.kubernetes.io/name` label; empty by default |
| `fullnameOverride` | Replaces the whole object name prefix (`<release>-gateway` by default); empty by default |
| `gateway.config` (`--set-file gateway.config=my.yaml`) | The whole YAML; the ConfigMap gets a checksum and forces a rollout |
| `gateway.existingConfigMap` | Your own ConfigMap, with the `gateway.yaml` key (the rollout is up to you) |
| `gateway.existingSecret` | An existing Secret |
| `gateway.adminToken.generate` | `false`: the administrator token's SHA-256 comes from `gateway.existingSecret`. `true`: the chart generates the token into `<release>-gateway-admin-token`, keeps it across upgrades and prints a command that copies it ([above](#let-the-chart-generate-the-admin-token)) |
| `gateway.adminToken.sha256Env` | `""`: with `generate`, the variable that carries the hash is `admin.token_sha256_env` of the chart's YAML. Required with `gateway.existingConfigMap`: the name your ConfigMap's `admin.token_sha256_env` uses |
| `gateway.existingTrustSecret` | CAs and client certificates, mounted at `/var/run/gateway/trust` |
| `database.engine` | The database engine, `postgres` (the only one today); the chart refuses any other value |
| `database.bundled.enabled` | `false` uses your own database through `GATEWAY_DATABASE_URL` in the Secret, or through `database.external` |
| `database.external.*` | Your own database addressed by fields, with the username and password from an existing Secret ([below](#external-database-from-a-username-and-password-secret)) |
| `ingress.*` | An optional Ingress to the gateway Service ([below](#ingress)) |
| `database.bundled.image`, `database.bundled.storage`, `database.bundled.storageClassName`, `database.bundled.resources` | The chart's PostgreSQL; `database.bundled.serviceName` (`gateway-postgres`) is the host of the URL |
| `collector.enabled` | `false` (default): no Collector. `true` runs the example one and points the OTLP endpoints at it; the gateway sends only with the `otlp_*` flags on in `gateway.config` |
| `collector.image` | The example OpenTelemetry Collector image, pinned by digest |
| `collector.config` | `""`: the chart's example pipeline; a string replaces the whole Collector configuration |
| `collector.resources` | Requests and limits of the Collector container (50m/64Mi requested by default) |
| `service.type` | `ClusterIP` by default; the Kubernetes Service type in front of the gateway Pods |
| `service.annotations` | `{}`: annotations of the gateway Service, passed through unchanged, where a cloud load balancer controller reads its settings (on GKE `cloud.google.com/neg: '{"ingress": true}'` for container-native load balancing and `cloud.google.com/backend-config: '{"default": "<name>"}'` for a BackendConfig's timeout, draining and health check). Values are strings. The `prometheus.io/*` keys belong to `metrics.serviceAnnotations`; setting one in both places fails the render |
| `gateway.otlpLogsEndpoint`, `gateway.otlpTracesEndpoint` | An external Collector |
| `gateway.httpReadTimeoutSeconds` | [HTTP read timeout](/docs/operate/http-input-limits/) |
| `gateway.startupProbe.periodSeconds` | `2`: how often, in seconds, the startup probe asks `/health/live` while the gateway boots and migrates |
| `gateway.startupProbe.failureThreshold` | `30`: the floor of failed probes tolerated before the kubelet restarts the container. The chart raises it to cover 2 × `storage.database.startup_timeout` + `migration_timeout` of the gateway YAML plus 30 s, the longest a boot can retry its database before it listens (210 s with the bundled YAML). With `gateway.existingConfigMap` the chart cannot read the YAML and uses this value as set: size it the same way |
| `nodeSelector`, `tolerations`, `affinity` | Scheduling of the gateway Pods; empty by default |
| `database.bundled.nodeSelector`, `database.bundled.tolerations`, `database.bundled.affinity` | Scheduling of the chart's PostgreSQL, for example on the nodes that can attach its volume |
| `analyticsStore.bundled.image`, `analyticsStore.bundled.pullPolicy`, `analyticsStore.bundled.serviceName`, `analyticsStore.bundled.storage`, `analyticsStore.bundled.storageClassName`, `analyticsStore.bundled.resources` | The chart's ClickHouse, with `analyticsStore.bundled.enabled` ([analytics store](/docs/features/analytics-store/)): the image pinned by digest, pulled `IfNotPresent`; the Service `gateway-clickhouse`; a 20Gi volume on the default class; 250m/1Gi requested and 2/4Gi limits |
| `analyticsStore.bundled.nodeSelector`, `analyticsStore.bundled.tolerations`, `analyticsStore.bundled.affinity` | Scheduling of the chart's ClickHouse; empty by default |
| `serviceAccount.*`, `imagePullSecrets` | The Pods' ServiceAccount (cloud workload identity) and registry credentials ([below](#pod-identity-and-registry-credentials)) |
| `podAnnotations`, `podLabels`, `extraEnv`, `extraEnvFrom`, `extraVolumes`, `extraVolumeMounts` | Extra Pod metadata and container settings ([below](#extra-pod-metadata-and-container-settings)) |
| `serviceMonitor.*` | An optional Prometheus Operator ServiceMonitor ([below](#servicemonitor)) |
| `networkPolicy.*` | Optional NetworkPolicies for the gateway and the chart's PostgreSQL ([below](#networkpolicy)) |

The values schema rejects unknown types and keys, and the chart rejects `gateway.config` together with `gateway.existingConfigMap`. Values configure the deployment; `gateway.yaml` configures the behavior; credentials stay in the Secret. Replicas, autoscaling and the PodDisruptionBudget are in [high availability](/docs/operate/kubernetes-availability/#helm).

Every option below is off or empty by default, and the default release renders byte for byte what it rendered before they existed: an upgrade that sets none of them changes no object.

### Pod identity and registry credentials

```yaml
serviceAccount:
  create: true                     # false (default): the namespace's default account
  name: ""                         # empty with create: the release's full name
  annotations:
    eks.amazonaws.com/role-arn: arn:aws:iam::<account>:role/<role>
  automountServiceAccountToken: false
imagePullSecrets:
  - name: registry-login           # a kubernetes.io/dockerconfigjson Secret you create
```

| Value | Default | Contract |
| --- | --- | --- |
| `serviceAccount.create` | `false` | Renders a ServiceAccount and runs the gateway Pods as it |
| `serviceAccount.name` | `""` | With `create`, the account's name (empty: `<release>-gateway`); without it, an existing account the Pods and the migration Job run as (empty: the namespace's `default`) |
| `serviceAccount.annotations` | `{}` | Copied to the created account; this is where a cloud identity is bound |
| `serviceAccount.automountServiceAccountToken` | `null` | `false` keeps the Kubernetes API token out of the gateway and migration Pods; `null` leaves the Kubernetes default (mounted) |
| `imagePullSecrets` | `[]` | `[{name: ...}]`, set on every Pod the chart runs: gateway, migration Job, PostgreSQL and Collector |

Why a ServiceAccount: a cloud maps a Kubernetes ServiceAccount to a cloud identity, so the gateway reaches cloud providers, secret managers or object storage without a stored key. The annotation each cloud reads:

| Cloud | Annotation on the account | Also needed |
| --- | --- | --- |
| AWS (IRSA) | `eks.amazonaws.com/role-arn: arn:aws:iam::<account>:role/<role>` | The role's trust policy names `system:serviceaccount:<namespace>:<account>` |
| Google Cloud (GKE Workload Identity, impersonating a Google service account) | `iam.gke.io/gcp-service-account: <name>@<project>.iam.gserviceaccount.com` | `roles/iam.workloadIdentityUser` for `<project>.svc.id.goog[<namespace>/<account>]` on that service account. With direct workload identity federation, no annotation: grant the roles to the account's principal instead |
| Azure (Workload Identity) | `azure.workload.identity/client-id: <client id>` | The Pod label `azure.workload.identity/use: "true"` (in `podLabels`) and a federated credential for `system:serviceaccount:<namespace>:<account>` |

**Measured on GKE (2026-11-20), direct workload identity federation.** The setup:

- `serviceAccount: {create: true, name: m7gtw, automountServiceAccountToken: false}`, with no annotation;
- a node pool with `workload_metadata_config.mode: GKE_METADATA`;
- `roles/aiplatform.user` granted to `principal://iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<project>.svc.id.goog/subject/ns/<namespace>/sa/m7gtw`.

With it, a `vertex_ai` provider (`auth: gcp_adc`) answered chat, stream and embeddings with no key file and no Google service account.

Current Gemini models are served at the `global` location (`https://aiplatform.googleapis.com/v1/projects/<project>/locations/global/publishers/google`); a regional URL answered 404 for them on a new project, while the text embedding models stay regional.

The gateway never calls the Kubernetes API, so `automountServiceAccountToken: false` removes a credential it does not use. The three cloud webhooks project their own token into the Pod, so they keep working with it.

**The migration Job.** A `pre-install`/`pre-upgrade` hook runs before the release's objects exist, so it cannot use the account the chart creates. The two setups:

- **With `serviceAccount.create` and `migrations.job.enabled`,** the chart renders a hook copy, `<account>-migrate`, with the same annotations, deleted after the hooks succeed. The cloud identity must trust that account too (one more subject in the IAM trust policy, workload identity binding or federated credential).
- **With `create: false` and a `name`,** the Deployment and the Job both run as that existing account, which is the simplest setup with a migration Job.

The copy is separate on purpose: recreating the Deployment's own account on every upgrade would invalidate the tokens bound to the running Pods.

### Extra Pod metadata and container settings

```yaml
podAnnotations:
  example.com/owner: platform
podLabels:
  azure.workload.identity/use: "true"
extraEnv:
  - {name: HTTPS_PROXY, value: "http://proxy.example.com:3128"}
  - name: PROVIDER_KEY
    valueFrom: {secretKeyRef: {name: provider-keys, key: primary}}
extraEnvFrom:
  - secretRef: {name: more-provider-keys}
extraVolumes:
  - name: provider-ca
    configMap: {name: provider-ca}
extraVolumeMounts:
  - {name: provider-ca, mountPath: /var/run/provider-ca, readOnly: true}
```

| Value | Default | Contract |
| --- | --- | --- |
| `podAnnotations` | `{}` | String values, added to the gateway and migration Job Pods next to `checksum/config` (which they cannot override) |
| `podLabels` | `{}` | Valid label keys and values, added to the same Pods. They never enter a selector. The chart's own keys (`app.kubernetes.io/name`, `instance`, `managed-by`, `component`) and controller-owned ones (`pod-template-hash`, the Job and StatefulSet labels) are refused |
| `extraEnv` | `[]` | Kubernetes `EnvVar` objects, after the chart's own variables |
| `extraEnvFrom` | `[]` | `EnvFromSource` objects, after `gateway.existingSecret` |
| `extraVolumes` | `[]` | `Volume` objects, after the chart's own |
| `extraVolumeMounts` | `[]` | `VolumeMount` objects with an absolute `mountPath`, each naming a volume in `extraVolumes` |
| `extraEnv[].name` | required | Name of each extra variable; the chart refuses one that would replace a variable it sets itself |
| `extraVolumes[].name` | required | Name of each extra volume, which `extraVolumeMounts[].name` refers to |
| `extraVolumeMounts[].name` | required | The `extraVolumes` entry this mount uses |

All six apply to the gateway container and to the migration Job, which runs the same binary with the same configuration, so a variable or file the gateway needs at boot is there for `gateway migrate` too.

**Why labels never enter a selector.** A Deployment's selector is immutable, so a label added to it would make the next upgrade fail, and a selector that included a label only some Pods carry would orphan the others.

What the chart refuses at render time, naming the value, instead of leaving it to Kubernetes' last-one-wins rule or to a failed apply:

- an `extraEnv` name the chart already sets on the container: `GATEWAY_CONFIG`; with `database.external`, the URL variable, `PGUSER` and `PGPASSWORD`; with the migration Job, `GATEWAY_DATABASE_AUTO_MIGRATE`; and the HTTP, lifecycle and OTLP variables the chart renders from their own values. Use those values instead;
- the same `extraEnv` name, volume name or mount path twice;
- the volume names `config` and `infrastructure-trust`, a mount path at or inside `/etc/gateway` or `/var/run/gateway/trust`, which the chart mounts read-only, and a mount above them (`/etc`, `/var/run`, ...), which would hide the image's own files there, the CA bundle in `/etc/ssl` included;
- a mount naming no volume in `extraVolumes`.

The container's root file system stays read-only: mount an `emptyDir` for any path a tool must write.

:::caution[Sidecar injectors and the migration Job]
A sidecar injector annotation in `podAnnotations` also reaches the migration Job; an injected sidecar that never exits keeps the Job from finishing, so check that your injector handles Jobs (Kubernetes native sidecars do).
:::

### ServiceMonitor

For clusters that run the Prometheus Operator. Off by default.

```yaml
serviceMonitor:
  enabled: true
  interval: 30s
  scrapeTimeout: 10s
  scheme: http                     # https when a sidecar or mesh serves the port over TLS
  tlsConfig: {}                    # with https: how Prometheus checks the gateway's certificate
  labels: {release: prometheus}    # whatever your Prometheus's serviceMonitorSelector matches
  relabelings: []
  metricRelabelings: []
```

| Value | Default | Contract |
| --- | --- | --- |
| `serviceMonitor.enabled` | `false` | Renders a `monitoring.coreos.com/v1` ServiceMonitor for `/metrics` on the gateway Service's `http` port |
| `serviceMonitor.interval` | `30s` | Whole seconds, minutes or hours (`30s`, `1m`) |
| `serviceMonitor.scrapeTimeout` | `10s` | Same format; not above `interval`, which Prometheus would refuse |
| `serviceMonitor.scheme` | `http` | `http` or `https`, rendered on the endpoint (set it to an empty string to leave Prometheus's own default). The gateway itself serves plain HTTP; set `https` when something in the Pod serves the Service's `http` port over TLS (a sidecar proxy or a service mesh with strict TLS), or the scrape fails |
| `serviceMonitor.tlsConfig` | `{}` | The endpoint's Prometheus Operator `TLSConfig` (`ca`, `cert`, `keySecret` from Secrets or ConfigMaps in the release namespace, `serverName`, `insecureSkipVerify`; or `caFile`, `certFile`, `keyFile` mounted in Prometheus), passed through and rendered only when set. It needs `scheme: https`; the chart refuses it with `http`, where Prometheus would ignore it |
| `serviceMonitor.labels` | `{}` | Added to the object, for the Prometheus selector; the chart's own label keys are refused |
| `serviceMonitor.relabelings`, `serviceMonitor.metricRelabelings` | `[]` | Prometheus Operator `RelabelConfig` objects, passed through |

To scrape through such a TLS port, trust its certificate authority and name the certificate's host:

```yaml
serviceMonitor:
  enabled: true
  scheme: https
  tlsConfig:
    ca:
      secret: {name: gateway-ca, key: ca.crt}   # a Secret in the release namespace
    serverName: gateway.example.com            # a name in that certificate
```

The ServiceMonitor selects only the gateway Service (`app.kubernetes.io/name` and `instance`), not PostgreSQL or the Collector. Two conditions:

- The cluster must have the Prometheus Operator CRDs, or the install fails naming the missing `ServiceMonitor` kind. The chart does not skip it silently, so a release never looks monitored when it is not.
- The `metrics_endpoint` flag must be on in the gateway YAML (it is in the bundled one), or `/metrics` answers 404 and the target shows down.

The metrics themselves are in [observability](/docs/features/observability/#metrics-prometheus). `metrics.serviceAnnotations` (the `prometheus.io/*` annotations) is the alternative for a Prometheus without the operator.

### NetworkPolicy

Off by default, and it needs a CNI that enforces NetworkPolicy (most managed clusters offer one; a CNI that does not silently ignores the objects).

```yaml
networkPolicy:
  enabled: true
  ingressFrom:                     # NetworkPolicyPeer objects; empty: any source
    - namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: ingress-system}}
    - namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: monitoring}}
  egress:
    enabled: true                  # false (default): egress stays open
    extraRules:                    # NetworkPolicyEgressRule objects
      - to: [{ipBlock: {cidr: 0.0.0.0/0, except: [10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16]}}]
        ports: [{port: 443, protocol: TCP}]
```

| Value | Default | Contract |
| --- | --- | --- |
| `networkPolicy.enabled` | `false` | Renders a policy for the gateway Pods and, with `database.bundled.enabled`, one for the chart's PostgreSQL |
| `networkPolicy.ingressFrom` | `[]` | Who may connect to the gateway's `http` port; empty allows any source on that port |
| `networkPolicy.egress.enabled` | `false` | Restricts the gateway's outbound connections to DNS, the chart's PostgreSQL and Collector, and `extraRules` |
| `networkPolicy.egress.extraRules` | `[]` | Every other destination: providers, an external database, identity and secret services, OTLP and log destinations |

What the policies do:

- **The gateway Pods** accept connections only on the `http` port, which carries inference, the console, health and `/metrics`. List Prometheus's namespace in `ingressFrom` with the ingress controller's, or scraping stops. Kubelet probes come from the node, and the common enforcing CNIs allow node-to-Pod traffic, so readiness keeps working.
- **The chart's PostgreSQL** accepts connections on 5432 only from the gateway Pods of the release. Its selectors never match the migration Job (which requires an external database anyway) or the Collector.
- **Egress** stays open unless `egress.enabled`. Why: the gateway calls providers, identity providers, secret managers and export destinations whose addresses only you know, and a policy that guessed them would break inference without a clear error.

**With `egress.enabled` on,** the chart allows only:

- DNS on port 53 to any destination (a DNS Pod, a node-local cache or the node itself);
- its own PostgreSQL on 5432;
- its own Collector on 4318, when `collector.enabled`.

Add everything else in `extraRules`. A cloud workload identity needs its endpoints too:

| Cloud | Endpoint to allow |
| --- | --- |
| GKE | The metadata server (`169.254.169.254/32`, ports 80 and 988) |
| AWS and Azure | The token services over 443 |

A NetworkPolicy matches addresses, not host names: for a provider behind a CDN, allow 443 to the internet as in the example, or use an egress gateway or firewall that filters by name ([hardening](/docs/security/hardening/#what-is-up-to-the-operator)).

**Tested on 2026-11-08** on an ephemeral Kubernetes 1.35 cluster with Calico. The chart was installed with `serviceAccount.create`, `automountServiceAccountToken: false`, `imagePullSecrets`, `podLabels`, `podAnnotations`, `extraEnv`, an `emptyDir` extra volume and `networkPolicy` with `egress.enabled` and `ingressFrom` one namespace.

| What was checked | Result |
| --- | --- |
| The gateway Pod | Ran as the new account with no API token volume |
| Its Deployment selector | Kept only the two chart labels |
| Readiness | The Pod became Ready through the egress policy (DNS and PostgreSQL) |
| `/health/ready` | Answered from the allowed namespace and timed out from another |
| PostgreSQL | Gave no response to either namespace |
| The same upgrade with `serviceMonitor.enabled` and no Prometheus Operator CRDs | Failed with `no matches for kind "ServiceMonitor"` and left the release as it was |

### Ingress

Off by default. With `ingress.enabled: true` the chart renders one `networking.k8s.io/v1` Ingress whose every path goes to the gateway Service on `service.port`. It installs no controller and assumes none: the cluster must already run one.

```yaml
ingress:
  enabled: true
  className: edge                 # an IngressClass in the cluster; empty uses the default class
  annotations: {}                 # passed to the controller unchanged
  hosts:
    - host: gateway.example.com   # "" or omitted matches any host
      paths:
        - {path: /, pathType: Prefix}
  tls:
    - secretName: gateway-tls     # a kubernetes.io/tls Secret you or a certificate controller manage
      hosts: [gateway.example.com]
```

| Value | Default | Contract |
| --- | --- | --- |
| `ingress.enabled` | `false` | Renders the Ingress; requires at least one entry in `ingress.hosts` |
| `ingress.className` | `""` | `spec.ingressClassName`; empty leaves it out, so the cluster's default IngressClass applies |
| `ingress.annotations` | `{}` | String values only, copied to the object |
| `ingress.hosts[].host` | omitted | A DNS name, optionally with a leading `*.` wildcard |
| `ingress.hosts[].paths[].path` | required | Starts with `/`; each host needs at least one path |
| `ingress.hosts[].paths[].pathType` | `Prefix` | `Prefix`, `Exact` or `ImplementationSpecific` |
| `ingress.tls[].secretName` | omitted | The certificate Secret, in the release namespace |
| `ingress.tls[].hosts` | required | At least one DNS name the certificate covers |

What changes behind HTTPS:

- **`admin.allow_insecure_http: false`** in the gateway YAML (`gateway.config` or your ConfigMap). The bundled YAML keeps `true` only for a local port-forward; with `false` the console session cookie carries `Secure`, so a browser never sends it over plain HTTP ([hardening](/docs/security/hardening/)). The chart does not flip it for you: values configure the deployment, the YAML configures the gateway.
- **Streaming.** Chat completions and other SSE responses arrive token by token only when the controller does not buffer the response, and only as long as its read timeout covers the longest stream. Both are controller settings, set through `ingress.annotations` with the keys your controller documents; the gateway's own budgets are in [network configuration](/docs/operate/network-configuration/) and [HTTP input limits](/docs/operate/http-input-limits/).

An Ingress routes HTTP only; it does not replace the gateway's authentication.

**Tested on 2026-11-08** with a TLS entry and a self-signed certificate:

| Request | Answer |
| --- | --- |
| `/health/ready` over HTTPS through the controller | 200 |
| Plain HTTP | Redirected (308) |
| An unknown host | The controller's 404 |
| An unauthenticated `/v1/chat/completions` | The gateway's own 401 |

### External database from a username and password Secret

Off by default. Use it when the database login already lives in a Secret of its own (written by a database operator, a secrets manager or your pipeline) and you do not want to assemble a URL with the password inside it:

```yaml
database:
  bundled:
    enabled: false
  external:
    enabled: true
    host: db.internal.example.com
    port: 5432
    name: gateway
    sslmode: require
    existingSecret: gateway-db-login    # holds the username and password
    usernameKey: username
    passwordKey: password
```

The chart then sets three variables on the gateway container:

```yaml
- {name: GATEWAY_DATABASE_URL, value: "postgres://db.internal.example.com:5432/gateway?sslmode=require"}
- name: PGUSER
  valueFrom:
    secretKeyRef: {name: "gateway-db-login", key: "username"}
- name: PGPASSWORD
  valueFrom:
    secretKeyRef: {name: "gateway-db-login", key: "password"}
```

**Why this shape.** The URL carries no credentials, and the PostgreSQL driver takes the username and password from `PGUSER` and `PGPASSWORD` when the URL has none, exactly as libpq does.

:::caution[Other `PG*` variables]
The driver also reads any other `PG*` variable it finds (`PGOPTIONS`, `PGSSLROOTCERT`, `PGAPPNAME`, ...), so keep them out of `gateway.existingSecret` unless you mean them.
:::

The values are read raw, so:

- a password with `@`, `:`, `/`, `?`, `#`, `%`, quotes, spaces or `$(...)` works without URL escaping;
- the password never appears in the rendered manifest, in `helm get manifest` or in the Deployment object.

A URL assembled with Kubernetes `$(VAR)` expansion would have neither property: the expansion inserts the value unescaped, and a password with `@` or `/` breaks the URL.

| Value | Default | Contract |
| --- | --- | --- |
| `database.external.enabled` | `false` | Requires `database.bundled.enabled: false`, `host` and `existingSecret`; the chart refuses the release otherwise, naming the missing value |
| `database.external.host` | `""` | A DNS name or IPv4 address, or an IPv6 address in brackets |
| `database.external.port` | `5432` | 1–65535 |
| `database.external.name` | `gateway` | The database; letters, digits, `_` and `-`, up to 63 characters |
| `database.external.sslmode` | `require` | `disable`, `allow`, `prefer`, `require`, `verify-ca` or `verify-full` |
| `database.external.existingSecret` | `""` | A Secret in the release namespace; the chart never creates it |
| `database.external.usernameKey` | `username` | The key holding the username |
| `database.external.passwordKey` | `password` | The key holding the password |

- **Which variable.** The URL goes to the name in `storage.database_url_env` of the chart's YAML (`GATEWAY_DATABASE_URL` by default). With `gateway.existingConfigMap` the chart cannot read that YAML and uses `GATEWAY_DATABASE_URL`; keep that name there.
- **Precedence.** An explicit `env` entry wins over the same name from `envFrom`, so a `GATEWAY_DATABASE_URL` left in `gateway.existingSecret` is ignored while this mode is on. Remove it anyway, so that switching the mode off does not silently fall back to an old URL.
- **TLS.** `sslmode` is the libpq mode in the URL. For a managed database, mount its CA with `gateway.existingTrustSecret` and set `storage.database.tls.mode: verify_full` in the YAML, which takes precedence over `sslmode` ([managed PostgreSQL](/docs/operate/managed-postgres/)).
- **Rotation.** Kubernetes reads `secretKeyRef` values when the container starts. After changing the password in the Secret, restart the Deployment (`kubectl rollout restart`); running Pods keep the old password for every new connection until then, so keep the old one valid on the server until the rollout completes.

**Tested on 2026-11-08** against a PostgreSQL 16 in the same namespace, with a 42-character password holding 16 URL-special characters:

- both replicas logged `database_ready` (107 migrations on the first, none pending on the second);
- PostgreSQL listed their sessions under the Secret's username;
- the password occurred zero times in the release manifest and the live Deployment;
- a deliberately wrong `GATEWAY_DATABASE_URL` in `gateway.existingSecret` was ignored.

### Uninstalling

`helm uninstall gateway -n m7gtw` removes the gateway, the Collector if enabled, the chart's PostgreSQL StatefulSet, their Services and the ConfigMap. Two things stay:

- **The `gateway-secrets` Secret:** you created it.
- **The PostgreSQL volume, `data-gateway-postgres-0`:** a StatefulSet never deletes the claims its template created. A later install with the same release name and password finds the same data. Delete the claim to drop the data for good.

The gateway Pods themselves have no volume to keep: they run with a read-only root filesystem and keep their state only in PostgreSQL.

## Installing with Kustomize

1. **Create the namespace.**

   ```sh
   kubectl apply --server-side --field-manager=m7gtw -f deploy/base/namespace.yaml
   ```

2. **Create the Secret** from the env file of [Before you start](#before-you-start):

   ```sh
   kubectl -n m7gtw create secret generic gateway-secrets \
     --from-env-file=deploy/kubernetes/.env.local --dry-run=client -o yaml \
     | kubectl apply --server-side --field-manager=m7gtw -f -
   ```

   You should see: `gateway-secrets` in `kubectl -n m7gtw get secret`.

3. **Apply the root Kustomization**, which includes PostgreSQL (see [deployment modes](/docs/operate/deployment-modes/#kubernetes) to use your own). The example OpenTelemetry Collector is a component, off by default: uncomment `components: [deploy/base/collector]` in `kustomization.yaml` to add it ([send telemetry to your collector](/docs/features/observability/#send-telemetry-to-your-collector)).

   ```sh
   kubectl apply --server-side --field-manager=m7gtw -k .
   ```

   If it fails with a field-manager conflict, another owner (Helm, or a client-side `kubectl apply`) manages the objects: see the rules below.

4. **Wait for PostgreSQL, then the gateway.**

   ```sh
   kubectl -n m7gtw rollout status statefulset/gateway-postgres
   kubectl -n m7gtw rollout status deployment/m7gtw
   ```

   You should see: both rollouts complete. If the gateway Pod stays in `ImagePullBackOff`, the image is not in the cluster ([the image](#the-image)); if it restarts, `kubectl -n m7gtw logs deployment/m7gtw` shows the startup error.

5. **Reach the gateway locally.**

   ```sh
   kubectl -n m7gtw port-forward service/m7gtw 8080:8080
   ```

   It keeps running while it forwards port 8080; run the [checks in Verifying](#verifying) from another terminal.

Rules for applying:

- Always use **server-side apply** with the `m7gtw` field manager: the OpenAPI contract in the ConfigMap exceeds the 256 KiB limit of the client-side apply annotation.
- Do not use `--force-conflicts` by default. Pick one owner for each deployment: do not alternate between Helm and `kubectl` on the same objects.
- Kustomize generates the ConfigMap with a hash, and a change in the YAML triggers a rollout.

Open `http://localhost:8080/ui` with the admin token. In production: TLS at the ingress, `admin.allow_insecure_http: false`, Secrets from a manager compatible with the cluster, and database backup and retention.

### Removing a Kustomize install

To remove it, `kubectl delete -k .` deletes the gateway, the Collector if you added its component, the PostgreSQL StatefulSet, their Services and the ConfigMaps.

The namespace is not part of the root (you applied it in the first step), so the `gateway-secrets` Secret and the PostgreSQL volume claim `data-gateway-postgres-0` stay, as with a Helm uninstall ([Uninstalling](#uninstalling)).

To drop the data for good, delete that claim, or the whole namespace (`kubectl delete namespace m7gtw`).

## Verifying

1. **Readiness.**

   ```sh
   curl -i http://localhost:8080/health/ready
   ```

   You should see: `200` with an empty body. A `503` means the gateway is not ready yet or is draining for shutdown.

2. **An authenticated request.**

   ```sh
   curl -i http://localhost:8080/v1/models -H "Authorization: Bearer $GATEWAY_CLIENT_TOKEN" -H 'X-Request-Id: smoke-001'
   ```

   You should see: `200` and a JSON body `{"object":"list","data":[...]}` with the model aliases the key may use. If it fails with `401 unauthorized` (`Valid bearer key required`), the token is missing or does not match the hash in `GATEWAY_CLIENT_KEY_SHA256`.

3. **Telemetry and resources.**

   ```sh
   kubectl top pods -n m7gtw
   ```

   `kubectl top` needs metrics-server ([below](#optional-metrics-and-dashboard)). Telemetry export is off by default; with the OTLP flags on and the example Collector component added, `kubectl -n m7gtw logs deployment/otel-collector` shows what it receives ([send telemetry to your collector](/docs/features/observability/#send-telemetry-to-your-collector)).

Use the `X-Request-Id` to follow the request in **Request logs** and in your OTLP backend ([logs, traces, and metrics](/docs/features/observability/)). Swagger is at `/docs/swagger/`; this site is published separately (`docs_site.url`), or at `/docs/` when the gateway serves a build of it.

## Diagnose a readiness probe

For the binary/Docker probe:

1. Check the safe `healthcheck_failed` code and status.
2. Correlate its request/trace IDs with the target's request logs.

Success is quiet. What a failure tells you:

- Configuration errors fail before an HTTP send.
- Connection refusal, timeout and non-200 status remain distinct without exposing private targets.
- Configure the final URL rather than a redirect.

The [CLI contract](/docs/reference/cli/#healthcheck) defines file precedence, syntax, wildcard/IPv6 defaults and the unchanged two-second deadline. Kubernetes HTTP GET probes remain governed by their manifests.

The console reports startup selection metadata, not a live check; a new CLI invocation resolves its own inputs.

## Investigate an action failure

1. Start from the response `X-Request-Id` and `traceparent`.
2. Find the matching contextual failure event in JSON output or the configured OTLP log backend.
3. Follow provider-attempt and derived helper IDs.

Do not infer the final request status from a failed attempt that later fell back. Client cancellation is 499/Info; operator stop is the expected 503 policy result.

What to check by kind of failure:

- **Storage failure:** it should name its owning operation and safe cause exactly once.
- **Synchronization failure after a committed configuration write:** it requires reading the current version before retrying; the log is not evidence of rollback.
- **OTLP delivery problems:** inspect local structured export/shutdown diagnostics and dropped counters; export diagnostics intentionally bypass their own failed exporter.

The [observability guide](/docs/features/observability/#failure-events-and-ownership) describes event fields and the distinction between persisted request metadata and detailed logs.

## Optional metrics and dashboard

- **metrics-server** gives node and pod CPU and memory (`kubectl top`) and is a prerequisite for the HPA. It does not replace application metrics.
- **Prometheus and Grafana** (`deploy/observability`): create the `grafana-admin` Secret with a strong username and password and apply the overlay. The **m7gtw · Journey and Capacity** dashboard comes provisioned. The overlay uses `emptyDir`: the history is lost when the pods are recreated.

For OTLP, set [signal destinations](/docs/features/observability/#destinations-and-startup) to your Collector service; loopback defaults address the gateway container itself. Endpoint/flag changes require a rollout. Check delivery at the Collector: Configured in the console is startup provenance, not health, and an export outage must not stop inference.

Keep `/metrics`, Prometheus, Grafana, and OTLP internal or protected. Replicas, HPA, and topology are in [high availability](/docs/operate/kubernetes-availability/).

## Upgrading and rolling back

1. Read the version's `CHANGELOG.md` and check flags, YAML, and migrations.
2. **Back up PostgreSQL** and preserve `GATEWAY_PROVIDER_ENCRYPTION_KEY`: without it, the provider credentials encrypted in the database cannot be opened.
3. Roll out (`helm upgrade --atomic --wait` or `kubectl apply`). An invalid configuration keeps the new pod from becoming ready. To change the schema as a separate step first, see [migrations as a separate step](#migrations-as-a-separate-step).
4. Follow along with `kubectl rollout status` and `kubectl rollout history`.

### Rules for rolling back

- Migrations are additive, transactional, and serialized. **Do not drop tables** to go back a version.
- **A rollback does not undo the schema.** `helm rollback`, `helm upgrade --atomic` (which rolls back on failure) and `kubectl rollout undo` restore the previous Deployment, not the database.
  - Once the new release migrated, the previous binary refuses to start against the newer schema (`database schema newer than this binary`): its Pods that are still running keep serving, but any of them that restarts, and every new one, stays down.
  - With the migration Job this happens as soon as the Job succeeded, even if the rollout then fails.
  - To go back for real, restore the backup taken before the upgrade, or fix forward with the new release.
- An older version does not know about new flags, roles, protocols, or fields. Before the rollback, while still on the new version, revert through the console or the API the overrides the old version does not understand, and remove anything unknown from the YAML.
- **Turning a restriction off widens access.** Team policies, plans, and limits stop applying in a version that does not know them: express the critical restrictions in the YAML or at the edge before going back.
- Never change the provider encryption key without the [offline keyring check/apply/recheck and recovery procedure](/docs/security/keyring-rotation/). Stop all writers; preserve the matching backup and keys. A successful scan is snapshot proof, not an online old-writer fence.
- Reload `/ui` after the rollout to pick up the new console.

### Migrations as a separate step

By default every gateway process applies the pending migrations when it starts, under one PostgreSQL advisory lock: during a rolling upgrade the first new Pod migrates and the others wait for it (`migration_lock_wait_ms`). That needs no extra step, and it is the right default for most installations.

Run migrations as their own step instead when you want the schema to change once, at a moment you choose, under your deploy tooling: right after a backup, in a change window, or from a CI stage that must succeed before any Pod changes. Two pieces make that work:

- **`gateway migrate`** applies the pending migrations and exits, with the same lock, timeouts and `database_ready` log as a booting gateway; `gateway migrate --check` only reports (exit 0 current, 3 pending). See the [CLI](/docs/reference/cli/#migrate).
- **`storage.database.auto_migrate: false`** (default `true`; boot setting, restart to change; `GATEWAY_DATABASE_AUTO_MIGRATE=true|false` overrides it) stops the serving process from migrating. At boot it reads the migration history without the lock and without changing anything.
  - When the schema is current it starts normally (`database_ready` with `"migration_mode":"verify"`).
  - When the schema is behind the binary it refuses to start, before the listener, with `startup_failed`, stage `database schema out of date`:

```json
{"level":"ERROR","msg":"startup_failed","stage":"database schema out of date","error":"postgres schema check: database schema is at version 107 but this binary requires version 108 (1 migration pending) and storage.database.auto_migrate is false: run `gateway migrate` with this release first"}
```

| Parameter | Default | Allowed values | Effect | Where it is set |
| --- | --- | --- | --- | --- |
| `storage.database.auto_migrate` | `true` | `true`, `false` | `true`: each process applies pending migrations at boot under the advisory lock; `false`: it only verifies the schema and refuses to start when it is behind | YAML (boot setting, restart to change); environment `GATEWAY_DATABASE_AUTO_MIGRATE=true\|false` overrides it; the Helm migration Job sets it to `false` |

```yaml
storage:
  database:
    auto_migrate: false
```

A schema newer than the binary is refused in both modes, as before, now with stage `database schema newer than this binary` and the versions. The console shows the effective value and its source (Default, YAML or Environment) as the last row of **Database startup settings**.

The order of an upgrade becomes:

1. Back up.
2. Run `gateway migrate` with the **new** release (its image or binary).
3. Roll out the new release.

An old replica still running when the schema moves ahead keeps serving: it checked the schema when it started. A replica that restarts on the old release afterwards refuses the newer schema, so finish the rollout.

#### Helm migration Job

```yaml
database:
  bundled: {enabled: false} # required: see below
  external: {enabled: true, host: db.internal.example.com, existingSecret: gateway-db-login}
migrations:
  job:
    enabled: true
    backoffLimit: 1
    activeDeadlineSeconds: 240
    ttlSecondsAfterFinished: null
    resources: {}
```

With `migrations.job.enabled`, the chart renders a Job that runs `gateway migrate` as a `pre-install,pre-upgrade` hook, with the gateway's image, `gateway.existingSecret`, `database.external` variables, trust Secret, scheduling and security context, and sets `GATEWAY_DATABASE_AUTO_MIGRATE=false` on the Deployment.

Helm creates the Job before it applies anything else of the release and waits for it: a failed Job fails `helm install`/`helm upgrade` and the Deployment is not changed, so the running Pods keep serving the previous release.

| Value | Default | Contract |
| --- | --- | --- |
| `migrations.job.enabled` | `false` | Requires `database.bundled.enabled: false`; the chart refuses the release otherwise |
| `migrations.job.backoffLimit` | `1` | 0–10 retries; each attempt resumes after the last committed step |
| `migrations.job.activeDeadlineSeconds` | `240` | 30–86400; the whole Job, every attempt included |
| `migrations.job.ttlSecondsAfterFinished` | `null` | `null` keeps the finished Job until the next hook run replaces it; 0–2592000 lets Kubernetes delete it that many seconds after it finishes |
| `migrations.job.resources` | `{}` | Empty uses the gateway's `resources` |

- **Why `database.bundled.enabled: false`, on install and upgrade alike.** One rule for both keeps the release reproducible from its values.
  - **On install:** a pre-install hook runs before the release's own objects exist, so the chart's PostgreSQL StatefulSet is not there yet and the Job would wait for a database that cannot appear.
  - **On an upgrade** that database exists, but the chart refuses the combination there too: a chart that ran the Job only on upgrades would install Pods with migrations off against an empty database, and those Pods could never start.
  - Use your own database (`database.external` or a URL in `gateway.existingSecret`). With the chart's PostgreSQL, keep the default: every Pod migrates at boot under the lock.
- **Which YAML.** Hooks also run before the release ConfigMap is updated, so the Job mounts its own copy of this revision's YAML (`<release>-gateway-migrate-config`), created just before the Job and deleted when the hooks finish. With `gateway.existingConfigMap` the Job mounts that ConfigMap: update it before the upgrade.
- **Timeouts.** Each attempt stops by itself after `storage.database.startup_timeout` + `migration_timeout` of the YAML (120 s with the shipped profile), so the default `backoffLimit` and `activeDeadlineSeconds` fit two attempts.
  - Helm waits for the hook within `--timeout` (5 minutes by default): keep `activeDeadlineSeconds` below it.
  - When the deadline kills an attempt, Kubernetes deletes its Pod and its log with it; a timeout inside the gateway is logged as `migration_failed` first.
- **Its own labels.** The Job and its Pod are labeled `app.kubernetes.io/name: gateway-migrations` (component `migrations`), like the chart's PostgreSQL has its own name: no gateway selector (Service, Deployment, topology spread, PodDisruptionBudget) reaches the finished Pod. Otherwise the PDB would count a Pod owned by a Job, fail with `jobs.batch does not implement the scale subresource`, allow zero disruptions and block every `kubectl drain`.
- **Logs.** `kubectl -n <namespace> logs job/<release>-gateway-migrate` shows `migration_applied` per step, as each commits, and `database_ready`. The Job stays after success (`hook-delete-policy: before-hook-creation`) and is replaced on the next upgrade. `helm uninstall` does not delete hooks: remove the last Job with `kubectl delete job <release>-gateway-migrate`.

Tested on 2026-11-08 on a two-node cluster, namespace of its own, with a PostgreSQL 16 reached through `database.external`:

| Step | Result |
| --- | --- |
| `helm install`, empty database | Job applied 107 migrations in 1,103 ms (`schema_from` 0 → 108, lock wait 0 ms), finished 4 s after it started; both Pods then logged `migration_mode: verify`, 0 applied, and became Ready; install took 12 s |
| Schema set back to 107, one Pod deleted | Its replacement refused to start (`database schema out of date`, versions 107 and 108) and restarted in back-off; the other Pod kept serving |
| `helm upgrade` to a new image | Job applied migration 108 in 15 ms (`schema_from` 107 → 108); the Deployment then rolled both Pods to the new image, each in verify mode; upgrade took 19 s |
| `helm upgrade` with an unreachable database host | Job failed at its 30 s deadline, the upgrade failed, the Deployment kept its previous database host and both Pods stayed Ready |
| `/api/v1/admin/config` | 11 PostgreSQL rows; `storage.database.auto_migrate` value `false`, source `environment` |
| PDB on, finished Job kept | PDB `SufficientPods`, 2 healthy, 1 disruption allowed; the Service lists only the two gateway Pods; a server-side dry-run eviction of a gateway Pod and a dry-run `kubectl drain` of its node both accepted |

Run again on 2026-11-20 on a three-zone GKE cluster (Kubernetes 1.36.4, one `e2-standard-2` node per zone), PostgreSQL 16.15:

| Case | Result |
| --- | --- |
| Three replicas created together (scale 0 → 3) on an empty database, `auto_migrate: true` | One Pod applied the 187 migrations (`schema_from` 0 → 192, 6,034 ms, lock wait 2 ms); the other two waited on the advisory lock (`pg_locks` sampled every 100 ms: one granted holder, two waiting backends) and logged `migrations_applied: 0` after waiting 4,637 and 5,738 ms. All three reached `database_ready`, none restarted, each version is recorded once, and the schema dump equals the one of a database migrated by rolling upgrades |
| Job mode, `helm install --no-hooks` on an empty database | `gateway migrate --check` exit 3 (0 of 187); both Pods refused to start with stage `database schema out of date`, naming `gateway migrate` |
| Job mode, `helm upgrade` with hooks | The Job applied the 187 migrations in 9 s; both Pods then started with `migration_mode: verify`; `gateway migrate --check` exit 0 |
| Job mode upgrade under load, 26 pending migrations | While the Job applied the 26 migrations (1,007 ms), the old Pods served 120 of 120 requests |

#### Kustomize and other tools

The root Kustomization keeps migrating at boot. To run the step yourself, add a Job and the override in your overlay:

```yaml
# my-overlay/kustomization.yaml
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
namespace: m7gtw # required: without it the Job keeps the unhashed ConfigMap name
resources:
  - ../path/to/m7gtw
  - migrate-job.yaml
patches:
  - target: {kind: Deployment, name: m7gtw}
    patch: |-
      - op: add
        path: /spec/template/spec/containers/0/env/-
        value: {name: GATEWAY_DATABASE_AUTO_MIGRATE, value: "false"}
```

```yaml
# my-overlay/migrate-job.yaml
apiVersion: batch/v1
kind: Job
metadata:
  name: m7gtw-migrate
spec:
  backoffLimit: 1
  activeDeadlineSeconds: 240
  template:
    spec:
      restartPolicy: Never
      securityContext: {runAsNonRoot: true, seccompProfile: {type: RuntimeDefault}}
      containers:
        - name: migrate
          image: gateway:local # the same image as the Deployment
          args: [migrate]
          envFrom:
            - secretRef: {name: gateway-secrets}
          env:
            - {name: GATEWAY_CONFIG, value: /etc/gateway/gateway.yaml}
          securityContext: {allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: {drop: [ALL]}}
          volumeMounts:
            - {name: config, mountPath: /etc/gateway, readOnly: true}
      volumes:
        - name: config
          configMap:
            name: gateway-config # Kustomize appends the same hash as the Deployment's
```

`kubectl apply -k` has no ordering: the Job and the new Pods start together. New Pods that start before the Job finishes refuse to start and restart in back-off, while the old Pods keep serving (`maxUnavailable: 0`), and they become Ready once the Job completes.

To keep the rollout waiting:

1. Apply the Job first and wait for it:

   ```sh
   kubectl -n m7gtw wait --for=condition=complete job/m7gtw-migrate --timeout=5m
   ```

2. Then apply the overlay.

A Job's Pod template is immutable: delete the finished Job before applying a new image.

```sh
kubectl -n m7gtw delete job m7gtw-migrate
```

The overlay above was rendered with `kubectl kustomize` (the Job mounts the hashed ConfigMap and the Deployment gets the override); it was not applied to a cluster.

Outside Kubernetes, run `gateway migrate` (same `GATEWAY_CONFIG` and database URL as the server) from the deploy pipeline before replacing the processes, and check it with `gateway migrate --check` (exit 3 means pending).

### How a schema upgrade runs

Migration 458 adds nullable valuation proof and recalculation metadata to the usage ledger. It preserves existing amounts and request fingerprints without a data rewrite. To return to a version before this schema, restore the pre-upgrade backup.

Migration 460 adds the nullable managed-key update time without rewriting keys. Existing keys have an unknown update time until changed. To return to an older binary after migrating, restore the pre-upgrade backup.

PostgreSQL records each applied migration in `gateway_schema_migrations`. How an upgrade runs:

- Startup owns a dedicated database session and holds the migration advisory lock across the upgrade, so replicas that start together apply each migration once.
- Each missing migration runs in its own transaction: its SQL and history marker commit together.
- If a later step fails, the completed prefix remains, the failed step rolls back and the next startup resumes after the cause is corrected.
- The existing migration timeout bounds the operation; the dedicated session closes on every exit.

- Unsupported history, including a newer unknown version, is refused before any pending migration is applied.
- A high version alone never stands in for missing earlier migrations.
- Preserve the history table, its timestamps and the data when moving a database; do not erase markers to bypass a failure.

:::caution[Back up and test on a copy first]
Back up first and test the upgrade against a copy before production rollout. The checks above do not cover manual schema changes or binary downgrades. Never edit migration markers to bypass a failure.
:::

### Provider credential validation

Static provider credentials may not hold HTTP-invalid ASCII controls (C0 except HTAB, and DEL). What the validation does:

- Invalid YAML-resolved values prevent startup.
- Invalid/missing later rotations return503 without a provider attempt.
- API/console secret writes refuse invalid values without changing metadata, version, ciphertext or audit.

Repair the declared external value and retry; do not turn off security checks or replace the database.

## Keep clocks in sync

Keep the clocks of the nodes, the gateway, and PostgreSQL in sync. RPM, leases, and receipt timestamps use the database clock; a clock that runs ahead can push recent events out of the query window and confuse the reading of traces.

A long-lived receipt may stay pending while its actual operation renews the lease; age since acceptance alone is not abandonment. Inspect `durable_lease_renew_failed` and the [receipt recovery procedure](/docs/features/durable-usage/#diagnosing-a-long-running-receipt), and never replay inference to recover a receipt.

## Turn on budgets

To turn on [budgets and TPM](/docs/features/budgets-and-tpm/):

1. Review connections, approved rates, subjects, and ceilings.
2. Turn on the flags.
3. Roll out to **all** replicas before announcing the limit.

On rollback, preserve the tables and do not reset counters. A provider failure or an aggregate invoice does not authorize releasing unknown reservations: use [reconciliation](/docs/features/quota-finance/).

## Replaceable infrastructure

Start with the standalone profile: your own PostgreSQL and in-memory cache, with no Redis or Memcached. To replace a piece:

1. Change the endpoint in the YAML and in the Secret.
2. Validate connectivity, TLS, failure, and recovery in the environment.
3. Back up before touching durable data.

The guides for each piece:

- [Local or managed PostgreSQL](/docs/operate/managed-postgres/): pool, TLS and mTLS, backup, cutover, restore.
- [Cache backends](/docs/operate/cache-backends/): Redis and Memcached.
- [Network](/docs/operate/network-configuration/): proxy, CA, mTLS, and timeouts.

In a cache incident, the gateway keeps going without cache, after authorization. In a PostgreSQL incident, whatever depends on it fails closed. Do not turn off TLS or release unknown balance to recover availability.

## Emergency stop (panic)

In an incident that is out of control, a global admin triggers **!panic** in the console or through the API:

```bash
curl -X POST https://gateway.example.com/api/v1/admin/panic \
  -H "X-CSRF-Token: $CSRF" -b "$COOKIE_FILE" -d '{"reason": "provider incident"}'
```

- **Inference:** new requests while engaged and in-flight calls interrupted before headers get `503 gateway_panic`.
  - An unfinished response or stream whose headers were sent is interrupted without changing its sent HTTP status, reporting a normal end or replaying the call.
  - A client cancellation or deadline that happened first retains its own classification.
  - The policy stop is not a provider-health failure.
- **Background processes:** they pause; batches and evals resume where they left off.
- **Stay up:** console, administrative API, health, and metrics.
- **Replicas:** all of them stop within 5 s.
- **Release:** `DELETE /api/v1/admin/panic` or the **Release** button on the red banner.

### `emergency_stop` flag

| Field | Value |
| --- | --- |
| What it does | Allows engaging the emergency stop: `POST /api/v1/admin/panic` and the console's **!panic** |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A session with `features:manage` (held only by global admins) can engage the stop described above |
| When off | `POST /api/v1/admin/panic` answers `404 feature_disabled` ("Emergency stop is disabled"). A stop already engaged stays enforced; `GET /api/v1/admin/panic` still reads it and `DELETE /api/v1/admin/panic` still releases it |
| Requires | Nothing else |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/emergency_stop` when `feature_management` is on |

```yaml
features:
  emergency_stop: true
```

See also [incident response](/docs/security/incident-response/).

## Verify lifecycle configuration

Use [graceful shutdown](/docs/operate/shutdown/) for YAML defaults, overrides, safe applied-source inspection and rollout checks.

- Validate before starting; an invalid lifecycle override now fails before database/exporter startup.
- During a controlled SIGTERM test, correlate admission refusal, existing-stream completion/cancellation and persisted usage/receipts by request and trace IDs.
- Size the external deadline beyond application drain/shutdown and cleanup; the 180s shipped grace and 40s Helm allowance are sizing defaults, not a whole-process exit guarantee.
- External ConfigMap/Secret contents require operator alignment.

## Inspect Go runtime policy

Validate the [runtime YAML](/docs/operate/runtime-configuration/) and compare configured policy with actual startup observations for each replica after rollout.

- Exact bytes matter for non-MiB environment values and the disabled soft-cap sentinel.
- An Environment source can legitimately show Go's fallback 100 for malformed `GOGC`.
- A malformed `GOMEMLIMIT` may terminate before the application starts or exports logs; gateway redaction cannot intercept that Go diagnostic.
- Distinguish GC soft limits from admission and OS limits, preserve headroom, and measure workload-specific tuning separately.

## Interpret persistence and recovery outcomes

A provider HTTP 200 is not proof of event persistence, and a completed durable receipt is not proof of financial settlement. Use the captured IDs and the relevant receipt/ledger states; unknown work is not released or replayed by inference.

During a database failure, a safe configuration view may return its last valid snapshot while database-backed authority, reads and mutations fail. See [the operation contracts](/docs/operate/persistence-contracts/) for exact boundaries and recovery ownership.

## Realtime policy rollout

- **Before enabling:** back up PostgreSQL before enabling [`realtime_management`](/docs/features/realtime/#realtime_management-flag).
- **After a save:** policy saves converge asynchronously. Compare the dedicated endpoint on each replica; existing connections deliberately retain their snapshots.
- **Turning it off:** Flagoff restores the baseline for new requests without deleting the override or existing leases.
- **Retrying:** on `configuration_sync_pending`, read current version/state before retrying.

[Full policy and reversion](/docs/features/realtime/#manage-policy-without-reconnecting-existing-sessions).

## Destination policy rollout and loss accounting

The policy is nonsecret instance and tuning settings.

- **Before enabling:** back up PostgreSQL before enabling `log_destination_management`.
- **Templates:** keep approved template IDs stable: update/revert saved references before deleting or renaming a YAML template.
- **What stays in YAML:** endpoint/credential/profile changes require operator YAML and rollout.
- **Convergence:** compare policy versions per replica; a success is not instantaneous cluster convergence or acknowledgement of every queued log.
- **Loss accounting:** inspect current-generation destination counters and `dropped_during_reconfiguration`. Queues are volatile; older superseded workers may be cancelled to bound ownership.
- **Retrying:** read current version after `configuration_sync_pending` before retrying.

[Detailed lifecycle](/docs/features/observability/#generations-loss-and-recovery).

## Restart-required settings rollout

1. Back up PostgreSQL.
2. Keep YAML as the per-instance baseline. Enable [`boot_settings_management`](/docs/operate/http-input-limits/#boot_settings_management-flag) only in a storage-backed profile; an already-enabled YAML feature such as `feature_management` must still cause PostgreSQL to open when the management flag itself is persisted. A DSN alone with all storage features disabled is not a database-flag discovery mechanism.
3. Read the current version and local instance ID, then save the complete three-field policy through the API/console. Inspect raw override, desired values/sources and the unchanged applied observation. A global version change alone does not mean restart is pending.
4. Check environment masking before rollout: nonempty `GATEWAY_HTTP_READ_TIMEOUT` still wins and is captured once. Remove/update that deployment override explicitly if the console policy should take effect. Offline `gateway validate` checks YAML/ENV only, not persisted desired state.
5. Restart replicas explicitly using the chosen deployment system. Check each new instance's actual values/sources and pending state; no cluster-wide atomic adoption or automatic restart is promised. Preserve unrelated readiness, shutdown, stream and pool settings.
6. To revert, delete the override at its current version and restart again where the baseline differs.
   - Disabling management keeps the saved override dormant and affects next-startup selection only.
   - Invalid persisted boot policy stops startup before listen; fix/revert using another healthy supporting instance or restore a tested backup, never edit migration history.
   - Runtime database/read failures retain the last valid snapshot.

Source ownership is part of pending state, including equal-valued console/default transitions.

The dedicated panel and the safe startup record are authoritative for console provenance. This finite writer does not provision infrastructure or replace the [HTTP contract](/docs/operate/http-input-limits/#save-changes-for-the-next-startup).

## Trial activation recovery

Before enabling `enterprise_trial`:

1. Back up PostgreSQL.
2. Verify the compiled public trust catalog.

Trial state is shared in PostgreSQL, survives key reversion/restart and is not a deletion/retention target.

- The states `expired` and `clock_rollback` are terminal: repair clock synchronization and activate a definitive key using the existing license API/console; do not reset ledger rows to extend a trial.
- Preserve activation/audit history with backups.
- A new database or full historical restore is an explicit offline trust limitation, not a certified anti-rollback mechanism.

[Licensing and classification](/docs/operate/licensing/).

## Organization plan ceiling rollout

1. Back up PostgreSQL before enabling `organization_plan_entitlements`.
2. Keep the required `organizations` and `plan_entitlements` flags enabled.
3. Prepare actual organization IDs and bindings; inspect effective source/version in Plans & entitlements.
4. Test an allowed team and a restricted team before rollout.

Turning it off and reverting:

- Disabling only the organization flag makes assignments dormant while preserving team ceilings; re-enabling restores them.
- A versioned revert restores YAML or no additional ceiling, with audit.
- Referenced active-organization assignments guard plan deletion even while dormant.

See [the contract and recovery boundary](/docs/features/entitlements/#optional-organization-ceiling).

## Expanded feature-plan rollout

1. Back up PostgreSQL.
2. Prepare tenant rights before enabling `feature_plan_entitlements`. The mode requires `plan_entitlements`; missing rights deny inference/resources as well as scoped product views.
3. Inspect the complete applicability catalog and use an allowed and denied team to verify the rollout.

Operator quotas, authentication, guardrails, telemetry and admission remain mandatory.

**What PostgreSQL records.** The gateway records approved YAML/flag activation.

- With the default empty vendor commercial catalog there is no commercial restriction.
- A nonempty classified edition requires PostgreSQL approval storage; first/new activation needs a valid signed key, while unchanged approved activation survives expiry/restart.
- Dormant plans are checked when enabled.
- A rejected feature/YAML activation rolls back version, override, approval and audit together.

**Recovery.**

- Renew through the normal license API/console; for a rejected startup YAML restore the last approved configuration or provide valid activation.
- Do not delete approval/trial rows.

[Plan/activation contract](/docs/features/entitlements/#recovery).

### External rankings policy rollout

The policy is one PostgreSQL override table.

- Back up before enabling `model_rankings_management`; retain the default-off `model_rankings` viewing switch and its prerequisites until the source/read profile is desired.
- The policy writer uses the existing control version/audit lock; new operations adopt refreshed duration settings, while in-flight fetches keep their captured budget.
- Save/revert never triggers inference or changes billing.

**Failures and reverting.**

- If the source fails initially, inspect the request-correlated `rankings_unavailable` failure and network reachability to the fixed original source; do not replace it with an arbitrary mirror or fabricated scores.
- A refresh failure with an existing successful snapshot returns explicit stale provenance.
- Restart clears the process-local cache.
- Use versioned override revert for the policy, or disable the feature.
- Managed store failure retains the existing last-valid configuration behavior; no other engine is silently selected.

See [rankings](/docs/features/model-rankings/).

## Public research rollout

1. Back up PostgreSQL.
2. Enable the independent default-off registry/management flags.

Inspect anonymous disclosure, global policy permissions and effective source provenance before activation.

- **Source policy:** saved source policy affects new fetches/cache lookups after replica refresh; YAML requires restart.
- **Required-source failure** serves only explicitly stale accepted data or 503.
- **Optional enrichment failure** keeps the primary catalog with an explicit warning and no unsubstantiated enrichment.
- Neither failure reconfigures routes/prices.
- **Turning it off:** disable the registry flag to stop new public reads; deleting policy restores YAML/defaults.

See [configuration, failure and recovery](/docs/features/public-model-research/).

## Activate the client-source perimeter

Before enabling [`source_ip_controls`](/docs/security/source-ip-controls/#source_ip_controls-flag):

- validate the [proxy/CIDR profile](/docs/security/source-ip-controls/);
- prevent direct bypass of trusted ingress ranges;
- include operator/IdP/provisioner recovery sources.

What to know:

- The administrative ceiling covers login/UI/API and SSO/SCIM callbacks; use the deployment control plane to restore a locked-out startup policy.
- This does not provision a proxy/firewall.
- The [`client_ip_logging` flag](/docs/security/source-ip-controls/#client_ip_logging-flag) is separately opt-in and sends only canonical stdout/OTLP metadata; configure collector access and retention explicitly.

## Rolling out provider pools

1. Keep a reviewed primary for account-bound objects; changing it or its secret does not move those objects.
2. Stage/test the [pool profile](/docs/features/provider-credentials/) before enabling weighting/cooldowns.

What to know:

- State is local and restarts cold; disabling weighting retains primary and never bypasses disabled/missing credentials.
- Back up the pool ciphertext table with the matching keyring.
- No optional cache service or managed infrastructure is provisioned.

## Conditional routing rollout

Target conditions are stored in the model JSON. Stage and enable `conditional_routing` after the normal database, configuration and key backup.

What to know:

- A configured conditional alias with the flag off is deliberately503; zero eligible targets is403 before provider/cache.
- Existing resource polling/settlement remains owner/provider-bound.

See [conditional routing](/docs/features/conditional-routing/).

## Enforced prompt rollout

To bind an [enforced system prompt](/docs/features/enforced-system-prompt/):

1. Stage a static system-only publication.
2. Bind its current revision and owner.
3. Activate the flag.

Publication or ownership loss fails protected traffic closed; restore the reviewed publication/reference. No additional infrastructure is needed.

## Provider network rollout and rotation

Mount [provider CA/mTLS/proxy references](/docs/features/provider-network/) consistently on every replica before storing profiles.

- New reference admission needs YAML/deployment rollout; file replacement alone does not promise rotation.
- Capture failure rejects a candidate and leaves the last valid snapshot; already admitted work keeps its transport until close.
- Do not restore availability through silent direct/global fallback or skipped TLS validation.

## Native passthrough rollout

1. Keep provider secrets and network mounts on the deployment boundary before storing a [passthrough policy](/docs/features/passthrough/).
2. Test the chosen native action and authorized key before enabling client traffic.

A failed operation is not replayed; missing native usage stays unknown and cannot relax a financial limit.

## See also

- [Deployment modes](/docs/operate/deployment-modes/).
- [High availability](/docs/operate/kubernetes-availability/).
- [Business continuity](/docs/security/business-continuity/): backup and restore.
