---
title: "One executable on every release"
description: "Each m7gtw release attaches the gateway for Linux, macOS and Windows, scanned, signed and listed with its checksums, next to the container image."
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

The release workflow cross-compiles the six targets with the build settings of the image, then packs them with no clock, user or file order in the bytes. Two builds of one commit from empty caches gave byte-identical archives on our validation machine.

Each later job checks what it downloads against a digest the job that made it stated, never against the copy it downloaded: the archives against the build job's, the SBOM against the scan job's, and the signed set against the publish job's before the page is written. The scan jobs read the executables out of the archives, confirm each was built for its target by the Go toolchain the source declares, and scan them offline with the same advisory data as the image. A finding stops the release, and so does an executable a scanner could not read.

## Signed like the image

The job that publishes waits for a maintainer's approval. It signs each archive and the checksum file keyless, with the workflow's identity at that tag, and attests the build provenance of every file. The release page lists each file with its SHA-256 and the commands that verify a download:

```sh
sha256sum --check --ignore-missing SHA256SUMS
cosign verify-blob --bundle SHA256SUMS.sigstore.json \
  --certificate-identity "https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/vX.Y.Z" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  SHA256SUMS
```

The checksum proves the archive is the file the release lists. The signature proves the release workflow wrote that list.

## From download to the console

The executable makes its own tokens: `gateway keygen` prints a token and its SHA-256, and the gateway keeps only the hash. With seven variables set, the first start on a fresh database took 4 seconds on our validation machine, schema migrations included.

:::reproduce
`scripts/rehearse-release-binaries.sh` builds the six archives on your machine, checks each executable's format and build settings, signs them with a throw-away key and proves that a changed file does not verify. It takes about two and a half minutes. The steps for a real download are in [install from a release binary](https://m7gtw.com/docs/start/install-binary/).
:::

Shipped in [m7gtw 0.1.0](https://github.com/m7gtw/gateway/releases/tag/v0.1.0).
