# Semantic validation of the HTTP contract

[OpenAPI](../api/openapi.yaml) · [AGENTS](../AGENTS.md) · [Deployment](deployment-modes.md)

## Three layers of validation

1. Go checks routes, permissions, the catalog/curls, local references, component types, responses, unique operationIds and path parameters. Inverse tests introduce invalid references and an ambiguous YAML description.
2. The full semantic validator uses OpenAPI 3.1 and exact dependencies from the [test lock](../scripts/openapi-validation-requirements.lock). It detects structures that a YAML parser and a reference resolver accept even though they are invalid in the contract.
3. Gateway/browser/SDK tests exercise the implemented profiles. A valid document does not certify that every provider or client works.

## Where the semantic check runs

| Where | Runs it? |
| --- | --- |
| Static gate in CI | Runs on pull requests, pushes to `main` and manual dispatch. The workflow provisions the locked interpreter. |

The gate finds the interpreter in `OPENAPI_PYTHON`, or, when that is unset, at `~/.cache/m7gtw-tooling/openapi/bin/python`. It never installs packages from the network. The check and its tests take about 50 seconds (8 s for the document, 40 s for the inverse tests, measured on 2026-12-04 with the 2.73 MiB contract).

CI requires the locked interpreter for the semantic check.

## Provisioning the locked interpreter

In the isolated environment, use a fresh venv and dependencies pinned by hash.

```sh
python3 -m venv ~/.cache/m7gtw-tooling/openapi
~/.cache/m7gtw-tooling/openapi/bin/python -m pip install \
  --require-hashes --only-binary=:all: \
  -r scripts/openapi-validation-requirements.lock
~/.cache/m7gtw-tooling/openapi/bin/python scripts/verify-openapi.py api/openapi.yaml
~/.cache/m7gtw-tooling/openapi/bin/python scripts/verify-openapi.py --self-test
```

Every gate mode uses that environment from then on. To use another one, export `OPENAPI_PYTHON` with its interpreter. Recreate the environment when the lock changes: the verifier refuses an installed version that differs from the lock.

Run individual verifier commands in an [isolated environment](validation-isolation.md). See [SDK certification](sdk-compatibility.md) for the separate compatibility harness.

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
