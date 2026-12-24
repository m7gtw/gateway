# Continuous integration

Every pull request goes through **CI**. Its one required check is `required`. A merge to `main` that changes the product triggers **Deliver**, which publishes the candidate CI already built. Site changes have their own deploy workflow. [Secure development](secure-development.md) · [Release procedure](../skills/release/SKILL.md)

## From a change to a release

Start on a branch cut from `origin/main`. Commit the change and run `python3 scripts/integration-pipeline.py --title TITLE --body-file FILE` with the pull request description. The script tests the affected Go packages and changed scripts or test files in the isolated runner. It squashes the branch into one commit under the project's neutral identity and opens the pull request.

The script waits for `required` on that commit and fast-forwards `main`. When the change touches site inputs, it also waits for the site deploy. A failed step stops the script. Run the same command after fixing the cause to resume. Follow the description and review requirements below.

## What runs when

`pipeline.yml` runs on pull requests, pushes to `main` and manual dispatch. Plan compares a pull request head with its merge base on `main`. A push uses the previous tip when available. If the selected base is the head itself, Plan uses its parent. Plan classifies product and site changes and records the candidate's git tree and version. A pull request adding more than 400 net test lines needs a `Test budget: REASON` line in the description.

`scripts/ci/affected.py` finds changed Go packages and their transitive importers, including test imports. Shared inputs and unknown paths select all testable packages. The package list determines whether to add the Go and PostgreSQL shards. A console-only change exercises the embedded Go package in the console job. Site selection reads the deploy workflow's push paths through `scripts/site-paths.py`.

The supply-chain gate runs first for jobs that build, test or run the main scans. Plan and independent checks can run alongside it. It checks pins, requires new Go and npm versions to be at least seven days old, verifies Go modules, and runs locked npm installs with lifecycle scripts disabled. It rejects known-malicious packages using a pinned matcher and a verified advisory snapshot. A supply-chain failure blocks the dependent jobs and makes `required` fail.

| Job | When | What it checks |
| --- | --- | --- |
| Gate matrix | Every run | Static 1/3, 2/3 and 3/3 always (3/3 is the deprecated-API analysis alone). When Go is affected, unit 1/2 and 2/2 and PostgreSQL 1/6 through 6/6. These are stages of `scripts/quality-gate.sh public`. The database shards use isolated, owned test services. |
| Console | Console changes | TypeScript typecheck, console build and tests, plus `go vet` and Go tests for the embedded console package. |
| End-to-end journeys | Go or console changes | Chromium drives the real gateway and PostgreSQL. A loopback provider stub supplies deterministic responses. The test inventory is in [critical journeys](../web/tests/journeys.md). |
| Site build | Site deploy paths change | The documentation and landing site build through `scripts/build-site.sh`, just as in the deploy. |
| Scan | Every run after supply-chain | OSV rejects newly introduced vulnerabilities and any high or critical finding. Govulncheck checks reachable Go vulnerabilities, zizmor checks workflows, and Gitleaks scans commits in `origin/main..HEAD`. |
| Semgrep CE | Pull requests and manual runs | Security rules at the pinned commit. The job summary lists findings and exceptions. |
| Dependency review | Pull requests | The reusable `dependency-review.yml` checks added or upgraded dependencies for vulnerabilities from low severity and for licenses against the policy. |
| Private lists | Same-repository pull requests other than Dependabot, plus manual runs | Check private data in files and commit metadata and other product names in the tree. A missing list fails the job when it is selected. |
| Review | Pull requests | Check the current description for the sensitive-path review record. Check the branch, title and commits for task IDs. Run actionlint. |
| Candidate image | Product changes | Build native Linux amd64 and arm64 image archives. Trivy blocks high and critical vulnerabilities. Syft writes a CycloneDX SBOM for each platform. |
| Candidate binaries | Product changes | Build executables for Linux, macOS and Windows on amd64 and arm64. Record the stamped version and payload checksum for each target. |
| `required` | Every run | Check that each job succeeded or skipped exactly as selected. For product changes, require all eight producer checksums and upload their record. |

Main push runs execute their selected checks and can seed caches. Their candidates aren’t used for promotion. CodeQL runs on every push to `main` and weekly, not on pull requests: its two 7-10 minute jobs held two of the 20 concurrent runners while the gate waited, and it never gated a merge. A CodeQL finding therefore appears after the merge and its release, never before. The PR gate includes Semgrep and the static security checks.

The **Daily** workflow runs on `main` each day. Its matrix has seven race shards, two fuzz shards, eight browser shards, two packaging shards, one dynamic scan and one security job. The browser round includes the mocked console suite and site browser checks. The dynamic scan runs both profiles and judges their coverage floors in one job. The security job installs the pinned security tools and runs `scripts/security-scan.sh` (gosec, golangci, deadcode, npm audit, gitleaks and trivy) over the tree. A red run opens or updates an issue for the next pull request to fix.

