# Changelog

Every notable change to m7gtw, in the [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) format. Versions follow [Semantic Versioning](https://semver.org/). [RELEASED.md](RELEASED.md) records what each version published.

## [Unreleased]

## [0.0.1] - 2026-12-05

### Added

- The first public release of m7gtw: a self-hosted AI gateway written in Go, with its own console. One OpenAI-compatible API (plus Responses, Anthropic Messages and Gemini) in front of 134 provider presets, with routing and resilience, costs and budgets, guardrails, evaluations, traces, teams and organizations. Every feature, its flag and its default are in the [documentation](https://m7gtw.com/docs/features/).
- Community Edition under the Apache License 2.0; the Enterprise Edition (the code under `ee/`) under the m7gtw Enterprise License, with a licence key in production ([editions](https://m7gtw.com/docs/operate/editions/)).
- A multi-platform container image (linux/amd64 and linux/arm64), signed keyless with its SBOM and build provenance attested, and the Helm chart at the same version ([verifying a release image](https://m7gtw.com/docs/operate/operations/#verifying-a-release-image)).

[Unreleased]: https://github.com/m7gtw/gateway/compare/v0.0.1...HEAD
[0.0.1]: https://github.com/m7gtw/gateway/releases/tag/v0.0.1
