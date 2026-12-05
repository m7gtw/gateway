"""Traces, evaluations and evaluators of m7gtw.

Server-side, dependency-free, synchronous helpers over the gateway's public
API with a key of one team:

- ``ingest_spans``: POST an OTLP/HTTP trace export (JSON or protobuf bytes)
  to ``/v1/traces`` (scope ``traces:write``);
- ``get_trace``, ``list_traces``, ``iter_spans``: read the team's traces and
  spans (``traces:read``);
- ``list_evaluations``: read results (``evaluations:read``);
- ``submit_score``: write a result on a request, span, trace, session or run
  item (``scores:write``);
- ``list_evaluators``, ``get_evaluator``, ``put_evaluator``,
  ``publish_evaluator``: evaluators as code from CI (``evaluators:read`` /
  ``evaluators:write``);
- ``run_experiment``: run a dataset with a local task and local evaluators,
  each item linked to the run with its output and request ID, each
  evaluator's verdict a result on the run item (``evals:read``,
  ``evals:write``, ``scores:write``);
- ``create_agent_eval``, ``record_agent_results``, ``get_agent_eval``: the
  agent evaluation API that ``m7gtw_prompts.agent_eval`` drives.

Same transport rules as PromptClient: HTTPS unless loopback or explicitly
allowed, no ambient proxy, no redirects, bounded responses, and errors that
never keep a response body.
"""
from __future__ import annotations

from http.client import HTTPException
import json
import re
from typing import Any, Callable, Iterator, Mapping, Sequence
from urllib.error import HTTPError, URLError
from urllib.parse import quote, urlencode
from urllib.request import Request

from . import PromptClient

_TRACE_ID = re.compile(r"[0-9a-f]{32}\Z")
_NAME = re.compile(r"[^\r\n\x00]{1,80}\Z")
_CODE = re.compile(r"[a-z][a-z0-9_]{0,63}\Z")
_REQUEST_ID = re.compile(r"[A-Za-z0-9._:-]{1,128}\Z")


class GatewayError(Exception):
    """A refused call: the HTTP status, the gateway's error code and request ID only."""

    def __init__(self, status: int, code: str, request_id: str | None = None):
        self.status = status
        self.code = code
        self.request_id = request_id
        super().__init__(f"Gateway request failed (status={status}, code={code})")


class GatewayTransportError(Exception):
    def __init__(self):
        super().__init__("Gateway transport failed")


