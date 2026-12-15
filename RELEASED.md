# Releases

What each published version shipped: the image digests, the chart version, the database migrations and the upgrade notes. Each release is built by the release workflow from a `v*` tag of this repository, scanned per platform, signed keyless and attested, and its digest is recorded here. The same workflow writes the release's GitHub page from `release/notes/<tag>.md` with the published digests. [CHANGELOG.md](CHANGELOG.md) says what changed.

From the release after 0.0.1, each release also attaches the gateway as one executable for Linux, macOS and Windows (amd64 and arm64) to its GitHub page, with `SHA256SUMS`, keyless signatures and build provenance: see [install from a release binary](https://m7gtw.com/docs/start/install-binary/).

## 0.1.9 (2026-12-14)

Upgrade from 0.1.8 (or an earlier 0.1.x) by changing the image tag (or the chart version) to `0.1.9`. This release changes the installers' first sign-in and the console's warning for the shared admin token: no migrations, no new flags and no API change. The Helm value `gateway.adminToken.generate` is off by default.

| Item | Value |
| --- | --- |
| Tag and commit | `v0.1.9` on commit `6640450` |
| Image | `ghcr.io/m7gtw/gateway:0.1.9`, linux/amd64 and linux/arm64 |
| Index digest | `sha256:b48d42878963192967d411dfc533a1e49a9b8c1a301c1aaa42c2f5f07118333b` |
| Platform digests | linux/amd64 `sha256:3d294de9b5d072061a55e8acbdd3aa62bd35dcdcca3b01cb31e1451050b1ea56`, linux/arm64 `sha256:e98514e9f6d6c1967b34ed558406414700caba0eae756239a3fbcaf3f89b7446` |
| Signature | keyless; certificate identity `https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.1.9`, OIDC issuer `https://token.actions.githubusercontent.com` |
| Attestations | CycloneDX SBOM on each platform manifest, SLSA build provenance on the index and on each executable |
| Helm chart | `oci://ghcr.io/m7gtw/charts/gateway`, version `0.1.9` (digest `sha256:ba62643eb8b91e984b829a9eea6fd4cc6bfc257488ce14ec342ec0f9a689fd82`) |
| Executables | six archives, the OpenAPI document and the SBOM on the [release page](https://github.com/m7gtw/gateway/releases/tag/v0.1.9); `SHA256SUMS` SHA-256 `28d243b2593059f6d0c74e06c676a0dcc777bc6161a2bdb4d81daf89aac5e9a5`, signed keyless |
| Database schema | no migration |
| Gates | pull request run [49438688947](https://github.com/m7gtw/gateway/actions/runs/49438688947) on commit `6640450`; tag run [49440727497](https://github.com/m7gtw/gateway/actions/runs/49440727497) |

```sh
cosign verify \
  --certificate-identity https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.1.9 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  -a org.opencontainers.image.version=0.1.9 \
  ghcr.io/m7gtw/gateway@sha256:b48d42878963192967d411dfc533a1e49a9b8c1a301c1aaa42c2f5f07118333b
```

## 0.1.8 (2026-12-14)

Upgrade from 0.1.7 (or an earlier 0.1.x) by changing the image tag (or the chart version) to `0.1.8`: the gateway applies migrations 448 to 457 at start, which add tables, nullable columns and `NOT VALID` checks without rewriting or scanning a table. A rollback to an older binary needs the backup taken before the upgrade. Every new feature of this release is off by default.

| Item | Value |
| --- | --- |
| Tag and commit | `v0.1.8` on commit `dc0ffa6` |
| Image | `ghcr.io/m7gtw/gateway:0.1.8`, linux/amd64 and linux/arm64 |
| Index digest | `sha256:73c801f27adbc8fa06aebe1d17966039b8f96cf01d7af4afdbeaae60a0c2fa54` |
| Platform digests | linux/amd64 `sha256:0f333aec6a0b32da63c58e591c34e14c8582fe0449425ac1becaecb8638a6502`, linux/arm64 `sha256:de458187cd1753b2f09b3b98ca042c4168f0901092b3ccfb3f679033245ea429` |
| Signature | keyless; certificate identity `https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.1.8`, OIDC issuer `https://token.actions.githubusercontent.com` |
| Attestations | CycloneDX SBOM on each platform manifest, SLSA build provenance on the index and on each executable |
| Helm chart | `oci://ghcr.io/m7gtw/charts/gateway`, version `0.1.8` (digest `sha256:73585140e60258c7acc48faf0db04ab9f193ccca1cea0f0a6ff27b02e0e3b028`) |
| Executables | six archives, the OpenAPI document and the SBOM on the [release page](https://github.com/m7gtw/gateway/releases/tag/v0.1.8); `SHA256SUMS` SHA-256 `f39c26a374bd04bbc05879b8ab061f69e842cb2eb69984770fc1aae265f913b0`, signed keyless |
| Database schema | migrations 448 to 457: MCP trail operations and ingress sessions (448), the MCP Apps policy override (449), the gateway server kind and named runtime policies (450), replay keys (451), the artifact tables, object stores, sizes, link epochs and indexes (452, 454, 455, 456), the response headers policy (453), the SCIM group's last-synced mapping (457) |
| Gates | pull request run [49232660199](https://github.com/m7gtw/gateway/actions/runs/49232660199) on commit `dc0ffa6`; tag run [49234740842](https://github.com/m7gtw/gateway/actions/runs/49234740842) |

```sh
cosign verify \
  --certificate-identity https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.1.8 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  -a org.opencontainers.image.version=0.1.8 \
  ghcr.io/m7gtw/gateway@sha256:73c801f27adbc8fa06aebe1d17966039b8f96cf01d7af4afdbeaae60a0c2fa54
```

## 0.1.7 (2026-12-14)

Upgrade from 0.1.6 (or an earlier 0.1.x) by changing the image tag (or the chart version) to `0.1.7`. This release changes only the console's layout: no migrations, no new flags and no API change.

| Item | Value |
| --- | --- |
| Tag and commit | `v0.1.7` on commit `8594606` |
| Image | `ghcr.io/m7gtw/gateway:0.1.7`, linux/amd64 and linux/arm64 |
| Index digest | `sha256:fa45bbc6817a6b76f58ad91f92a71567c41cec3c3463ab99be4921033e76c044` |
| Platform digests | linux/amd64 `sha256:15cb2da181b1d84d3ad32da31f8bb0c4b50ad3ad52f11b4539cfb1c76e43ba58`, linux/arm64 `sha256:4691c9a817b2beefe7d4d5243ea08aad5dc437aaf47acbcb8a6d7a28338b6fd0` |
| Signature | keyless; certificate identity `https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.1.7`, OIDC issuer `https://token.actions.githubusercontent.com` |
| Attestations | CycloneDX SBOM on each platform manifest, SLSA build provenance on the index and on each executable |
| Helm chart | `oci://ghcr.io/m7gtw/charts/gateway`, version `0.1.7` (digest `sha256:ea4e2d3df7496b14c582cd32b97ea268d62526807b8d4f5d97b5fc64affb8191`) |
| Executables | six archives, the OpenAPI document and the SBOM on the [release page](https://github.com/m7gtw/gateway/releases/tag/v0.1.7); `SHA256SUMS` SHA-256 `3b6971e138dbe5123717dc2219d23e1bc649b9fbc6b27ce297a5bbfaa3538aa9`, signed keyless |
| Database schema | no migration |
| Gates | pull request run [49211918555](https://github.com/m7gtw/gateway/actions/runs/49211918555) on commit `8594606`; tag run [49213835191](https://github.com/m7gtw/gateway/actions/runs/49213835191) |

```sh
cosign verify \
  --certificate-identity https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.1.7 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  -a org.opencontainers.image.version=0.1.7 \
  ghcr.io/m7gtw/gateway@sha256:fa45bbc6817a6b76f58ad91f92a71567c41cec3c3463ab99be4921033e76c044
```

## 0.1.6 (2026-12-12)

Upgrade from 0.1.5 (or an earlier 0.1.x) by changing the image tag (or the chart version) to `0.1.6`: the gateway applies migrations 445, 446 and 447 at start, which add columns with constant defaults or nullable columns to the managed keys, chat answer cache and usage events tables without rewriting them. Every new feature of this release is off by default.

| Item | Value |
| --- | --- |
| Tag and commit | `v0.1.6` on commit `3f41bcd` |
| Image | `ghcr.io/m7gtw/gateway:0.1.6`, linux/amd64 and linux/arm64 |
| Index digest | `sha256:c0a21ffdc50ff1e79184b8dc49cd40042bd7fba34d064db2949c4d4519d7d8db` |
| Platform digests | linux/amd64 `sha256:37038218e97b751b18049c5f860eb255f6c60cc93ee758612adfbc20d0005e62`, linux/arm64 `sha256:4e29f4357a0ab69ee639ecce3e9d1d724ba595e1247b5d36bd7095fb97b609f8` |
| Signature | keyless; certificate identity `https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.1.6`, OIDC issuer `https://token.actions.githubusercontent.com` |
| Attestations | CycloneDX SBOM on each platform manifest, SLSA build provenance on the index and on each executable |
| Helm chart | `oci://ghcr.io/m7gtw/charts/gateway`, version `0.1.6` (digest `sha256:7aeb101e17a3960a1b1d4eaaaab68eda17fe123ab557bbb8bf74db3ca916ab5e`) |
| Executables | six archives, the OpenAPI document and the SBOM on the [release page](https://github.com/m7gtw/gateway/releases/tag/v0.1.6); `SHA256SUMS` SHA-256 `31fde16787cd0418b1e8ce2a7b2bb009d9b77ebb5cd01acc89b24f584e63fe30`, signed keyless |
| Database schema | migrations 445 and 446 (cache-only and cache group settings on keys, the group tag on the chat answer cache), 447 (cache hit savings on usage events) |
| Gates | pull request run [49021865670](https://github.com/m7gtw/gateway/actions/runs/49021865670) on commit `3f41bcd`; tag run [49023569938](https://github.com/m7gtw/gateway/actions/runs/49023569938) |

```sh
cosign verify \
  --certificate-identity https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.1.6 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  -a org.opencontainers.image.version=0.1.6 \
  ghcr.io/m7gtw/gateway@sha256:c0a21ffdc50ff1e79184b8dc49cd40042bd7fba34d064db2949c4d4519d7d8db
```

## 0.1.5 (2026-12-12)

Upgrade from 0.1.4 (or an earlier 0.1.x) by changing the image tag (or the chart version) to `0.1.5`: the gateway applies migration 440, which adds one column, at start. Read the **Breaking** entry of the [change log](CHANGELOG.md#015---2026-12-12) first: the `secret_key` guardrail detector finds more kinds of secret, so a `block` guardrail that lists it refuses requests it used to pass; list the secret rules by name to keep the narrower set.

| Item | Value |
| --- | --- |
| Tag and commit | `v0.1.5` on commit `8998dcb` |
| Image | `ghcr.io/m7gtw/gateway:0.1.5`, linux/amd64 and linux/arm64 |
| Index digest | `sha256:972133023ace6b2a855fd402c7b1362a60840eecc171ed1a2d7c9b7f16d9f9c3` |
| Platform digests | linux/amd64 `sha256:4c4311b859a76bd5d35550c4ebef222499de1d59c7f186cc6a49e61c527091e4`, linux/arm64 `sha256:fefcf419e60fc40620bc1c3744908f2be917692474cfa2a4e820462666043bde` |
| Signature | keyless; certificate identity `https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.1.5`, OIDC issuer `https://token.actions.githubusercontent.com` |
| Attestations | CycloneDX SBOM on each platform manifest, SLSA build provenance on the index and on each executable |
| Helm chart | `oci://ghcr.io/m7gtw/charts/gateway`, version `0.1.5` (digest `sha256:fca5f2800a8861b01069e3d1a04f98116449c5f2469b6a1f646858b404d8c68c`) |
| Executables | six archives, the OpenAPI document and the SBOM on the [release page](https://github.com/m7gtw/gateway/releases/tag/v0.1.5); `SHA256SUMS` SHA-256 `806999d9d9d81ca4964d2acbe2b64bbf55373cc255963b118fa46e139f77e5e5`, signed keyless |
| Database schema | migration 440 (adds `argument_conditions` to the MCP tool approvals) |
| Gates | pull request run [48953392574](https://github.com/m7gtw/gateway/actions/runs/48953392574) on commit `8998dcb`; tag run [48955390940](https://github.com/m7gtw/gateway/actions/runs/48955390940) |

```sh
cosign verify \
  --certificate-identity https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.1.5 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  -a org.opencontainers.image.version=0.1.5 \
  ghcr.io/m7gtw/gateway@sha256:972133023ace6b2a855fd402c7b1362a60840eecc171ed1a2d7c9b7f16d9f9c3
```

## 0.1.4 (2026-12-11)

Upgrade from 0.1.0, 0.1.1 or 0.1.2 by changing the image tag (or the chart version) to `0.1.4`; there is no new migration. Read the **Breaking** entries of the [change log](CHANGELOG.md#014---2026-12-11) first: guardrails now read every inference route, tool-call arguments, agents and MCP tool calls, and agent calls, MCP tool calls, fine-tuning jobs and containers need a per-call rate under a budget policy. It also fixes an agent credential variable that console and API writers could point at any variable of the gateway (0.1.0 to 0.1.2). From this release the signatures are logged in Sigstore's Rekor v2: verify with cosign 3.0.1 or later (or 2.6.0 or later).

| Item | Value |
| --- | --- |
| Tag and commit | `v0.1.4` on commit `7aa2d90` |
| Image | `ghcr.io/m7gtw/gateway:0.1.4`, linux/amd64 and linux/arm64 |
| Index digest | `sha256:15097d273af68e7d1d6f45afecd2f7604c1825832c7bceef20d5dcb473d242af` |
| Platform digests | linux/amd64 `sha256:b221a84aa45bddbde21374470dc96ab227dd3ac54b2f55325ce30ab325bf2fd4`, linux/arm64 `sha256:4682224c6d742bdb7bf9cf6e8e1fa38d42864ec474f371376386b4fad268b2c3` |
| Signature | keyless; certificate identity `https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.1.4`, OIDC issuer `https://token.actions.githubusercontent.com` |
| Attestations | CycloneDX SBOM on each platform manifest, SLSA build provenance on the index and on each executable |
| Helm chart | `oci://ghcr.io/m7gtw/charts/gateway`, version `0.1.4` (digest `sha256:3540ecbad289d8d58babaa841c4b1deddb3101023129091479e0c0420343673d`) |
| Executables | six archives, the OpenAPI document and the SBOM on the [release page](https://github.com/m7gtw/gateway/releases/tag/v0.1.4); `SHA256SUMS` SHA-256 `37a0b3df03cefc92503bde3ca2214c5eb2fbe050cecc1be0542bbde19e8bb834`, signed keyless |
| Database schema | migration 435 (no new migration since 0.1.0) |
| Gates | pull request run [48796009891](https://github.com/m7gtw/gateway/actions/runs/48796009891) on commit `7aa2d90`; tag run [48798175001](https://github.com/m7gtw/gateway/actions/runs/48798175001) |

```sh
cosign verify \
  --certificate-identity https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.1.4 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  -a org.opencontainers.image.version=0.1.4 \
  ghcr.io/m7gtw/gateway@sha256:15097d273af68e7d1d6f45afecd2f7604c1825832c7bceef20d5dcb473d242af
```

**0.1.3 was never published.** The tag `v0.1.3` exists, but its publication stopped at the signature on 2026-12-11 while Sigstore's Rekor v1 failed uploads; nothing reached the registry or a release page. 0.1.4 ships its content.

## 0.1.2 (2026-12-10)

A release of the new pipeline (the pull request builds, the tag publishes); its change-log entries are part of [0.1.4](CHANGELOG.md#014---2026-12-11). No new migration.

| Item | Value |
| --- | --- |
| Tag and commit | `v0.1.2` on commit `f8dbe3d` |
| Image | `ghcr.io/m7gtw/gateway:0.1.2`, linux/amd64 and linux/arm64 |
| Index digest | `sha256:291821797754104539fc84ebe210779de53f1d030c0d5ec6ec9b641a4919e072` |
| Platform digests | linux/amd64 `sha256:c1904769ec4cbdce92e5854581e6221de8c87c4956fc2b943f022958e8dd12e0`, linux/arm64 `sha256:cbfdf8f3d6c93f6273c8136ef0a7b717478da5cf842e25e66323805b78cd002a` |
| Signature | keyless; certificate identity `https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.1.2`, OIDC issuer `https://token.actions.githubusercontent.com` |
| Attestations | CycloneDX SBOM on each platform manifest, SLSA build provenance on the index and on each executable |
| Helm chart | `oci://ghcr.io/m7gtw/charts/gateway`, version `0.1.2` (digest `sha256:cceeead04553d608b8f814139d0eb3879c68f6bbca55036c7704b4701ab26dd1`) |
| Executables | six archives, the OpenAPI document and the SBOM on the [release page](https://github.com/m7gtw/gateway/releases/tag/v0.1.2); `SHA256SUMS` SHA-256 `ad08e37b2518ffb1e687ef06db184089df146511a35bf0f931a2343deb822005`, signed keyless |
| Database schema | migration 435 (no new migration since 0.1.0) |

## 0.1.1 (2026-12-10)

The first release of the new pipeline; its change-log entries are part of [0.1.4](CHANGELOG.md#014---2026-12-11). No new migration.

| Item | Value |
| --- | --- |
| Tag and commit | `v0.1.1` on commit `684242e` |
| Image | `ghcr.io/m7gtw/gateway:0.1.1`, linux/amd64 and linux/arm64 |
| Index digest | `sha256:735fd3d72028188a4aec3caf2a2a11637dddd8f4feba62ce83539114c92eb0f4` |
| Platform digests | linux/amd64 `sha256:14fc59bf9a76d95e8ce6a445e074c21d8b178896ba099be5f59c2858068624f2`, linux/arm64 `sha256:48d0243eaeb814c012c8c0807ee7e6cd1d1b7234b5fb72ed0fb804739c37afe4` |
| Signature | keyless; certificate identity `https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.1.1`, OIDC issuer `https://token.actions.githubusercontent.com` |
| Attestations | CycloneDX SBOM on each platform manifest, SLSA build provenance on the index and on each executable |
| Helm chart | `oci://ghcr.io/m7gtw/charts/gateway`, version `0.1.1` (digest `sha256:d71a5e8561f22818fee516ebb82a6c6de2583d0facd2468b4e4688c86694fe2e`) |
| Executables | six archives, the OpenAPI document and the SBOM on the [release page](https://github.com/m7gtw/gateway/releases/tag/v0.1.1); `SHA256SUMS` SHA-256 `78631b168d5775debc624850afdd1d97ca25c435549e86082cf9ab8e581fb1fe`, signed keyless |
| Database schema | migration 435 (no new migration since 0.1.0) |

## 0.1.0 (2026-12-07)

Upgrade from 0.0.1 by changing the image tag (or the chart version) to `0.1.0`: the gateway applies migration 435 at start. If you sign in to the console with the read-only viewer token and use the shipped configuration, set `features.admin_viewer: true` first. Every change is in [CHANGELOG.md](CHANGELOG.md#010---2026-12-07).

| Item | Value |
| --- | --- |
| Tag and commit | `v0.1.0` on commit `b0ae6a8` |
| Image | `ghcr.io/m7gtw/gateway:0.1.0`, linux/amd64 and linux/arm64 |
| Index digest | `sha256:9e13f3180766078732e3818a527e5d9cd5f5de60c962508334e2423e90428bf6` |
| Platform digests | linux/amd64 `sha256:ff5d7e3aea24d6cb3580c6c52c25399d82cfcecc2ed0618a5c99cd3baea5ecfc`, linux/arm64 `sha256:2361f5a98383e3cd511c100606d6790bf65dfd7016ed36fb05502a651bc4f3e2` |
| Signature | keyless; certificate identity `https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.1.0`, OIDC issuer `https://token.actions.githubusercontent.com` |
| Attestations | CycloneDX SBOM on each platform manifest, SLSA build provenance on the index and on each executable |
| Helm chart | `oci://ghcr.io/m7gtw/charts/gateway`, version `0.1.0` (digest `sha256:3cb767778eaf9eddafd85b5cee430b6043518ba7b2f0ca6d3b291b3bf2de2e05`) |
| Executables | six archives (Linux, macOS, Windows on amd64 and arm64), the OpenAPI document and the SBOM on the [release page](https://github.com/m7gtw/gateway/releases/tag/v0.1.0); `SHA256SUMS` SHA-256 `5378f41210b44869b7a15361f24439eff1595a573967e93ce61e5d39d7f91a72`, signed keyless |
| Database schema | migration 435 |

Verify the image by its index digest before you run it ([verifying a release image](https://m7gtw.com/docs/operate/operations/#verifying-a-release-image)), and an executable as [install the binary](https://m7gtw.com/docs/start/install-binary/) shows:

```sh
cosign verify \
  --certificate-identity https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v0.1.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  -a org.opencontainers.image.version=0.1.0 \
  ghcr.io/m7gtw/gateway@sha256:9e13f3180766078732e3818a527e5d9cd5f5de60c962508334e2423e90428bf6
```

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
