---
name: release
description: Cut an m7gtw release end to end, from the version bump to the published image, the verified signatures, the release notes, the docs deployed and the blog posts of every feature it ships. Use for every release, final or candidate; it is the only way a release is made.
---

# Release

The whole procedure of a release, so it never depends on memory. Run the steps in order; each names the command and what you should see. A step that fails stops the release until it is fixed: never skip one, never move a tag.

`<version>` is `x.y.z` (a final) or `x.y.z-rc.N` (a private candidate: steps 11 to 13 do not apply); `<tag>` is `v<version>`.

## Before you start

- `main` is green on the fast gate and every change meant for this release is merged, and the public `main`'s latest push run passed its release jobs (a release promotes a `main` that is already green; a red release job on `main` is fixed before the bump, not found by it).
- `scripts/check-release-content.py` passes: every user-facing entry under `[Unreleased]` links its docs page, every new feature and flag links its English post (written as the maintainers' blog guide describes).
- The private lists (personal data, other products' names) are the repository's Actions secrets `PRIVATE_DATA_VALUES` and `NEUTRAL_NAMES_LIST`; the CI's private-lists job fails closed without them.

## Steps

1. **Version bump.** Set `<version>` in `deploy/npx/package.json`, the executable's default (`version` in `cmd/gateway/command.go`), `info.version` of `api/openapi.yaml` and the Helm chart's `version` and `appVersion` (`deploy/helm/gateway/Chart.yaml`), all without the `v` (`TestDevelopmentVersionMatchesTheNPXPackage` holds them equal). Move every place that pins the released image to it: the hosted-platform templates and Terraform defaults in `deploy/platforms/` and `.do/`, `deploy/terraform/local`, the README's and the Quickstart's examples (`git grep -n '<previous version>'` lists them). Refresh the API contract baseline in the isolated runner, which copies the file it writes back: `python3 scripts/sandbox.py run --writes api/openapi-release-surface.txt -- env GATEWAY_REFRESH_API_BASELINE=<version> go test ./api -run TestAPIContractAgainstRelease`, then the same without the variable (and without `--writes`) passes. Only the paths `--writes` names come back; any other change is shown as a diff and refused. Put the same `<version>` in the examples of `docs/install-binary.md` (they name the newest release with binaries).
2. **Change log.** `CHANGELOG.md` is the one change log, and it is public. Close its `[Unreleased]` as `## [<version>] - <date>` and open an empty `[Unreleased]` above it; every entry is written for users and links its docs page, and the entries of new features and flags link their posts (`scripts/check-release-content.py` checks both). At the bottom, point `[Unreleased]` at `compare/<tag>...HEAD` and add the line of `<version>` (`compare/<previous tag>...<tag>`). The release gate fails without the declared version's section. The **Breaking** entries move with the section: `TestAPIContractAgainstRelease` reads them only under `[Unreleased]`, and the baseline refreshed in step 1 already holds the new contract.
3. **Notes.** Write `release/notes/<tag>.md`, the body of the GitHub release page: what it is, install (`docker pull ghcr.io/m7gtw/gateway:<version>`, `helm install ... --version <version>`, and one line pointing at the binaries below with `https://m7gtw.com/docs/start/install-binary/`; the workflow appends the file list, their SHA-256 and the verification commands itself, so the notes never repeat them), verify (the `cosign verify` and `gh attestation verify` commands of step 10, with the digest left for the workflow), and a link to the release post `https://m7gtw.com/blog/m7gtw-<x-y-z>/`. The tag's version job refuses a tag without it.
4. **Release gate, the local half.** The heavy groups no longer run here: the public CI runs the whole release gate on the merged commit on every push to `main` (step 7), and the tag needs every one of those jobs green. What stays is `scripts/quality-gate.sh release-local`: the release gate minus the sections marked `public_ci`, plus the Go tests the export itself changes (`python3 scripts/sandbox.py run -- python3 scripts/release_local_go.py plan` lists them, from the isolated runner). Like every gate it runs in the isolated runner (AGENTS.md rule 15): commit steps 1 to 3, then

    ```sh
    sh scripts/quality-gate.sh release-local    # checks, security, the site specs and the Go tests the export changes
    ```

    One call runs the four groups with work, one after the other (one sandbox run at a time holds the runner's volumes), about 25 minutes by the host's figures until measured in the runner. `GATEWAY_GATE_GROUP=<group>` repeats one group after a fix. The `checks` group runs `scripts/check-release-content.py --release-gate`: the declared version's section exists in `CHANGELOG.md`, its entries link docs pages that changed since the last release, and every feature post it ships is written (no scaffold text). A section whose inputs did not change since its last pass is reused by the gate records and says so.
5. **Pull request.** Look at every new image or PDF first. With step 4 green on the commit of steps 1 to 3, from the release branch: `python3 scripts/integration-pipeline.py --title 'm7gtw <version>'`. It reuses step 4's gate sections, squashes the branch into one commit by the neutral identity, opens the pull request, waits for the four required checks and fast-forwards `main` to the very commit they passed on.
6. **Site.** The same command then waits for `Deploy the site` on that commit: the docs of the new version go live now; the feature posts are still drafts and stay out of the build. If the deploy run fails, fix the cause and rerun it (`gh run rerun <run> --repo m7gtw/gateway --failed`); `sh scripts/deploy-site.sh` is the manual fallback.
7. **Public CI, the heavy half.** Once the pull request's checks pass (about 6 min) and `main` moves to its commit, and that push runs the release gate on the public tree: 19 jobs by group and shard, at most 12 at a time, about 32 min (estimate until measured). Then, from any machine signed in to GitHub:

    ```sh
    python3 scripts/release-evidence.py check --repository m7gtw/gateway --sha <public commit>
    ```

    It must print `release evidence: push run <id> passed all <n> release jobs`. A failed shard: fix the cause if it is a defect (a new commit, a new pull request, a new push run), or, for a failure the shard's log shows is not about the commit, rerun only it: `gh run rerun <run> --repo m7gtw/gateway --failed` (the evidence check takes each job's latest attempt; the jobs hand each other nothing, so a partial rerun loses nothing here, unlike step 9's). A run cancelled while it waited (a later push to `main` took its place) has no failed job: `--failed` cannot fix it; rerun it whole (`gh run rerun <run> --repo m7gtw/gateway`) or push again, and check again. The tag's version job runs the same check and refuses the tag otherwise. The commit is the squash of the release branch step 4 ran on: the same tree.
8. **Tag.** In the public clone: `git tag <tag> && git push origin <tag>`. A tag cannot be moved: GitHub keeps the release and the registry keeps the digest, and a version is never rebuilt with other bytes. If the run fails after the push, fix it and cut the next version (or the next `-rc.N`); never delete and re-push a tag.
9. **Approve.** The publish job waits in the protected `release` environment: Actions, the run, **Review deployments**, approve. Only then is anything pushed to GHCR. The release page is written by the workflow's release-page job from `release/notes/<tag>.md` with the digests, never by a person or a personal token. If a job of the run failed, a scan leg included, use **Re-run all jobs**, never **Re-run failed jobs**: a partial re-run may lose the digests the other scan leg stated (the amd64 leg's SBOM digests), and the publish job then stops at its digest check.
10. **Verify without credentials.** From a machine logged in to nothing, never this one (AGENTS.md rule 15: the released executable is m7gtw's code): a throwaway VM or container with none of this machine's files or credentials:

    ```sh
    cosign verify \
      --certificate-identity https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/<tag> \
      --certificate-oidc-issuer https://token.actions.githubusercontent.com \
      ghcr.io/m7gtw/gateway@<index digest>
    gh attestation verify oci://ghcr.io/m7gtw/gateway@<index digest> --repo m7gtw/gateway
    docker pull ghcr.io/m7gtw/gateway:<version>
    helm pull oci://ghcr.io/m7gtw/charts/gateway --version <version>
    gh release download <tag> --repo m7gtw/gateway --dir assets && cd assets
    sha256sum --check SHA256SUMS
    cosign verify-blob --bundle SHA256SUMS.sigstore.json \
      --certificate-identity https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/<tag> \
      --certificate-oidc-issuer https://token.actions.githubusercontent.com SHA256SUMS
    gh attestation verify m7gtw-<version>-linux-amd64.tar.gz --repo m7gtw/gateway
    ```

    The first four pass anonymously (`gh` needs a sign-in of any account). The release page must hold 16 files; `sha256sum` reports eight `OK` (the signatures are not listed in `SHA256SUMS`). Unpack the archive of your machine and run `gateway version`: the version, the tagged commit and `"modified":false`. On the first release with binaries, also start a Windows executable on Windows, which no earlier check ran. A package of a personal account is created private on its first push and does not follow the repository's visibility: on the first publication of a new package, a maintainer makes it public by hand (package settings, **Change visibility**), then the pulls above are retried.
11. **Record.** Copy the digests, the chart digest, the SHA-256 of `SHA256SUMS` (the record's `assets`), the tag run and the gates from the run's `release-record` artifact and summary into the version's section of `RELEASED.md`, the public release record (newest first, as the earlier ones: the upgrade note, the table, the verification command). The gates are two lines: the push run the version job accepted (its summary names it) and the four release-local groups' runs with their commit (the gate records' report names each, and any reuse).
12. **Blog.** `python3 scripts/sandbox.py run --writes 'site/landing/src/content/blog/**.md' -- python3 scripts/publish-release-posts.py <version>` (in the isolated runner; the posts it writes come back): every post the version's sections link leaves draft with the release date and a line linking the release page, and the release post `m7gtw-<x-y-z>` is written (or its list updated) linking each of them. A second run prints `nothing to do`. Read the release post and add a paragraph of your own above **What it ships** if the release needs it.
13. **Record the release for the checks.** `python3 scripts/sandbox.py run --writes scripts/release-content-baseline.json -- python3 scripts/check-release-content.py --record-baseline` (in the isolated runner): writes the version, `HEAD` and the flag catalog to `scripts/release-content-baseline.json`. From now on every gate checks this release's posts are published and linked, and new entries and flags are compared with it. Then `python3 scripts/sandbox.py run -- python3 scripts/check-release-content.py` must print `OK`.
14. **Docs and site.** Commit steps 11 to 13 on a branch and integrate it: `python3 scripts/integration-pipeline.py --title 'm7gtw <version>: release record and posts'`. After the merge `Deploy the site` deploys only what changed, which now includes the posts, the release post and the feeds, and prints what it uploaded; the pipeline waits for it. If that run fails, fix the cause and rerun it until it passes; the release is not done before that.
15. **Check the live site.** `curl -sI https://m7gtw.com/blog/m7gtw-<x-y-z>/` answers 200; the post is on `https://m7gtw.com/blog/releases/rss.xml`; the docs pages the change log links answer 200.

## Who does what

- The maintainer cutting the release runs every step except 9 and the first-publication visibility change of step 10, which need a repository administrator (an approval in GitHub and a package setting).
- A feature change never releases, pushes or deploys; it delivers its feature with its docs page, its CHANGELOG entry linking the page and its English post as a draft.
