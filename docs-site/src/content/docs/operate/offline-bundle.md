---
title: "Offline runtime bundle"
description: "To install the gateway in an environment without internet access, the offline bundle carries the approved gateway image, the PostgreSQL image every deploymen..."
---

To install the gateway in an environment without internet access, the offline bundle carries the approved gateway image, the PostgreSQL image every deployment mode pins, and everything needed to run them (chart, manifests, Compose, configuration and contract). It comes with a verifier that checks integrity before loading and a quick test with the network blocked. The format is `offline-runtime-bundle/v2`.

PostgreSQL is mandatory, so the bundle runs it by default: the Compose `db` service and the chart's StatefulSet use the bundled image. To use your own database instead, point `GATEWAY_DATABASE_URL` at it (and set `database.bundled.enabled: false` in the chart).

The bundle does not download images or publish anything. On its own, it does not certify a complete air-gapped environment or the security of the images.

## Profile boundary

### Which images go in

The preparer requires, all obtained from an external approval:

- `--image repository:tag` and `--expected-id sha256:...`;
- `--database-image` naming the exact pinned PostgreSQL (or an explicitly approved local alias) and its `--database-expected-id`.

The database must be the pinned digest and the same platform as the gateway. `--expected-id` is the ID `docker image inspect` shows.

The bundle names each image by its config digest instead, which is the same under the classic and the containerd image stores, and reports both as `image_id` and `database_image_id`. It records a single Linux `arm64`/`amd64` platform and any existing RepoDigests. A local image config ID is never invented as a registry digest.

