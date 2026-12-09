# Semantic validation of the HTTP contract

[OpenAPI](../api/openapi.yaml) · [AGENTS](../AGENTS.md) · [Deployment](deployment-modes.md)

## Three layers of validation

1. Go checks routes, permissions, the catalog/curls, local references, component types, responses, unique operationIds and path parameters. Inverse tests introduce invalid references and an ambiguous YAML description.
2. The full semantic validator uses OpenAPI 3.1 and exact dependencies from the [test lock](../scripts/openapi-validation-requirements.lock). It detects structures that a YAML parser and a reference resolver accept even though they are invalid in the contract.
3. Gateway/browser/SDK tests exercise the implemented profiles. A valid document does not certify that every provider or client works.

## Where the semantic check runs

| Where | Runs it? |
| --- | --- |
| `scripts/quality-gate.sh release`, and the `checks` group of the full suite in CI | Always: the gate refuses to start without the locked interpreter |
| The fast gate in CI (every push and pull request) | Always: the job provisions the locked environment before the gate |
| `scripts/quality-gate.sh fast` or `full` on a workstation | When the locked environment exists (below); otherwise the gate prints an explicit `SKIP` on standard error and keeps the Go checks |

The gate finds the interpreter in `OPENAPI_PYTHON`, or, when that is unset, at `~/.cache/m7gtw-tooling/openapi/bin/python`. It never installs packages from the network. The check and its tests take about 50 seconds (8 s for the document, 40 s for the inverse tests, measured on 2026-12-04 with the 2.73 MiB contract).

A `SKIP` is not a pass. The contract was invalid for eleven days (2026-11-23 to 2026-12-04) while every fast gate was green, because no workstation had the environment and the full suite had not run: provision it once, as below.

## Local or CI provisioning

Use a fresh isolated venv and dependencies pinned by hash:

```sh
python3 -m venv ~/.cache/m7gtw-tooling/openapi
~/.cache/m7gtw-tooling/openapi/bin/python -m pip install \
  --require-hashes --only-binary=:all: \
  -r scripts/openapi-validation-requirements.lock
~/.cache/m7gtw-tooling/openapi/bin/python scripts/verify-openapi.py api/openapi.yaml
~/.cache/m7gtw-tooling/openapi/bin/python scripts/test_verify_openapi.py
```

Every gate mode uses that environment from then on. To use another one, export `OPENAPI_PYTHON` with its interpreter. Recreate the environment when the lock changes: the verifier refuses an installed version that differs from the lock.

Run `scripts/quality-gate.sh release` with the locked `OPENAPI_PYTHON`; the [owned validation runner](validation-isolation.md) supplies isolated local PostgreSQL/cache fixtures. Unset shared test endpoint variables before invoking it. `SDK_PYTHON` additionally enables [SDK certification](sdk-compatibility.md). In any CI, provision the tools once, keep the lock/cache and run the same gate; do not depend on an external account's configuration to validate the contract.

## Resolution and network

The verifier rejects external references before starting the resolver, including `$dynamicRef`; the contract's references are local. DNS/connections are blocked during validation. Do not use the validator to read arbitrary URLs or secret data. The contract is public and has explicit input/structure limits.

## Input limits

| Limit | Value | Why |
| --- | --- | --- |
| File size | 8 MiB | Keeps the parser from reading a file that is not the contract (a generated artifact, a runaway merge). It is not a budget for the contract's growth: the document was 2.73 MiB on 2026-12-04, about a third of the bound |
| Mappings and sequences | 200,000 | The document had 42,647 on 2026-12-04 |
| Nesting depth | 128 | The document's deepest path was 18 |

When the contract comes within reach of a limit, raise it in `scripts/verify-openapi.py` with the new size and date in the comment beside it; a test fails when the real document no longer fits.

## Exclusive bounds

OpenAPI 3.1 uses JSON Schema 2020-12, where `exclusiveMinimum` and `exclusiveMaximum` are the bound itself: write `exclusiveMinimum: 0`, never `minimum: 0` with `exclusiveMinimum: true` (the OpenAPI 3.0 form). The validator refuses the boolean form, and an inverse test keeps that refusal.

The inverse tests check a valid document, an invalid flow-mapping response, a schema in the wrong section, an attempted external reference without network, a file one byte over the size limit and a boolean exclusive bound. They preserve the difference between a valid YAML parse and a semantically valid OpenAPI document.
