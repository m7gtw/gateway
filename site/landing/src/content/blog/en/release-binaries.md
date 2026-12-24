---
title: "One executable on every release"
description: "Each m7gtw release attaches the gateway for Linux, macOS and Windows, signed and listed with its checksums, next to the container image."
date: 2026-12-07
author: team
category: article
tags: [deploy, security]
docs:
  - title: Install from a release binary
    href: /docs/start/install-binary/
  - title: Release publishing controls
    href: /docs/security/secure-development/#release-publishing-controls
  - title: Deployment modes
    href: /docs/operate/deployment-modes/#binary-and-npx
draft: false
---

m7gtw is one Go executable with the console embedded. Until now you got it as a container image, or you built it. Each release now also attaches it to its GitHub release page, ready to run on a virtual machine or a laptop with no Docker, Node or Go.

## What a release attaches

Six archives: Linux, macOS and Windows, each for amd64 and arm64. Next to them sit the OpenAPI document of that version, a CycloneDX SBOM, a `SHA256SUMS` file and one signature file for each archive and for the checksums. An archive holds the executable, both licences, the third-party notices and the default configuration as a reference.

The executable is the same build as the image: same version, same features, same flags. It still needs a PostgreSQL that you provide.

## Built once, checked in every job

CI builds all six targets during the pull request. After the merge, Deliver locates the candidate for the merged tree and version and packages the executables it already built.

Deliver verifies the artifact digests and the candidate jobs' checksums. It packages the source SBOM with the executables and checks the final release files before publishing the page.

## Signed like the image

The delivery workflow signs each archive and the checksum file keyless and attests each file's build provenance. The release page lists each file's SHA-256 and verification commands. Use this identity for v0.1.10 and later.

```sh
sha256sum --check --ignore-missing SHA256SUMS
cosign verify-blob --bundle SHA256SUMS.sigstore.json \
  --certificate-identity "https://github.com/m7gtw/gateway/.github/workflows/deliver.yml@refs/heads/main" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  SHA256SUMS
```

`RELEASED.md` gives the exact verification command for releases v0.1.9 and earlier, which `release.yml` signed at their release tag.

The checksum proves the archive is the file the release lists. The signature proves the release workflow wrote that list.

## From download to the console

The executable makes its own tokens: `gateway keygen` prints a token and its SHA-256, and the gateway keeps only the hash. With seven variables set, the first start on a fresh database took 4 seconds on our validation machine, schema migrations included.

:::reproduce
`scripts/rehearse-release-binaries.sh` builds the six archives in an isolated rehearsal, checks each executable's format and build settings, signs them with a throw-away key and proves that a changed file does not verify. It takes about two and a half minutes. The steps for a real download are in [install from a release binary](https://m7gtw.com/docs/start/install-binary/).
:::

Shipped in [m7gtw 0.1.0](https://github.com/m7gtw/gateway/releases/tag/v0.1.0).
