"""Published text prompt client. No inference, retries, cache or credential discovery."""
from __future__ import annotations

from dataclasses import dataclass
from http.client import HTTPException
from decimal import Decimal, InvalidOperation
import ipaddress
import json
import math
import unicodedata
import re
from types import MappingProxyType
from typing import Mapping
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener

__version__ = "0.1.0.dev0"
_ID = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,63}\Z")
_VARIABLE = re.compile(r"[A-Za-z_][A-Za-z0-9_]{0,63}\Z")
_LABEL = re.compile(r"[a-z][a-z0-9_-]{0,31}\Z")
_REQUEST_ID = re.compile(r"[A-Za-z0-9._:-]{1,128}\Z")
_TRACE = re.compile(r"[0-9a-f]{2}-[0-9a-f]{32}-[0-9a-f]{16}-[0-9a-f]{2}\Z")
_CODES = frozenset({"overloaded", "request_timeout", "request_too_large", "auth_unavailable", "invalid_request", "invalid_id", "invalid_revision", "invalid_label", "invalid_variables", "scope_forbidden", "feature_disabled", "entitlement_forbidden", "prompt_not_found", "prompt_unavailable", "prompt_revision_conflict", "version_conflict", "base_changed", "storage_unavailable", "unauthorized", "team_required", "rate_limited", "gateway_panic", "client_closed_request"})


class PromptError(Exception):
    """Safe status and bounded identifiers only; response bodies are never retained."""
    def __init__(self, status: int, code: str, request_id: str | None = None):
        self.status = status
        self.code = code if code in _CODES else "gateway_error"
        self.request_id = request_id
        super().__init__(f"Gateway prompt request failed (status={status}, code={self.code})")


class PromptProtocolError(Exception):
    def __init__(self):
        super().__init__("Gateway returned an invalid prompt response")


class PromptTransportError(Exception):
    def __init__(self):
        super().__init__("Gateway prompt transport failed")


@dataclass(frozen=True)
class PromptMessage:
    role: str
    content: str


@dataclass(frozen=True)
class PromptVariable:
    required: bool
    min_length: int
    max_length: int
    enum: tuple[str, ...] = ()


@dataclass(frozen=True)
class RenderedPrompt:
    id: str
    revision: int
    content_hash: str
    messages: tuple[PromptMessage, ...]

    def as_messages(self) -> list[dict[str, str]]:
        """Return a fresh list for an application's separately authorized model call."""
        return [{"role": message.role, "content": message.content} for message in self.messages]


@dataclass(frozen=True)
class PublishedPrompt(RenderedPrompt):
    schema_profile: str
    variables: Mapping[str, PromptVariable]


@dataclass(frozen=True)
class TypedPublishedPrompt(RenderedPrompt):
    schema_profile: str
    input_schema: Mapping[str, object]


def _safe_number(lexeme):
    # Bound before Decimal/float conversion; Decimal never expands exponents here.
    if len(lexeme) > 64:
        raise ValueError()
    exponent = lexeme.lower().partition("e")[2]
    if exponent and (len(exponent.lstrip("+-0")) > 3 or abs(int(exponent)) > 308):
        raise ValueError()
    value = Decimal(lexeme)
    number = float(lexeme)
    if not math.isfinite(number) or abs(value) > 9007199254740991 or Decimal(str(number)) != value:
        raise ValueError()
    return int(lexeme) if "." not in lexeme and "e" not in lexeme.lower() else number


def _json_tree(value, *, schema=False):
    nodes = 0
    def visit(item, depth):
        nonlocal nodes
        nodes += 1
        if nodes > (65536 if schema else 4096) or depth > (24 if schema else 5):
            raise ValueError()
        if item is None or type(item) is bool:
            return item
        if type(item) is str:
            item.encode("utf-8", errors="strict")
            if not schema and len(item) > 8192:
                raise ValueError()
            return item
        if type(item) in (int, float):
            _safe_number(str(item))
            return item
        if type(item) is list:
            if not schema and len(item) > 64:
                raise ValueError()
            return tuple(visit(child, depth + 1) for child in item)
        if type(item) is dict:
            if any(type(key) is not str for key in item):
                raise ValueError()
            for key in item:
                key.encode("utf-8", errors="strict")
                if len(key) > 8192:
                    raise ValueError()
            return MappingProxyType({key: visit(child, depth + 1) for key, child in item.items()})
        raise ValueError()
    return visit(value, 0)


