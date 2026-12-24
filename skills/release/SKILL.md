---
name: release
description: Release m7gtw by merging a passing product pull request. Choose the version label, verify the published artifacts and signatures, and roll back through a revert pull request.
---

# Release

A product merge to `main` is a release. CI builds the candidate for the pull request's tree and version. Deliver promotes that candidate after the merge. Documentation and site-only changes follow the site workflow when they touch its inputs. [Continuous integration](../../docs/ci.md)

## Choose the version before merging

- Leave both release labels unset for a patch. Use this for fixes and for a revert that rolls back a release.
- Apply `release:minor` for a new backward-compatible feature.
- Apply `release:major` for a breaking change. If both labels are present, major wins.

Add user-facing changes to `[Unreleased]` in `CHANGELOG.md`. Link the relevant documentation and draft feature post as required by the contributor guide. Deliver uses the entries added since the previous tag for the release page.

Use the normal integration pipeline. Confirm `required` is green and the candidate carries the version implied by the current tags and labels. If either changes, rerun CI on the pull request before merging. Deliver needs a candidate from a successful run for the merged tree and the selected version.

## Watch delivery

Find the Deliver run for the merge commit and watch it. For sensitive changes, an authorized reviewer approves the `release` environment before promotion.

```sh
gh run list --repo m7gtw/gateway --workflow deliver.yml --branch main --commit "$MERGE_SHA"
gh run watch "$RUN_ID" --repo m7gtw/gateway --exit-status
gh release view "v$VERSION" --repo m7gtw/gateway
```

Check the release page for the version, new changelog entries, image and chart digests, and downloadable assets. The Deliver run's `delivery-record` identifies the original CI run and build revision. If there is an infrastructure failure, follow the maintainer rerun procedure. [Infrastructure reruns](../../docs/ci.md#failures-that-are-not-about-the-commit)

## Verify publication

Set `VERSION` to the published version without `v`. Copy `IMAGE_DIGEST` and `CHART_DIGEST` from the release page. Use cosign v3, GitHub CLI and an empty download directory.

```sh
IDENTITY=https://github.com/m7gtw/gateway/.github/workflows/deliver.yml@refs/heads/main
ISSUER=https://token.actions.githubusercontent.com
SIGNER=m7gtw/gateway/.github/workflows/deliver.yml
IMAGE="ghcr.io/m7gtw/gateway@$IMAGE_DIGEST"
CHART="ghcr.io/m7gtw/charts/gateway@$CHART_DIGEST"

cosign verify --certificate-identity "$IDENTITY" --certificate-oidc-issuer "$ISSUER" "$IMAGE"
cosign verify --certificate-identity "$IDENTITY" --certificate-oidc-issuer "$ISSUER" "$CHART"
gh attestation verify "oci://$IMAGE" --repo m7gtw/gateway \
  --signer-workflow "$SIGNER" --source-ref refs/heads/main

gh release download "v$VERSION" --repo m7gtw/gateway --dir assets
cd assets
cosign verify-blob --bundle SHA256SUMS.sigstore.json \
  --certificate-identity "$IDENTITY" --certificate-oidc-issuer "$ISSUER" SHA256SUMS
sha256sum --check SHA256SUMS
gh attestation verify "m7gtw-$VERSION-linux-amd64.tar.gz" --repo m7gtw/gateway \
  --signer-workflow "$SIGNER" --source-ref refs/heads/main
```

For v0.1.9 and earlier, use the signer identity recorded for that tag in [RELEASED.md](../../RELEASED.md).

## Publish the release post

The blog convention is an English release post under `site/landing/src/content/blog/en/`, named `m7gtw-X-Y-Z.md` with category `release` and the published version in its front matter. Link to the GitHub release page and the feature posts for the entries it shipped. Publish those feature drafts with their release links. A site-only pull request can ship these updates, then the site workflow publishes the site and feeds.

Deliver leaves `RELEASED.md` as the historical record. Use the GitHub release page and the Deliver run's artifact for the current record.

## Roll back

Open a pull request that reverts the affected change. Leave both release labels unset. Run it through the same checks and merge to publish a new patch. Keep every published tag in place. Never move or delete one.
