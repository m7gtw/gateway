---
title: "Secure development"
description: "This is m7gtw's secure development policy. It describes what happens on every change, and each step is verifiable: CI fails if any of them does not pass (con..."
---

[Security and trust](/docs/security/trust/) · [OWASP Top 10 for LLM applications](/docs/security/owasp-llm-top-10/)

This is m7gtw's secure development policy. It describes what happens on every change, and each step is verifiable: CI fails if any of them does not pass (continuous integration).

## The cycle of each change

1. **Recorded decision:** a change to a trust boundary, persistence, protocol or scale gets an ADR in docs/adr, with the comparison between the reference tools and the reason for the choice.
2. **Tests:** unit tests, real PostgreSQL, Redis and Memcached, and Playwright in the browser, under the console's real CSP.
3. **Adversarial counter-test:** invalid input, missing permission, a service down, replay and reactivation.
4. **Mutation testing** on security and billing changes. A surviving mutant becomes a test case.
5. **Real validation:** the feature runs in the gateway with the real external piece (IdP, vault, bucket, provider), on ephemeral infrastructure destroyed afterwards.
6. **The full suite** (every job of `.github/workflows/ci.yml`, on the push to `main`; a tag needs it green): all tests, plus the race detector and `go vet`, OpenAPI validation, compatibility with the official SDKs, the documentation site and the security scan below.
7. **Documentation and CHANGELOG** in the same commit.

## Security scanning

`scripts/security-scan.sh` runs in the Security scan jobs of every pull request. Any finding fails them. The two dead code checks also run in the static job, through `scripts/dead-code.sh`, so unused code fails the change that leaves it instead of waiting for a release.

