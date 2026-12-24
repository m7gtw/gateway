#!/usr/bin/env python3
"""Validate the complete local OpenAPI 3.1 document without network access.

Test dependencies are pinned in scripts/openapi-validation-requirements.lock. Install
those once in an isolated environment; this command never installs packages.
"""
import argparse
from contextlib import contextmanager, ExitStack
from pathlib import Path
from importlib import metadata
import re
import os
import stat
import socket
import sys
from unittest import mock

# The input bound keeps the parser from reading a file that is not the
# contract (a generated artifact, a device, a runaway merge); it is not a
# budget for the contract's growth. The document was 2.73 MiB on 2026-12-04
# and had grown by about 1 MiB in the three weeks before, so 8 MiB leaves
# close to three times its size; the measured parse and validation time at
# that date is about 8 s. Raise it deliberately, with the new size and date
# here, when the contract comes within reach of it.
MAX_SPEC_BYTES = 8 * 1024 * 1024
SPEC_BOUND = f"{MAX_SPEC_BYTES // (1024 * 1024)} MiB"
MAX_NODES = 200000
MAX_DEPTH = 128


class ContractError(ValueError):
    pass


class DependencyError(RuntimeError):
    pass


def reject_external_references(document):
    """Check all reference keywords before loading a resolver or validator."""
    if not isinstance(document, dict) or not isinstance(document.get("openapi"), str) or not document["openapi"].startswith("3.1."):
        raise ContractError("The contract must declare OpenAPI 3.1.x")
    pending = [(document, 0, False)]
    visited, active, nodes = set(), set(), 0
    while pending:
        value, depth, leaving = pending.pop()
        if not isinstance(value, (dict, list)):
            continue
        identity = id(value)
        if leaving:
            active.remove(identity)
            visited.add(identity)
            continue
        if identity in active:
            raise ContractError("Cyclic YAML aliases are not supported")
        if identity in visited:
            continue
        nodes += 1
        if nodes > MAX_NODES or depth > MAX_DEPTH:
            raise ContractError("Contract structure exceeds the validation limit")
        active.add(identity)
        pending.append((value, depth, True))
        if isinstance(value, dict):
            for name, item in value.items():
                if not isinstance(name, str):
                    raise ContractError("OpenAPI object keys must be strings")
                if name in ("$ref", "$dynamicRef", "$recursiveRef") and (not isinstance(item, str) or not item.startswith("#")):
                    raise ContractError("External references are forbidden; use a local fragment")
                pending.append((item, depth + 1, False))
        else:
            pending.extend((item, depth + 1, False) for item in value)


