# Changelog

Every notable change to m7gtw, in the [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) format. Versions follow [Semantic Versioning](https://semver.org/). [RELEASED.md](RELEASED.md) records what each version published.

## [Unreleased]

### Added

- A security policy, [SECURITY.md](https://github.com/m7gtw/gateway/blob/main/SECURITY.md): the supported versions, how to report a vulnerability privately through the repository's Security tab, and what to expect. ([docs](https://m7gtw.com/docs/security/secure-development/#security-policy), [post](https://m7gtw.com/blog/how-a-release-is-published/))
- Code scanning with CodeQL, the OpenSSF Scorecard (badge in the README) and a dependency review that fails a pull request adding a vulnerable dependency or a license outside the project's policy. ([docs](https://m7gtw.com/docs/security/secure-development/#code-scanning-codeql), [post](https://m7gtw.com/blog/how-a-release-is-published/))
- Release pages are written by the release workflow from the versioned notes in `release/notes/`, with the published image, platform and chart digests appended. ([docs](https://m7gtw.com/docs/security/secure-development/#release-publishing-controls), [post](https://m7gtw.com/blog/how-a-release-is-published/))

### Security

- Every workflow is checked by a GitHub Actions security linter in CI and in the release scan. The push checks, whose result a release requires, no longer read build caches, and the release reads none.

### Fixed

- A review automation no longer passes over traces recorded right after it is created or resumed when the database's clock runs ahead of the gateway's: its starting point is now taken on the gateway's clock, which stamps the traces.
- Resolving the customer an inference request names follows `storage.database.admission_timeout` (default 2 s) instead of a fixed 1.5 s, and the customer portal's administrative steps take `admission_timeout` when it is larger than their own bound, so raising it for a far or busy database no longer leaves them refusing with `503 storage_unavailable`. ([docs](https://m7gtw.com/docs/operate/managed-postgres/#a-database-far-from-the-gateway-admission_timeout))
- Managing organizations and their model aliases, teams, console users and managed keys follows `storage.database.admission_timeout` when it is larger than the step's own bound (2 to 5 s), so raising it for a far or busy database no longer leaves these administrative requests refusing with `503 storage_unavailable`. ([docs](https://m7gtw.com/docs/operate/managed-postgres/#a-database-far-from-the-gateway-admission_timeout))
- An alert rule's backtest counts the requests and spans recorded in the second it runs: its last 24 hours ended on the last whole second, so a backtest run right after traffic could answer no matches. Its `from` and `to` now carry sub-second precision.

## [0.0.1] - 2026-12-05

### Added

- The first public release of m7gtw: a self-hosted AI gateway written in Go, with its own console. One OpenAI-compatible API (plus Responses, Anthropic Messages and Gemini) in front of 134 provider presets, with routing and resilience, costs and budgets, guardrails, evaluations, traces, teams and organizations. Every feature, its flag and its default are in the [documentation](https://m7gtw.com/docs/features/).
- Community Edition under the Apache License 2.0; the Enterprise Edition (the code under `ee/`) under the m7gtw Enterprise License, with a licence key in production ([editions](https://m7gtw.com/docs/operate/editions/)).
- A multi-platform container image (linux/amd64 and linux/arm64), signed keyless with its SBOM and build provenance attested, and the Helm chart at the same version ([verifying a release image](https://m7gtw.com/docs/operate/operations/#verifying-a-release-image)).

[Unreleased]: https://github.com/m7gtw/gateway/compare/v0.0.1...HEAD
[0.0.1]: https://github.com/m7gtw/gateway/releases/tag/v0.0.1
