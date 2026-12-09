---
title: "Enterprise modules"
description: "How to build a feature of the Enterprise edition so it lives under ee/, and how to change a feature's edition later. Read editions and licences first."
---

How to build a feature of the Enterprise edition so it lives under `ee/`, and how to change a feature's edition later. Read [editions and licences](/docs/operate/editions/) first.

[Editions and licences](/docs/operate/editions/) · [All variables](/docs/reference/variables/) · [Agent resources](/docs/reference/agent-resources/)

## The rule

- **A feature behind an Enterprise flag is born in `ee/<name>`**, under the m7gtw Enterprise License. Its handlers, workers and logic live in the package.
- **The Community code never imports `ee/`.** A module reaches the gateway through a narrow host interface in `internal/eehooks`, implemented by `internal/gateway/ee_host.go`. The core calls a module only through a hook that is nil without it, at the place the feature acts: `if hook != nil { hook(...) }`.
- **One binary carries both editions.** `cmd/gateway/main.go` links every module in; the licence key decides at run time which Enterprise flags may be on.

## Choose the edition

- **Community:** what a single team needs to run models through the gateway: providers, routing, budgets and limits, keys and teams, usage and cost, logs and traces, basic guardrails, MCP, the console.
- **Enterprise:** what a larger organization needs on top: single sign-on and SCIM, organizations and custom roles, evaluations and experiments, audit export and tamper evidence, external secret managers, policy layers.
- **When in doubt, check what comparable products do.** A dimension they give away free stays Community, as budgets per AI coding tool did.

## Start a module

```bash
python3 scripts/new-ee-module.py costforecast --flag cost_forecast
```

It creates `ee/costforecast` with one admin route registered in `init()` and guarded by the flag, a unit test, and the links in `cmd/gateway/main.go` and both `ee_wiring_test.go` files. It prints the flag's other registration points; the tests name any that is missing.

Then:

1. **Replace the sample route** with the feature's own routes (`eehooks.AdminRoutes`, or a route list with a host of its own), jobs (`eehooks.BackgroundJobs`) and hooks.
2. **Ask the host for what the module needs**, narrowly. Add methods to an interface in `internal/eehooks` and implement them in `ee_host.go` by delegating to the gateway; pass data, not the server.
3. **Keep module state in the module**, per host, not on the gateway's `Server`.
4. **Share a value, never copy it.** A flag name, a bound or a pure helper that the core and a module both use lives once in a neutral package both import: `internal/evaltypes` for evaluation, `internal/corekit` for the rest. A module never imports `internal/gateway`, and never keeps its own copy of a core declaration.
5. **Test it.** Unit tests of the module's logic go in the package, on `gatewaytest.BareHost(gateway.New)` (the host of a gateway with an empty configuration) or a small fake host. End-to-end tests drive the linked routes from `internal/gateway` tests. Do not export internals for tests.
   - **A test that drives a whole gateway and runs one of the module's own steps in the middle** (holds its admission state, forges what it sealed, calls a step with an authority the test supplies) is a package test of the module, in a `*_gateway_test.go` file. `ee/sso`, `ee/evals` and `ee/topicsapi` are the examples.
   - Such a test builds the gateway with `internal/gatewaytest`, the fixtures the gateway's own tests use (the server, a PostgreSQL database per test, console sessions, fake OIDC and SAML identity providers, log capture), and takes the module's host from `gatewaytest.Host(server)`. The package's `TestMain` calls `gatewaytest.Main`.
   - **Add such a package to `MODULE_PACKAGES`** in `scripts/gateway-postgres-tests.py`: the fast gate's Go round has no database, and that step is what runs these tests there.
   - **`internal/gatewaytest` does not import `internal/gateway`**, so that package's tests use it too: a fixture takes the constructor (`gateway.New`). Only test files may import it.
   - **The gateway exports nothing for tests.** `gatewaytest.Build` takes the host where the gateway hands it to a linked module (the route table) and keeps it for `gatewaytest.Host`; `gatewaytest.SetLogger` swaps the logger a fixture built the gateway with. A test changes the configuration before the gateway serves, or in place between the requests of a gateway that runs no worker.
   - **No module exports a bridge for tests.** A test in `internal/gateway` reaches a module the way the gateway does: its routes, the hooks in `internal/eehooks` and its background jobs. Where a test needs a worker's pass at once, it asks for it as an administrator does (the run-now routes of [human review](/docs/features/human-review/#sweep-an-automation-now), [evaluation results](/docs/features/evaluation-results/), [evaluators](/docs/features/evaluators/#api) and [Topics](/docs/features/topics/#run-a-pass-now)) and then polls what it expects with a deadline; it never sleeps a worker's interval. `ee/evals` and `ee/topicsapi` are the examples of both kinds of test.
6. **Write down the nil behaviour** of every hook the core calls: without the module, the feature behaves as when its flag is off.

## Checks that hold the rule

- `ee/ee_boundary_test.go` parses the imports of every Go file outside `ee/`, tests included, and refuses an import of `ee/` from any file that is not one of its listed import points: `cmd/gateway/main.go`, the two `ee_wiring_test.go` files and three white-box tests of `internal/gateway`, each with its reason. A listed file that no longer imports `ee/` fails too.
- The same file plants an import in every shape (an alias, a raw string, the root `ee` package, a test file, a directory outside `cmd/` and `internal/`) and proves each is refused.
- `internal/gatewaytest` refuses an import of itself from a file that is not a test (`TestOnlyTestsImportGatewaytest`), so the fixtures never reach a binary.
- The same file counts how often an Enterprise flag's name is written outside `ee/` and `internal/config` (the core's one-line gates). The count may only go down: a change that adds Enterprise logic to the core fails it.
- `internal/communitybuild` builds the gateway with no Enterprise module linked and with every flag on: the Enterprise routes do not exist and the Community gateway serves.
- `go run ./cmd/loggingcheck` scans `ee/` like the gateway: a handler that writes a dynamic status needs the reviewed failure ownership.
- The licence check turns an Enterprise flag off at run time in an official build without a licence.

## Change a feature's edition

- **Enterprise to Community:** move the package's code into the core (or keep the package and change its licence notice), and change the flag's line in `internal/config/feature_editions.go` to `community`. Always allowed.
- **Community to Enterprise:** move the logic into `ee/<name>` and change the flag's line to `enterprise`, **only before the feature's first release**. A released free feature never becomes paid ([the first promise](/docs/operate/editions/#three-promises)).