def load_document(path):
    try:
        import yaml
    except ImportError as error:
        raise DependencyError("Missing locked OpenAPI test dependencies") from error

    class UniqueLoader(yaml.SafeLoader):
        pass

    def mapping(loader, node, deep=False):
        loader.flatten_mapping(node)
        result = {}
        for key_node, value_node in node.value:
            key = loader.construct_object(key_node, deep=deep)
            if not isinstance(key, str):
                raise ContractError("OpenAPI object keys must be strings")
            if key in result:
                raise ContractError("Duplicate YAML key in OpenAPI document")
            result[key] = loader.construct_object(value_node, deep=deep)
        return result

    UniqueLoader.add_constructor(yaml.resolver.BaseResolver.DEFAULT_MAPPING_TAG, mapping)
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as source:
        info = os.fstat(source.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_size > MAX_SPEC_BYTES:
            raise ContractError("OpenAPI input must be a regular file up to " + SPEC_BOUND)
        raw = source.read(MAX_SPEC_BYTES + 1)
    if len(raw) > MAX_SPEC_BYTES:
        raise ContractError("OpenAPI document exceeds " + SPEC_BOUND)
    try:
        document = yaml.load(raw, Loader=UniqueLoader)
    except (yaml.YAMLError, RecursionError) as error:
        raise ContractError("Invalid or excessively nested YAML") from error
    reject_external_references(document)
    return document


@contextmanager
def network_disabled():
    def blocked(*_args, **_kwargs):
        raise OSError("Network access is disabled during OpenAPI validation")

    # Block both name resolution and direct-IP socket paths. The validator's
    # OpenAPI/JSON-Schema metaschemas are distributed with its locked packages.
    with ExitStack() as stack:
        for name in ("getaddrinfo", "getnameinfo", "gethostbyname", "gethostbyname_ex", "gethostbyaddr", "create_connection"):
            stack.enter_context(mock.patch.object(socket, name, blocked))
        for name in ("connect", "connect_ex", "sendto", "sendmsg"):
            if hasattr(socket.socket, name):
                stack.enter_context(mock.patch.object(socket.socket, name, blocked))
        yield


def validate_document(document):
    reject_external_references(document)
    with network_disabled():
        try:
            from openapi_spec_validator import OpenAPIV31SpecValidator
        except ImportError as error:
            raise DependencyError("Missing locked OpenAPI test dependencies") from error
        failures = []
        try:
            for error in OpenAPIV31SpecValidator(document).iter_errors():
                location = "/".join(map(str, error.absolute_path)) or "document"
                failures.append(location[:512] + ": " + error.message[:1000])
                if len(failures) >= 20:
                    failures.append("Further errors omitted")
                    break
        except Exception as error:
            raise ContractError("Contract validation/resolution failed with networking disabled: " + type(error).__name__) from error
    if failures:
        raise ContractError("\n".join(failures))


def verify_locked_versions():
    lock = Path(__file__).with_name("openapi-validation-requirements.lock")
    with lock.open("r", encoding="utf-8") as source:
        raw = source.read(128 * 1024 + 1)
    if len(raw) > 128 * 1024 or sys.version_info < (3, 11):
        raise DependencyError("OpenAPI validation requires its bounded lock and Python 3.11+")
    expected = {}
    for line in raw.splitlines():
        found = re.fullmatch(r"([A-Za-z0-9_.-]+)==([^ \\\t]+)(?: \\)?", line)
        if found:
            name, version = found.groups()
            if name in expected:
                raise DependencyError("Duplicate public dependency in OpenAPI lock")
            expected[name] = version
    if "openapi-spec-validator" not in expected or "PyYAML" not in expected:
        raise DependencyError("OpenAPI dependency lock is incomplete")
    # Look up only named public test packages; do not enumerate installed host
    # distributions, inspect credentials or perform package/network operations.
    for name, expected_version in expected.items():
        try:
            installed = metadata.version(name)
        except metadata.PackageNotFoundError as error:
            raise DependencyError("Missing locked test dependency " + name) from error
        if installed != expected_version:
            raise DependencyError("OpenAPI test dependency version differs from lock: " + name)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("contract", nargs="?", default="api/openapi.yaml", type=Path)
    args = parser.parse_args()
    verify_locked_versions()
    validate_document(load_document(args.contract))
    print("OpenAPI 3.1 semantic validation PASS (local references; network disabled)")


def _self_test():
    import copy
    import unittest
    from unittest import mock

    gate = sys.modules[__name__]

    def contract():
        return {"openapi": "3.1.0", "info": {"title": "Synthetic", "version": "1.0.0"}, "paths": {"/health": {"get": {"operationId": "health", "responses": {"200": {"description": "Ready"}}}}}}

    class OpenAPISemanticGateReview(unittest.TestCase):

        def test_valid_local_contract_passes(self):
            gate.validate_document(contract())

        def test_external_reference_fails_before_validator_import_or_network(self):
            for keyword in ("$ref", "$dynamicRef", "$recursiveRef"):
                for reference in ("https://127.0.0.1:9/untrusted", "other.yaml#/components/schemas/Model", "file:///tmp/not-a-contract"):
                    with self.subTest(keyword=keyword, reference=reference):
                        broken = copy.deepcopy(contract())
                        broken["components"] = {"schemas": {"Model": {keyword: reference}}}
                        with mock.patch.object(gate, "network_disabled", side_effect=AssertionError("validator/network phase reached")):
                            with self.assertRaisesRegex(gate.ContractError, "External references"):
                                gate.validate_document(broken)

    suite = unittest.TestSuite([
        OpenAPISemanticGateReview('test_external_reference_fails_before_validator_import_or_network'),
        OpenAPISemanticGateReview('test_valid_local_contract_passes'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    try:
        main()
    except DependencyError as error:
        print(str(error) + "; install scripts/openapi-validation-requirements.lock in an isolated environment.", file=sys.stderr)
        sys.exit(2)
    except (ContractError, OSError, UnicodeError, TypeError, KeyError) as error:
        print("OpenAPI semantic validation FAIL: " + str(error), file=sys.stderr)
        sys.exit(1)