class ObservabilityClient:
    """Traces, evaluations and evaluators of one team, by its key."""

    __slots__ = ("_p",)

    def __init__(self, base_url: str, api_key: str, *, timeout: float = 10.0, max_response_bytes: int = 4 * 1024 * 1024, allow_insecure_http: bool = False):
        # PromptClient validates the origin, the key and the bounds.
        self._p = PromptClient(base_url, api_key, timeout=timeout, max_response_bytes=max_response_bytes, allow_insecure_http=allow_insecure_http)

    def __repr__(self):
        return "ObservabilityClient(base_url=<configured>, api_key=<redacted>)"

    # --- transport ---

    def _call(self, method: str, path: str, *, query: Mapping[str, Any] | None = None, body: bytes | None = None, content_type: str = "application/json", headers: Mapping[str, str] | None = None) -> tuple[int, bytes, str]:
        p = self._p
        url = p._base + path
        if query:
            clean = {k: v for k, v in query.items() if v is not None}
            if clean:
                url += "?" + urlencode(clean)
        h = {"Authorization": "Bearer " + p._key, "Accept": "application/json"}
        if body is not None:
            h["Content-Type"] = content_type
        for k, v in (headers or {}).items():
            h[k] = v
        try:
            try:
                response = p._opener.open(Request(url, data=body, headers=h, method=method), timeout=p._timeout)
            except HTTPError as error:
                response = error
            with response:
                status = response.status
                raw = response.read(p._max_bytes + 1)
                rid = response.headers.get("X-Request-Id")
                kind = response.headers.get("Content-Type", "")
        except (URLError, OSError, HTTPException):
            raise GatewayTransportError() from None
        if not isinstance(rid, str) or _REQUEST_ID.fullmatch(rid) is None or p._key in rid:
            rid = None
        if status >= 400:
            code = "gateway_error"
            try:
                candidate = json.loads(raw).get("error", {}).get("code")
                if isinstance(candidate, str) and _CODE.fullmatch(candidate):
                    code = candidate
            except (ValueError, TypeError, AttributeError, RecursionError):
                pass
            raise GatewayError(status, code, rid)
        if len(raw) > p._max_bytes:
            raise GatewayError(status, "response_too_large", rid)
        return status, raw, kind

    def _json(self, method: str, path: str, *, query=None, payload=None) -> Any:
        body = None if payload is None else json.dumps(payload, ensure_ascii=False, allow_nan=False).encode("utf-8")
        _, raw, _ = self._call(method, path, query=query, body=body)
        if not raw:
            return None
        try:
            return json.loads(raw)
        except ValueError:
            raise GatewayError(200, "invalid_response") from None

    # --- ingest ---

    def ingest_spans(self, export: Mapping[str, Any] | bytes, *, protobuf: bool | None = None, gzip_body: bool = False) -> dict:
        """Send an OTLP trace export: a dict (JSON) or bytes (protobuf, or
        JSON bytes with protobuf=False). Returns the OTLP answer: {} or
        {"partialSuccess": {...}} for JSON."""
        if isinstance(export, (bytes, bytearray)):
            body = bytes(export)
            kind = "application/json" if protobuf is False else "application/x-protobuf"
        else:
            body = json.dumps(export, ensure_ascii=False, allow_nan=False).encode("utf-8")
            kind = "application/json"
        headers = {}
        if gzip_body:
            import gzip
            body = gzip.compress(body)
            headers["Content-Encoding"] = "gzip"
        _, raw, ctype = self._call("POST", "/v1/traces", body=body, content_type=kind, headers=headers)
        if ctype.startswith("application/json") and raw:
            try:
                return json.loads(raw)
            except ValueError:
                raise GatewayError(200, "invalid_response") from None
        return {} if not raw else {"protobuf": raw}

    # --- traces ---

    def get_trace(self, trace_id: str, *, fields: Sequence[str] | None = None) -> dict:
        if not isinstance(trace_id, str) or _TRACE_ID.fullmatch(trace_id) is None:
            raise ValueError("trace_id is 32 lowercase hex characters")
        query = {"fields": ",".join(fields)} if fields else None
        return self._json("GET", "/v1/traces/" + trace_id, query=query)

    def list_traces(self, *, q: str | None = None, scope: str = "traces", start: str | None = None, end: str | None = None, limit: int = 50, cursor: str | None = None, fields: Sequence[str] | None = None) -> dict:
        if scope not in ("traces", "spans"):
            raise ValueError("scope is traces or spans")
        if type(limit) is not int or not 1 <= limit <= 200:
            raise ValueError("limit is 1 to 200")
        query = {"scope": scope, "q": q, "from": start, "to": end, "limit": limit, "cursor": cursor, "fields": ",".join(fields) if fields else None}
        return self._json("GET", "/v1/traces", query=query)

    def iter_spans(self, *, q: str | None = None, start: str | None = None, end: str | None = None, page_size: int = 200, max_pages: int = 1000) -> Iterator[dict]:
        """Every span matching q, page after page by cursor."""
        cursor = None
        for _ in range(max_pages):
            page = self.list_traces(q=q, scope="spans", start=start, end=end, limit=page_size, cursor=cursor)
            yield from page.get("data", [])
            if not page.get("has_more"):
                return
            cursor = page.get("next_cursor")

    # --- evaluations ---

    def list_evaluations(self, *, q: str | None = None, limit: int = 50, cursor: str | None = None, **terms: str) -> dict:
        query = dict(terms)
        query.update({"q": q, "limit": limit, "cursor": cursor})
        return self._json("GET", "/v1/evaluations", query=query)

    def submit_score(self, name: str, *, value: float | bool | None = None, string_value: str | None = None, data_type: str | None = None, trace_id: str | None = None, span_id: str | None = None,
                     request_id: str | None = None, session_id: str | None = None, run_item: str | None = None, metric_type: str | None = None, assessment: str | None = None,
                     source: str = "api", comment: str | None = None, evaluator_id: str | None = None, extra: Mapping[str, Any] | None = None) -> dict:
        """One result. Target: a span (trace_id with span_id), a trace, a
        request, a session or a run item ("<run_id>/<item_id>")."""
        if not isinstance(name, str) or _NAME.fullmatch(name) is None:
            raise ValueError("name is 1 to 80 characters")
        body: dict[str, Any] = {"name": name, "source": source}
        if isinstance(value, bool):
            body["value"], body["data_type"] = 1.0 if value else 0.0, data_type or "boolean"
        elif value is not None:
            body["value"], body["data_type"] = float(value), data_type or "numeric"
        if string_value is not None:
            body["string_value"], body["data_type"] = string_value, data_type or "categorical"
        for key, item in (("trace_id", trace_id), ("span_id", span_id), ("request_id", request_id), ("session_id", session_id), ("metric_type", metric_type), ("assessment", assessment), ("comment", comment), ("evaluator_id", evaluator_id)):
            if item is not None:
                body[key] = item
        if run_item is not None:
            body["target"] = {"type": "run_item", "id": run_item}
        body.update(extra or {})
        return self._json("POST", "/v1/scores", payload=body)

    # --- evaluators ---

    def list_evaluators(self) -> list[dict]:
        return self._json("GET", "/v1/evaluators").get("data", [])

    def get_evaluator(self, name: str) -> dict:
        return self._json("GET", "/v1/evaluators/" + quote(name, safe=""))

    def put_evaluator(self, name: str, definition: Mapping[str, Any]) -> dict:
        """Save the definition as a new draft version of the team's evaluator
        with this name (created when there is none)."""
        return self._json("PUT", "/v1/evaluators/" + quote(name, safe=""), payload=dict(definition))

    def publish_evaluator(self, name: str, version: int | None = None) -> dict:
        return self._json("POST", "/v1/evaluators/" + quote(name, safe="") + "/publish", payload={"version": version} if version else None)

    # --- experiments ---

    def run_experiment(self, dataset: str, name: str, task: Callable[[Any], Any], evaluators: Mapping[str, Callable[[dict, Any], float | bool | None]] | None = None, *, description: str | None = None, max_items: int = 2000) -> dict:
        """Run task on each item of the dataset, link each output to one new
        run, and post each evaluator's verdict on the run item. task returns
        the output, or a dict {"output": ..., "request_id": ...} to link the
        gateway request it made. Returns the run with its items."""
        run_id = None
        page, seen = 1, 0
        while seen < max_items:
            items = self._json("GET", "/v1/datasets/" + quote(dataset, safe="") + "/items", query={"page": page, "limit": 100})
            data = items.get("data", [])
            for item in data:
                seen += 1
                result = task(item.get("input"))
                output, request_id = result, None
                if isinstance(result, dict) and "output" in result:
                    output, request_id = result["output"], result.get("request_id")
                link: dict[str, Any] = {"item_id": item["id"], "output": output if isinstance(output, str) else json.dumps(output)}
                if run_id is None:
                    link.update({"dataset_name": dataset, "run_name": name})
                    if description:
                        link["run_description"] = description
                else:
                    link["run_id"] = run_id
                if request_id:
                    link["request_id"] = request_id
                linked = self._json("POST", "/v1/dataset-run-items", payload=link)["item"]
                run_id = linked["run_id"]
                for ev_name, ev in (evaluators or {}).items():
                    verdict = ev(item, output)
                    if verdict is not None:
                        self.submit_score(ev_name, value=verdict, run_item=linked["score_target"])
            if len(data) < 100:
                break
            page += 1
        if run_id is None:
            raise ValueError("the dataset has no items")
        return self._json("GET", "/v1/datasets/" + quote(dataset, safe="") + "/runs/" + quote(run_id, safe=""))

    # --- agent evaluations ---

    def create_agent_eval(self, plan: Mapping[str, Any]) -> dict:
        """Plan an agent evaluation (evals:write): name, dataset_name,
        trials, tasks or task_ids, targets. Returns the plan with each
        target's run_id. The runner in m7gtw_prompts.agent_eval builds
        the plan from its tasks and targets."""
        return self._json("POST", "/v1/agent-evals", payload=dict(plan))

    def record_agent_results(self, agent_eval_id: str, results: Sequence[Mapping[str, Any]]) -> dict:
        """Record 1-100 trial outcomes (evals:write)."""
        return self._json("POST", "/v1/agent-evals/" + quote(agent_eval_id, safe="") + "/results", payload={"results": [dict(r) for r in results]})

    def get_agent_eval(self, agent_eval_id: str, *, trials: str | None = None) -> dict:
        """Read the plan and the scorecard per target (evals:read); trials
        names a target label whose trials are listed too."""
        return self._json("GET", "/v1/agent-evals/" + quote(agent_eval_id, safe=""), query={"trials": trials})


__all__ = ["ObservabilityClient", "GatewayError", "GatewayTransportError"]