## Reading the results

Open the CI run summary for the affected suites and the jobs they selected. If `required` fails, follow the job name in its log to the failing step. Fix a test or scanner finding on the branch. Record an accepted scanner exception and its reason in the same change.

Semgrep uses the pinned security rules. Each accepted finding in `.semgrep-exceptions.yaml` names the rule, exact file, count and reason. The summary reports findings and any taint-analysis timeouts that prevent a verdict on an existing exception.

### Failures that are not about the commit

`rerun-infrastructure-failures.yml` runs every 15 minutes and on demand. It reviews recent failures and reruns failed jobs when every failure has a recognized infrastructure cause or follows from one. Examples include a lost runner, an action download failure, or a registry or signing service outage. It allows three attempts in total, then opens an issue. A failed test or a scanner finding calls for a fix.

Deliver failures with a recognized infrastructure cause get a maintainer issue. Once the service recovers, the maintainer can run `gh run rerun RUN_ID --repo m7gtw/gateway --failed` and approve promotion if GitHub asks. The scheduled workflow limits automated retries to one per pass and waits when two other runs are queued or running.

## Branch protection

`.github/ruleset.json` protects the default branch from deletion and non-fast-forward updates, with no bypass actors. It requires the GitHub Actions check `required`. The ruleset does not require strict up-to-date checks. The integration script checks the relationship of the tested commit to `main` before fast-forwarding it.

### The pull request's description

The integration script requires this section. Name what ran, distinguish real integrations from stand-ins, and explain any remaining gap.

```markdown
## Verification

- Ran: <checks and results>
- Real or stand-in: <what was real and what used a stand-in>
- Not verified: <gap and reason, or none>
```

### Sensitive paths and the review record

A non-author checks the diff and contract for counterexamples and regressions. When a change touches a path in `scripts/sensitive-paths.txt`, include the review record. The list covers paths such as money, authentication and sessions, migrations, workflows and release files. The integration script checks the record before opening the pull request. CI reads the current description so a rerun sees an edit.

```markdown
## Review record

- Reviewer: <non-author reviewer>
- Read: <files and every area touched>
- Result: <findings and outcome>
```

## Publishing a release

A product merge is a release. Changes limited to documentation, the site, release notes, issue templates, the README, the changelog or the historical release record skip promotion.

The next version starts from the highest final `vX.Y.Z` tag. A patch is the default. Use `release:minor` or `release:major` for the corresponding bump. Choose the label before the passing candidate build. If it changes, rerun CI on the pull request so the candidate carries the intended version. The major label takes precedence if both are present.

Deliver matches the merged git tree and version to a successful same-repository pull request or manual CI run. It downloads the complete candidate from that one run and checks GitHub's artifact digests, the producer checksums and the version stamp. Candidate artifacts expire after 30 days. A product merge without a matching candidate fails promotion.

Promotion assembles the scanned images into a multi-platform index, packages the existing executables, checks the source SBOM's licenses, and publishes the image and Helm chart to GHCR. For sensitive paths it waits for approval in the `release` environment. It checks both the previous and current sensitive-path list. Other product changes use `release-automatic`, with no approval or secrets. Restrict both environments to `main` and require reviewers on `release`.

A maintainer can dispatch Deliver on `main` with a successful CI `run_id` when recovering a delivery. It still requires the correct tree and version. Delivery also checks that the merge is still the tip of `main`.

### Release page

After promotion succeeds, Deliver verifies the release files and publishes the tag and GitHub release page. Its notes contain only the changelog entries added since the previous release tag. The page carries the image and chart digests, executable archives, OpenAPI document, source SBOM, checksums and signature bundles for the public release. The run's `delivery-record` artifact records the candidate run, tree, version and published digests.

### Signatures

Public releases use cosign v3 with GitHub Actions OIDC. Deliver signs the image index and chart by digest and signs the release files. It attaches the platform CycloneDX SBOMs and GitHub build provenance for the image, and GitHub build provenance for the checksummed files.

