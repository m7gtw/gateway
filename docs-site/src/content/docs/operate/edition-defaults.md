---
title: "Build-time feature defaults"
description: "Edit internal/config/edition/defaults.json before building a distribution. This versioned file selects boolean defaults from the existing flag catalog; it do..."
---

Edit `internal/config/edition/defaults.json` before building a distribution. This versioned file selects boolean defaults from the existing flag catalog; it does not grant an administrative permission or define an enterprise license.

```json
{"version":1,"defaults":{"docs_site":false}}
```

The `defaults` object is deliberately sparse. An omitted flag preserves both its existing compiled fallback and its existing shipped profile value. The shipped empty object uses the validation profile, which defaults every flag on in both editions. Missing configuration or an Enterprise licence keeps the affected feature inactive. Explicit selections change the compiled fallback and the generated default profile.

Unknown flags, non-booleans, duplicate members, unsupported versions and missing prerequisites fail the build tools. Prerequisites involving storage, secrets and model policy are still checked at gateway startup; the builder never invents them.

Run `go run ./cmd/edition -catalog` to list every known flag and its compiled fallback. `-template` prints an empty valid manifest; `-check` validates the manifest and the bundled profile. An explicit value in a custom profile takes precedence over the catalog fallback.

## Change a build default, step by step

1. **Find the flag and its current fallback.**

   ```sh
   go run ./cmd/edition -catalog
   ```

   You should see one JSON array of `{"id": ..., "fallback": ...}` objects, one per catalog flag.

2. **Add the selection** to `internal/config/edition/defaults.json`, for example `{"version":1,"defaults":{"docs_site":false}}`.

3. **Validate the manifest and the bundled profile.**

   ```sh
   go run ./cmd/edition -check
   ```

   You should see no output and exit status 0.

4. **Build the matching artifacts** into a new directory.

   ```sh
   scripts/build-gateway.sh /absolute/new/output
   ```

5. **Verify the build.** `/absolute/new/output/gateway edition` prints the embedded manifest; it should match `config/edition-defaults.json` in the same output directory.

If it fails, the tool prints `edition generation failed: <reason>` and exits 1:

| Reason | What to do |
| --- | --- |
| `invalid edition manifest: require version 1 and unique known boolean defaults` | Fix the version, a misspelled flag ID, a non-boolean value or a duplicate member |
| `invalid edition manifest: feature <old> was renamed to <new>` | Use the new flag ID |
| `edition flag <flag> requires <parent>` | Also select the prerequisite flag, or leave the flag out |
| `edition flag <flag> requires budget_limits or tpm_limits` | Select one of the two |
| `select exactly one output mode` | Pass only one of `-catalog`, `-template`, `-check` or `-out` |

## Matching distribution artifacts

`scripts/build-gateway.sh /absolute/new/output` builds the executable, manifest and matching default profiles. The output includes `config/gateway.yaml`, `config/edition-defaults.json`, a Helm chart directory, the Compose file and Kubernetes resources. Build the console and documentation before compiling Go; the script does this. Use the profiles from that output directory for this build. A source checkout's old YAML is an explicit configuration and may intentionally override the compiled defaults.

The Docker image and NPX package generate their shipped profile from the same embedded manifest during packaging. The generated Compose profile uses a prebuilt image: set its existing image selector to the image built with this edition. It does not contain a checkout or build context; the source Compose file retains its developer build option. Helm, Compose and Kubernetes deployments use the matching generated files; edit those or supply an explicit operator profile as needed. Changing an image alone does not rewrite an external ConfigMap or an existing Helm value.

For an explicit native configuration, run `GATEWAY_CONFIG=/absolute/output/config/gateway.yaml /absolute/output/gateway`. Explicit YAML values and versioned console overrides retain their normal precedence. Removing a console override restores that build's selected YAML or compiled fallback. Selection changes require a new build and deployment; they do not change an already running instance.

`gateway edition` prints the embedded versioned manifest without reading environment variables, resolving credentials or starting services. Compare it with the packaged `edition-defaults.json` when identifying a build. No provider credentials belong in this file.

## Offline bundle boundary

The fixed offline bootstrap remains an explicit, trusted smoke-test profile, independent of product defaults. Its trusted hash is not replaced by a value supplied by the bundle. The bundle additionally carries `config/defaults.yaml` and `config/edition-defaults.json` in its complete integrity map. Preparation verifies that the explicitly approved local image reports the same edition manifest, using a short utility container with no network or volumes and exact cleanup. These advisory default artifacts do not replace the fixed bootstrap or certify a new deployment channel.

## Commercial classification is separate

The optional vendor catalog `internal/config/edition/enterprise.json` classifies feature administration independently of boolean defaults. It ships empty; choosing the free/enterprise cutoff is deferred. Licensing and trial behavior, permission scope, recovery exceptions and validation are described in [license activation](/docs/operate/licensing/#enterprise-classification-at-build-time). Do not use operational defaults as commercial entitlements.
