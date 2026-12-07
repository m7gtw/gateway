# Releases

What each published version shipped: the image digests, the chart version, the database migrations and the upgrade notes. Each release is built by the release workflow from a `v*` tag of this repository, scanned per platform, signed keyless and attested, and its digest is recorded here. The same workflow writes the release's GitHub page from `release/notes/<tag>.md` with the published digests. [CHANGELOG.md](CHANGELOG.md) says what changed.

From the release after 0.0.1, each release also attaches the gateway as one executable for Linux, macOS and Windows (amd64 and arm64) to its GitHub page, with `SHA256SUMS`, keyless signatures and build provenance: see [install from a release binary](https://m7gtw.com/docs/start/install-binary/).

## 0.0.1 (2026-12-05)

The first public release. There is no earlier version to upgrade from: install it as the [Quickstart](https://m7gtw.com/docs/start/quickstart/) shows, and pin the index digest below in production.

| Item | Value |
| --- | --- |
| Tag and commit | `v0.0.1` on commit `5824dd4` |
| Image | `ghcr.io/m7gtw/gateway:0.0.1`, linux/amd64 and linux/arm64 |
| Index digest | `sha256:bb0264b7d87760554c55e32b9520606527ccd117b61b81fb32decc7d2530efde` |
| Platform digests | linux/amd64 `sha256:57f1c3889b95b521bdcfc6c7f75b6adffe7aee556e617a94d39292dda18b3f98`, linux/arm64 `sha256:c8520f6f3a48c2691d67259ec950cf4233411bdacb80dfa519b3f73cd807d8b7` |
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
  ghcr.io/m7gtw/gateway@sha256:bb0264b7d87760554c55e32b9520606527ccd117b61b81fb32decc7d2530efde
```