Use the certificate identity `https://github.com/m7gtw/gateway/.github/workflows/deliver.yml@refs/heads/main` and issuer `https://token.actions.githubusercontent.com`. For v0.1.9 and earlier, `release.yml` signed at the release tag. See the historical [release record](../RELEASED.md) and the [current verification commands](../skills/release/SKILL.md#verify-publication).

## Secrets and permissions

Workflows start with no default token permissions. Each job grants only what it needs. Checkouts disable credential persistence. Test, build and scan jobs use read permissions. Plan, review and delivery classification also read pull requests.

| Job | Credentials and permissions |
| --- | --- |
| Private lists | `PRIVATE_DATA_VALUES` and `NEUTRAL_NAMES_LIST` in trusted runs. Fork and Dependabot pull requests lack these secrets. |
| Deliver promotion | `contents: read` and `actions: read` for candidate lookup and downloads, `packages: write` for GHCR, and `id-token: write` and `attestations: write` for signing and provenance. |
| Release page | `contents: write` to create the tag and GitHub release with `GITHUB_TOKEN`. |
| Daily reporting | `issues: write` to report a failed daily run. |
| Infrastructure reruns | `contents: read`, `checks: read`, `actions: write` and `issues: write` to inspect failures, rerun jobs and report persistent outages. |
| Site deploy | `contents: read` and the `site` environment secrets `CLOUDFLARE_ACCOUNT_ID` and `CLOUDFLARE_PAGES_API_TOKEN`. |

## Pins

Actions use full commit SHAs with the version in a comment. External images use digests. Go uses `go.mod`, npm uses checked-in lockfiles, and the OpenAPI validation environment uses a hash-locked Python requirements file.

`scripts/check-pinned-deps.py` enforces the workflow pins. `scripts/ci-tools.lock.json` pins tools such as cosign, Trivy, Syft and Helm, plus the BuildKit and Semgrep images and Semgrep rules. `scripts/security-inputs.lock.json` records security tool and advisory pins. Installers verify checksums where declared.

## Caches

Pull requests restore CI caches. Only successful jobs on pushes to `main` save them. The gate caches Go build and staticcheck outputs by platform, stage, shard, module sums and commit, with a same-module fallback. Security tools and the known-malicious matcher use exact keys based on their locked inputs.

Candidate builds use fresh inputs without restoring a build cache. Deliver downloads the verified artifacts from the selected run. The site build and deploy use no Actions cache.

## Runner budgets

The pull request checks have a seven-minute wall-clock budget on GitHub's standard four-CPU runners. Merge to publication has a three-minute budget, excluding approval wait. Together they give a ten-minute budget from change to production. Manual runs, site deploys and the daily run have a fifteen-minute budget.

These are flow budgets. Individual job timeouts allow more time in some cases. Measure an overrun before proposing any change to check scope.

## Executable Quickstart

`scripts/run-quickstart.py check` checks the shell block markers in the [Quickstart](quickstart.md). Mark each Bash block with `<!-- run: ID -->` to execute it or `<!-- no-run: REASON -->` to show an example. The static checks catch missing or repeated markers and missing or reordered steps.

For an isolated rehearsal, `python3 scripts/run-quickstart.py run` executes the marked blocks in order with shared shell state. It checks readiness, sign-in, a completion from a simulated provider, backups and teardown. It refuses to start over existing files, a Compose project or a port in use. Use `--port`, `--image`, `--project` or `--file` to select different inputs.

## Terraform local install

`scripts/check-terraform-local.py` rehearses the [local Kubernetes with Terraform](quickstart.md#local-kubernetes-with-terraform) Quickstart in an isolated environment with Docker, k3d, Terraform, kubectl, Helm and Node. It builds and compares the published ZIP twice, then installs from the unpacked ZIP using an ephemeral cluster and registry.

The script checks the printed URLs, sign-in, a completion from a simulated provider, an empty second plan and port-forward recovery. It destroys its Terraform resources and checks cleanup. Use `--prerelease` to exercise image import and the checked-out chart, or `--image` to reuse an available image.

## Local rehearsal

The gate runs only in CI. Use the approved isolated runner for focused rehearsals that need no push. The Quickstart and Terraform scripts above exercise their setup paths with owned fixtures. Use `scripts/check-workflows.py` with the pinned zizmor for workflow lint or `scripts/semgrep-scan.py --rules RULES_CHECKOUT` with the pinned rules for Semgrep.

`scripts/rehearse-release-binaries.sh` exercises packaging, checksums and signature verification with a disposable key. `scripts/rehearse-release-signing.sh` exercises image signing with a disposable registry and key. These rehearsals require their pinned tools. The production signing identity comes from GitHub Actions.

## Deploying the site from CI

`deploy-site.yml` runs on a push to `main` that changes its listed inputs, or on manual dispatch. The list includes the docs, documentation site, landing site, OpenAPI, local Terraform bundle and shared design inputs. Site deploy runs are serialized. The integration script waits for this workflow when the changed paths match.

The build job runs `scripts/build-site.sh` without deploy secrets. It uploads `site/dist` and `site/build` as a one-day artifact. The deploy job filters the artifact, installs the locked Wrangler without lifecycle scripts, applies pending D1 migrations, updates changed knowledge index sections by hash and deploys to Cloudflare Pages. Pages reuses files it already holds by content hash.

Configure the `site` environment for `main` and scope the two Cloudflare credentials to that environment. Use a token limited to the site deploy operations. Build and deploy failures appear in the workflow run, and the integration script reports a failed deploy.
