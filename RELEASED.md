# Releases

What each published version shipped: the image digests, the chart version, the database migrations and the upgrade notes. Each release is built by the release workflow from a `v*` tag of this repository, scanned per platform, signed keyless and attested, and its digest is recorded here. [CHANGELOG.md](CHANGELOG.md) says what changed.

## 0.0.1 (2026-12-05)

The first public release. There is no earlier version to upgrade from: install it as the [Quickstart](https://m7gtw.com/docs/start/quickstart/) shows, and pin the index digest below in production. The rows marked pending are filled in from the release workflow's record of the tag run.

| Item | Value |
| --- | --- |
| Tag and commit | `v0.0.1` (commit pending) |
| Image | `ghcr.io/m7gtw/gateway:0.0.1`, linux/amd64 and linux/arm64 |
| Index digest | pending |
| Platform digests | linux/amd64 pending, linux/arm64 pending |
| Signature | keyless; certificate identity `https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.0.1`, OIDC issuer `https://token.actions.githubusercontent.com` |
| Attestations | CycloneDX SBOM on each platform manifest, SLSA build provenance on the index |
| Helm chart | `oci://ghcr.io/m7gtw/charts/gateway`, version `0.0.1` |
| Database schema | migration 421 |

Verify the image by its index digest before you run it ([verifying a release image](https://m7gtw.com/docs/operate/operations/#verifying-a-release-image)):

```sh
cosign verify \
  --certificate-identity https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.0.1 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  -a org.opencontainers.image.version=0.0.1 \
  ghcr.io/m7gtw/gateway@sha256:INDEX_DIGEST
```
