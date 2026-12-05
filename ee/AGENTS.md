# Enterprise modules guide

Read this with the [contributor guide](../AGENTS.md) before changing anything under `ee/`, or before giving a feature an Enterprise flag. Every rule of the contributor guide applies here as well; this file adds the rules for Enterprise code and never relaxes one.

## Enterprise code lives in `ee/`

- **A new or changed feature behind an Enterprise flag is born in `ee/<name>`.** Its handlers, workers and logic go in the package; it registers routes, jobs and hooks in `init()` through `internal/eehooks`; `cmd/gateway/main.go` and the two `ee_wiring_test.go` files import it. The core keeps only the call site: a one-line gate ("if the hook is set, call it") at the place the feature acts. Never add Enterprise logic to `internal/gateway`; moving it out later is expensive.
- **Community code never imports `ee/`.** A module reaches the gateway through a narrow host interface (`eehooks.*Host`, implemented by `internal/gateway/ee_host.go`); its unit tests use `gatewaytest.BareHost(gateway.New)` or a small fake host, not an exported white-box bridge; `internal/gateway` exports nothing for tests.
- **Changing a feature's edition** is moving its package and the one line in `internal/config/feature_editions.go`. Community to Enterprise only before the feature's first release: a released free feature never becomes paid ([editions](https://m7gtw.com/docs/operate/editions/)).
- Start a module with `python3 scripts/new-ee-module.py <name> --flag <flag>`; the guide is [Enterprise modules](https://m7gtw.com/docs/reference/enterprise-modules/). The code under `ee/` is under the [m7gtw Enterprise License](LICENSE); the rest under the [Apache License 2.0](../LICENSE).