| Tool | What it looks for |
|---|---|
| `govulncheck` | Known vulnerabilities in Go dependencies that the code actually reaches, for the shipped Linux build and again for the Windows and macOS binaries (`windows/amd64`, `darwin/arm64`, `darwin/amd64`): build-tagged files, the standard library and dependency code differ there |
| `gosec` | Go static analysis, medium severity or higher: command injection, file paths, SSRF, cookies, integer conversions and more |
| `golangci-lint` (gosec only) | The same gosec rules over every package: gosec alone type-checks a package from its absolute file paths, and `go/packages` splits a list longer than 16,383 characters into partial packages, so the late files of the large packages would never be analysed. golangci-lint loads by package |
| `gosec` and `golangci-lint` for Windows and macOS | The same rules with `GOOS`/`GOARCH` of each shipped Windows and macOS binary, over the packages that have platform-specific files (a `//go:build` line or a `_windows.go`-style name: today `internal/securefile`, `internal/netlisten`, `internal/neterr`, the extension SDK) and `cmd/gateway`, chosen by `security_replay.platform_packages` and kept only where they have files to build. The Linux analysis never sees `*_windows.go`; its first run found three integer conversions in the Windows file reader, all bounded buffers (annotated in place) |
| `deadcode` | Go functions that no binary under `cmd/` or `scripts/` reaches; a helper only tests call belongs in a `_test.go` file. Functions of the test-support packages (`scripts/test-support-packages.txt`), which only test files import, are skipped |
| `staticcheck` (U1000, without tests) | Unused Go constants, variables, types and fields, which `deadcode` does not see |
| `npm audit` | Vulnerabilities in the dependencies of the console; the documentation site's are audited the same way in the maintainers' development repository, where the site is built |
| `gitleaks` | Secrets in this project's git history and in changes not yet committed |
| `trivy` | High and critical vulnerabilities in all lockfiles and, at release, in the Docker image; misconfiguration in the Dockerfile, the Kubernetes manifests and the Helm chart, rendered with its default values and again with every optional template on (below) |
| Compose rules (`scripts/check-compose.py`) | Trivy has no Compose checks, so the project's own rules (`internal/composecheck`) over every Compose file (`compose.yaml`, `docker-compose.yml`, `docker-compose-<name>.yml`, `<name>.compose.yaml` and their override and `.json` forms) and the one the offline bundle writes, rendered by the preparer's own builder from the inputs it takes (local tags, never a digest reference): `privileged`, host network/PID/IPC/UTS/user/cgroup namespaces, a container engine socket or a host directory that holds one (`/`, `/var`, `/run`, `/var/run`, `/run/containerd`, `/run/user/<uid>`, `~/.docker`...), even mounted read-only, a writable host path (a named volume whose `driver_opts` bind a host directory, `o: bind`, counts as one), a missing `read_only: true`, `cap_add`, `cap_drop` without `ALL`, no `no-new-privileges:true`, seccomp/AppArmor/SELinux turned off (`label=disable`) or an unconfined SELinux type (`label=type:spc_t`, `unconfined_t`), host devices, a published port not on loopback, a secret-named variable with a literal value or default, a URL with a literal password in any variable (`postgres://user:password@host`), an image without `@sha256`. Values are read as Compose reads them with no environment: in a path, port, image or environment value `${NAME:-default}` is its default, while `${NAME:?message}`, `${NAME}` and `${NAME:+value}` (set only when the variable is) are operator-supplied and never taken as safe; the settings that decide privilege (`privileged`, the namespace modes, `read_only`, `cap_add`, `cap_drop`, `security_opt`, `devices`, `device_cgroup_rules`) take no interpolation at all, and a host path the operator supplies may be one holding the engine socket. The project's own Compose files must be found: the generated document alone does not pass. Every pull request runs it (under a second once built) |
| `syft` | CycloneDX SBOM (below) |
| `zizmor` | GitHub Actions workflows: template injection into shell, excessive or undocumented permissions, credentials left by a checkout, dangerous triggers, cache poisoning, unpinned actions. Every pull request runs it too ([workflow security lint](#workflow-security-lint)) |
| `check-licenses.py` | Component licenses from the SBOM ([third parties and licenses](/docs/security/third-party/)) |

Four more checks answer what a vulnerability scan cannot, each described in its own section below:

| Check | What it looks for | Runs in |
|---|---|---|
| `osv-scanner` over the malicious-packages records | A dependency that is itself malware: a typosquat, a hijacked release, a package turned hostile, none of which has a CVE ([malicious packages](#malicious-packages)) | Every pull request |
| `check-dependency-health.py` | A direct dependency whose source repository is archived, unknown, weakly scored or runs a dangerous workflow ([dependency health](#dependency-health)) | Every pull request |
| `capslock` | A Go dependency whose own code gained a capability (network, files, running programs, system calls, unsafe pointers) in an upgrade ([dependency capabilities](#dependency-capabilities)) | Every pull request, analysing only when `go.mod` or `go.sum` changed |
| OWASP ZAP API scan | Injection, traversal and leakage in the running gateway, attacked through its own contract ([dynamic scan](#dynamic-scan)) | Pull requests that change Go, the contract or deployment files; every push to `main` |

Tool versions are pinned in `scripts/security-inputs.lock.json` and installed by `scripts/install-security-tools.sh`, outside the repository; see [pinned gate inputs](#pinned-gate-inputs). The accepted publication policy requires refreshing advisory inputs before **every new publication**, then pinning an immutable snapshot for an offline verdict; see [offline verdict from the captured bundle](#offline-verdict-from-the-captured-bundle). Historical replay does not authorize a new publication.

**False positives** are not ignored wholesale:
- in `gosec`, each one gets a `#nosec` annotation in the code itself, with the rule and the verified reason;
- in `deadcode`, an accepted finding goes into `scripts/dead-code-allow.txt` with its reason, and in `staticcheck`, into a `//lint:ignore U1000` annotation in place. The accepted ones are the Windows listener helpers of `internal/netlisten/sockaddr.go`, which only `listen_windows.go` calls and which carry no build tag so their tests run on every system, and three test seams that tests of other packages need (`license.UseTrustForTest`, `config.ConfigureSecretManager`, `querylang.MapFacts.Fact`). An accepted finding the tool no longer reports fails as stale;
- in `gitleaks`, each synthetic or public value goes into `.gitleaks.toml` as an exact pattern, never a whole test directory.
- in the Compose rules, each accepted finding goes into `.compose-exceptions.yaml`: the rule, the exact `path#service` with the number of findings read there, and a statement. One more finding there, another service, or an entry that accepts more than exist fails.
  - Tooling Compose files that never ship (the owned test runner's services) are listed under `excluded`, only below `deploy/validation/` or `docs/benchmarks/`, with a reason, and an exclusion of a missing file fails.
  - Today it accepts two kinds of finding. The first is the image by tag, for the gateway (the project's own build, in Compose and its external profile) and for both images of the offline bundle, which approves them by content ID in its manifest because a loaded archive cannot be referenced by registry digest offline.
  - The second is the two read-only host paths of the external profile, the operator's reviewed gateway YAML and certificate directory, which the check cannot see;
- in `npm audit` (`scripts/npm_audit.py`), each accepted advisory goes into `.npm-audit-exceptions.yaml` by its GitHub advisory ID, in the Semgrep format below: the exact npm trees, the number of packages of each tree's report that carry it, and a statement of why it is accepted and what ends the acceptance. A package passes only when every advisory behind it, through its dependencies, is accepted in its tree; any other advisory, the same one in another tree, another count or an entry nothing reports any more fails;
- in `zizmor`, each accepted finding's rule and exact workflow file go into `.zizmor-exceptions.yaml`, in the Semgrep format below, with the number of findings and a statement of why it is a false positive; inline `zizmor: ignore` comments and configuration files are not honoured;
- in Semgrep CE (the Semgrep job of every pull request: continuous integration), each accepted finding's rule and exact file go into `.semgrep-exceptions.yaml` with a statement of why; a stale entry fails too.

**Counter-test:** the scan was exercised with a planted secret, a command built from request input and a dependency downgraded to a vulnerable version. It failed in all three cases, each in the right scanner.

## Pinned gate inputs

The verdict of the security scan depends on the scanners, their rule sets and policies, the flags each scanner runs with, the configuration they load implicitly, and the advisory data they read. `scripts/security-inputs.lock.json` pins the scanners, rule sets, policies and advisory sources, and `scripts/check-security-inputs.py` fails when one is missing or drifts. The check is offline and uses only the Python standard library; every pull request runs it, together with its counterexamples in `scripts/test_check_security_inputs.py`.

| Input | Pinned as | The check fails when |
|---|---|---|
| Go scanners (`govulncheck`, `gosec`, `golangci-lint` as `golangci`, `deadcode`, `staticcheck`, `gitleaks`, `osv-scanner` as `osvscanner`, `capslock`) | Exact module version, package and Go module checksum (`h1:`, as published by the Go checksum database) | A version is not exact `vMAJOR.MINOR.PATCH`, the checksum is missing, the installer's version line differs, the installer does not check the checksum, or the capture's module map disagrees |
| Release scanners (`trivy`, `syft`, `zizmor`) | Exact version, release URL and the archive SHA-256 for each supported platform (macOS and Linux, arm64 and amd64) | A platform digest is missing or malformed, or the installer trusts a checksum file downloaded next to the archive |
| Scanner list | The lock's tool set | `scripts/security-scan.sh` runs a scanner the lock does not pin, or the reverse |
| Rule sets and policies | SHA-256 of `.gitleaks.toml` (secret-scan exceptions), `.trivyignore.yaml` (accepted misconfigurations), `.compose-exceptions.yaml` with everything else the Compose verdict depends on (`internal/composecheck/check.go`, `exceptions.go`, `cmd/composecheck/main.go`, `internal/lazyregexp/lazyregexp.go`, `scripts/check-compose.py` and `scripts/offline_bundle.py`, which builds the offline Compose document it checks) and the Helm scan profiles (`deploy/helm/security-scan/*.yaml`), `scripts/check-licenses.py` (license policy), `scripts/security-scan.sh` (scanner flags, severities), the dead code check (`scripts/dead-code.sh`, its accepted findings in `scripts/dead-code-allow.txt` and the skipped packages in `scripts/test-support-packages.txt`), `scripts/security_secrets.py` (secret-scan coverage), the workflow lint (`scripts/check-workflows.py`, its flags and inputs, and `.zizmor-exceptions.yaml`), the npm audit verdict (`scripts/npm_audit.py` and `.npm-audit-exceptions.yaml`) and the `.npmrc` of the console and the site (npm audit settings) | A file changed without re-pinning, a required policy is not listed, or the advisory capture does not bind it (the `.npmrc` files are pinned by the lock alone: the capture never reads project npm configuration) |
| Implicit scanner configuration | Must be one of the pinned policies | A `.trivyignore`, `trivy.yaml`/`trivy.yml` or `.npmrc` exists at the project root, or a `staticcheck.conf` in any package, without being pinned: each would be loaded silently and could suppress findings |
| Advisory sources | The Go vulnerability database, Trivy database and checks, and the npm registry, each with `pin: publication_manifest` | A source differs from the one `scripts/security_capture.py` fetches |
| Malicious-packages snapshot | The source repository's commit, its date, the SHA-256 of the npm, Go and PyPI databases built from it, their record counts and one canary record of each (`snapshots.malicious_packages`) | A field is missing or malformed, or another snapshot is declared. The installed databases are compared with the digests every time the check runs |

Advisory **data** is never stored in the lock. It is refreshed before every new publication and pinned by the SHA-256 of that publication's capture manifest (below); the lock pins where it comes from, and the capture binds the lock and the checker among its inputs. The malicious-packages records are the one exception in kind: about 70 MB that every pull request's static job reads, pinned in the lock by commit and digest and built next to the tools by the installer.

### How the installer verifies the tools

The installer reads the lock. Before building a Go scanner it asks `go mod download -json` for the module checksum and stops on any difference. It overrides the ambient Go settings for the install, so neither an exemption nor a modified cached source can pass for the pinned module:

- `GOENV=off` (the user's `go env -w` file is ignored);
- `GONOSUMDB`, `GOINSECURE`, `GOPRIVATE`, `GONOPROXY` and `GOFLAGS` cleared;
- `GOSUMDB=sum.golang.org`, `GOPROXY=https://proxy.golang.org` and `GOTOOLCHAIN=local`;
- a fresh private module cache.

A release archive is installed only when its SHA-256 equals the lock's digest for the platform. A mismatch exits non-zero before the tool is placed. After installing, it writes `security-inputs.stamp.json` next to the tools with the tool pins and the SHA-256 of each binary it verified.

### How the release scan checks the installed tools

The release scan starts with `python3 scripts/check-security-inputs.py --tools <dir>`, which proves the installed scanners are the ones the installer verified for the current pins:

- each binary's SHA-256 must equal the stamp, and a stamp written for other pins is refused;
- each Go binary must embed the pinned module path, version and checksum without replaced modules or link-time flags (`go version -m`);
- `trivy` and `syft` must report the pinned version.

A stale, replaced or missing binary stops the scan before any verdict; tools installed before this check have no stamp, so run the installer again. The scan then clears `TRIVY_*` and `npm_config_*` variables and `GOFLAGS`, and sets `GOENV=off`, so ambient settings cannot change the verdict. The CI jobs require the installed tools and `go` for the identity counterexamples; fast reports an explicit skip without them.

The stamp lives next to the tools: anyone who can replace a binary there can rewrite it too. It detects stale and accidentally replaced tools, not a local attacker with write access to the tools directory.

**Changing an input** is a reviewed commit:

- A scanner upgrade changes the version line in `scripts/install-security-tools.sh` and the lock entry together: the new module checksum from `https://sum.golang.org/lookup/<module>@<version>`, or the new archive digests from the release's published checksums, compared before they are written.
- A rule or policy change (a new secret-scan exception, an accepted misconfiguration, a scanner flag) is reviewed, then re-pinned with `python3 scripts/check-security-inputs.py --write-policy-digests`, which rewrites only the policy digests.

The host Go toolchain, Node and npm versions also influence results; the capture records them and the offline replay refuses a host whose versions differ (below), but the lock does not pin them.

## Capture current security intelligence

Every new publication requires a new explicit refresh. Install the pinned tools with `scripts/install-security-tools.sh`, then run from the project directory:

```sh
python3 scripts/refresh-security-inputs.py \
  --publication release-candidate-001 \
  --output test-results/security-inputs
```

Use a unique lowercase publication identifier (letters, digits, dots, underscores or hyphens; at most 80 characters). An existing destination, including an empty directory or symlink, is refused. The output directory is created owner-only; existing output directories must already have owner-only permissions. Paths must use canonical nonsymlink components. Staging uses the OS private temporary directory on the same filesystem as the output; a cross-filesystem commit is refused, with no copying fallback.

`--root` defaults to this project. `--tools` defaults to `~/.cache/m7gtw-tooling/bin` or `SECURITY_TOOLS`. The command records exact scanner versions and executable SHA-256 identities, host tool identities, platform, manifest/lock and security-policy digests, exact settings and capture timestamps. It does not read provider credentials or load personal Git/npm/Docker configuration. Source files and tools are rechecked before committing the capture.

| Source | Captured and validated |
|---|---|
| Go vulnerability database | Fresh public bulk ZIP, all advisory files and three indexes; full ID, timestamp and affected-module reference multiplicities must agree |
| Trivy vulnerability database | New private cache, schema/framing checks and actual pinned reader; global/old caches are not substituted |
| Trivy checks | Public OCI manifest and compressed layer, pinned by digest before Trivy loads them; complete paths and SHA-256 values must match every cached content file, with no missing or extra member |
| npm console and docs | Exact private manifest/lock copies, neutral project/user/global configs, explicit public registry and all dependency classes; report shape, lock references, full overlapping inventory counters and command exits must agree |

npm capture uses no transport retry and a 120-second request timeout. Links, root workspace installations and dependencies without the supported version/location profile are rejected; published workspace metadata on an ordinary dependency does not make it a workspace installation. Advisory findings are preserved, including exit 1, rather than discarded as transport errors. A clean npm inventory alone cannot prove registry advisory completeness: the capture also binds the exact trusted tool, command/settings and full manifest/lock inputs. The supported report profile is npm audit report version 2, validated with npm 11.19.0.

Source bodies remain only in the private working directory and are removed before commit. Ignored project npm configuration is neither read nor copied. The accepted bundle retains source/policy hashes, public intelligence and reports.

The resulting `<output>/<publication>/manifest.json` binds every file below `data/`. SHA-256 proves integrity, not a publisher signature or release authorization. The command prints the manifest hash only after successful capture. Private payloads are limited to 8 GiB and 100,000 entries; exceeding a limit fails rather than truncating coverage. Reserve space for the database and temporary download/cache data; the actual validation database was about 1.7 GB before the remaining artifacts. Keep the printed hash in trusted release evidence, outside the mutable bundle.

**Atomic acceptance:** the complete private directory is hashed, made durable and verified before one native exclusive rename makes it visible. There is no check-then-overwrite fallback. macOS uses `renameatx_np(RENAME_EXCL)` and Linux uses `renameat2(RENAME_NOREPLACE)`; unsupported hosts/filesystems fail closed. Native behavior was exercised on macOS arm64 and Linux arm64; the full public-source capture was exercised on macOS arm64. This does not certify a full Linux capture or change the gateway's runtime OS support.

Failure or cancellation before the rename leaves no new accepted bundle and preserves earlier bundles. After the rename, a durability, output-identity or cleanup failure reports **completion uncertain** and exits unsuccessfully; the complete committed bundle stays immutable and is never rolled back or replaced. Preserve it for investigation, verify the requested output identity and recorded manifest hash, and resolve durability/cleanup before relying on any artifact. That status does not authorize shipping. Snapshot verification checks bytes and structure; it is not an offline vulnerability verdict.

This command is **capture only**; the verdict is the offline replay below.

## Offline verdict from the captured bundle

A ship verdict comes only from replaying one captured bundle offline. A new publication does both in one step, and the release build's scan jobs run it:

```sh
scripts/security-scan.sh --publication release-candidate-001
# optional image profile, from an explicit local archive (no registry):
docker save -o gateway.tar m7gtw:candidate
scripts/security-scan.sh --publication release-candidate-001 \
  --image-archive gateway.tar --image-sha256 "$(shasum -a 256 gateway.tar | cut -c1-64)"
```

This captures the bundle into `test-results/security-inputs/<publication>` (network), then runs `scripts/replay-security-inputs.py` against exactly that bundle. Commit first: both steps require a clean tree. `scripts/security-scan.sh --replay <bundle dir>` replays an existing bundle on the commit it was captured from: it reproduces that bundle's verdict and never authorizes a new publication. Only `--image-archive` and `--image-sha256` may follow either form. The release build's scan job names the publication from `SECURITY_PUBLICATION`, or `release-<revision>-<UTC time>`. Without arguments, `security-scan.sh` keeps the live scan as a developer intelligence check, never a ship verdict.

Before any scanner runs, the replay refuses to give a verdict unless:

- the pinned-input check passes (`scripts/check-security-inputs.py --tools`: tool stamp, implicit scanner configuration);
- the bundle's manifest verifies every byte below `data/`;
- the project source is the one the capture recorded: the same commit, the same SHA-256 of the project's index entries, and a clean tree both at capture and now. A clean tree has no modified tracked file, no untracked file, no skip-worktree or assume-unchanged entry and no ignored Go, YAML, Terraform, Dockerfile or lock file (all hidden from `git status` but read by the scanners).
  - Two kinds of ignored output do not count, because they cannot change a verdict. The first is the non-Go files under the directories every replayed Trivy and Syft run skips (`docs-site/dist/`, `test-results/`, where the bundles themselves live); a Go file there still counts, since the Go analyses walk `./...`.
  - The second is the site build's copy `docs-site/public/openapi.yaml` while it is byte-identical to the tracked `api/openapi.yaml`. Without this exception the site build of a CI job would make every release capture "unclean";
- every source input the capture recorded (Go and npm manifests and locks, rule sets, policies, the scan, capture and replay scripts, the lock) has the same SHA-256 now; the error names what changed;
- every scanner executable has the SHA-256 the capture recorded, and `go version`, `node --version`, `npm --version` and `helm version --short` print what the capture recorded (govulncheck reports standard-library findings for the `go` it runs with; helm renders the chart's opt-in profiles, and CI installs the pinned one from `scripts/ci-tools.lock.json`);
- the bundle's advisory sources equal the lock's;
- the host proves the network denial: a grandchild process connects to a local listener without the wrapper, and with it the wrapper runs a program (a nonce is echoed) while the grandchild's connection is refused (its own exit status 7). macOS uses a `sandbox-exec` profile denying all network; Linux a new network namespace (`unshare --net`). Denial the replay did not observe is no verdict.

:::note[Limits of the network denial]
Linux namespaces leave filesystem Unix sockets (for example a Docker socket) reachable, and on macOS name resolution through the system resolver service still works; neither carries scanner data.
:::

### Scanner settings during the replay

Go analyses run with explicit settings only: `GOENV=off`, `GOFLAGS=-mod=readonly`, `GOPROXY=off`, `GOSUMDB=off`, no checksum exemptions, `GOTOOLCHAIN=local`, `GOWORK=off`, a private build cache, and `go mod verify` against `go.sum` first.

They analyse the shipped build configuration, `GOOS=linux CGO_ENABLED=0` with the host's architecture, not the host's (build-tagged files differ), and then each other shipped target (`GO_PLATFORMS`: `windows/amd64`, `darwin/arm64`, `darwin/amd64`). govulncheck included: v1.1.4 panicked building the Linux standard library of Go 1.27, and the pinned v1.9.0 does not.

Trivy and Syft run with an empty `--config` file, so no `trivy.yaml` or `.syft.yaml` changes their settings. The module cache is a fresh private download through the checksum database made before the denied step (`--modcache` reuses an existing one, which `go mod verify` still checks). Ambient `TRIVY_*`, `npm_config_*` and `GOFLAGS` never reach a scanner.

| Check | Offline input | Fails on |
|---|---|---|
| govulncheck | `data/go-db` through `file://`; its reported database and modification time must be the bundle's | A called vulnerable symbol |
| gosec | Source, private caches | Medium severity and confidence and up (exit status must agree). Files it could not type-check are listed but decided by the next row (the replay runs it without `-quiet`, which writes no report for a clean tree) |
| gosec-packages | Source, private caches; golangci-lint 2.15.0 with only gosec enabled (it embeds gosec 2.29.0, so these are that release's rules; the standalone 2.30.0 adds its newer ones where it can type-check), no exclusions, generated files included, unlimited issues | Any gosec finding; any other issue (a type-check or load error means a package was not analysed); any `//nolint` directive in shipped Go code, since golangci-lint honours it and a suppression must be a `#nosec` with its reason: fail closed |
| deadcode | Source; inverse control `-whylive` must find `gateway.New` | Any unreachable function outside the accepted findings and the test-support packages, or an accepted finding no longer reported |
| staticcheck | Source | U1000 without tests; exit status must agree with the findings |
| gitleaks | History, exact index, deliverable working tree | Any finding |
| npm | The recorded full `npm audit` reports, re-validated against the current locks, the recorded settings and counts | Low or higher, unless `.npm-audit-exceptions.yaml` accepts every advisory behind it in its tree; a stale or miscounted entry fails. `npm audit --offline` is never used as evidence |
| trivy fs | Bundle database through a private cache (copy-on-write clones or copies, never links); `go.mod` and both npm locks must be reported | HIGH/CRITICAL |
| trivy config | Bundle checks; Trivy's log must show the checks loaded from disk (the embedded fallback is refused); every tracked Dockerfile and static Kubernetes manifest, the Helm chart and each Terraform directory must be reported (a file Trivy cannot parse is otherwise silently absent). The scope is what ships for deployment and has Trivy checks: the Dockerfile, the Kubernetes manifests and the Helm chart rendered with its default values (trivy-helm below renders it with every optional template, the compose row covers Compose, which Trivy has no checks for, and the image is scanned for vulnerabilities only when the publication is given its archive). The Terraform, manifests and containers of the disposable validations and of the benchmark rig (`deploy/validation/cloudsql`, `deploy/validation/windows-ec2`, `deploy/validation/windows-gce`, `deploy/validation/gke-vault`, `deploy/validation/sagemaker-endpoint`, `deploy/validation/gke-multiregion`, `docs/benchmarks/kit/terraform`) are tooling that never ships and is skipped, by name and with a reason, in `CONFIG_TOOLING_EXCLUDED` of `scripts/security_replay.py`; the replay refuses an entry outside `deploy/validation/` and `docs/benchmarks/` or one that is or holds a product path, and a test fails when a tracked Dockerfile, manifest or Terraform directory under those roots would reach the scan | MEDIUM+ failures after `.trivyignore.yaml` |
| trivy-helm | The chart rendered by `helm template` with each profile of `deploy/helm/security-scan`: `bundled.yaml` turns on the bundled database and analytics store, the Collector, Ingress with TLS, NetworkPolicy with egress, HPA, PodDisruptionBudget, topology spread, ServiceMonitor with both PrometheusRules, Service and metrics annotations, a created ServiceAccount, the trust Secret and extra env/volumes; `external.yaml` the external database, the migration Job and KEDA, which the chart refuses beside the first. helm renders it because Trivy's own Helm renderer drops hook manifests (the migration Job); the output keeps the chart's paths, so `.trivyignore.yaml` applies unchanged. Same bundle checks and loaded-from-disk proof as trivy config; every rendered file must be reported, and every template must be rendered by one profile (`verify-helm-chart.sh` checks the same in every mode, so a new optional template needs its switch there). The live `scripts/security-scan.sh` renders the same profiles, fails the same way when a template is never rendered, and skips `test-results/` (where it writes that output) in its root `trivy config .`, as the replay does | MEDIUM+ failures after `.trivyignore.yaml` |
| compose | `scripts/check-compose.py` (above), built for the host, offline | Any finding `.compose-exceptions.yaml` does not accept, a stale entry, or no Compose file found; a malformed file or exceptions entry is no verdict |
| govulncheck, gosec, gosec-packages `-<os>-<arch>` | The same inputs, with `GOOS`/`GOARCH` of `windows/amd64`, `darwin/arm64` and `darwin/amd64`; govulncheck over `./...`, gosec and golangci-lint over the platform packages and `cmd/gateway` | As their Linux rows |
| zizmor | `scripts/check-workflows.py` over every workflow, `--offline` | A finding `.zizmor-exceptions.yaml` does not accept, a stale entry, or no workflow found; a malformed report or exit status is no verdict |
| syft | Source | Empty or non-CycloneDX SBOM, no Go or no npm component, license policy. It does not compare coverage package by package with the locks |
| image | `--image-archive` with its SHA-256, read by `trivy image --input` and `syft docker-archive:`/`oci-archive:` | HIGH/CRITICAL; a different or changed archive is refused |

### How the replay runs and reports

The checks run concurrently, at most four at a time. The Trivy checks run one at a time on a worker of their own (their runs share the cache directory), so waiting for each other never takes a slot from the other checks. The report keeps their order, every check runs to its end, and the first failure in that order is the one raised.

| Replay on the measuring machine (12 cores) | Time |
|---|---|
| Before the platform and chart checks | 89 s |
| With the 12 new checks, concurrent | About 141 s |
| The same checks one after another | About 240 s |

An unknown exit status, malformed scanner output or a changed bundle after the scanners ran is no verdict. The report `test-results/security/replay-<publication>-deny.json` records each check's verdict, details and a normalized evidence digest; `--network allow` produces the same report from the same bundle for comparison only.

| Exit status | Meaning |
|---|---|
| `0` | Every check passed with the network denied |
| `1` | A finding or no verdict |
| `2` | Usage |
| `4` | A comparison run passed (never a ship verdict) |

Each publication keeps a bundle of about 2 GB under `test-results/security-inputs`; remove old ones you no longer need to replay.

The unit job runs deterministic capture regressions, including actual npm/Arborist against a disposable loopback registry, a HIGH advisory fixture, neutral configuration/auth isolation, an endpoint failure, the real Trivy corrupt-database rejection, source/archive integrity, cancellation, native atomic commit and cleanup. These tests fetch no public advisory data. Fast reports an explicit skip when a real tool is absent; full/release require it. Actual public refresh validation runs separately from that hermetic gate.

## Secret scanner inputs

The release scan delegates to `python3 scripts/security_secrets.py`, using Gitleaks 8.28.0 from `scripts/install-security-tools.sh`. The unit job requires that pinned scanner for real regression counterexamples; fast runs them when installed and otherwise reports an explicit skip. Install the tools before full validation. These checks are contributor tooling and add no provider connection, runtime flag or user-facing configuration.

The helper covers three distinct inputs:

- History reachable from the selected HEAD, restricted to this project within a monorepo. Full ancestry and separate merge-parent diffs include subsequently deleted content, merged-away branch changes and content introduced only in a merge; it does not traverse unrelated branches or sibling projects.
- Raw staged index blobs, so a secret staged for commit is checked even if its working copy has been overwritten or deleted. No checkout filters or external diff drivers run.
- Current tracked files, including tracked files now matching an ignore pattern, plus nonignored untracked files. Ignored untracked files and build artifacts are outside the deliverable boundary.

### How the secret scan is isolated

The helper pins and reads local HEAD history and copies index/working inputs into a private temporary directory, uses the reviewed `.gitleaks.toml` exceptions, and supplies an empty fingerprint-ignore file. Inherited `GITLEAKS_*`, alternate Git indexes, global Git configuration and ambient credential variables do not control the scan. The existing Gitleaks detection rules are preserved; inline `gitleaks:allow` suppression is disabled, so only reviewed TOML exceptions apply.

Success requires all three scans to exit cleanly with empty findings and no unexpected diagnostics. A finding, missing/malformed verdict, tool failure, cancellation or snapshot cleanup failure cannot produce a clean result. Raw findings, paths, file contents and scanner stderr are suppressed; the public summary contains only coverage counts.

### What fails closed

- Symlinks, submodules, unresolved index stages, special files, colliding snapshot paths and unsafe paths fail closed.
- Complete local ancestry is required: shallow history and legacy grafts are rejected without fetching. The history scan ignores mutable graft/shallow rewrites and cached commit graphs; missing objects never trigger lazy remote fetching.
- Explicit diff options prevent local presentation settings or binary attributes from hiding historical text, and external diff/textconv/signature programs do not run.
- The helper rechecks HEAD, index, file inventory and working content after scanning and rejects changes. A passing result applies to that captured revision/content; it does not authorize later edits.

| Snapshot safety limit | Value |
|---|---|
| Files per input | 100,000 |
| Size per file | 64 MiB |
| File contents per input | 512 MiB |

Exceeding a limit fails rather than truncating coverage.

Regression tests generate synthetic credentials only inside disposable repositories. They exercise clean and detected committed/staged/unstaged/untracked content, deleted history, a staged secret with a clean or missing working file, ignored tracked files, unusual filenames, monorepo isolation, approved synthetic exceptions, hostile environment/ignore files, source/index mutation, merged/root/binary-attribute history, inline suppression, external textconv refusal, incomplete ancestry, invalid verdicts and cleanup. The tests never use a provider key or call a provider.

## Release publishing controls

A release is published only by the release workflow, from a `v*` tag of the public repository, and the repository is set so that a stolen token with write access cannot publish or rewrite one on its own:

- **Approval before publishing.** The only job that can write packages (push the image and the chart, sign and attest them) runs in the protected `release` environment. It waits for a maintainer to approve it, and the environment accepts only `v*` tags, so a workflow run from a branch cannot use it.
- **Tags cannot move or disappear.** A ruleset refuses updating or deleting any `v*` tag, with no bypass; creating one is limited to repository administrators.
- **Immutable releases.** A published release's tag and assets cannot be changed.
- **Pinned actions, enforced.** Besides every action being pinned by commit SHA in the workflow files, the repository refuses to run an action that is not.
- **No long-lived publishing secret.** The workflow uses only `GITHUB_TOKEN`, with permissions per job; signing is keyless.
- **Binaries built, scanned and signed like the image.** The same run cross-compiles the gateway for Linux, macOS and Windows on amd64 and arm64 with the image's build settings, and packs one archive per target with the OpenAPI document and `SHA256SUMS` ([install from a release binary](/docs/start/install-binary/)):
  - Each scan job reads the three executables of its architecture out of those archives and scans them offline with the image's advisory data (Trivy, HIGH and CRITICAL; a Go inventory by Syft).
  - A finding, an executable a scanner could not read, or one built for another target or by another Go toolchain than the one the source declares stops the release.
  - The publish job adds the source SBOM the scan judged, signs each archive and `SHA256SUMS` keyless, and attests the build provenance of every file. It checks the files against the final digest again before it signs, so nothing else enters the transparency log.
  - Every job checks what it downloads against a digest the job that made it stated as a job output, never against the copy it downloaded: the archives against the build job's `SHA256SUMS` digest, the source SBOM and each image SBOM against the scan job's, and, in the release-page job, the final `SHA256SUMS` and the record that lists every attached file, signatures included, against the publish job's.
- **The release page is written by the workflow, never by a person's token.** After the publish job, a last job (the only one with `contents: write`) creates the GitHub release from the notes `release/notes/<tag>.md` when that file exists, else the change log's `## [<version>]` section, else its `[Unreleased]` section. Its author is the Actions bot. No notes file is required before a tag.
- **The page carries the digests and the files.** The job appends the published digests of the image index, each platform and the Helm chart, lists each attached file with its SHA-256 and the verification commands, and attaches the files in the same call, each checked against the record: a release is published with all of its files or not at all.
- **Re-creating a release page** uses the manual `github-release.yml` workflow, in the same `release` environment and with the same approval: it takes an existing `vX.Y.Z` tag and writes its notes (same sources as above) byte for byte, refusing when a release already exists.

To publish: push the tag, then approve the `release` deployment in the workflow run (Actions → the run → Review deployments). The image's digest, signature and provenance can be checked by anyone without credentials ([operations](/docs/operate/operations/#verifying-a-release-image)).

## Repository security controls

Besides the gate, the public repository runs these controls on GitHub. Each workflow pins its actions by commit SHA and starts from no permission.

### Security policy

`SECURITY.md` at the repository root states the supported versions and how to report a vulnerability: GitHub's private vulnerability reporting, enabled in the **Security** tab, under the [disclosure policy](/docs/security/vulnerability-disclosure/).

### Workflow security lint

`zizmor` reads every workflow as an attacker would, in the static job of every pull request (`scripts/check-workflows.py`, about 0.15 seconds). It runs pinned and offline, with the pedantic persona, and fails on any finding that `.zizmor-exceptions.yaml` does not accept. Its first run found two issues, both fixed:

- **Cache poisoning.** A tag publishes what a pull request's run built, so that build reads no cache an earlier run could have poisoned: the release build and its scan jobs read nothing but the pinned security tools, restored by the exact key of their lock. A push to `main` only seeds caches.
- **Undocumented permissions.** Every write permission of the release workflow now says why it is there.

The one accepted entry is the pull-request-only caches: the tool cannot evaluate an event condition.

### Code scanning (CodeQL)

`codeql.yml` analyzes the Go code and the JavaScript and TypeScript code on every push to `main`, every pull request and weekly. Go is built by hand from `go.sum`; the console's build output is replaced by a placeholder, so no npm package runs in a job that can write security events. Results appear under **Security → Code scanning**.

### OpenSSF Scorecard

`scorecard.yml` scores the repository's supply-chain practices weekly and on every push to `main`. It publishes the results to the Scorecard API, which feeds the README badge, and uploads them to code scanning.

### Dependency review

The `Dependency review` job of `ci.yml` fails a pull request that adds a dependency with a known vulnerability of any severity, in any scope, or a license outside the policy of `scripts/check-licenses.py`. Its allowed licenses mirror that policy, and a gate test fails when the two drift apart. The repository holds no lock file of a build-only tool (the documentation site is built, and its dependencies audited, in the maintainers' development repository), so the workflow allows no package by name; the test fails if such a lock file is ever added without its packages listed.

The action reads the dependency graph's comparison of the two commits, so it needs the repository's dependency graph switched on (**Settings**, **Advanced Security**, **Dependency graph**). With the graph off, GitHub answers `403 Forbidden` to every pull request, Dependabot's and a maintainer's alike, whatever the workflow's permissions: `contents: read` is all the action needs, and Dependabot's runs get exactly that.

### Code owners

`.github/CODEOWNERS` names the `@m7gtw/maintainers` team as owner of the workflows, the release and security tooling, the release files, the Helm chart, the export manifest and the security documents. Branch protection does not require a code owner's review: with a single maintainer it would block every change.

## Dependency updates

Dependabot proposes updates on the public repository every Monday (`.github/dependabot.yml`), for the Go modules, the npm packages of the console and the clients, the GitHub Actions and the base images:

- **Cooldown.** A release is proposed only once it is 7 days old, and a new major version of a Go module or npm package only after 30 days. Most malicious releases (a hijacked maintainer account, a poisoned patch version) are found and withdrawn within days of publication; the wait keeps them out. Security updates are not delayed.
- **Majors apart.** Minor and patch updates arrive as one pull request per ecosystem; every major update has its own, because it is a migration that can break the build and must not hold back the routine updates beside it.
- **Pins kept.** The updates keep every pin's shape: exact npm versions, Actions by full commit SHA with the tag in a comment, images by tag and digest.

The public repository is generated from the maintainers' development repository, so a Dependabot pull request is never merged on GitHub. Each update enters the development repository, passes the same checks as any change there, and reaches the public repository in the next export, which closes the pull request. On the way in, every update must pass:

| Check | What it decides |
|---|---|
| [Malicious packages](#malicious-packages) | No new version is a known malicious package, against a snapshot refreshed for the update |
| [Dependency capabilities](#dependency-capabilities) | A Go module that gains a capability (network, files, exec, unsafe pointers) is accepted with a written reason, or the update is dropped |
| [Dependency health](#dependency-health) | Every direct dependency still has an acceptable OpenSSF Scorecard result |
| Licences (`scripts/check-licenses.py`) | Every new package and action carries an allowed licence; an action's licence is read at the pinned SHA |
| Pins (`scripts/check-pinned-deps.py`) | The new versions are pinned exactly, the image digests and action SHAs included |
| The tests of what it touches | The console's build, byte budget, unit and browser tests for an npm update; the PostgreSQL, analytics-store and cache tests for a Go module; the image build for a base image |

npm installs the update with its resolution held to versions published at least 7 days earlier (`npm install --before`), so a package pulled in beside the named ones keeps the same minimum age. A major update that needs more than a small change is left out of the batch with its reason, and comes back as its own pull request.

## Malicious packages

A vulnerability scan finds flaws in honest packages. It does not notice a package that was published to do harm: a typosquat one letter away from a real name, a release pushed by someone who took over a maintainer's account, a dependency whose author turned hostile. These have no CVE. The OpenSSF malicious-packages repository records them (`MAL-` identifiers, in the OSV format), from the registries' own takedowns and from researchers.

`scripts/check-malicious-packages.py` matches every Go module, npm package and Python package this repository locks against those records:

- **What it reads:** every `go.mod`, `package-lock.json` and pip requirements lock (`*requirements*.lock`, `requirements*.txt`: the test tooling's two locks today), and each `package.json` without a lockfile by its exact versions (a range there is refused). `go.mod` and `web/package-lock.json` must exist: nothing to check is never a pass.
- **The matcher:** the pinned `osv-scanner`, offline, pointed at a database that holds only these records, with an empty configuration so an `osv-scanner.toml` beside a lockfile cannot ignore a finding. Nothing is sent anywhere.
- **The data:** the records of one commit of the source repository, reduced to the npm, Go and PyPI entries. The same commit always builds the same bytes, and the lock pins their SHA-256.
- **Proof on every run:** the check plants one known malicious package of each ecosystem (the lock's canaries) beside the real lockfiles. If the scanner does not report both, the check fails: an unread database can never look like a clean tree.
- **No exception list.** A finding means removing the dependency. When the source withdraws a record, refreshing the snapshot removes it.

| | |
|---|---|
| Trigger | A change to a lockfile, a `go.mod`, a `package.json`, the pin or the check |
| Cost per run | About 2 seconds for the scan, 3.5 more for its tests |
| Gate mode | Every mode, and CI on every push and pull request; the release also requires a recent snapshot |
| Fails closed on | A missing scanner or snapshot, a snapshot whose bytes differ from the pin, a lockfile the scanner read no package from, a canary not found, any scanner exit other than "clean" or "findings" |

**Refreshing the snapshot** is a reviewed commit, never something the gate does:

```sh
python3 scripts/check-malicious-packages.py --refresh   # pins the source's current commit, builds and installs it
git diff scripts/security-inputs.lock.json               # the commit, its date, both digests, the counts
```

`scripts/install-security-tools.sh` builds the pinned snapshot on any other machine and stops when its digests differ from the lock; with the snapshot already in place it downloads nothing. A release refuses a snapshot whose commit is more than 14 days older than the commit being released (compared by the two commit dates, never the clock), so refreshing it is part of every release.

**Counter-test** (`scripts/test_check_malicious_packages.py`, with the real scanner): a planted malicious npm package, Go module and Python package each fail with the record named; a release hijacked from version 2.0.0 to 2.0.1 fails only in those versions; a damaged or missing snapshot, an unread lockfile and a scanner that reports nothing each fail.

### Install scripts stay off

A malicious npm package usually acts in its install script, before any of its code is imported. Every `.npmrc` of the repository sets `ignore-scripts=true`, so no `npm ci` or `npm install`, on a workstation, in CI or in the image build, runs a dependency's script. `scripts/check-pinned-deps.py` fails when a `package.json` has no `.npmrc` with that line beside it.

The console, the documentation site and the landing page build from a clean install without scripts. Of the packages that declare one, `esbuild`, `workerd` and `fsevents` only verify a prebuilt binary, and `@scarf/scarf`, which `swagger-ui-dist` brings, would report the installation to its publisher.

Go modules run no code at install time and are verified against the checksum database.

## Dependency health

A dependency can be free of known vulnerabilities and still be a risk: nobody maintains it, or its repository lets a stranger's pull request reach the release credentials. The OpenSSF Scorecard measures those practices per source repository. `scripts/check-dependency-health.py` reads a pinned snapshot of its results for every **direct** dependency: the Go modules `go.mod` requires without `// indirect` and the packages each `package.json` names.

A direct dependency fails when its repository:

| Rule | Meaning | Why it fails |
|---|---|---|
| `unscored` | Scorecard has no result for it | Its practices are unknown; someone has to look once |
| `archived` | The repository is archived | Nobody will fix the next vulnerability |
| `dangerous-workflow` | It scores 0 on Dangerous-Workflow | A workflow runs untrusted pull-request code with write access or secrets, the pattern behind hijacked releases |
| `low-score` | Its overall score is below 3.0 | A floor: see below |

A finding is fixed by replacing the dependency, or accepted in `scripts/dependency-health-allow.txt` with the dependency, the rule and a reason of what was reviewed instead. An accepted line whose finding no longer applies fails as stale.

**Why this threshold.** The overall score mixes in repository hygiene (fuzzing, badges, pinned CI actions) that says little about the risk to a consumer, so it is only a floor. 3.0 sits below every direct dependency's score when the rule was written except one, accepted by name: a new dependency cannot be weaker than the weakest already reviewed. Three signals are reported and never fail on their own:

- **Inactive** (no commit or issue activity in 90 days, not archived): a small finished library looks the same, and so does a mirror whose work happens elsewhere.
- **Branch protection:** Scorecard cannot read it without an administrator's token, so most repositories show no value.
- **Signed releases:** most libraries publish none, and Go modules are verified by the checksum database instead.

`python3 scripts/check-dependency-health.py --report` prints every dependency with its repository, score and these three signals, and each accepted finding with its reason.

| | |
|---|---|
| Trigger | A change to a `go.mod`, a `package.json`, the snapshot, the allow list or the check |
| Cost per run | Under 0.1 second, 0.15 more for its tests; offline |
| Gate mode | Every mode of this repository's gate and its CI; the release also requires a snapshot at most 30 days older than the commit |
| Fails closed on | A direct dependency without data, a leftover entry, a malformed snapshot or allow line, a stale accepted finding |

`python3 scripts/check-dependency-health.py --refresh` rebuilds `scripts/dependency-health.lock.json` from the Go module proxy, the npm registry and the Scorecard API. Its diff is a reviewed commit; adding a dependency needs it.

**State on 2026-12-07:** 37 direct dependencies in 33 repositories, ten accepted findings, six repositories reported as inactive. Each accepted reason says why the dependency is safe:

- **One dangerous workflow** that lives in an upstream's own CI, not in the source module we compile.
- **One score under the floor:** a frozen single-purpose encoder whose code has no network, file or exec access.
- **Eight without a Scorecard result:** the YAML parser's maintained successor, the site generator and its theme, an image tool, the deploy tool and three font packages. Only the first ships in the gateway.

The first run found the YAML parser's upstream archived; the gateway moved to its successor.

## SQL text is built from constants

An injection is written when a value from outside reaches the text of a statement. `TestStoreSQLIsBuiltFromConstants` (`internal/store/sqlbuild_test.go`) reads the Go source of both stores and checks the SQL argument of every `Query`, `QueryRow`, `Exec`, `PrepareBatch` and batch `Queue` call, and the table and columns of every `CopyFrom`: 3,242 statements today. Each must be made only of:

- string literals and constants, joined with `+`, `strings.Join` or `fmt.Sprintf`;
- numbers (`strconv.Itoa`, a `%d`): a number cannot carry SQL;
- what a function of the package returns, when everything it can return is built this way (a switch that picks a column);
- a parameter, when every call in the package passes it such a value; a parameter of an exported function is never one;
- a field of a struct literal the source spells, such as a table of statements;
- a reviewed fragment in `internal/store/testdata/sqlbuild-allow.txt`, with its reason.

Values go in the arguments (`$1`, `?`), which the check never reads. It follows locals by their declaration, so a name declared again in an inner block is another variable.

**Reviewed fragments today: 35,** each with the reason it cannot carry SQL. Six apply across a package (the analytics store's database name, validated at boot as an identifier; a placeholder returned by the query dialect; a value written only after a check against a fixed list). The others are single statements: column names from fixed tables, partition names built from a date, the migration script.

`TestOnlyTheStoresSendSQL` closes the other door: a file outside the two stores that imports a database driver and sends a statement fails, because the rule would not read it.

| | |
|---|---|
| Trigger | A change to Go code of the stores, or any Go file that imports a database driver |
| Cost per run | 0.3 second for both stores, no database; part of the Go test round |
| Gate mode | Every mode and CI |
| Fails closed on | Fewer statements read than expected, a fragment that is not a constant and not reviewed, a reviewed line that matches nothing, a driver call outside the stores |

**Counter-test:** a fixture of planted statements (`testdata/sqlbuild/planted`) must report its seven violations (concatenation, `Sprintf`, a value through a helper, an exported parameter, an unexported one fed by one caller, a value passed through a function, a reassigned local) and none of its ten correct twins. A concatenation planted in the real store, and a driver call planted in another package, each failed the test.

**Limits.** The check is syntactic. It cannot prove a value harmless, only that the source spells every piece, and a reviewed fragment is trusted by its text within its function or package.

## Dependency capabilities

A dependency upgrade is reviewed for what it fixes. `scripts/check-go-capabilities.py` shows what else it brought: a parser that starts opening sockets, a logger that now runs a program. The pinned `capslock` reads the code of every dependency package the gateway builds with (188 packages of 47 modules today) and reports which capabilities each module's **own** code has. `scripts/go-capabilities.lock.json` records that list with the SHA-256 of `go.mod` and `go.sum`.

- **Judged capabilities:** network, files, running programs (`EXEC`), arbitrary execution (assembly, linkname), system calls, operating-system access, reading or changing system state, cgo and unsafe pointers. A module that has one now and did not in the record fails, a new module's included.
- **Recorded, never failing:** reflection, runtime internals and calls the analysis cannot follow. Nearly every module has them.
- **Accepting one:** a line in `scripts/go-capabilities-allow.txt` with the module, the capability and what the module uses it for. A line whose module no longer has the capability fails as stale.
- **Attribution:** a capability belongs to the module whose code reaches the standard library for it, not to every module that calls that one. The analysis is of both Linux builds that ship, `amd64` and `arm64`, each analysed with its architecture set, and a module's capabilities are the union of the two, so the record does not depend on the machine that writes it (a record written on an `arm64` workstation once missed two modules' `amd64` assembly).

After a dependency change, `python3 scripts/check-go-capabilities.py --update` analyses and rewrites the record; it refuses while a new capability has no reason. The record's diff is what a reviewer reads.

| | |
|---|---|
| Trigger | Only a change of `go.mod` or `go.sum`: while their digest equals the record's, the check reads two files and ends |
| Cost per run | A few milliseconds unchanged; about 10 seconds to analyse, offline. Its tests, 9 seconds, run when the check itself changes |
| Gate mode | Every mode and CI; full and release always analyse and require the record to equal the result (about 6 seconds) |
| Fails closed on | A gained capability without a reason, a record that does not match `go.mod` and `go.sum`, a package the tool did not analyse, a capability name the check does not know, a missing tool or record |

**Counter-test** (`scripts/test_check_go_capabilities.py`, with the real tool): a local dependency whose function starts running a program and opening a socket fails with `EXEC` and `NETWORK` named, and `--update` refuses to record it without reasons.

## Dynamic scan

Static analysis reads the code; the dynamic scan attacks the running program. `scripts/dast-scan.py` builds the gateway from the tree, starts it on loopback, and lets the OWASP ZAP API scan import `api/openapi.yaml` and attack its operations with the active rules (SQL injection, command injection, path traversal, server-side includes and template injection, CRLF injection, external redirects, XXE and more) and the passive header and leakage rules.

It runs in two profiles, because a flag that is off answers 404 before its handler runs:

| Profile | Configuration | Routes reached | Answered 2xx | Time |
|---|---|---|---|---|
| `shipped` | `config/gateway.yaml` as it ships | 125 of 952 (13%) | 52 | 219 s |
| `all-flags` | The same file with every feature flag on that it validates with: 355 of the 376 it ships off | 603 of 952 (63%) | 224 | 448 s |

A route counts as reached when it answered something other than 401, 403, 404 or 405 at least once. The numbers are from 2026-12-07, about 267,000 requests per profile.

- **Target:** the real binary, a database created for each pass on the gate's owned PostgreSQL and dropped afterwards, and a local stand-in provider. No request leaves the machine and nothing is billed.
- **Authenticated:** a team's service key on the inference API and the administrator token on `/api/v1/admin/`. The scan refuses to start unless both answer 200, and fails when either stops answering 200.
- **Two passes,** each on a gateway and database of its own: the inference API first, then the admin API. In one pass, the attack on the admin API changes policies, and the inference routes attacked after it are refused.
- **Scanner:** the `zaproxy/zap-stable` image pinned by tag and digest, started with `-silent` so it never updates its rules: the image is the rule set.
- **Verdict:** every alert of risk Low or higher fails, unless `scripts/dast-exceptions.yaml` accepts that rule on that exact method and path with a statement of why. An accepted entry no run reports fails as unused (judged in `all-flags`, where every accepted operation exists), unless it is marked `flaky: true`.
- **Server errors** are judged from the gateway's own request log: any 5xx other than 503 fails. A 503 is the gateway failing closed (a database bound missed under the attack, a feature whose service is absent); more than 1% of the scan's requests answered 503 fails.
- **Also a failure:** a gateway that stopped answering or logged a panic, a pass that imported no operation or a scan that imported less than 80% of them, a malformed report, a timeout.

### What the scan changes so that it reaches the handlers

ZAP builds each request from the contract, and a request refused at the door tests nothing. The copy of the contract ZAP reads, and the scan's configuration, differ from the originals in these ways, each checked by a test and each failing the scan when it no longer applies:

- **The model.** Every `model` field names the shipped alias `chat-default`, which is given every capability the configuration validates with. The contract has no example there, and a made-up name is refused with 403.
- **Scopes.** The scan's key and its team's policy get one route scope per capability.
- **A chat message** is described as a role and a text, so ZAP sends one instead of a bare string.
- **Header parameters are left out.** ZAP fills each with placeholder text, which becomes a second credential or a malformed tag list. Its injection rules attack the path, the query and the body.
- **The emergency stop is not attacked:** engaging it makes the whole inference API answer 503.
- **One flag stays off** in `all-flags`: `plan_entitlements` refuses every inference route until a plan exists. The 20 other flags left off need that flag, a service or a trust setting (an identity provider, a vault, a remote cache, signing keys) and are printed by each run.

### The coverage floor

A scan can pass because nothing was wrong or because nothing was reached. The scan therefore fails when:

- fewer than 10% (`shipped`) or 55% (`all-flags`) of the routes were reached, each floor a little under the measured share above;
- one of the inference routes that must reach the provider never answered 2xx: chat completions, messages, embeddings, moderations, image generation, speech and decisions;
- one of three admin routes that the scan's own credential check does not call (keys, configuration, audit) never answered 2xx, so the administrator token is proven on ZAP's requests and not only on the check's;
- no inference request reached the stand-in provider (listing models does not count).

The first version of this scan had no floor and passed with every inference request refused with 403: the floor fails that run.

### What is not judged, and why

- **Informational alerts** and the scan script's two status-code alerts (a 4xx or 5xx was returned, an answer was not JSON).
- **The boolean heuristic of the SQL injection rule.** It reports an operation whose answer differs between a "true" and a "false" condition, with no evidence from the database. Here answers differ for other reasons: a compare-and-swap write answers 409 the second time, an audit list grows during the scan, an inference route shapes its answer by the request. Which operation trips it changed from run to run.
- **What is still judged for SQL injection:** the same rule's error-based findings and the time-based rules. The self-test plants one, and `TestPriceBookStoresSQLTextAsDataPostgres` proves on PostgreSQL that SQL text in the flagged write is stored as data.
- **What replaces the heuristic** is deterministic and runs on every pull request: [SQL text is built from constants](#sql-text-is-built-from-constants). The release scan's `gosec` rules for SQL string building (G201, G202) do not recognise this code's driver calls: a planted concatenation into a query gave no finding, so they are not relied on here.

**Counter-test on every run:** `scripts/dast-scan.py --self-test` points the same pinned image at a deliberately vulnerable local endpoint. ZAP must report its planted SQL injection (by the database's error message) and its missing header, and the verdict must fail on them.

| | |
|---|---|
| Trigger | A change to the gateway's code, the API contract, the shipped configuration, the exceptions or the scan |
| Cost per run | About 11 minutes on the measuring machine (12 cores) for both profiles: 219 s and 448 s, plus the 16 s self-test |
| Where it runs | The dynamic scan jobs of CI; needs Docker and the job's owned PostgreSQL, and is never skipped there |
| Fails closed on | Missing Docker or database, a credential that does not answer 200 before or after a pass, a coverage floor, too few operations imported, no request in the gateway's log, any scanner exit without a report |

**Accepted alerts on 2026-12-07,** each read and found a false positive (`scripts/dast-exceptions.yaml` holds the reasons): a private address that is a form placeholder in the console and a test case of the guardrail data sets, catalog dates and a script constant read as timestamps, the public Visa test number in the guardrail data sets, a server-side-include match on a licence comment in the console's script, and an error phrase inside the published contract.

**Limits.** Some routes are still refused before their handlers in both profiles: ZAP fills optional body fields with placeholder text (a Responses request names a previous response that does not exist), and 20 flags need services the scan does not start. The scan complements the static analysis and the authorization tests; it does not replace them.

## Component inventory (SBOM)

On every scan, `syft` generates `test-results/security/sbom-source.cdx.json`, with the Go modules, the npm packages of the console and the site, and their versions. With an image (`scripts/security-scan.sh image <image>`), it also generates `sbom-image.cdx.json`. The SBOM is the software asset inventory: it tells you whether a new vulnerability affects a published version without having to rebuild it.

## Dependencies

- A reachable vulnerability in a dependency is fixed by upgrading the version, not annotated as an exception.
- The image pins the Go patch version (`golang:1.27.5-alpine`): the minor-version tag once pulled a vulnerable standard library from the local cache. `go.mod` names the same patch as its `toolchain`, so a native build with an older local Go switches to it (Go 1.27.5 fixes GO-2026-7037, GO-2026-7038, GO-2026-7039, GO-2026-7049, GO-2026-7051 and GO-2026-7052 in `encoding/json`, `mime/multipart` and `net/http`; Go 1.27.4 fixed GO-2026-6859).
- Every dependency is pinned to an exact version: npm packages without ranges (with `save-exact=true` and `ignore-scripts=true` in each `.npmrc`; see [install scripts stay off](#install-scripts-stay-off)), Python locks with `==` and hashes, tools by exact release, and every third-party image by exact tag **and** `@sha256` digest, so a re-pushed tag cannot change a build. `scripts/check-pinned-deps.py` enforces this in the gate. An upgrade is a deliberate commit that changes the version and the digest together.
- The image base is distroless, with no shell or package manager, and runs as non-root.

## What the first scan found

The first run, on 2026-10-27, found and fixed:
- **4 reachable vulnerabilities** in `pgx` (SQL injection and memory flaws), in `go-jose` (a JWE panic) and in `golang.org/x/text`;
- **20 high and critical findings in the image**, among them the Go 1.25 standard library, which no longer receives fixes;
- **one critical finding in `astro`** for the documentation site, which was upgraded to version 7;
- **a panic in the realtime meter:** a WebSocket frame with the highest bit of the 64-bit length set, which RFC 6455 forbids, became a negative length. The session is now marked as invalid, and a test reproduces the case.