Only the platform present in the daemon can be exported. There is no implicit pull/build/push and no export of every image in the daemon. [Docker save](https://docs.docker.com/reference/cli/docker/image/save/) lets you select the tag and platform; [Docker load](https://docs.docker.com/reference/cli/docker/image/load/) restores images and tags, which is why the verifier examines the manifests before loading.

### When a local tag has moved

A local tag can move even when its version text stays the same. Preparation still requires the exact pinned PostgreSQL source RepoDigest, matching platform/data-volume profile and the independently supplied local ID.

If your version tag points elsewhere, do not overwrite that operator tag: name the already pinned image with a new tag you own and pass that alias. An alias changes the name, never the approved database content.

### What the directory contains

The directory contains a fixed allowlist: the two Docker-save images, the chart, offline values, a rendered Kubernetes manifest, Compose, the bootstrap YAML, the OpenAPI, a static helper with its source, and documentation/verifiers.

It does not include `.env`, certificates, kubeconfig, Kubernetes Secrets, tokens, storage state or PostgreSQL data.

:::caution[The approved image is yours to vet]
The approved image remains the operator's responsibility: this process does not detect secrets previously written into layers and does not perform vulnerability analysis.
:::

### The bootstrap configuration

The [bootstrap](https://github.com/m7gtw/gateway/blob/main/deploy/offline/gateway.yaml) configuration enables UI, Chat and the local provider directory (`provider_catalog`); the other flags are omitted/disabled. External feeds, automatic price resolution, external OIDC/JWT, MCP and OTLP are off.

The loopback provider is a placeholder for the proof, and `GATEWAY_OFFLINE_PROVIDER_KEY` holds its credential (the bootstrap's `providers[].api_key_env`). Set it to the internal provider's key when you replace the placeholder; copy and adjust the configuration outside the bundle before pointing it at an authorized internal service.

`allow_insecure_http:true` is for local bootstrap only; use HTTPS and an appropriate policy when you deploy.

### Secrets and what stays with the operator

Secrets are external references: the gateway's keys and, for the bundled database, `GATEWAY_DATABASE_PASSWORD` and the `GATEWAY_DATABASE_URL` that points at it. Backups, retention and the internal network stay with the operator; the bundle does not perform that rollout.

The external Collector is disabled in the profile (Swagger ships with the gateway, at `/docs/swagger/`); its images are not exported without a separate profile and approval of their own.

## Prepare

The Docker daemon, Helm and the Go toolchain must be available. The only build is of the small static helper, using the stdlib and the local cache, never of the approved image.

There is no `helm dependency update`, chart download or repository access. [Helm package](https://helm.sh/docs/helm/helm_package/) packages the local chart; the values guarantee `imagePullPolicy: Never`, an explicit image and identical configuration in all three modes.

1. **Set the four approved values** you received through a channel separate from the images. Each line stops the shell with its message when the variable is missing.

   ```sh
   : "${APPROVED_IMAGE:?provide the approved tag}"
   : "${APPROVED_IMAGE_ID:?provide the local image ID approved through another channel}"
   : "${APPROVED_DATABASE_IMAGE:?provide the approved local PostgreSQL tag or owned alias}"
   : "${APPROVED_DATABASE_ID:?provide its independently approved local image ID}"
   ```

2. **Prepare the bundle** into a directory that does not exist yet (its parent must).

   ```sh
   python3 scripts/prepare-offline-bundle.py \
     --image "$APPROVED_IMAGE" --expected-id "$APPROVED_IMAGE_ID" \
     --database-image "$APPROVED_DATABASE_IMAGE" --database-expected-id "$APPROVED_DATABASE_ID" \
     --output "$TMPDIR/gateway-offline-bundle"
   ```

   You should see one JSON line with `"result": "PREPARED"`, the `profile`, `manifest_sha256`, `image_id`, `database_image_id`, `platform` (for example `linux/arm64`) and `output`.

3. **Record the three identifiers.** Keep `manifest_sha256`, `image_id` and `database_image_id` through a trusted channel separate from the directory: the load step needs them.

Preparation uses staging and publishes a new directory only after verifying every artifact. It does not overwrite existing output.

If it fails, it prints `Offline preparation FAIL: <reason>` and exits 1 (130 with `Offline preparation cancelled` on Ctrl-C). The common reasons:

| Reason | What to do |
| --- | --- |
| `Explicit tagged image and approved sha256 ID are required` | Pass a `repository:tag` (not a digest reference) and a `sha256:` ID |
| `Explicit PostgreSQL tag and approved sha256 ID are required` | The same for `--database-image` and `--database-expected-id` |
| `Preparation command failed: <first three words of the command>` | A Docker, Helm or Go command failed; `docker image inspect` there usually means the image is not in this daemon: load or build the approved image first, since nothing is pulled |
| `Local image does not match explicit approved ID` | The tag points at another image; check `docker image inspect` against the approved ID, or use an alias you own ([when a local tag has moved](#when-a-local-tag-has-moved)) |
| `PostgreSQL image must be a distinct image for the same platform` | Give a PostgreSQL image of the gateway image's platform |
| `Output must be new and its parent must exist` | Choose a new `--output` directory under an existing parent |
| `Image tag changed during export` | The tag moved while it was exported; rerun once it is stable |

The optional `--release-inputs` parameter points to an explicitly selected public snapshot with `chart/` and `openapi.yaml`; by default it uses the current versioned sources. The proof compares the packaged OpenAPI with the contract actually embedded in the image. Mixing a new source with an old image must fail.

## Verify, load and prove

### Check integrity offline

Without execution flags, the verifier uses only the Python stdlib, local files and no extraction. It does not require Docker, Helm or the network:

```sh
python3 scripts/verify-offline-bundle.py "$TMPDIR/gateway-offline-bundle"
```

You should see one JSON line with `"result": "PASS"`, the `manifest_sha256`, `image_id` and `database_image_id`, `"integrity": "checksums-not-signatures"`, `"loaded": false` and `"smoke": "not-requested"`. Compare the three identifiers with the ones you recorded when you prepared the bundle.

If it fails, it prints `Offline verification FAIL: <reason>` and exits 1, for example `artifact integrity mismatch: <file>` (a file's size or SHA-256 differs from the manifest), `unlisted or missing bundle artifact` or `bundle symlink forbidden`. Do not load a bundle that fails; obtain a new copy.

:::caution[Checksums are not authenticity]
Use a copy of the verifier obtained through a trusted channel; running a tampered script received along with the files does not establish trust. This check demonstrates checksum consistency, not authenticity. If an attacker swaps the manifest and the files together, you need a trusted external hash to detect the substitution.
:::

Signatures, publisher identity, SBOM and admission policy are outside the profile. [Helm provenance](https://helm.sh/docs/topics/provenance/) describes signatures as distinct from simple hashes; this bundle does not create a fictitious signature.

### Load and run the proof

Loading and running are explicit opt-ins and require the trusted manifest hash and both image IDs reported by the preparer:

```sh
: "${APPROVED_MANIFEST_SHA256:?hash received through the trusted channel}"
python3 scripts/verify-offline-bundle.py "$TMPDIR/gateway-offline-bundle" \
  --expected-manifest-sha256 "$APPROVED_MANIFEST_SHA256" \
  --expected-id "$BUNDLE_IMAGE_ID" --expected-database-id "$BUNDLE_DATABASE_ID" --load --smoke
```

`BUNDLE_IMAGE_ID` and `BUNDLE_DATABASE_ID` are the `image_id` and `database_image_id` the preparer reported. You should see the same `"result": "PASS"` line, now with `"loaded": true` and `"smoke": "network-none-ui-core-synthetic-bundled-postgresql"`.

If it fails (`Offline verification FAIL: <reason>`):

| Reason | What to do |
| --- | --- |
| `Load/smoke require separately trusted manifest hash and both image IDs` | Pass `--expected-manifest-sha256`, `--expected-id` and `--expected-database-id` |
| `manifest digest differs from trusted expected value` | The manifest is not the one you recorded; do not load this copy |
| `image ID differs from trusted expected value` or `PostgreSQL image ID differs from trusted expected value` | An expected ID does not match the bundle; check the recorded values |
| `Existing image tag differs; refusing to overwrite it` | The daemon already has the tag on another image; remove that tag only if it is yours to remove, or load into another daemon |
| `Bundled PostgreSQL readiness timed out` or `Network-none gateway readiness timed out` | A proof container did not become ready within its deadline; the proof's own resources are removed, and you can rerun it |
| `Offline UI/core probe failed: <output>` | The helper's checks failed; its output names the check |

1. **Before loading,** it creates a private copy and verifies the hashes again.
2. **It refuses to overwrite an existing tag that points to a different image:** for the bundle platform, `docker image inspect --platform` must resolve the tag to the archive's config or image manifest digest, with the same layers.
3. **The proof then runs that verified ID** with `--platform`, never the tag.

The tools need a Docker that supports `image inspect --platform`. It uses the Docker environment the operator already chose, without switching contexts, printing certificates or persisting credentials. Do not remove or re-add production tags to test the inverse case: use a temporary tag of your own.

### What the proof starts

The proof starts only its own resources, with random names:

- the bundled PostgreSQL with `--network=none` and its own data volume;
- a volume and a stopped staging container to copy the configuration/helper;
- a `--pull=never --read-only` gateway runtime that joins the database's network namespace (loopback only), with no published ports and with memory/pids/CPU limits.

It works with a remote daemon through the volume, without depending on bind mounts of client paths. [Docker network none](https://docs.docker.com/engine/network/drivers/none/) leaves only loopback in the container.

### What the proof checks

`/gateway healthcheck` tests readiness. The helper runs inside the same namespace and serves a fake provider exclusively on `127.0.0.1`. It:

- checks GET of the UI/assets/CSP and the OpenAPI;
- denies an invalid key without sending anything;
- performs exactly one authorized synthetic inference with correlation and credential substitution.

The helper's deadline is 15s; processes, commands and cleanup also have deadlines. Synthetic keys exist only in the environment or in a temporary `0600` file and are discarded. The summary does not print tokens or payloads.

## Verifier limits

- Manifest at most 1 MiB; a fixed allowlist of files/directories, with no links, absolute names, `..`, backslashes, Windows drives, duplicates or special types.
- Image file up to 2 GiB, at most 4,096 physical headers and 128 layers; expanded chart up to 32 MiB/256 headers. PAX/GNU extended TAR headers, sparse files and links are refused before the parser. It is not a universal importer for every Docker/Helm file format.
- Docker/OCI manifests must point to a single approved image/tag/platform, the correct config ID and consistent blobs. One build attestation (in-toto SBOM/provenance) bound to that image manifest is accepted and its blobs verified; it is never loaded as an image. Legacy v1Compatibility metadata from the export may form only a limited chain with no additional tags; an unknown format fails closed.
- Helm, Compose and Kubernetes values must keep the bundle's image/config; the chart and the bundle must share the same OpenAPI. The bundle references an external Secret and does not create a Secret.
- The smoke test covers the platform of the image actually approved. It does not prove every cluster, engine, architecture, external database, internal provider or multi-region operation. Each node must receive the approved image; importing into the test daemon does not distribute the image to the Kubernetes nodes.

## Deploy from the bundle

To deploy, load/verify both images in each node's runtime or use an approved internal registry; provide the Secrets externally.

| Mode | What to use |
| --- | --- |
| Helm | `deploy/values.offline.json` and the local chart. It runs the bundled database through `database.bundled` |
| Compose | `deploy/compose.json` with the operator's environment |
| Kubernetes | `deploy/kubernetes.yaml` |

Under Compose, both services run with a read-only root filesystem, no Linux capability and `no-new-privileges`, PostgreSQL as its image's user 70. The gateway publishes 8080 on loopback only (the bootstrap allows plain HTTP for local use; put your TLS proxy in front to reach it from elsewhere).

:::danger[Replace the placeholder first]
Do not apply the profile without replacing the provider placeholder and reviewing flags and access.
:::

### The secrets every mode needs

The gateway reads these from its environment (Compose) or from the Secret `gateway-secrets` (Helm and the rendered manifest), which the bundle references and never creates:

- `GATEWAY_CLIENT_KEY_SHA256`, `GATEWAY_UI_ADMIN_SHA256` and `GATEWAY_UI_SESSION_KEY`: the gateway's client key hash, console admin token hash and session key;
- `GATEWAY_OFFLINE_PROVIDER_KEY`: the credential of the provider in the bootstrap configuration;
- `GATEWAY_DATABASE_URL`, and `GATEWAY_DATABASE_PASSWORD` for the bundled PostgreSQL.

### Deploy with Compose, step by step

Run these from the bundle directory, with the six values above exported in the shell (`GATEWAY_DATABASE_URL` pointing at the `db` service on port 5432).

1. **Load both images** into the Docker daemon.

   ```sh
   docker load -i images/gateway.tar
   docker load -i images/postgres.tar
   ```

2. **Start the services.** Nothing is pulled (`pull_policy: never`).

   ```sh
   docker compose -f deploy/compose.json up -d
   ```

3. **Verify readiness.**

   ```sh
   curl -s -o /dev/null -w "%{http_code}\n" http://127.0.0.1:8080/health/ready
   ```

   You should see `200`.

If it fails: `set GATEWAY_DATABASE_PASSWORD (earlier named GATEWAY_POSTGRES_PASSWORD)` means the database password is not exported; a gateway that restarts logs one `startup_failed` record whose `stage` names the cause, such as `PostgreSQL is required` when `GATEWAY_DATABASE_URL` is missing.

### Deploy with Helm, step by step

1. **Make both images available on every node,** by loading `images/gateway.tar` and `images/postgres.tar` into each node's container runtime, or by pushing them to your approved internal registry and changing the image in a copy of the values. The values set `pullPolicy: Never`, so a node without the image cannot start the Pod.

2. **Create the namespace and the Secret** from a file holding the six values as `NAME=value` lines.

   ```sh
   kubectl create namespace m7gtw
   kubectl -n m7gtw create secret generic gateway-secrets --from-env-file=gateway-secrets.env
   ```

3. **Install the chart from the bundle.**

   ```sh
   helm upgrade --install gateway charts/gateway.tgz -n m7gtw \
     -f deploy/values.offline.json --atomic --wait --timeout 15m
   ```

4. **Verify** that the gateway and `gateway-postgres` Pods are `Running` and ready.

   ```sh
   kubectl -n m7gtw get pods
   ```

If it fails: a Pod in `ErrImageNeverPull` runs on a node that does not have the image (step 1); a gateway Pod that restarts names its cause in a `startup_failed` record (`kubectl -n m7gtw logs`).

The rendered `deploy/kubernetes.yaml` is the same chart, rendered as release `offline-gateway` in the namespace `gateway`: create that namespace and the `gateway-secrets` Secret in it, then apply it with `kubectl apply --server-side -f deploy/kubernetes.yaml`.

Changing operational copies does not modify the approved bundle and requires a new review. Rollback requires a compatible image/config/schema and backups of your own.

## See also

- [Deployment modes](https://m7gtw.com/docs/operate/deployment-modes/).
- [Operations on Kubernetes](https://m7gtw.com/docs/operate/operations/).

## Cancellation, cleanup and certification scope

### Ordinary cancellation

Ordinary SIGTERM and Ctrl-C enter the tools' cleanup paths and exit nonzero with a finite cancellation message.

- Cleanup revalidates run labels and deletes containers by the inspected immutable ID, so replacement names do not authorize deletion.
- Docker volumes use their exact run-owned names/labels.
- Cleanup failure is an error.

### After SIGKILL, daemon loss or host failure

SIGKILL, daemon loss and host failure cannot guarantee automatic cleanup. Preserve the selected Docker context and daemon identity, then inspect the exact `gateway-offline-*`/`gateway-edition-*` run labels, names and mounts in that daemon before scoped recovery.

The tools do not emit a startup receipt; record those identities beforehand when interruption recovery is required.

:::danger[Never prune by image or age]
Never prune the daemon or delete resources based on image/age alone.
:::

### What was exercised

The exercised profile is one Linux/ARM64 bundle with the pinned PostgreSQL, UI/core API and a synthetic loopback provider under Docker network-none. The gateway and database share only that isolated loopback namespace; no host port or public provider is used.

Installed images, ordinary lifecycle and a tampered payload are checked separately from manifest checksum consistency.

Not inferred from it: other architectures, full disconnected Kubernetes clusters, every optional integration, provider accounts, publisher signatures/SBOM/security qualification and a complete air-gap environment. The optional Python client wheel/NPX package and a documentation-site build are separate artifacts; the runtime bundle does not require them.