class _NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *_args, **_kwargs):
        return None


def _revision(value):
    if type(value) is not int or not 1 <= value <= 100:
        raise ValueError("revision must be an integer from 1 to 100")
    return value


def _pairs(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate response field")
        result[key] = value
    return result


def _text(value):
    if not isinstance(value, str):
        raise ValueError("text required")
    value.encode("utf-8", errors="strict")
    if any(unicodedata.category(char) == "Cc" and char not in "\n\r\t" for char in value):
        raise ValueError("invalid control character")
    return value


def _parse(raw: bytes, prompt_id: str, revision, rendered: bool, label=None):
    try:
        value = json.loads(raw, object_pairs_hook=_pairs, parse_int=_safe_number, parse_float=_safe_number, parse_constant=lambda _: (_ for _ in ()).throw(ValueError()))
        fields = {"id", "revision", "content_hash", "messages"}
        if not rendered:
            profile = value.get("schema_profile") if isinstance(value, dict) else None
            if profile not in ("flat_strings_v1", "json_schema_v1"):
                raise ValueError()
            fields |= {"schema_profile", "input_schema" if profile == "json_schema_v1" else "variables"}
        if label is not None:
            # A read or render by label answers the label it resolved.
            fields |= {"label"}
        if not isinstance(value, dict) or set(value) != fields or value["id"] != prompt_id or (label is not None and value["label"] != label):
            raise ValueError()
        actual_revision = _revision(value["revision"])
        if revision is not None and actual_revision != revision:
            raise ValueError()
        digest = value["content_hash"]
        if not isinstance(digest, str) or re.fullmatch(r"[0-9a-f]{64}", digest) is None:
            raise ValueError()
        source = value["messages"]
        if not isinstance(source, list) or not 1 <= len(source) <= 32:
            raise ValueError()
        messages = []
        size = 0
        for item in source:
            if not isinstance(item, dict) or set(item) != {"role", "content"} or item["role"] not in ("system", "user", "assistant"):
                raise ValueError()
            content = _text(item["content"])
            size += len(content.encode("utf-8"))
            messages.append(PromptMessage(item["role"], content))
        if size > (128 if rendered else 64) * 1024:
            raise ValueError()
        common = dict(id=prompt_id, revision=actual_revision, content_hash=digest, messages=tuple(messages))
        if rendered:
            return RenderedPrompt(**common)
        if value["schema_profile"] == "json_schema_v1":
            schema = value["input_schema"]
            if type(schema) is not dict or len(json.dumps(schema, ensure_ascii=False, separators=(",", ":"), allow_nan=False).encode("utf-8")) > 65536:
                raise ValueError()
            frozen = _json_tree(schema, schema=True)
            if schema.get("type") != "object" or schema.get("additionalProperties") is not False or type(schema.get("properties")) is not dict or len(schema["properties"]) > 64:
                raise ValueError()
            return TypedPublishedPrompt(**common, schema_profile="json_schema_v1", input_schema=frozen)
        variables = value["variables"]
        if value["schema_profile"] != "flat_strings_v1" or not isinstance(variables, dict) or len(variables) > 64:
            raise ValueError()
        parsed = {}
        for name, definition in variables.items():
            if _VARIABLE.fullmatch(name) is None or not isinstance(definition, dict) or not {"required", "min_length", "max_length"} <= set(definition) <= {"required", "min_length", "max_length", "enum"}:
                raise ValueError()
            required, low, high = (definition[key] for key in ("required", "min_length", "max_length"))
            if type(required) is not bool or type(low) is not int or type(high) is not int or not 0 <= low <= high <= 8192 or high < 1:
                raise ValueError()
            enum = definition.get("enum", [])
            if not isinstance(enum, list) or len(enum) > 100 or any(not isinstance(item, str) or not low <= len(_text(item)) <= high for item in enum) or len(set(enum)) != len(enum):
                raise ValueError()
            parsed[name] = PromptVariable(required, low, high, tuple(enum))
        return PublishedPrompt(**common, schema_profile="flat_strings_v1", variables=MappingProxyType(parsed))
    except (ValueError, TypeError, KeyError, UnicodeError, RecursionError, OverflowError, InvalidOperation):
        pass
    # Do not attach the codec/JSON exception, which can retain private input.
    raise PromptProtocolError()


class PromptClient:
    """Server-side synchronous client. Defaults: timeout10s, response ceiling1MiB.

    HTTPS is required except explicit loopback HTTP or allow_insecure_http=True.
    Settings are per-client; no ambient proxy or credential discovery is used.
    """
    __slots__ = ("_base", "_key", "_timeout", "_max_bytes", "_opener")

    def __init__(self, base_url: str, api_key: str, *, timeout: float = 10.0, max_response_bytes: int = 1024 * 1024, allow_insecure_http: bool = False):
        if not isinstance(base_url, str) or any(ord(char) < 33 or ord(char) > 126 for char in base_url):
            raise ValueError("base_url must be an absolute HTTP(S) origin or path prefix")
        try:
            url = urlsplit(base_url)
            port = url.port
            host = url.hostname
        except ValueError:
            url = None
        if url is None:
            raise ValueError("invalid base_url")
        if url.scheme not in ("http", "https") or not host or url.username is not None or url.password is not None or "?" in base_url or "#" in base_url or "\\" in base_url:
            raise ValueError("base_url must not contain credentials, query or fragment")
        try:
            loopback = ipaddress.ip_address(host).is_loopback
        except ValueError:
            loopback = host.lower() == "localhost"
        if type(allow_insecure_http) is not bool:
            raise ValueError("allow_insecure_http must be a boolean")
        if url.scheme == "http" and not loopback and not allow_insecure_http:
            raise ValueError("non-loopback HTTP needs allow_insecure_http=True")
        if not isinstance(api_key, str) or not 1 <= len(api_key) <= 8192 or any(ord(char) < 33 or ord(char) > 126 for char in api_key):
            raise ValueError("api_key must be explicit printable ASCII without whitespace")
        if type(timeout) not in (int, float) or not math.isfinite(timeout) or not 0 < timeout <= 300:
            raise ValueError("timeout must be finite and greater than zero, at most300 seconds")
        if type(max_response_bytes) is not int or not 1 <= max_response_bytes <= 16 * 1024 * 1024:
            raise ValueError("max_response_bytes must be1..16777216")
        self._base, self._key = base_url.rstrip("/"), api_key
        self._timeout, self._max_bytes = timeout, max_response_bytes
        self._opener = build_opener(ProxyHandler({}), _NoRedirect())

    def __repr__(self):
        return "PromptClient(base_url=<configured>, api_key=<redacted>)"

    def get(self, prompt_id: str, *, revision: int | None = None, label: str | None = None, request_id: str | None = None, traceparent: str | None = None) -> PublishedPrompt | TypedPublishedPrompt:
        """With label (prompt_labels), the revision that label points at, published or not."""
        return self._request(prompt_id, revision, None, request_id, traceparent, label)

    def render(self, prompt_id: str, variables: Mapping[str, str], *, revision: int | None = None, label: str | None = None, request_id: str | None = None, traceparent: str | None = None) -> RenderedPrompt:
        if not isinstance(variables, Mapping) or len(variables) > 64 or any(not isinstance(key, str) or _VARIABLE.fullmatch(key) is None or not isinstance(value, str) or len(value) > 8192 for key, value in variables.items()):
            raise ValueError("variables must contain at most64 named strings of at most8192 characters")
        return self._request(prompt_id, revision, dict(variables), request_id, traceparent, label)

    def render_json(self, prompt_id: str, variables: Mapping[str, object], *, revision: int | None = None, label: str | None = None, request_id: str | None = None, traceparent: str | None = None) -> RenderedPrompt:
        valid = False
        try:
            if type(variables) is dict and len(variables) <= 64 and all(type(key) is str and _VARIABLE.fullmatch(key) for key in variables):
                _json_tree(variables)
                valid = True
        except (ValueError, TypeError, UnicodeError, RecursionError, OverflowError, InvalidOperation):
            pass
        if not valid:
            raise ValueError("variables must be a bounded safe JSON object")
        return self._request(prompt_id, revision, variables, request_id, traceparent, label)

    def _request(self, prompt_id, revision, variables, request_id, traceparent, label=None):
        if not isinstance(prompt_id, str) or _ID.fullmatch(prompt_id) is None:
            raise ValueError("invalid prompt_id")
        if revision is not None:
            _revision(revision)
        if label is not None and (not isinstance(label, str) or _LABEL.fullmatch(label) is None):
            raise ValueError("label must be 1-32 lowercase letters, digits, - or _, starting with a letter")
        headers = {"Authorization": "Bearer " + self._key, "Accept": "application/json"}
        if request_id is not None:
            if not isinstance(request_id, str) or _REQUEST_ID.fullmatch(request_id) is None:
                raise ValueError("invalid request_id")
            headers["X-Request-Id"] = request_id
        if traceparent is not None:
            if not isinstance(traceparent, str) or _TRACE.fullmatch(traceparent) is None or traceparent.startswith("ff-") or traceparent[3:35] == "0" * 32 or traceparent[36:52] == "0" * 16:
                raise ValueError("invalid traceparent")
            headers["traceparent"] = traceparent
        path = "/v1/prompts/" + prompt_id
        data = None
        if variables is None:
            query = []
            if revision is not None:
                query.append("revision=" + str(revision))
            if label is not None:
                query.append("label=" + label)
            if query:
                path += "?" + "&".join(query)
        else:
            path += "/render"
            body = {"variables": variables}
            if revision is not None:
                body["revision"] = revision
            if label is not None:
                body["label"] = label
            try:
                data = json.dumps(body, ensure_ascii=False, allow_nan=False).encode("utf-8")
            except UnicodeError:
                data = None
            if data is None:
                raise ValueError("variables must be valid Unicode")
            if len(data) > 256 * 1024:
                raise ValueError("render request exceeds256KiB")
            headers["Content-Type"] = "application/json"
        try:
            try:
                response = self._opener.open(Request(self._base + path, data=data, headers=headers, method="GET" if variables is None else "POST"), timeout=self._timeout)
            except HTTPError as error:
                response = error
            with response:
                status = response.status
                raw = response.read(self._max_bytes + 1)
                rid = response.headers.get("X-Request-Id")
                if not isinstance(rid, str) or _REQUEST_ID.fullmatch(rid) is None or self._key in rid:
                    rid = None
                if status != 200:
                    code = "gateway_error"
                    if len(raw) <= self._max_bytes:
                        try:
                            error = json.loads(raw, object_pairs_hook=_pairs)
                            candidate = error.get("error", {}).get("code")
                            if candidate in _CODES:
                                code = candidate
                        except (ValueError, TypeError, AttributeError, RecursionError):
                            pass
                    raise PromptError(status, code, rid)
                if len(raw) > self._max_bytes or response.headers.get("Content-Type", "").split(";", 1)[0].strip().lower() != "application/json":
                    raise PromptProtocolError()
            return _parse(raw, prompt_id, revision, variables is not None, label)
        except (URLError, OSError, HTTPException):
            pass
        # A transport exception may carry a private URL. Do not chain it.
        raise PromptTransportError()


__all__ = ["PromptClient", "PublishedPrompt", "TypedPublishedPrompt", "RenderedPrompt", "PromptMessage", "PromptVariable", "PromptError", "PromptProtocolError", "PromptTransportError"]
