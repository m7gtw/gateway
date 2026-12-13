# Continuous integration and release

[Secure development](secure-development.md) · [Releases](../RELEASED.md)

This page is the one description of how a change is checked, merged and released. Read it top to bottom once; after that each section stands alone. Everything named here is a file of this repository.

## The pipeline in one minute

1. **Change.** Commit on a branch cut from `origin/main`. Run the tests of what you touched in the isolated runner ([reproducing a job](#reproducing-a-job)).
2. **Pull request.** `python3 scripts/integration-pipeline.py --title TITLE --body-file FILE` opens it ([landing a change](#landing-a-change)). The workflow `ci.yml` runs the jobs the change can affect, in parallel. One check is required: the job `CI`.
3. **Main.** The pipeline fast-forwards `main` to the very commit that passed. The push checks the integrated diff. A new or rewritten branch with no comparable ancestor checks every delivery surface.
4. **Release.** A tag `v<version>` on a commit of `main` runs `release.yml`: it checks the complete set of jobs and built artifacts of the candidate pull request on that commit, waits for one approval, and publishes the bytes the pull request built ([releasing](#from-a-change-to-a-release)).
5. **Daily.** `daily.yml` scans `main` against the day's advisories and opens an issue when something turned red without a commit. It gates nothing.

| Workflow | Starts on | What it is for |
| --- | --- | --- |
| `.github/workflows/ci.yml` | pull request, push to `main` or a release branch, manual, 02:47 UTC | impact-based delivery and nightly regression |
| `.github/workflows/release.yml` | a `v*` tag | publishes what the pull request built |
| `.github/workflows/daily.yml` | 04:23 UTC, manual | detects drift, opens an issue |
| `.github/workflows/deploy-site.yml` | push to `main` that touches the site, manual | [deploys m7gtw.com](#deploying-the-site) |
| `.github/workflows/github-release.yml` | manual | re-creates a [release page](#release-page) |
| `.github/workflows/codeql.yml`, `scorecard.yml` | GitHub events and schedule | CodeQL selects affected source languages for a change and runs both when inputs are shared or scheduled. Scorecard follows its own schedule |

There is no local gate: the job scripts refuse to run on a development machine, and the pull request's run is the one full check ([AGENTS.md](../AGENTS.md) rules 15 and 16).

## The jobs of `ci.yml`

Each job is one command. "When" says whether a pull request runs it: `always`, or the area of [what a pull request runs](#what-a-pull-request-runs) that selects it. Each push has its own workflow run and checks affected delivery surfaces. The scheduled run checks every surface using the extended profile. Manual runs default to delivery and accept the optional `extended` input. "Time" is the job's measured duration on recent pull requests (2026-12-12, hosted 4-vCPU runners), then its limit; a job that reaches its limit is cancelled and fails.

| Job | Command | Why | When | Time, limit (min) |
| --- | --- | --- | --- | --- |
| What the change can affect | `go run ./scripts/ci-changes` | decides which jobs below run | always | 5 minute limit |
| Verified scanner tools | `scripts/install-security-tools.sh` | verify the pinned tools once per run and pass the same bytes by artifact ID and digest to every scanner | always | 10 minute limit |
| Static checks | `scripts/ci/static.sh checks` | tree rules, documentation and parity, release content, workflow lint, supply chain (malicious packages, dependency capabilities and health), OpenAPI, deployment files | except article-only changes | 4 to 10, 15 |
| Static go | `scripts/ci/static.sh go` | vet for other systems, formatting, logging, test hygiene, timeouts, dead code | except article-only changes | 15 minute limit |
| Static deprecated | `scripts/ci/static.sh deprecated` | runs pinned SA1019 on native and shipping cross-builds. The extended profile also checks files selected only by the race build tag | except article-only changes | 15 minute limit |
| Unit scripts | `scripts/ci/unit.sh scripts` | the tests of repository scripts and clients | policy selects scripts | part of 2.5 to 11.5 as one job, 15 |
| Unit contracts | `scripts/ci/unit.sh contracts` | design token regressions and OpenAPI validation | repository tooling or shared design inputs | 10 minute timeout |
| Unit web | `scripts/ci/unit.sh web` | console and site unit tests, builds and link check | site or shared changes | the rest of it, 15 |
| Unit console | `scripts/ci/unit.sh console` | console unit tests | isolated console changes | 15 minute limit |
| Secrets, commit and description rules, actionlint | workflow steps | gitleaks over the history, task IDs, the description's [verification and review record](#the-pull-requests-description), actionlint | always | 3 to 4, 15 |
| Personal data and other products' names | `go run ./scripts/check-private-data`, `go run ./scripts/check-neutral-names` | two lists kept as repository secrets | always (not from a fork) | 1, 10 |
| Semgrep | `scripts/semgrep-scan.py` | security rules at a pinned commit | every PR and push, with exact candidate reuse on protected main | 2 to 3, 15 |
| Security scan 1/2, 2/2 | `scripts/security-scan.sh` | govulncheck, gosec, npm audit, Trivy, licences, with live advisory data | code-bearing changes | 4 to 6 each, 15 |
| Dependency review | `actions/dependency-review-action` | a new dependency with a known vulnerability or a licence outside the policy | always (pull request only) | under 1, 10 |
| Go tests | `scripts/ci/go.sh unit` | every Go package, three balanced delivery shards, one extended coverage job | `go` | 20-minute timeout per job |
| PostgreSQL tests 1/3 to 3/3 | `scripts/ci/go.sh postgres K/3` | the gateway, the money path and the analytics store against real services | `go` | 20 minute limit |
| Prepare Go race compilation | `go test -race -c` | same-run compiled objects for the gateway and its dependencies, bound to the producer by digest | extended runs with 12 race shards | 8 minute limit |
| Race | `scripts/ci/go.sh race-critical` at delivery and `race K/12` nightly | the tests under the race detector, with every service | `race` | not yet measured in this form ([budget](#time-budget)), 20 |
| Fuzz 1/2, 2/2 | `scripts/ci/go.sh fuzz K/2` | every fuzz target for 20 seconds | extended regression | 8.5 to 11, 20 |
| Guards 1, 2 | `scripts/ci/go.sh guards N` | go vet, allocation guards, official SDKs; load profile, packages | `go` | 4.5 to 8.5 each, 15 |
| Dynamic scan 1 to 3 | `scripts/ci/dast.sh N` | OWASP ZAP against a running gateway, one pass each | `go` | 7 to 11 each, 15 |
| Dynamic scan floors | `scripts/ci/dast.sh judge` | each profile's floors over its two passes | `go` | under 1, 5 |
| Browser console | `scripts/ci/browser.sh console K/N` (3 delivery, 12 extended) | the console in a real browser | `console` | not yet measured in this form, 20 |
| Browser site | `scripts/ci/browser.sh site K/N` (1 prose, 2 delivery, 6 extended) | m7gtw.com as built, in Chromium and WebKit | `site` | not yet measured in this form, 20 |
| Site build | `scripts/build-site.sh` | the build the deploy runs | `site` | 1, 15 |
| Release image, executables, pack, scan | `scripts/build-release-*.sh`, `scripts/security-scan.sh --artifacts-only` | [the release build](#the-release-build) | `build` (never on a push) | 1.5 to 6 each, 15 |
| Release build | workflow step | every build job passed; writes the record of every digest | `build` | under 1, 5 |
| **CI** | workflow step | passes only when no job failed or was cancelled; **the required check** | always | under 1, 5 |

`scripts/test_ci_jobs.py` fails when a job script is run by no workflow, when a `scripts/test_*.py` is run by no job, when the job `CI` does not need every other job, or when a job has no time limit.

### What a pull request runs

`scripts/ci-changes` matches every changed path against its table in `scripts/ci-changes/rules.go`, first match wins, and prints the areas:

| Area | Selected by a change under | Jobs |
| --- | --- | --- |
| `go` | `internal/`, `cmd/`, `ee/`, `api/`, `config/`, `extensions/`, `deploy/`, `clients/`, `web/*.go` | Go tests, PostgreSQL tests, Guards, Dynamic scan |
| `race` | a Go file: of the gateway package, or of more than five packages, the whole round in twelve parts; else only the changed packages | Race |
| `fuzz` | whatever selects the whole race round (the fuzz targets live in the gateway package) | Fuzz |
| `console` | `web/` (not its Go files or the site's specs), `design-tokens/` | Browser console |
| `site` | `docs/`, `docs-site/`, `site/`, `api/`, `design-tokens/`, `CHANGELOG.md`, the site's specs and build scripts | Site build, Browser site |
| `build` | what the image and the executables are built from: the Go and console sources, `config/`, `api/`, `deploy/`, `Dockerfile`, `release/` (so `release/next-version`), `LICENSE` | the release build |

- **A shared input selects everything:** `go.mod`, `go.sum`, a lock file, `.github/`, anything under `scripts/` but a script's own test.
- **A path no rule names selects everything,** and the job's log says which path it was. Add its rule when you add a new kind of file.
- Guides run the repository checks. README, release records, hosted documentation and deployment templates also select their Go consumers.
- **Nightly regression on `main`.** The integrated diff selects the same delivery surfaces. The scheduled run exercises the complete regression matrix. If it catches a missed dependency, fix the selector with the regression.

To change what a path selects, edit `scripts/ci-changes/rules.go` and its test (`scripts/ci-changes/main_test.go`).

### Time budget

The end-to-end delivery budget is 900 seconds. Start a monotonic clock immediately before the first edit to the candidate checkout and keep its UTC timestamp. Stop when the changed content or runtime has been verified at its destination and all required checks for the integrated changes have finished. A release also includes approval, signing, publication, verification of the published files, and integration of the release record.

Keep the original start across queues, retries and replacement PRs. Record PR and merge SHAs, Actions run IDs, approval and publication timestamps, deployed digests and the final HTTP receipt. Record any earlier development or fixture qualification separately. The CI job reports its own elapsed time from workflow creation. The delivery result requires all applicable milestones within the same 900 seconds.

For an isolated rehearsal, dispatch `ci.yml` on the branch. With no inputs it exercises every delivery surface and creates build artifacts. Set `extended=true` to measure the exhaustive regression matrix. To measure a change on a branch, pass its full ancestor SHA as the optional `base` input. Neither mode is a publishable candidate. Release qualification requires the actual candidate pull request, its dependency review and every required shard.

| Delivery surface | Required before delivery |
| --- | --- |
| Public Markdown in the blog or hosted docs | Secret and private-data checks, Semgrep, schema, links and site build, followed by a rendered browser check. Technical source under `docs/` also runs its Go consumers. Changes to templates or code use the corresponding code profile. |
| Backend | Go unit tests, PostgreSQL integration, critical race tests for concurrency, revocation, routing, quotas and settlement, SDK/guards, DAST, static analysis, dependency and artifact scans. |
| Console | Console unit tests and critical browser journeys for login/MFA, keys, provider auth, routing, guardrails, quotas and request logs. Edited console specs also run. Console code is embedded, so its changes qualify the product build. |
| Multiple surfaces and release candidates | Union of selected surfaces. Candidates run every delivery surface and verify the SHA and digests of both image architectures, six executables and SBOMs. |

The hosted delivery check reports elapsed seconds from workflow creation and rejects a qualification exceeding 900 seconds. The delivery site browser covers headers, redirects, blog, analytics, privacy, and mobile interaction in its supported engines, along with each edited site spec. The nightly profile runs the exhaustive site and console suites, every Go package under the race detector and time-boxed fuzz campaigns. The daily scheduler also dispatches extended regression on each changed maintenance branch head once. The ordinary Go tests still execute the regression seed corpus before delivery. Public prose continues through the checks that read content. Source, dependency and image scans run for code-bearing changes.

### When a job fails

1. Open the run; the job `CI` lists each job's result. Read the failed job's log: every job script prints the command that failed, and `static.sh` lists every failed check of the job, not only the first.
2. A failure about the change: fix it in a new commit on the branch and run the pipeline again. Never retry to get green, skip a test or loosen an assertion.
3. A failure not about the change (a registry timeout, a lost runner): `gh run rerun <run> --repo m7gtw/gateway --failed` reruns only the failed jobs. A retry keeps the original start time. Once the 900-second budget expires, start a fresh qualification after fixing its cause. If a required artifact has expired (the verified scanners, race compilation, checked site and intermediate binaries are kept for one day), start a new full run to regenerate its inputs.
4. A job at its time limit is a failure to report with its log, not a limit to raise.
5. A failed run on `main` opens the issue "The full suite failed on main" (or comments on the open one). The next pull request fixes it. Investigate a red default branch before preparing the next candidate.

### Reproducing a job

A job is its script, so the same command runs in the isolated runner, a container with no credentials and no network while tests run (`scripts/sandbox.py`, always the main checkout's copy):

```sh
python3 -I -S "$(sed -n 1p ~/.config/m7gtw-sandbox/harness)/scripts/sandbox.py" --tree "$PWD" run -- sh scripts/ci/static.sh checks
python3 -I -S "$(sed -n 1p ~/.config/m7gtw-sandbox/harness)/scripts/sandbox.py" --tree "$PWD" run --postgres -- sh scripts/ci/go.sh postgres 1/3
```

`--postgres` starts the test services for the command; `--writes GLOB` brings back the files a fixer changed (`python3 scripts/gate_fix.py` applies every deterministic fix: formatters and generated pages). One runner run at a time.

### Setup and caches

`.github/actions/setup` gives a job its toolchain: Node at the `Dockerfile`'s version, Go at `go.mod`'s, Python 3.14.7, then what the job asks for (pinned tools, the locked Python environments, the security tools, the site's dependencies, the test service images, WebKit). Tools land in `~/.cache/m7gtw-tooling`, where `scripts/ci/lib.sh` finds them and where the isolated runner's image has them; no step writes `GITHUB_ENV` or `GITHUB_PATH`.

- **Who writes a cache:** only a job that passed on a push to `main` or its scheduled run (`.github/actions/seed`): the Go build caches (`static`, `go`, `postgres`, `race`), the Go module and npm caches, the pinned security tools.
- **Who reads one:** a pull request, a push to `main` and its scheduled run. A manual run and a tag read none.
- **The release build reads no cache at all** but the pinned security tools, restored by the exact key of their lock and checked against it before any scan.

## Landing a change

`main` moves only through a pull request whose job `CI` passed, as one commit by the project's neutral identity whose message is the pull request's title. `.github/ruleset.json` holds the rule (no deletion, no force push, the one required check, no bypass actor, administrators included); `.github/apply-ruleset.sh --apply` applies it, and without `--apply` prints what it would send.

`python3 scripts/integration-pipeline.py --title TITLE --body-file FILE`, from the branch, runs five resumable steps (`--status` shows them):

| Step | What it does | When it fails |
| --- | --- | --- |
| `tests` | the tests of the changed Go packages, scripts and test files, in the isolated runner | fix the test; run the command again |
| `pull-request` | squashes the branch into one commit by the neutral identity, pushes it, opens or updates the pull request | check `gh auth status`; run again |
| `checks` | waits up to 30 minutes for the job `CI` | [when a job fails](#when-a-job-fails); run again |
| `merge` | fast-forwards `main` to that very commit and deletes the branch | `main` moved meanwhile: rebase the branch, run again |
| `site` | when the commit touches the site, waits for `Deploy the site` | read that run's log |

The pull request is never merged with a button: GitHub's merge, squash or rebase writes a commit by the account that presses it, and the private-lists job reads each commit's author and committer. Pushing the checked commit keeps its hash and GitHub shows the pull request as merged.

### The pull request's description

**Every pull request says what was verified.** The pipeline is how a pull request is opened, and it starts no step until the description (`--body-file FILE`) holds this section, with each item filled in:

```markdown
## Verification

- Ran: the commands or checks that ran, and their result
- Real or stand-in: what ran against the real service, binary or provider, and what against a stand-in
- Not verified: nothing
```

`Not verified` is `nothing`, or it names what was not verified, with a `because`, and who must lift it. A missing section or item, a placeholder, or an unverified item without its reason is refused, and the refusal prints the section to fill in (`scripts/pull_request_body.py`; `scripts/test_pull_request_body.py` and `scripts/test_integration_pipeline.py` prove each refusal). A reader decides from these lines whether to open the diff; an item under `Not verified` keeps the change open ([AGENTS.md](../AGENTS.md) rules 3 and 12). An open pull request takes the new title and description on the next run of the pipeline.

### Sensitive paths and the review record

**A change to a sensitive path carries the record of its review by a second reader.** `scripts/sensitive-paths.txt` lists the paths, in five areas:

| Area | What it covers |
| --- | --- |
| `money` | usage capture, valuation, the ledger, quotas and budgets, what a caller is shown, reports |
| `authentication` | sign-in, tokens, MFA, the session keyring, permissions and roles, identity, secrets at rest, the licence |
| `migrations` | the migration runner, which lists every step, the schema steps, the analytics store's schema |
| `workflows` | the workflows, the ruleset, the integration pipeline, this list and its check |
| `release` | the scripts that build, sign, publish and record a release, and their pins |

When a pull request changes, adds, removes or renames a file on the list, its description holds this section, each item filled in:

```markdown
## Review record

- Reviewer: who read it and did not write it
- Read: what they read, naming each area the change touches
- Result: the verdict, and what was found and settled
```

- **Who reviews.** Someone who did not write the change ([AGENTS.md](../AGENTS.md) rule 2). A second agent that did not write it counts, so one maintainer working with agents can meet the rule; the [change review skill](../skills/change-review/SKILL.md) says how the review runs.
- **Where it is checked.** The pipeline refuses to open the pull request without the record, before any step. The hygiene job checks it again on the pull request (`scripts/pull_request_body.py --base … --head … --body-file …`), reading the description as it is now through the API, so editing the description and rerunning the job is enough.
- **What the check cannot know.** It proves the record exists and names the areas. Whether the reviewer really did not write the change, and whether the review was good, stays with the people who read the record. And a pull request runs its own copy of the workflow, the list and the check, as every check of a pull request does: one that edits them to pass is caught by reading its diff, which shows those files changed, not by the check.
- **The list guards itself.** A pattern that matches no tracked file fails the check, so the list follows renames. The list, its check and the workflows are on it and cannot be taken off, so shortening the list needs a recorded review too.

A pull request opened outside the pipeline (Dependabot's, a contributor's) that touches a listed path fails the hygiene job until a maintainer lands it through the pipeline with the record. `scripts/test_pull_request_body.py` proves each refusal and each area's paths.

**Pull requests are squash-merged.** A pull request becomes one commit on `main` whose message is the pull request's title (the pipeline's squash, above), so the title describes the change as a commit message would. The hygiene job (`Secrets, commit and description rules, actionlint`) fails a pull request whose commits, head branch or title carry a task ID (`go run ./scripts/check-task-ids --commits BASE..HEAD --branch BRANCH --title TITLE`, with the public tree rules' pattern, lowercase included); the public tree rules fail a file that does.

## From a change to a release

A release is one pull request, one tag and one approval.

1. **The release pull request** declares the version (`release/next-version` and the files the [release skill](../skills/release/SKILL.md) lists). Because it changes `release/next-version`, its run includes [the release build](#the-release-build) at that version.
2. **Candidate qualification.** Changing `release/next-version` selects every area, the full static analysis, both browser suites and the critical race invariants. The nightly regression profile adds the complete race and fuzz rounds. The aggregate compares each job with the impact plan. Only an own-repository candidate PR earns the qualification marker.
3. **Check, then tag.** `gh workflow run release-preflight.yml --repo m7gtw/gateway --ref main -f sha="$(git rev-parse HEAD)"` starts a read-only Linux preflight. Wait for the run named `Release evidence for <full-commit-sha>` to pass before tagging. Its summary identifies the candidate and integrated push. The publish job checks that same run and attempt again after approval. Wait for the push CI on the integrated SHA to pass, including the privacy check on its commit metadata. On protected main, a single-parent fast-forward of a complete candidate may reuse its PR qualification when the most recent run succeeded on that exact head and pre-push base. The push reruns the private-list checks. A clean checkout of the exact fast-forwarded commit can reuse the PR's successful secret scan and actionlint steps. A missing step, a dirty checkout or a scanner policy change triggers a fresh scan. It accepts the successful Semgrep job from the same complete PR run because that job scanned the exact commit with pinned rules and scanner. A change to the Semgrep exclusions or exceptions requires a fresh push scan. Changes under `.github/` or `scripts/`, changes to Go module or workspace manifests, a missing receipt or a failed API lookup select the ordinary push checks. Then `git tag v<version> <commit> && git push origin v<version>`.
4. **Approve.** `release.yml` checks the version and the candidate evidence in parallel on separate read-only runners. Both verify the tagged commit’s ancestry before running project code. Its publish job waits in the `release` environment for a maintainer's approval. Approved, it publishes within about three minutes (measured: 2.4 to 4.5).

`release.yml` builds and tests nothing. Its jobs:

| Job | What it does | When it fails |
| --- | --- | --- |
| Tag matches the declared version | the tag is `v<release/next-version>`, every pin names that version (`go run ./scripts/check-release-version`), the commit is on `main` or its release line | the tag is wrong: delete nothing; fix in a pull request and tag the next version |
| The candidate qualified this commit | Verify the candidate marker, all required matrix members and the build record for this SHA | Inspect the missing or failed jobs on the candidate run |
| Push to GHCR, record the digest | after the approval: downloads the build run's artifacts, checks each against the recorded digest, pushes the image and the chart, signs, attests ([publishing](#publishing-a-release)) | an outage of a signing service: rerun all jobs once it is back and approve again ([recovery](#release-binaries)) |
| GitHub release page | `go run ./scripts/github-release create` ([release page](#release-page)) | rerun the job |

A tag is never moved or pushed again; a release that cannot be published becomes the next version.

### The release build

The image (linux/amd64 and linux/arm64) and the executables of six targets are built once, in the pull request's run, on the pull request's own commit, from a clean tree with no cache, at the version `release/next-version` declares. Each platform's archive and executables are scanned with fresh advisory data and replayed with the network denied; the SBOMs are written; the job `Release build` records every digest in the artifact `release-build-record` (kept 30 days). The tag downloads those artifacts by the run's id and checks each against the record before anything is pushed: the bytes that were scanned are the bytes published. `scripts/build-release-image.sh`, `scripts/build-release-binaries.sh` and `scripts/security-scan.sh --publication <id> --artifacts-only` are the commands; [release binaries](#release-binaries) and [signatures](#signatures) say what each guarantees.

If the undelivered candidate artifacts have expired, qualify a fresh candidate before creating the tag.

## The daily run

`daily.yml` runs `scripts/security-scan.sh` on `main` with the day's advisory data (two jobs, 4 to 6 minutes each) and `go run ./scripts/check-release-version --recorded`, which fails while a tagged version has no `RELEASED.md` section or published release post. A failed job opens the issue "The daily run failed", or comments on the open one. Nothing reads this run: it blocks no merge and no tag.

When it fails: a new advisory is fixed by updating the dependency in a pull request, or accepted with its reason in the scanner's exceptions file; a missing release record by the last steps of the [release skill](../skills/release/SKILL.md).

## Reading the results

**Coverage.** The extended Go tests job's summary has a table of statement coverage per Go package. Delivery runs the same Go tests without coverage instrumentation. The extended report has no minimum threshold, and code that needs PostgreSQL counts as uncovered because that job runs without a database.

**Semgrep.** The Semgrep job's summary says whether the scan passed and lists every finding that is neither fixed nor accepted, with the rule, the file and the line; the `semgrep` artifact holds the full JSON. The rules are every rule with `category: security` (audit rules included) for Go, JavaScript, TypeScript and Python in the public rules repository at the pinned commit; the registry is never contacted and the engine runs with no network. `.semgrepignore` names what is not scanned (dependencies, build output, test code, benchmark tooling). A finding passes only when `.semgrep-exceptions.yaml` names its rule and its exact file, with the number of findings read in that file and a statement of why they are accepted; one entry per rule, exact paths, never a pattern. One more finding of that rule in a listed file fails (all of them are shown, since nothing tells the new one apart), and an entry that accepts more findings than exist fails as stale. Inline `nosemgrep` comments are ignored (`--disable-nosem`), no per-rule timeout cuts a rule short, and an engine error other than partial parsing of a file fails the scan. One limit no option lifts: the engine gives the taint analysis of each function a fixed time budget, and on a loaded machine more functions run out of it (239 to 341 of them in the repository's scans, against one for the same file scanned alone), so a taint finding can come and go between runs. The summary counts those functions, and an entry of a taint rule whose file had one and now shows fewer findings than it accepts is listed as not judged instead of stale; other rules' entries stay exact, a new finding still fails, and a scan that read no file fails. A rule entry can hold more than one `statement:` line, read as one text, so a private-only block that adds files also adds their reasons and the export removes both. When Semgrep reports something:

1. Read it. If it is a real problem, fix the code (the first scan fixed three: an Object-prototype key in the site's chart placeholders, a first-occurrence-only replacement, and a judge-variable path that could reach `__proto__`).
2. Only when it is not, add the file (or raise its count) in the rule's entry, or a new entry, and say why in its statement.

The scan runs in this job only. Run it alone with Docker: `python3 scripts/semgrep-scan.py --rules <checkout> [--source <tree>]`, with the rules at the commit `scripts/ci-tools.lock.json` pins.

**Secret scan.** It prints one line on success and a source-free failure otherwise; see [secret scanner inputs](secure-development.md#secret-scanner-inputs).

## Secrets and permissions

The workflows default to no permission and each job asks for what it needs. The only credential of `ci.yml` is the `GITHUB_TOKEN` Actions issues per run, read-only, plus two repository secrets read by the private-lists job alone (`PRIVATE_DATA_VALUES`, `NEUTRAL_NAMES_LIST`). The site's deploy job reads two secrets of the `site` environment.

| Job | Permissions |
| --- | --- |
| Every job of `ci.yml` and `daily.yml` but those below | `contents: read` |
| Hygiene, on a pull request | also `pull-requests: read` (the description as it is now) |
| `CI` and the daily report | `issues: write` (the one issue each opens) |
| Version and evidence (tag) | `contents: read`, `actions: read` |
| Publish (tag) | `contents: read`, `packages: write`; when the repository is public, `id-token: write` and `attestations: write` |
| Release page (tag), and `github-release.yml` | `contents: write`, after the approved publish job or in the `release` environment |
| CodeQL | `contents: read`, `security-events: write` |
| Scorecard | `contents: read`, `actions: read`, `security-events: write`, `id-token: write` |

The jobs that run the project's code and its dependencies never hold a write token. Values from the event (a title, a branch name) reach a shell only through environment variables. Every checkout sets `persist-credentials: false`.

## Pins

| Input | Where it is pinned | Updated by |
| --- | --- | --- |
| Actions (`checkout` 7.0.1, `setup-go` 7.1.0, `setup-node` 7.1.0, `setup-python` 7.1.0, `cache` 6.1.0, `upload-artifact` 7.0.2, `download-artifact` 8.0.2, `attest-build-provenance` 4.2.2, `github/codeql-action` 4.39.5 (`init`, `analyze`, `upload-sarif`), `ossf/scorecard-action` 2.6.0 and `dependency-review-action` 5.0.1) | full commit SHA in the workflow, the tag in a comment; each SHA was checked against the upstream tag (an annotated tag dereferenced to its commit), and each action's license is recorded in `scripts/check-licenses/policy.json` | Dependabot |
| Go | `toolchain go1.27.5` in `go.mod` (read by `setup-go`) | by hand, with the image's Go stage |
| Node | the `node:<version>-alpine` image of the `Dockerfile`, read by the workflow | Dependabot (Docker) |
| Python | 3.14.7, the interpreter the gate's scripts are qualified on | by hand |
| gitleaks, zizmor 1.33.1 and the release-gate scanners | `scripts/security-inputs.lock.json` (module checksums, archive SHA-256) | by hand ([pinned gate inputs](secure-development.md#pinned-gate-inputs)) |
| actionlint 1.7.12, cosign 3.1.4 (linux/amd64, and darwin/arm64 for the local rehearsal), crane 0.22.1, helm 4.2.4, kubectl 1.36.4, the Semgrep image 1.183.0 and BuildKit 0.34.2 (by digest), the Semgrep rules commit | `scripts/ci-tools.lock.json`, installed by `scripts/install-ci-tools/main.go`, which checks each Go module checksum or file SHA-256 before installing | by hand |

`scripts/check-pinned-deps.py` checks every workflow and local action (every `uses:` by commit SHA with its tag, every image by digest), so a moving reference fails the static job. The repository also refuses to run an action that is not pinned by SHA.

## Versions: release candidates and the final release

A release is either a **release candidate** `X.Y.Z-rc.N` (N from 1, no leading zero) or the **final** `X.Y.Z`; no other pre-release label and no build metadata (`+...`) is accepted as a tag. Release candidates are private: their images go to the private GHCR package, and nothing about them is public. The final `vX.Y.Z` is tagged on the commit that goes public. The first private release is `0.0.1-rc.1`; `v0.0.1` is kept for the first public one.

Every version, a candidate included, is published under its own tag only (`ghcr.io/<owner>/gateway:0.0.1-rc.1`): the workflow never writes a floating tag such as `latest` or `0.0.1`, and a version that already exists with another digest is refused, so `rc.1` is never rebuilt in place (the next candidate is `rc.2`). Making the GHCR package public is irreversible and exposes **every** version it holds: before the owner flips its visibility for the final release, delete the release-candidate versions that should stay private (package settings, or `DELETE /user/packages/container/m7gtw/versions/<id>` with a token that has `delete:packages`).

A Helm chart whose `version` is a pre-release is skipped by `helm install` from a chart repository unless `--devel` is given; installing from the source directory is unaffected.

Only the latest version receives fixes today. The workflows also accept a release line, `release/<major>.<minor>`, so one can be opened without changing them: [version support](version-support.md).

## Publishing a release

1. Declare the version in `release/next-version` (with the change log, the optional notes `release/notes/v<version>.md` and the other declarations the [release skill](../skills/release/SKILL.md) lists, when the release is a full one) in a change, integrated like any other. Its pull request's run builds, scans and records the release at that version, and the push to `main` runs every job on it; once that run ends, dispatch the read-only preflight and wait for success before tagging: `gh workflow run release-preflight.yml --repo m7gtw/gateway --ref main -f sha="$(git rev-parse HEAD)"`.
2. Tag that commit `v<version>` and push the tag. The version job refuses a tag that is not a release tag, whose version is not the one `release/next-version` declares at the commit, or on a commit that is on neither `main` nor the tag's release line. The evidence job requires the candidate PR, successful matrix members and a build record for the same SHA and version.
3. The publish job waits for the approval in the `release` environment, then downloads the run's image archives, binaries and scan evidence and checks each against the record's digests before anything is pushed: the archive against the index digest (every blob, both platform manifests), the release files against `SHA256SUMS`'s, the SBOMs against theirs. It pushes exactly that index to `ghcr.io/<owner>/gateway:<version>` and checks that the registry reports the same digest. A version is pushed once: a tag that already exists with another digest stops the job.
4. Only when the repository is public, the same job then signs that digest, attests both SBOMs and attaches GitHub's build provenance ([signatures](#signatures)).
5. The job summary and the `release-record` artifact (kept 90 days) hold the version, commit, index digest and per-platform digests, the chart's digest, and whether the image is signed, with the certificate identity when it is; record them in [RELEASED.md](../RELEASED.md).
6. The release-page job checks the record and the files against the digests the publish job stated, then creates the GitHub release ([release page](#release-page)) with the release's files attached ([release binaries](#release-binaries)). The pull request run's `release-scan-linux-amd64` and `release-scan-linux-arm64` artifacts hold each replay report, its advisory manifest digest and the image SBOM.

### The package stays private

GitHub's rules for a container package of a personal account: the first push creates it **private** (it does not take the repository's visibility); the image's `org.opencontainers.image.source` label, set by the build, links it to the repository before that push, so it takes the repository's access list; only an administrator of the package can make it public, by hand in its settings (Danger Zone), and that **cannot be undone**. There is no API for it, and `GITHUB_TOKEN` cannot change it. While the repository is private, the publish job adds two checks: before the push it refuses a package that an anonymous client can list (a public one), and after the push it checks again that an anonymous client is refused. Never change the package's visibility while the repository is private.

**Once the repository is public** its package is meant to be public: the owner makes it public by hand with the first public release, and every later version is published into it. The guard follows the same switch as the signatures: the publish job's first step reads the push event's `repository.visibility` and the live one from the API, and passes `REPOSITORY_VISIBILITY=public` to `scripts/publish-release-image.sh` only when both say `public` (then the guard is skipped and a public package is allowed), `private` otherwise (the guard applies). If the API cannot be read the step fails and nothing is pushed; the script refuses a ghcr.io push with no or another value before reading anything.

### Release page

The GitHub release page is never made with a person's token. The tag workflow's last job, `release-page`, runs after the publish job (whose approval in the `release` environment covers it; it has no environment of its own, so there is no second approval) and is the only job of any workflow here with `contents: write`. It runs `go run ./scripts/github-release create`, which:

1. takes the notes from `release/notes/<tag>.md` when it exists and is not empty, else from the `## [<version>]` section of `CHANGELOG.md`, else from its `[Unreleased]` section; no notes file or change-log entry is required before a tag;
2. after creating the release and on every retry of the tag workflow, checks the published release against the tag commit, title, notes, prerelease state and every recorded file’s name, state, size and SHA-256. An exact match completes the job. A missing digest or disagreement fails the job. Manual page creation refuses an existing release;
3. refuses a record whose SHA-256 differs from the one the publish job stated as a job output (`--record-sha256`, in the tag run), then checks the directory of release files against the record (exactly the recorded names, each with its size and SHA-256) and refuses a record with files and no directory, or the reverse;
4. runs `gh release create <tag> --verify-tag --title "m7gtw <version>"` with the notes followed by a table of the published digests (image index, each platform manifest, Helm chart) and a download section (each file with its SHA-256, the checksum command, and for a signed release the `cosign verify-blob` and `gh attestation verify` commands), `--latest` for a final version and `--prerelease --latest=false` for a candidate, and the files as arguments of the same call, so gh uploads them before it publishes the release.

To re-create a page, delete it, then dispatch **GitHub release page** (`github-release.yml`, public repository only) from `main` with the input `tag` (`vX.Y.Z`, which must exist). It runs in the `release` environment, so a maintainer approves it as for publishing, and writes the notes file of `main` byte for byte, without the digest table. The environment's deployment policy must allow `main` for this dispatch (the tag itself may predate its notes file, as `v0.0.1` does); the tag workflow's jobs keep running only from `v*` tags. `go test ./scripts/github-release` covers the refusals, the body and the exact gh calls with a stand-in gh.

### Release binaries

**What a release attaches.** Sixteen files: six archives (`m7gtw-<version>-<os>-<arch>.tar.gz` for linux and darwin, `.zip` for windows; amd64 and arm64), `m7gtw-<version>-openapi.yaml`, `m7gtw-<version>-sbom.cdx.json`, `SHA256SUMS`, and one Sigstore bundle (`<file>.sigstore.json`) for each archive and for `SHA256SUMS`. A private repository's run attaches the first nine, unsigned. Readers install from them with [install from a release binary](install-binary.md).

**The build** (`binaries` job, beside the image job, no cache) is `scripts/build-release-binaries.sh`:

- the console is built once (`npm ci`, `npm run build`, the Node version of the Dockerfile) and embedded;
- Go cross-compiles the six targets with the image's settings: `CGO_ENABLED=0`, `-trimpath`, `-buildvcs=false`, `-ldflags "-s -w"` and the version, commit and tree-state stamps, with the vendor's public licence key placed as for the image (`scripts/check-release-version/distribution_test.go` holds the two builds equal);
- `go run ./scripts/release-assets pack` writes each archive (the executable, `LICENSE`, `ee/LICENSE`, the third-party notices, the default configuration, a `README.txt`) with no clock, user or file order in the bytes: the commit time is the only time;
- the runner's own executable is read back out of its archive and must report the tagged version, the commit and an unmodified tree.

Two builds of one commit from empty Go caches, on one machine, gave byte-identical archives. The job's only output is the SHA-256 of `SHA256SUMS`; the scan and publish jobs check the files they download against it. The job takes its Go from `go.mod`'s `toolchain` line, and `go test ./scripts/release-assets` fails when the Dockerfile's Go image is another version, so the image and the executables come from one toolchain.

**The scan** is the replay's `binaries` check (`scripts/security_replay.py`), in each platform's scan job: it verifies the whole file set against that digest, reads the linux, darwin and windows executables of its architecture out of their archives, checks with `go version -m` that each was built by the toolchain `go.mod` declares, for its target, with CGO off and `-trimpath`, then runs Trivy (`rootfs`, HIGH and CRITICAL, the bundle's database, network denied) and Syft over them. A finding fails the release; so does an executable Trivy did not read as a Go binary or whose SBOM has no Go inventory. The amd64 job keeps the source SBOM its replay wrote and judged (licence policy included) and states its SHA-256 as a job output; that file is the release's SBOM. `go run ./scripts/release-assets`, which decides the bytes the scan reads, is a pinned security input (`scripts/security-inputs.lock.json`).

**The publish job** checks the files and adds the SBOM (`go run ./scripts/release-assets finalize`) before the image is pushed, so a wrong file stops the release while nothing is public: `SHA256SUMS` is compared with the build job's digest before any archive is opened, and the SBOM with the scan job's. Behind the [signature switch](#signatures), after the image is signed and the chart is pushed (the signing of the files adds no step between the image and its chart; the image's own signature still runs before the chart), `scripts/sign-release-assets.sh keyless` checks the files against the final `SHA256SUMS` digest, then signs each archive and `SHA256SUMS` with `cosign sign-blob --bundle`, verifies each bundle with the exact identity, and checks that a bundle does not verify another file; `actions/attest-build-provenance` then attests every file `SHA256SUMS` lists. A second run signs nothing that already verifies. The record gains `assets`: each file's name, size and SHA-256.

**The digest handoff.** Nothing a release attaches is trusted because it was downloaded. Each artifact is checked against a SHA-256 that the job that made it states as a job output: `binaries` states `SHA256SUMS`'s (read by the scan jobs and by publish), the amd64 scan leg the source SBOM's and each scan leg its image SBOM's (read by publish, which adds the first to the files and attests the others), and publish the final `SHA256SUMS`'s and the record's, taken after the record's last change (read by release-page, which runs `go run ./scripts/release-assets verify --final` and `go run ./scripts/github-release create --record-sha256`). The record lists every attached file, the signatures included. The workflow contract tests in `go test ./scripts/release-assets` hold each output and each check.

**Recovery.** The `release-assets` artifact is kept 90 days, like the record, so a page that failed is created again by re-running the release-page job. When a build, scan or publish job failed, re-run all jobs, not only the failed ones: a partial re-run may lose the digests an earlier leg stated, and publish then stops at its digest check. A re-run of publish pushes nothing again but signs again (a new runner has no bundles), so the image and the files get new signatures and new transparency-log entries. That job's limit (20 minutes) is above the 15 minutes the script gives `gh` for the upload: a slow upload is ended by the script, never by the runner in the middle of it, which would leave a draft to delete by hand.

**Cost, measured on a 12-core Apple Silicon machine (empty Go build cache):** console 21 s, each target 18 to 22 s (118 s for the six), packing and the stamp check 37 s, 176 s in all; the scan of three executables 4 to 5 s per job; in the rehearsal, the SBOM, two signing passes of seven files with a local key and every check together took 23 s. On a 4-vCPU hosted runner expect the build job to take 6 to 10 minutes; it runs beside the image job, and the scan jobs, the longest of the run, start when both are done. The files add about 135 MB to the release, to a one-day artifact (`release-binaries`) and to a 90-day one (`release-assets`).

**Rehearsal.** `scripts/rehearse-release-binaries.sh` builds the six archives, checks every executable's format, architecture and build settings, runs this machine's, adds an SBOM, signs with a throw-away key and no transparency log, proves that a changed file, another key and another file's signature do not verify, renders the page's download section, and runs the workflow lint; about two and a half minutes. `go test ./scripts/release-assets`, `go test ./scripts/github-release` and the `ReleaseBinaries` cases of `scripts/test_security_replay.py` cover the refusals with stand-in tools.

**Still to prove at the next tag:** the keyless signatures and the provenance of the files, verified with the documented identity (`cosign verify-blob`, `gh attestation verify`), and the Windows executables started on Windows (here they were checked by format, architecture and build settings only).

**Not part of this:** the npm package of the NPX launcher is not published (it needs the owner's npm account), and the manual `github-release.yml` re-creates a page from its notes only, without files: a release's files exist only in its tag run.

### Signatures

**Only a public repository signs.** Keyless signing (cosign with the workflow's OIDC identity) records the signing certificate in Sigstore's public, permanent transparency log (Rekor), and that certificate names the repository, the workflow, the tag, the commit and the repository's visibility next to the image digest. While the repository is private that would make its release public, so release candidates stay unsigned and signing starts with the first public release, `v0.0.1`. What identifies an unsigned image is its digest, recorded by the workflow and in RELEASED; pull by digest.

**One release version everywhere.** `go run ./scripts/check-release-version` holds the npx package, the executable's default, the OpenAPI document and the chart to `release/next-version`, and every pin of a released image, chart or executable in the README, the docs and the deploy files (image tags, chart versions, Terraform defaults, the example version) to the same version. The static job runs it on every pull request, and the tag's first job runs it again, so a release cannot leave the repository pointing at an older one: 0.1.1, 0.1.2 and 0.1.4 were tagged from `release/next-version` alone, and the hosted-platform templates kept deploying 0.1.0. Once `v<release/next-version>` is tagged, the daily run's record job (`--recorded`) needs its RELEASED.md section and its published release post; until they are merged the daily run is red and its issue stays open.

**Rekor v2, and retries.** The signatures and SBOM attestations go to Sigstore's Rekor v2 log (`cosign signing-config create --with-default-rekor-v2`, in `scripts/release-signing.sh`), not to the original log Sigstore's default configuration still names: on 2026-12-11 uploads to the original log failed for hours and stopped the 0.1.3 publication at the signature. Rekor v2's key is in Sigstore's trusted root, so cosign 3.0.1 or 2.6.0 and later verify with no extra setting. Every cosign write is retried up to six times, ten seconds apart and doubling (`SIGN_ATTEMPTS`, `SIGN_RETRY_DELAY`), about five minutes at most. GitHub's build provenance (`actions/attest-build-provenance`) still logs to the original log, since its client does not write to Rekor v2 yet; each provenance step runs up to three times, 30 and 90 seconds apart, and the third failure fails the job.

**The switch** is the repository's visibility, read twice in the publish job's first step: the push event's `repository.visibility` and the repository's current one from the API must both be `public`. There is no input or variable that turns signing on while the repository is private, so a mistaken setting cannot leak its names. When the switch is off the job summary says so and every signing step is skipped; the record says `"signed": false`. Nothing changes for release candidates.

**What runs when it is on**, in the publish job only (the only job with `id-token: write` and `attestations: write`), after `scripts/publish-release-image.sh` has checked the pushed digest, so only that digest is signed:

1. The pinned cosign (`scripts/ci-tools.lock.json`, installed by `scripts/install-ci-tools/main.go` like crane).
2. The scan jobs' SBOMs (`release-scan-*` artifacts), the ones their replay passed. Each scan leg states its SBOM's SHA-256 as a job output of its own (`sbom-linux-amd64-sha256`, `sbom-linux-arm64-sha256`).
3. `scripts/sign-release-image.sh`: it refuses an SBOM whose SHA-256 differs from the one its scan leg stated, before anything is signed; then `cosign sign --recursive` on the **index digest** (never a tag), which also signs both platform manifests, with the annotations `org.opencontainers.image.version=<version>` and `org.opencontainers.image.revision=<commit>`; then `cosign attest --type cyclonedx` of each platform's SBOM on that platform's manifest digest; then it verifies every signature and attestation with the exact identity before it succeeds.
4. `actions/attest-build-provenance` on the index digest, pushed to the registry next to the image (SLSA provenance v1, signed by the same identity).

The identity is `https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v<version>`, issuer `https://token.actions.githubusercontent.com`. Pinning the tag ref means a signature from a branch, another workflow, another repository or a fork does not verify; the version annotation means an older signed image under a moved tag fails a verification that asks for this version. Operators verify as [the operations guide](operations.md#verifying-a-release-image) shows. cosign 3 writes Sigstore bundles: GHCR has no OCI referrers API, so they are stored under the referrers tag `sha256-<digest>` of the digest they sign. These tags are not versions; the publish script only ever reads `<version>` tags.

Cost: Sigstore's public services and GitHub's attestations are free for a public repository; the steps add about one to three runner minutes to a release.

**Rehearsal.** Keyless signing needs a GitHub Actions job's OIDC token, so it cannot run on a developer machine. `scripts/rehearse-release-signing.sh` runs the same publish and sign scripts against a throw-away local registry with a throw-away key pair and no transparency log (a signing configuration with no service, so cosign keeps the bundle format the release writes), then checks that the signature, the annotations and both SBOM attestations verify, that the attested predicate is the scan's SBOM, and that an unsigned image, another key, a wrong commit annotation and a tag moved onto another signed version all fail; it removes the registry, the key and the images on exit and fails if anything is left. `go test ./scripts/release-image ./scripts/release-assets` (the unit job) checks the keyless path's exact cosign calls and that only the publish job may request the token and only behind the switch.

**Still to prove at the first public release:** a real keyless signature verified end to end (`cosign verify`, `cosign verify-attestation --type cyclonedx` and `gh attestation verify` pass with the documented identity and fail with a fork's identity and a wrong version), and the chart's Kyverno policy admitting the signed digest and refusing an unsigned image in a local cluster.

### What the checks do not protect

The workflow file that runs is the one in the tagged commit, so anyone who can push to the repository can tag a commit whose workflow drops these checks and still get `packages: write`. Without branch protection or tag rules on this plan, write access to the repository is the trust boundary: the checks catch mistakes, not a hostile collaborator. A scan job also runs `npm ci` (with install scripts, as the gate does) before its verdict; a compromised dependency could tamper with that job's verdict, though not with the digest that is pushed.

## Executable Quickstart

The [Quickstart](quickstart.md) is the guide's first page, so a script runs it as written. `scripts/run-quickstart.py` reads `docs/quickstart.md`, where the line right above every `bash` fence is an HTML comment, invisible on the site:

- `<!-- run: <id> -->`: the block runs, in document order, in one bash session from the repository root (what a block exports, the next one sees);
- `<!-- no-run: <reason> -->`: the block is only shown, and the reason says why (a placeholder, a private image, a newer version).

`scripts/run-quickstart.py check`, in the static job, fails on an unmarked shell block, a marker with no shell block under it, a repeated id, or a checked step missing or out of order; `scripts/test_run_quickstart.py` proves each case fails. `run` executes the runnable blocks and checks each known step: the image it built reports this commit; the three services run and the gateway is healthy; `/health/ready` and `/health/live` answer 200; the first call returns a chat completion from a simulated provider (the only provider it ever calls); the console, Swagger and the contract answer 200; the administrator token signs in and a key created for the `platform` team through the console's API answers 200; `validate`, the logs and the `pg_dump` backup work; `down` keeps the volume and `down -v` removes it. The commands run unchanged: the script sets only Compose variables of the documented interface (`COMPOSE_PROJECT_NAME`, `GATEWAY_CONFIG_FILE` with a copy of `config/gateway.yaml` whose `openai` provider points at the simulated one, and `OPENAI_API_KEY` with a key only that one accepts). The simulated provider runs in the Dockerfile's pinned node image (the copy already on the machine, else the same digest from `mirror.gcr.io`, which has no anonymous pull limit, else Docker Hub), in the gateway container's network namespace, because the gateway allows plain HTTP only to a local endpoint. It refuses to start when the files the page writes (or a symlink at one of their paths), its Compose project, its provider container or the port already exist, and then removes nothing. Once that check passed it removes exactly what it created and checks that none is left: a file only when it appeared while the block that writes it ran (`secrets` for the `.env.local` files, `backup` for `gateway-backup.sql`) and is still that file (same device, inode, modification time and size), so a file that appears at any other moment stops the run and stays; its project's containers, volumes and network; and the containers that carry its own random run label, found by label and removed by id. Each block runs in its own process group, which a timeout or an interruption ends as a whole; SIGTERM, SIGHUP and SIGINT still run the cleanup and exit with 128 plus the signal, and a second signal during the cleanup is ignored. A stalled pull from the mirror falls back to Docker Hub. Its work directory is `0711` and the saved shell state (`export -p` of each block) `0600`; only the configuration copy the gateway container mounts is readable by others. `scripts/test_run_quickstart.py` proves, with a recording fake `docker`, that a refused run (existing files, a dangling symlink, the project or the port) calls no `rm`, `down` or `logs` and leaves them untouched; that a run without Docker fails without a traceback; that a run failing after the check removes the file it wrote and brings down only its own project; that a file the reader creates during the run, or edits after the run wrote it, stays; that SIGTERM ends the block's process group, cleans up and exits 143; that a failed `docker run` removes only the container with its label; and that a stalled mirror pull falls back to Docker Hub.

No workflow runs the page itself: the static job's `check` keeps its markers complete and in order, and a maintainer runs it in the isolated runner when the page or what it starts changes.

Locally, with Docker: `python3 scripts/run-quickstart.py run`, with `--port` when 8080 is taken (it rewrites `localhost:8080` and sets `GATEWAY_PORT`), `--image` to build under another tag than `gateway:local` (use it whenever the machine already has an `gateway:local` to keep: the build moves that tag and leaves the old image untagged), `--project` for another Compose project, and `--file` to try a draft of the page. Both rewrites are refused when their text is missing from the runnable blocks.

## Terraform local install

The [local Kubernetes with Terraform](quickstart.md#local-kubernetes-with-terraform) path is proven by `scripts/check-terraform-local.py`. It needs Docker, k3d, Terraform, kubectl, Helm and Node, pulls public images and takes two to four minutes, so it runs on a developer machine before a change of the module, the chart or the zip is offered, never in a workflow. It:

1. builds the zip the docs site publishes twice, checks the two are byte-identical, and unpacks it outside the checkout;
2. starts a throwaway registry container standing in for `ghcr.io` and an ephemeral k3d cluster that pulls from it, created with the Quickstart's port mappings for `expose = "nodeport"` and `"loadbalancer"`;
3. builds the image from the checkout with `scripts/build-image.sh`, in a buildx builder of its own, and pushes it and the packaged chart at the version the module installs by default;
4. runs `terraform init` and `terraform apply` in the unpacked copy, with only `image_repository`, `chart_repository`, `kubeconfig_path` (the cluster's own file) and `local_port` (a free port) set;
5. with no port-forward of its own, right after `apply`: the printed `console_url` and `api_base_url` answer; then every Pod is ready, the Secret holds exactly the keys of `scripts/bootstrap-local-secrets.py` and the hashes of the output tokens, a second plan is empty, the admin and viewer tokens sign in, and the client token's first call through `api_base_url` returns 200 from the Quickstart's simulated provider, run as an ephemeral container of the gateway Pod; wrong tokens get 401;
6. the managed port-forward: it reconnects after a rollout of the gateway; killed with `-9`, the next plan replaces it and the next apply brings the URLs back, with an empty plan after; `apply -replace` restarts a running one on the same port; an apply on a port another process holds fails naming the port and `local_port`;
7. runs `terraform destroy` and checks the forward stopped, its port is free and `.port-forward/` is gone, and the namespace and the volume are gone;
8. `expose = "nodeport"`, then `"loadbalancer"`: the printed URLs answer through the k3d mappings and the admin token signs in; then `destroy` again;
9. removes the cluster, the registry and its volume, the network, the builder, the images it pulled or built (by ID, only those absent when it started), any process of its work directory and the directory itself, and audits that none is left and `~/.kube/config` is unchanged. No token or password may appear in the output of any Terraform command.

`--prerelease` proves the Quickstart's pre-release steps instead (`k3d image import` and the checkout's chart folder, no registry); `--image TAG` reuses a local image; `--report FILE` writes the steps, timings and results as JSON. The unit job runs `scripts/test_terraform_local.py`: the zip's reproducibility and exact contents, the Secret keys, a default and description for every variable, sensitive token outputs, exact provider pins with five platform checksums, the life cycle of `port-forward.sh` with a stand-in kubectl (under `sh` and, when installed, `dash`), and `terraform fmt -check` when `terraform` is on the PATH (an explicit SKIP otherwise, as on the CI runners).

## Deploying the site

The site (docs, landing page and blog) deploys from the public repository's CI: `.github/workflows/deploy-site.yml`. The workflow is the only deploy of the site; there is no deploy from a person's machine.

- **Trigger:** `push` to `main`, with `paths` limited to what the site is built from (`docs/**`, `docs-site/**`, `site/**`, `api/openapi.yaml`, `deploy/terraform/local/**`, `web/src/m7/**`, `design-tokens/**`, `CHANGELOG.md`, `scripts/build-site.sh`, `scripts/build-hosted-docs.sh` and the workflow itself), and `workflow_dispatch`. Runs never overlap and are never cancelled midway (one concurrency group).
- **Choosing the artifact.** On a push, the build job uses read access to pull requests and Actions to find the successful CI run of the merged main PR at the exact commit. Its site artifact must identify that PR and commit, have a SHA-256 digest and remain available for more than 15 minutes. A direct push, manual run or missing eligible artifact builds the site with `scripts/build-site.sh`.
- **Delivering the build.** The artifact contains `site/dist` and `site/build`. The deploy job has read access to contents and Actions. It checks the immutable artifact ID, run and digest, then verifies the download. Only the protected `site` environment holds the Cloudflare credential.
- **The deploy steps.** The deploy job runs, in order: the build's outputs through the runner's filter (`extract_outputs` of `scripts/sandbox.py`), the wrangler that `docs-site/package-lock.json` pins installed alone without install scripts (`wrangler_alone`), the Pages project created on first use, the pending D1 migrations, the m7 ai index sections whose hash changed (`site/scripts/kb-diff.mjs`), and the deploy of `site/dist` with `site/functions`.
- **No cache for the record.** A runner starts with no deploy record, so each run deploys in full and says so; Pages still uploads only the files whose hash it does not hold, so the upload stays incremental, and a restored cache could only make a deploy skip wrongly (the deploy reads no cache).
- **The Cloudflare IDs.** `site/wrangler.toml` holds the D1 database ID and the Email Sending account ID as they are: they are identifiers, not credentials. The only secrets are the deploy token and the account ID it authenticates with.
- **Cost:** about 4 minutes a run (npm installs about 2, the build under 1, the deploy about 1), so about 120 minutes for 30 site-changing pushes a month.
- **Failing closed:** the job fails on a failed build, list or deploy, and the push's checks show it red.

**What to create, once, in the public repository** (Settings, Environments, New environment):

1. The environment `site`.
2. Its secrets, and nothing else: `CLOUDFLARE_ACCOUNT_ID`, and `CLOUDFLARE_PAGES_API_TOKEN`, the Pages deploy token and nothing broader. No environment variables, and no Cloudflare secret at the repository or organization level, so no other workflow can read them.
3. Its protection rules: **Deployment branches and tags** set to *Selected branches and tags* with the one rule `main`, so a manual run from any other branch is refused before the job starts; **Allow administrators to bypass configured protection rules** off. No required reviewer: the branch rule is the protection, and a deploy never waits for an approval.

**First run:** start it by hand (Actions, Deploy the site, Run workflow, on `main`). The run's summary names the commit and the `pages.dev` address it deployed; the site must be identical to the one the development machine last deployed.

**Left slow, on purpose:** the npm installs of the build read no cache, because the deploy reads none, and every run uploads through wrangler even when nothing changed, because a runner keeps no deploy record; Pages still uploads only new files.
