"""Agent evaluations of m7gtw: tasks x targets x trials.

The runner executes on the client, in the caller's environment: it runs
every task against every target for a number of trials, each trial in its
own workspace directory, and checks the outcome with predicate, judge and
command checks. Every model call of a trial goes through the gateway with
one ``traceparent`` of the trial's own, so the trial is one trace there and
the gateway reads its cost, tokens and model calls from its own usage
ledger; judge checks run in a second trace of their own, so agent and judge
cost stay apart. The runner records only what it alone knows (the outcome,
the trial's wall-clock time, the tool calls its harness made and each
check's verdict) and the gateway answers the scorecard. No agent code and
no check ever runs in the gateway, and the runner never runs a command that
came from the gateway: command checks come from the caller's own task
definitions.

Targets (``Target.kind``):

- ``model``: a model alias through the gateway's chat completions, with a
  small tool loop over three workspace tools (``read_file``,
  ``write_file``, ``list_files``) unless ``settings["tools"]`` is false;
- ``claude_agent_sdk``: an agent of the Claude Agent SDK
  (``pip install claude-agent-sdk``), pointed at the gateway;
- ``openai_agents_sdk``: an agent of the OpenAI Agents SDK
  (``pip install openai-agents``), pointed at the gateway, with the same
  workspace tools and the SDK's own tracing export turned off;
- ``custom``: a callable ``run(ctx) -> AgentRun`` of the caller's, which
  must send ``ctx.headers`` on every model call.

Both SDKs are imported only when a target of their kind runs; the module
itself needs nothing but the standard library. The command line is
``python -m m7gtw_prompts.agent_eval run tasks.toml`` (see ``main``);
the gateway URL and key come from ``GATEWAY_URL`` and ``GATEWAY_API_KEY``,
never from the command line.
"""
from __future__ import annotations

import argparse
import asyncio
from concurrent.futures import ThreadPoolExecutor, as_completed
from dataclasses import dataclass, field
import datetime as _dt
import importlib
import inspect
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
from typing import Any, Callable, Mapping, Sequence

from . import __version__
from .observability import GatewayError, GatewayTransportError, ObservabilityClient

_ID = re.compile(r"[A-Za-z0-9_.-]{1,64}\Z")
_LABEL = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,39}\Z")
_CLASS = re.compile(r"[a-z][a-z0-9_]{0,39}\Z")
KINDS = ("model", "claude_agent_sdk", "openai_agents_sdk", "custom")
PREDICATE_OPS = ("contains", "not_contains", "equals", "regex", "file_exists", "file_contains", "file_equals", "tool_called", "max_tool_calls")
DETAIL_LIMIT = 500
# Settings of a target that are sent to the gateway with the plan, for the
# comparison. Anything else stays on the client: settings may name local
# paths or secrets.
_REPORTED_SETTINGS = ("max_turns", "tools", "allowed_tools", "permission_mode", "api", "temperature", "small_model", "instructions")


class AgentEvalError(Exception):
    """A plan or task definition the runner refuses before running anything."""


class MaxTurnsExceeded(Exception):
    """A harness stopped at its turn limit without finishing."""


class HarnessError(Exception):
    """A harness reported that its run failed."""


class ModelCallError(Exception):
    """A model call through the gateway was refused or failed."""

    def __init__(self, status: int, code: str):
        self.status, self.code = status, code
        super().__init__(f"model call failed (status={status}, code={code})")


# --- definitions ---


@dataclass
class Predicate:
    """A deterministic check of the outcome. ``op`` is one of PREDICATE_OPS
    (``value`` the text, pattern or number, ``path`` the workspace file for
    the file ops), or ``fn`` a callable ``fn(outcome) -> bool``."""
    op: str | None = None
    value: Any = None
    path: str | None = None
    fn: Callable[["TrialOutcome"], bool] | None = None
    name: str | None = None
    kind: str = field(default="predicate", init=False)


@dataclass
class Judge:
    """A check decided by a judge model through the gateway: ``criteria``
    judged by the alias ``model``, or the team's evaluator ``evaluator``
    (read with ``evaluators:read``: its judge alias, prompt and pass rule)."""
    criteria: str | None = None
    model: str | None = None
    evaluator: str | None = None
    name: str | None = None
    kind: str = field(default="judge", init=False)


@dataclass
class Command:
    """A command run in the trial's workspace on the client, without a shell
    (``argv`` is a list), with a timeout and an environment without the
    gateway key. Passes on ``expect_exit`` (and ``stdout_contains`` when
    set)."""
    argv: Sequence[str] = ()
    timeout_s: float = 60.0
    expect_exit: int = 0
    stdout_contains: str | None = None
    name: str | None = None
    kind: str = field(default="command", init=False)


Check = Predicate | Judge | Command


@dataclass
class Task:
    id: str
    prompt: str
    expected: Any = None
    checks: Sequence[Check] = ()
    files: Mapping[str, str] = field(default_factory=dict)
    timeout_s: float = 300.0
    metadata: Mapping[str, Any] = field(default_factory=dict)


@dataclass
class Target:
    label: str
    kind: str
    model: str | None = None
    settings: Mapping[str, Any] = field(default_factory=dict)
    run: Callable[["TrialContext"], "AgentRun"] | None = None


@dataclass
class ToolCall:
    name: str
    arguments: str = ""
    error: bool = False


@dataclass
class AgentRun:
    """What a harness answers for one trial."""
    text: str = ""
    tool_calls: list[ToolCall] = field(default_factory=list)
    turns: int = 0


@dataclass
class TrialContext:
    task: Task
    target: Target
    trial: int
    workspace: Path
    base_url: str
    api_key: str = field(repr=False)
    trace_id: str
    traceparent: str
    timeout_s: float
    allow_insecure_http: bool = False

    @property
    def headers(self) -> dict[str, str]:
        """The headers every model call of the trial carries."""
        return {"traceparent": self.traceparent}


@dataclass
class CheckResult:
    name: str
    kind: str
    passed: bool | None
    detail: str = ""


@dataclass
class TrialOutcome:
    task: Task
    target: Target
    trial: int
    workspace: Path
    run: AgentRun | None
    error: str = ""
    failure: str = ""
    latency_ms: int = 0
    trace_id: str = ""
    judge_trace_id: str = ""
    checks: list[CheckResult] = field(default_factory=list)
    outcome: str = "error"
    failure_class: str = ""

    @property
    def text(self) -> str:
        return self.run.text if self.run else ""

    def result(self, max_output_chars: int, report_details: bool) -> dict:
        out: dict[str, Any] = {"target": self.target.label, "task_id": self.task.id, "trial": self.trial, "outcome": self.outcome, "latency_ms": self.latency_ms}
        if self.failure_class:
            out["failure_class"] = self.failure_class
        if self.outcome == "error" and self.error:
            out["error"] = self.error[:2000]
        elif self.text and max_output_chars > 0:
            out["output"] = self.text[:max_output_chars]
        if self.run is not None:
            out["tool_calls"] = len(self.run.tool_calls)
        if self.trace_id:
            out["trace_id"] = self.trace_id
        if self.judge_trace_id:
            out["judge_trace_id"] = self.judge_trace_id
        if self.checks:
            out["checks"] = [{"name": c.name[:80], "kind": c.kind, "passed": c.passed, **({"detail": c.detail[:DETAIL_LIMIT]} if report_details and c.detail else {})} for c in self.checks[:20]]
        return out


def new_traceparent() -> tuple[str, str]:
    """A fresh W3C trace ID and its traceparent (sampled)."""
    trace, span = secrets.token_hex(16), secrets.token_hex(8)
    return trace, f"00-{trace}-{span}-01"


# --- workspace tools ---


def _inside(workspace: Path, rel: str) -> Path:
    if not isinstance(rel, str) or not rel or "\x00" in rel:
        raise ValueError("path must be a relative file name")
    path = (workspace / rel).resolve()
    root = workspace.resolve()
    if path != root and root not in path.parents:
        raise ValueError("path escapes the workspace")
    return path


class Workspace:
    """The three tools the model and OpenAI Agents SDK harnesses give the
    agent, confined to the trial's directory."""

    max_bytes = 256 * 1024

    def __init__(self, root: Path):
        self.root = root

    def read_file(self, path: str) -> str:
        p = _inside(self.root, path)
        data = p.read_bytes()[: self.max_bytes]
        return data.decode("utf-8", errors="replace")

    def write_file(self, path: str, content: str) -> str:
        p = _inside(self.root, path)
        if len(content.encode("utf-8")) > self.max_bytes:
            raise ValueError("content too large")
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(content, encoding="utf-8")
        return "wrote " + path

    def list_files(self) -> str:
        names = sorted(str(p.relative_to(self.root)) for p in self.root.rglob("*") if p.is_file() and not any(part.startswith(".") for part in p.relative_to(self.root).parts))
        return "\n".join(names[:500])


WORKSPACE_TOOLS = [
    {"type": "function", "function": {"name": "read_file", "description": "Read a file of the workspace.", "parameters": {"type": "object", "properties": {"path": {"type": "string"}}, "required": ["path"]}}},
    {"type": "function", "function": {"name": "write_file", "description": "Write a file of the workspace.", "parameters": {"type": "object", "properties": {"path": {"type": "string"}, "content": {"type": "string"}}, "required": ["path", "content"]}}},
    {"type": "function", "function": {"name": "list_files", "description": "List the files of the workspace.", "parameters": {"type": "object", "properties": {}}}},
]


def _call_tool(ws: Workspace, name: str, arguments: str) -> tuple[str, bool]:
    try:
        args = json.loads(arguments or "{}")
        if not isinstance(args, dict):
            raise ValueError("arguments must be an object")
        if name == "read_file":
            return ws.read_file(args.get("path")), False
        if name == "write_file":
            return ws.write_file(args.get("path"), str(args.get("content", ""))), False
        if name == "list_files":
            return ws.list_files(), False
        return "unknown tool " + name, True
    except (ValueError, OSError, TypeError) as error:
        return "tool error: " + str(error)[:200], True


# --- harnesses ---


def chat(gateway: ObservabilityClient, body: Mapping[str, Any], headers: Mapping[str, str]) -> dict:
    """One chat completion through the gateway; refusals raise ModelCallError."""
    try:
        _, raw, _ = gateway._call("POST", "/v1/chat/completions", body=json.dumps(body).encode("utf-8"), headers=headers)
    except GatewayError as error:
        raise ModelCallError(error.status, error.code) from None
    except GatewayTransportError:
        raise ModelCallError(0, "transport_failed") from None
    try:
        return json.loads(raw)
    except ValueError:
        raise ModelCallError(200, "invalid_response") from None


def run_model(ctx: TrialContext) -> AgentRun:
    """A model alias through the gateway, with the workspace tool loop. It
    stops at the task's deadline: no call starts after it, and each call's
    timeout is the time left."""
    s = ctx.target.settings
    deadline = time.monotonic() + ctx.timeout_s
    ws = Workspace(ctx.workspace)
    tools = s.get("tools", True)
    messages: list[dict] = []
    if s.get("instructions"):
        messages.append({"role": "system", "content": str(s["instructions"])})
    messages.append({"role": "user", "content": ctx.task.prompt})
    run = AgentRun()
    for _ in range(int(s.get("max_turns", 8))):
        body: dict[str, Any] = {"model": ctx.target.model, "messages": messages}
        if tools:
            body["tools"] = WORKSPACE_TOOLS
        if "temperature" in s:
            body["temperature"] = s["temperature"]
        left = deadline - time.monotonic()
        if left <= 0:
            raise TimeoutError()
        gateway = ObservabilityClient(ctx.base_url, ctx.api_key, timeout=min(300.0, max(0.5, left)), max_response_bytes=8 * 1024 * 1024, allow_insecure_http=ctx.allow_insecure_http)
        try:
            answer = chat(gateway, body, ctx.headers)
        except ModelCallError as error:
            if error.code == "transport_failed" and time.monotonic() >= deadline:
                raise TimeoutError() from None
            raise
        run.turns += 1
        try:
            message = answer["choices"][0]["message"]
        except (KeyError, IndexError, TypeError):
            raise ModelCallError(200, "invalid_response") from None
        calls = message.get("tool_calls") or []
        if not calls:
            run.text = message.get("content") or ""
            return run
        messages.append({"role": "assistant", "content": message.get("content"), "tool_calls": calls})
        for call in calls:
            fn = call.get("function", {})
            result, failed = _call_tool(ws, fn.get("name", ""), fn.get("arguments", "{}"))
            run.tool_calls.append(ToolCall(fn.get("name", ""), fn.get("arguments", ""), failed))
            messages.append({"role": "tool", "tool_call_id": call.get("id", ""), "content": result})
    raise MaxTurnsExceeded()


async def run_claude_agent_sdk(ctx: TrialContext) -> AgentRun:
    """An agent of the Claude Agent SDK, its every model call through the
    gateway: ANTHROPIC_BASE_URL and a bearer token of the gateway key, the
    trial's traceparent as a custom header, the user's own Claude settings
    and configuration directory left out."""
    sdk = importlib.import_module("claude_agent_sdk")
    s = ctx.target.settings
    config_dir = ctx.workspace.parent / (ctx.workspace.name + ".claude")
    config_dir.mkdir(exist_ok=True)
    env = {
        "ANTHROPIC_BASE_URL": ctx.base_url,
        "ANTHROPIC_AUTH_TOKEN": ctx.api_key,
        "ANTHROPIC_API_KEY": "",
        "ANTHROPIC_CUSTOM_HEADERS": "traceparent: " + ctx.traceparent,
        "CLAUDE_CONFIG_DIR": str(config_dir),
        "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
        "DISABLE_TELEMETRY": "1",
        "DISABLE_ERROR_REPORTING": "1",
    }
    # The SDK hands the whole process environment to the harness: blank
    # every credential of it (the gateway key goes only as the token above).
    for name, value in os.environ.items():
        if name not in env and (_SECRET_NAME.search(name) or (ctx.api_key and ctx.api_key in value)):
            env[name] = ""
    small = s.get("small_model") or ctx.target.model
    if small:
        env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] = small
        env["ANTHROPIC_SMALL_FAST_MODEL"] = small
    options = sdk.ClaudeAgentOptions(
        cwd=str(ctx.workspace),
        model=ctx.target.model,
        max_turns=int(s.get("max_turns", 8)),
        permission_mode=s.get("permission_mode", "acceptEdits"),
        allowed_tools=list(s.get("allowed_tools", ["Read", "Write", "Edit", "Glob", "Grep"])),
        setting_sources=[],
        env=env,
        **({"system_prompt": s["instructions"]} if s.get("instructions") else {}),
    )
    run = AgentRun()
    texts: list[str] = []
    async for message in sdk.query(prompt=ctx.task.prompt, options=options):
        if isinstance(message, sdk.AssistantMessage):
            run.turns += 1
            for block in message.content:
                if isinstance(block, sdk.ToolUseBlock):
                    run.tool_calls.append(ToolCall(block.name, json.dumps(block.input, sort_keys=True, default=str)))
                elif isinstance(block, sdk.TextBlock):
                    texts.append(block.text)
        elif isinstance(message, sdk.UserMessage) and isinstance(message.content, list):
            for block in message.content:
                if isinstance(block, sdk.ToolResultBlock) and block.is_error:
                    for call in reversed(run.tool_calls):
                        if not call.error:
                            call.error = True
                            break
        elif isinstance(message, sdk.ResultMessage):
            if getattr(message, "subtype", "") == "error_max_turns":
                raise MaxTurnsExceeded()
            if message.is_error:
                # The harness's own account of the failure (an API error
                # it received, a refusal): bounded, never the key.
                raise HarnessError(((getattr(message, "subtype", "") or "error") + ": " + str(message.result or ""))[:300].replace(ctx.api_key, "<key>"))
            if message.result:
                texts.append(message.result)
    run.text = texts[-1] if texts else ""
    return run


async def run_openai_agents_sdk(ctx: TrialContext) -> AgentRun:
    """An agent of the OpenAI Agents SDK over the gateway's chat completions
    (settings api: responses for the Responses API), with the workspace
    tools. The SDK's own trace export is turned off: the gateway records the
    trial's trace."""
    agents = importlib.import_module("agents")
    openai = importlib.import_module("openai")
    agents.set_tracing_disabled(True)
    s = ctx.target.settings
    ws = Workspace(ctx.workspace)
    client = openai.AsyncOpenAI(base_url=ctx.base_url + "/v1", api_key=ctx.api_key, default_headers=ctx.headers, max_retries=0, timeout=ctx.timeout_s)
    if s.get("api") == "responses":
        model = agents.OpenAIResponsesModel(model=ctx.target.model, openai_client=client)
    else:
        model = agents.OpenAIChatCompletionsModel(model=ctx.target.model, openai_client=client)
    errors: list[str] = []

    def guard(fn):
        def wrapped(*args):
            try:
                return fn(*args)
            except (ValueError, OSError, TypeError) as error:
                errors.append(fn.__name__)
                return "tool error: " + str(error)[:200]
        return wrapped

    def read_file(path: str) -> str:
        """Read a file of the workspace."""
        return guard(ws.read_file)(path)

    def write_file(path: str, content: str) -> str:
        """Write a file of the workspace."""
        return guard(ws.write_file)(path, content)

    def list_files() -> str:
        """List the files of the workspace."""
        return guard(ws.list_files)()

    tools = [agents.function_tool(f) for f in (read_file, write_file, list_files)] if s.get("tools", True) else []
    agent = agents.Agent(name=ctx.target.label, instructions=s.get("instructions") or "Complete the task. Use the workspace tools to read and write files.", model=model, tools=tools)
    try:
        result = await agents.Runner.run(agent, ctx.task.prompt, max_turns=int(s.get("max_turns", 8)))
    except agents.exceptions.MaxTurnsExceeded:
        raise MaxTurnsExceeded() from None
    except openai.APIStatusError as error:
        raise ModelCallError(error.status_code, "provider_error") from None
    except openai.APIConnectionError:
        raise ModelCallError(0, "transport_failed") from None
    run = AgentRun(text=str(result.final_output or ""))
    for item in result.new_items:
        if getattr(item, "type", "") == "tool_call_item":
            raw = item.raw_item
            run.tool_calls.append(ToolCall(getattr(raw, "name", "") or "", getattr(raw, "arguments", "") or ""))
    for name in errors:
        for call in run.tool_calls:
            if call.name == name and not call.error:
                call.error = True
                break
    run.turns = sum(1 for item in result.new_items if getattr(item, "type", "") == "message_output_item") or 1
    return run


HARNESSES: dict[str, Callable] = {"model": run_model, "claude_agent_sdk": run_claude_agent_sdk, "openai_agents_sdk": run_openai_agents_sdk}


# --- checks ---


def _check_name(check: Check, index: int) -> str:
    if check.name:
        return check.name
    if isinstance(check, Predicate):
        return check.op or "predicate"
    if isinstance(check, Command):
        return "command " + (check.argv[0] if check.argv else "")
    return "judge " + (check.evaluator or check.model or "")


def run_predicate(check: Predicate, o: TrialOutcome) -> CheckResult:
    name = _check_name(check, 0)
    if check.fn is not None:
        return CheckResult(name, "predicate", bool(check.fn(o)))
    text, op, value = o.text, check.op, check.value
    calls = o.run.tool_calls if o.run else []
    if op == "contains":
        ok = str(value) in text
    elif op == "not_contains":
        ok = str(value) not in text
    elif op == "equals":
        ok = text.strip() == str(value).strip()
    elif op == "regex":
        ok = re.search(str(value), text) is not None
    elif op in ("file_exists", "file_contains", "file_equals"):
        try:
            p = _inside(o.workspace, check.path or "")
        except ValueError as error:
            return CheckResult(name, "predicate", None, str(error))
        if not p.is_file():
            return CheckResult(name, "predicate", False, (check.path or "") + " does not exist")
        content = p.read_text(encoding="utf-8", errors="replace")
        ok = True if op == "file_exists" else (str(value) in content if op == "file_contains" else content.strip() == str(value).strip())
    elif op == "tool_called":
        ok = any(c.name == value for c in calls)
    elif op == "max_tool_calls":
        ok = len(calls) <= int(value)
    else:
        return CheckResult(name, "predicate", None, "unknown op")
    return CheckResult(name, "predicate", ok, "" if ok else f"{op} failed")


_SECRET_NAME = re.compile(r"(?i)(API_KEY|_KEY$|^KEY$|KEY_ID|ACCESS_KEY|PRIVATE_KEY|(^|_)AUTH(_|$)|OAUTH|TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL)")
_OUTPUT_TAIL = 64 * 1024


def _clean_env(key: str = "") -> dict[str, str]:
    """The caller's environment without credentials: every variable whose
    name looks like one (API_KEY, ..._KEY, TOKEN, SECRET, PASSWORD,
    CREDENTIAL, AUTH) and any whose value is the gateway key."""
    return {k: v for k, v in os.environ.items() if not _SECRET_NAME.search(k) and not (key and key in v)}


def _tail(f) -> str:
    f.seek(0, os.SEEK_END)
    size = f.tell()
    f.seek(max(0, size - _OUTPUT_TAIL))
    return f.read().decode("utf-8", errors="replace")


def run_command(check: Command, o: TrialOutcome, key: str = "") -> CheckResult:
    """Runs the command in the trial's workspace, without a shell, in a
    process group of its own (killed whole at the timeout), its output to
    temporary files of which only the last 64 KiB are read (stdout_contains
    is looked for in that window)."""
    name = _check_name(check, 0)
    argv = [str(a) for a in check.argv]
    if not argv:
        return CheckResult(name, "command", None, "empty argv")
    with tempfile.TemporaryFile() as out, tempfile.TemporaryFile() as err:
        try:
            proc = subprocess.Popen(argv, cwd=o.workspace, env=_clean_env(key), stdout=out, stderr=err, stdin=subprocess.DEVNULL, start_new_session=True)
        except OSError as error:
            return CheckResult(name, "command", None, "could not run: " + error.__class__.__name__)
        try:
            code = proc.wait(timeout=check.timeout_s)
        except subprocess.TimeoutExpired:
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except OSError:
                proc.kill()
            proc.wait()
            return CheckResult(name, "command", False, f"timed out after {check.timeout_s:g}s")
        # Whatever the check left running in its group (a server it
        # started) ends with it.
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        except OSError:
            pass
        stdout, stderr = _tail(out), _tail(err)
    ok = code == check.expect_exit and (check.stdout_contains is None or check.stdout_contains in stdout)
    tail = (stderr or stdout).strip()[-300:]
    return CheckResult(name, "command", ok, "" if ok else f"exit {code}" + (": " + tail if tail else ""))


_JUDGE_SYSTEM = "You are a strict evaluator. Decide whether the answer meets the criteria. Reply with JSON only: {\"pass\": true or false, \"reason\": \"one sentence\"}."
_JSON_OBJECT = re.compile(r"\{.*\}", re.S)
_PLACEHOLDER = re.compile(r"\{\{\s*([a-z_]+)\s*\}\}")


def _verdict(text: str) -> dict:
    m = _JSON_OBJECT.search(text or "")
    if not m:
        raise ValueError("no JSON verdict")
    v = json.loads(m.group(0))
    if not isinstance(v, dict):
        raise ValueError("verdict is not an object")
    return v


def _passes(rule: Mapping[str, Any] | None, score: float) -> bool:
    if not rule:
        return score >= 0.5
    op, value = rule.get("op", "gte"), float(rule.get("value", 0.5))
    return {"eq": score == value, "gte": score >= value, "gt": score > value, "lte": score <= value, "lt": score < value}.get(op, score >= value)


class Judges:
    """Judge checks of one runner: evaluator definitions read once."""

    def __init__(self, gateway: ObservabilityClient):
        self.gateway = gateway
        self._evaluators: dict[str, dict] = {}
        self._lock = threading.Lock()

    def evaluator(self, name: str) -> dict:
        with self._lock:
            if name not in self._evaluators:
                self._evaluators[name] = self.gateway.get_evaluator(name)
            return self._evaluators[name]

    def run(self, check: Judge, o: TrialOutcome, inference: ObservabilityClient, headers: Mapping[str, str]) -> CheckResult:
        name = _check_name(check, 0)
        expected = o.task.expected if isinstance(o.task.expected, str) or o.task.expected is None else json.dumps(o.task.expected)
        try:
            if check.evaluator:
                ev = self.evaluator(check.evaluator)
                model = ev.get("judge_model")
                prompt = str(ev.get("prompt") or "")
                # One pass: a value that itself contains a placeholder (an
                # answer of "{{expected_output}}") is never expanded.
                values = {"input": o.task.prompt, "output": o.text, "expected_output": expected or "", "expected": expected or ""}
                prompt = _PLACEHOLDER.sub(lambda m: values.get(m.group(1), m.group(0)), prompt)
                body = {"model": model, "messages": [{"role": "user", "content": prompt + "\n\nReply with JSON only: {\"explanation\": \"...\", \"score\": number}."}], "response_format": {"type": "json_object"}}
                verdict = _verdict(chat(inference, body, headers)["choices"][0]["message"]["content"])
                score = float(verdict.get("score"))
                rule = (ev.get("output") or {}).get("pass")
                ok = _passes(rule, score)
                return CheckResult(name, "judge", ok, "" if ok else str(verdict.get("explanation", ""))[:DETAIL_LIMIT])
            if not check.model or not check.criteria:
                return CheckResult(name, "judge", None, "a judge check needs model and criteria, or evaluator")
            user = f"Task:\n{o.task.prompt}\n\nCriteria:\n{check.criteria}\n\n" + (f"Expected answer:\n{expected}\n\n" if expected else "") + f"Answer:\n{o.text}"
            body = {"model": check.model, "messages": [{"role": "system", "content": _JUDGE_SYSTEM}, {"role": "user", "content": user}], "response_format": {"type": "json_object"}}
            verdict = _verdict(chat(inference, body, headers)["choices"][0]["message"]["content"])
            ok = verdict.get("pass") is True
            return CheckResult(name, "judge", ok, "" if ok else str(verdict.get("reason", ""))[:DETAIL_LIMIT])
        except (ModelCallError, GatewayError, GatewayTransportError, ValueError, KeyError, IndexError, TypeError) as error:
            return CheckResult(name, "judge", None, "judge unavailable: " + error.__class__.__name__)


# --- classification ---


def classify(o: TrialOutcome) -> None:
    """Sets outcome and failure_class from what happened. A trial whose
    harness failed, timed out or whose check could not run has no verdict
    (error); a failed check is a fail, classed by the check, or tool_misuse
    when the harness misused its tools."""
    if o.failure:
        o.outcome, o.failure_class = ("fail", "max_turns") if o.failure == "max_turns" else ("error", o.failure)
        return
    failed = [c for c in o.checks if c.passed is False]
    unknown = [c for c in o.checks if c.passed is None]
    if not failed and unknown:
        o.outcome, o.failure_class = "error", "check_error"
        return
    if not failed:
        o.outcome, o.failure_class = "pass", ""
        return
    o.outcome = "fail"
    calls = o.run.tool_calls if o.run else []
    seen: dict[tuple[str, str], int] = {}
    for c in calls:
        seen[(c.name, c.arguments)] = seen.get((c.name, c.arguments), 0) + 1
    if any(c.error for c in calls) or any(n >= 3 for n in seen.values()):
        o.failure_class = "tool_misuse"
    elif failed[0].kind == "command":
        o.failure_class = "command_failed"
    else:
        o.failure_class = "wrong_answer"


# --- the runner ---


def _validate(tasks: Sequence[Task], targets: Sequence[Target], trials: int) -> None:
    if not 1 <= trials <= 10:
        raise AgentEvalError("trials is 1-10")
    if not tasks or len(tasks) > 500:
        raise AgentEvalError("1-500 tasks")
    if not targets or len(targets) > 10:
        raise AgentEvalError("1-10 targets")
    ids = [t.id for t in tasks]
    if len(set(ids)) != len(ids) or any(_ID.fullmatch(i) is None for i in ids):
        raise AgentEvalError("task ids are unique, 1-64 letters, digits, dot, dash or underscore")
    labels = [t.label for t in targets]
    if len(set(labels)) != len(labels) or any(_LABEL.fullmatch(lbl) is None for lbl in labels):
        raise AgentEvalError("target labels are unique, 1-40 letters, digits, dot, dash or underscore")
    for t in targets:
        if t.kind not in KINDS:
            raise AgentEvalError(f"target {t.label}: kind is one of {', '.join(KINDS)}")
        if t.kind == "custom" and t.run is None:
            raise AgentEvalError(f"target {t.label}: a custom target needs run")
        if t.kind != "custom" and not t.model:
            raise AgentEvalError(f"target {t.label}: model is required")
    for task in tasks:
        if not isinstance(task.prompt, str) or not task.prompt:
            raise AgentEvalError(f"task {task.id}: prompt is required")
        for c in task.checks:
            if isinstance(c, Predicate) and c.fn is None and c.op not in PREDICATE_OPS:
                raise AgentEvalError(f"task {task.id}: predicate op is one of {', '.join(PREDICATE_OPS)}")
            if isinstance(c, Command) and (not c.argv or isinstance(c.argv, str)):
                raise AgentEvalError(f"task {task.id}: a command check's argv is a non-empty list")
        for rel in task.files:
            _inside(Path("/workspace"), rel)


def _plan_task(task: Task) -> dict:
    meta = dict(task.metadata)
    meta["checks"] = [{"kind": c.kind, "name": _check_name(c, i)[:80]} for i, c in enumerate(task.checks)][:20]
    item: dict[str, Any] = {"id": task.id, "input": task.prompt, "metadata": meta}
    if task.expected is not None:
        item["expected_output"] = task.expected
    if len(json.dumps(meta)) > 4096:
        item["metadata"] = {"checks": meta["checks"]}
    return item


class AgentEvalRunner:
    """Runs tasks x targets x trials and records each trial in the gateway.

    ``report=False`` runs locally only (no plan, no recording): useful to
    try a task file; the gateway still records every model call.
    """

    def __init__(self, base_url: str, api_key: str, *, allow_insecure_http: bool = False, max_concurrency: int = 4, workspace_root: str | None = None, keep_workspaces: bool = False, report: bool = True, report_details: bool = True, max_output_chars: int = 8192, settle_s: float = 5.0, on_trial: Callable[[TrialOutcome], None] | None = None):
        if not 1 <= max_concurrency <= 64:
            raise AgentEvalError("max_concurrency is 1-64")
        self.base_url, self._key = base_url.rstrip("/"), api_key
        self.allow_insecure_http = allow_insecure_http
        self.gateway = ObservabilityClient(base_url, api_key, timeout=30.0, allow_insecure_http=allow_insecure_http)
        self.inference = ObservabilityClient(base_url, api_key, timeout=120.0, max_response_bytes=8 * 1024 * 1024, allow_insecure_http=allow_insecure_http)
        self.max_concurrency, self.workspace_root, self.keep_workspaces = max_concurrency, workspace_root, keep_workspaces
        self.report, self.report_details, self.max_output_chars, self.on_trial = report, report_details, max_output_chars, on_trial
        self.settle_s = settle_s
        self.judges = Judges(self.gateway)
        self._post_lock = threading.Lock()

    def __repr__(self):
        return "AgentEvalRunner(base_url=<configured>, api_key=<redacted>)"

    def plan(self, name: str, dataset: str, tasks: Sequence[Task], targets: Sequence[Target], trials: int, description: str | None = None) -> dict:
        for t in targets:
            if len(json.dumps({k: v for k, v in t.settings.items() if k in _REPORTED_SETTINGS})) > 2048:
                raise AgentEvalError(f"target {t.label}: the reported settings (instructions included) exceed 2 KiB")
        body: dict[str, Any] = {
            "name": name, "dataset_name": dataset, "trials": trials,
            "tasks": [_plan_task(t) for t in tasks],
            "targets": [{"label": t.label, "kind": t.kind, **({"model": t.model} if t.model else {}), "settings": {k: v for k, v in t.settings.items() if k in _REPORTED_SETTINGS}} for t in targets],
            "runner": {"name": "m7gtw-prompts", "version": __version__},
        }
        if description:
            body["description"] = description
        return self.gateway.create_agent_eval(body)

    def _scrub(self, text: str) -> str:
        """An error text as it may leave the client: never the key."""
        return text.replace(self._key, "<key>") if self._key else text

    def trial(self, task: Task, target: Target, trial: int, base: Path, index: int = 0, trace: tuple[str, str] | None = None) -> TrialOutcome:
        """One attempt. ``index`` names its workspace (unique in the run);
        ``trace`` is the trial's trace ID and traceparent, minted before it
        was scheduled so an interrupted trial still names its trace."""
        trace_id, parent = trace or new_traceparent()
        workspace = base / f"trial-{index:05d}"
        o = TrialOutcome(task, target, trial, workspace, None, trace_id=trace_id)
        try:
            workspace.mkdir(parents=True)
            for rel, content in task.files.items():
                p = _inside(workspace, rel)
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(content, encoding="utf-8")
        except (OSError, ValueError) as error:
            o.failure, o.error = "agent_error", self._scrub("workspace setup failed: " + error.__class__.__name__)
            classify(o)
            return o
        ctx = TrialContext(task, target, trial, workspace, self.base_url, self._key, trace_id, parent, task.timeout_s, self.allow_insecure_http)
        started = time.monotonic()
        try:
            o.run = self._harness(ctx)
        except MaxTurnsExceeded:
            o.failure = "max_turns"
        except (asyncio.TimeoutError, TimeoutError):
            o.failure, o.error = "timeout", f"the trial ran past {task.timeout_s:g}s"
        except ModelCallError as error:
            o.failure, o.error = "provider_error", str(error)
        except HarnessError as error:
            o.failure, o.error = "agent_error", str(error)
        except ImportError as error:
            o.failure, o.error = "harness_unavailable", f"{error.name or 'module'} is not installed"
        except Exception as error:  # noqa: BLE001 - any harness failure is the trial's error
            o.failure, o.error = "agent_error", error.__class__.__name__ + ": " + str(error)[:300]
        o.error = self._scrub(o.error)
        o.latency_ms = int((time.monotonic() - started) * 1000)
        if not o.failure and o.latency_ms > task.timeout_s * 1000:
            # A synchronous custom harness cannot be stopped from outside;
            # an answer past the deadline is still a timeout.
            o.failure, o.error = "timeout", f"the trial ran past {task.timeout_s:g}s"
        if not o.failure:
            judge_headers: dict[str, str] | None = None
            for check in task.checks:
                if isinstance(check, Predicate):
                    o.checks.append(run_predicate(check, o))
                elif isinstance(check, Command):
                    o.checks.append(run_command(check, o, self._key))
                else:
                    if judge_headers is None:
                        o.judge_trace_id, tp = new_traceparent()
                        judge_headers = {"traceparent": tp}
                    o.checks.append(self.judges.run(check, o, self.inference, judge_headers))
            for c in o.checks:
                c.detail = self._scrub(c.detail)
        classify(o)
        return o

    def _harness(self, ctx: TrialContext) -> AgentRun:
        """Runs the target's harness in this worker thread. An async harness
        is cancelled at the task's timeout; the synchronous model harness
        stops itself at the deadline (ctx.deadline) before each call."""
        fn = ctx.target.run if ctx.target.kind == "custom" else HARNESSES[ctx.target.kind]
        if inspect.iscoroutinefunction(fn):
            async def bounded():
                return await asyncio.wait_for(fn(ctx), ctx.timeout_s)
            return asyncio.run(bounded())
        return fn(ctx)

    def _record(self, agent_eval_id: str, outcomes: list[TrialOutcome]) -> None:
        for i in range(0, len(outcomes), 100):
            batch = [o.result(self.max_output_chars, self.report_details) for o in outcomes[i:i + 100]]
            with self._post_lock:
                self.gateway.record_agent_results(agent_eval_id, batch)

    def run(self, *, name: str, dataset: str, tasks: Sequence[Task], targets: Sequence[Target], trials: int = 1, description: str | None = None) -> dict:
        """Plan, run every trial (at most max_concurrency at once), record
        each as it ends, and answer {"agent_eval", "scorecard", "outcomes"}
        (the gateway's scorecard; with report=False a local one, without
        costs). A Ctrl-C records every trial not run as an error
        (interrupted), so the scorecard never mistakes it for missing."""
        _validate(tasks, targets, trials)
        plan = self.plan(name, dataset, tasks, targets, trials, description) if self.report else None
        root = Path(tempfile.mkdtemp(prefix="agent-eval-", dir=self.workspace_root))
        # Each trial's trace is minted before it is scheduled: a trial cut
        # off while running still names the trace its calls went to.
        pending = [(task, target, n, new_traceparent()) for target in targets for task in tasks for n in range(1, trials + 1)]
        outcomes: list[TrialOutcome] = []
        pool = ThreadPoolExecutor(self.max_concurrency)
        aborted = False
        try:
            futures = {pool.submit(self.trial, task, target, n, root, i, trace): i for i, (task, target, n, trace) in enumerate(pending)}
            try:
                for future in as_completed(futures):
                    o = future.result()
                    outcomes.append(o)
                    if plan:
                        self._record(plan["id"], [o])
                    if self.on_trial:
                        self.on_trial(o)
            except BaseException as stop:
                # Nothing more is scheduled; trials already running are not
                # waited for here (the interpreter joins them at exit), and
                # their workspaces are kept, since they still write to them.
                aborted = True
                pool.shutdown(wait=False, cancel_futures=True)
                if isinstance(stop, KeyboardInterrupt) and plan:
                    done = {(o.task.id, o.target.label, o.trial) for o in outcomes}
                    rest = []
                    for task, target, n, trace in pending:
                        if (task.id, target.label, n) not in done:
                            o = TrialOutcome(task, target, n, root, None, failure="interrupted", error="the runner was interrupted", trace_id=trace[0])
                            classify(o)
                            rest.append(o)
                    if rest:
                        self._record(plan["id"], rest)
                raise
        finally:
            pool.shutdown(wait=False, cancel_futures=True)
            if aborted and not self.keep_workspaces:
                print(f"agent evaluation stopped: the workspaces of trials still running are kept in {root}", file=sys.stderr)
            elif not self.keep_workspaces:
                shutil.rmtree(root, ignore_errors=True)
        if plan:
            out = self._settled(plan["id"])
        else:
            out = {"agent_eval": None, "scorecard": local_scorecard(outcomes, tasks, targets, trials)}
        out["outcomes"] = [o.result(self.max_output_chars, self.report_details) for o in outcomes]
        return out


    def _settled(self, agent_eval_id: str) -> dict:
        """The scorecard once the gateway's ledger holds every trial's calls:
        the ledger row of a call is written just after its answer, so the
        last trials' costs may land a moment after they are recorded. Waits
        at most settle_s while a target with every trial recorded still
        reads metrics_complete false; answers what the gateway has then."""
        deadline = time.monotonic() + self.settle_s
        while True:
            out = self.gateway.get_agent_eval(agent_eval_id)
            waiting = [t for t in out.get("scorecard", {}).get("targets", []) if t.get("missing") == 0 and not t.get("metrics_complete")]
            if not waiting or time.monotonic() >= deadline:
                return out
            time.sleep(0.25)


def run_agent_eval(base_url: str, api_key: str, *, name: str, dataset: str, tasks: Sequence[Task], targets: Sequence[Target], trials: int = 1, **options: Any) -> dict:
    """The SDK helper: ``AgentEvalRunner(base_url, api_key, **options).run(...)``."""
    return AgentEvalRunner(base_url, api_key, **options).run(name=name, dataset=dataset, tasks=tasks, targets=targets, trials=trials)


def local_scorecard(outcomes: Sequence[TrialOutcome], tasks: Sequence[Task], targets: Sequence[Target], trials: int) -> dict:
    """Pass rates and failure classes without the gateway (no costs)."""
    out = []
    for target in targets:
        mine = [o for o in outcomes if o.target.label == target.label]
        planned = len(tasks) * trials
        passed = sum(o.outcome == "pass" for o in mine)
        classes: dict[str, int] = {}
        for o in mine:
            if o.failure_class:
                classes[o.failure_class] = classes.get(o.failure_class, 0) + 1
        per_task = {t.id: [o for o in mine if o.task.id == t.id] for t in tasks}
        out.append({
            "label": target.label, "kind": target.kind, "model": target.model, "planned": planned, "recorded": len(mine), "passed": passed,
            "failed": sum(o.outcome == "fail" for o in mine), "errors": sum(o.outcome == "error" for o in mine), "missing": planned - len(mine),
            "pass_rate": round(passed / planned, 4) if planned else 0,
            "pass_at_k": round(sum(any(o.outcome == "pass" for o in v) for v in per_task.values()) / len(tasks), 4),
            "pass_all_k": round(sum(sum(o.outcome == "pass" for o in v) == trials for v in per_task.values()) / len(tasks), 4),
            "tool_calls": sum(len(o.run.tool_calls) for o in mine if o.run), "failure_classes": classes,
        })
    return {"targets": out}


# --- task files and the command line ---


def _check_from(raw: Mapping[str, Any], where: str) -> Check:
    kind = raw.get("kind")
    known = {"predicate": {"kind", "op", "value", "path", "name"}, "judge": {"kind", "criteria", "model", "evaluator", "name"}, "command": {"kind", "argv", "timeout_s", "expect_exit", "stdout_contains", "name"}}
    if kind not in known:
        raise AgentEvalError(f"{where}: a check's kind is predicate, judge or command")
    extra = set(raw) - known[kind]
    if extra:
        raise AgentEvalError(f"{where}: unknown field {sorted(extra)[0]}")
    args = {k: v for k, v in raw.items() if k != "kind"}
    if kind == "predicate":
        return Predicate(**args)
    if kind == "judge":
        return Judge(**args)
    if not isinstance(args.get("argv"), list) or not all(isinstance(a, str) for a in args["argv"]):
        raise AgentEvalError(f"{where}: argv is a list of strings (no shell)")
    return Command(**args)


def load_task_file(path: str | Path) -> dict:
    """Reads a task file (``.toml`` or ``.json``): name, dataset, trials,
    max_concurrency, description, targets and tasks with their checks."""
    p = Path(path)
    raw_bytes = p.read_bytes()
    if p.suffix == ".toml":
        import tomllib
        doc = tomllib.loads(raw_bytes.decode("utf-8"))
    else:
        doc = json.loads(raw_bytes)
    if not isinstance(doc, dict):
        raise AgentEvalError("the task file is an object")
    allowed = {"name", "dataset", "trials", "max_concurrency", "description", "targets", "tasks"}
    if set(doc) - allowed:
        raise AgentEvalError(f"unknown field {sorted(set(doc) - allowed)[0]}")
    targets = []
    for i, t in enumerate(doc.get("targets", [])):
        if set(t) - {"label", "kind", "model", "settings"}:
            raise AgentEvalError(f"targets[{i}]: unknown field {sorted(set(t) - {'label', 'kind', 'model', 'settings'})[0]}")
        if t.get("kind") == "custom":
            raise AgentEvalError(f"targets[{i}]: a custom target is defined in Python, not in a task file")
        targets.append(Target(label=t.get("label", ""), kind=t.get("kind", ""), model=t.get("model"), settings=dict(t.get("settings", {}))))
    tasks = []
    for i, t in enumerate(doc.get("tasks", [])):
        fields = {"id", "prompt", "expected", "checks", "files", "timeout_s", "metadata"}
        if set(t) - fields:
            raise AgentEvalError(f"tasks[{i}]: unknown field {sorted(set(t) - fields)[0]}")
        checks = [_check_from(c, f"tasks[{i}].checks[{j}]") for j, c in enumerate(t.get("checks", []))]
        tasks.append(Task(id=t.get("id", ""), prompt=t.get("prompt", ""), expected=t.get("expected"), checks=checks, files=dict(t.get("files", {})), timeout_s=float(t.get("timeout_s", 300)), metadata=dict(t.get("metadata", {}))))
    return {"name": doc.get("name", p.stem), "dataset": doc.get("dataset", p.stem), "trials": int(doc.get("trials", 1)), "max_concurrency": int(doc.get("max_concurrency", 4)), "description": doc.get("description"), "targets": targets, "tasks": tasks}


def _money(cost: Mapping[str, Any] | None) -> str:
    if not cost or cost.get("state") == "none":
        return "-"
    v = cost.get("known_usd", "0")
    return {"known": "", "partial": ">= ", "unknown": "unknown "}.get(cost.get("state"), "") + ("" if cost.get("state") == "unknown" else "$" + v)


def markdown_scorecard(report: Mapping[str, Any]) -> str:
    """The scorecard as a Markdown table, one row per target."""
    card = report.get("scorecard") or {}
    lines = ["| Target | Passed | Pass rate | pass@k | pass^k | Errors | Missing | Agent cost | Judge cost | Cost per success | Model calls | Tool calls | p50 latency (ms) | Failure classes |", "|---|---|---|---|---|---|---|---|---|---|---|---|---|---|"]
    for t in card.get("targets", []):
        per = t.get("cost_per_success_usd")
        lines.append("| {label} | {passed}/{planned} | {rate:.1%} | {k:.1%} | {allk:.1%} | {errors} | {missing} | {agent} | {judge} | {per} | {calls} | {tools} | {p50} | {classes} |".format(
            label=t["label"], passed=t["passed"], planned=t["planned"], rate=t["pass_rate"], k=t["pass_at_k"], allk=t["pass_all_k"], errors=t["errors"], missing=t["missing"],
            agent=_money(t.get("agent_cost")), judge=_money(t.get("judge_cost")), per=("$" + per) if per else "-", calls=t.get("model_calls", "-"), tools=t.get("tool_calls", 0),
            p50=(t.get("latency") or {}).get("p50_ms") or "-", classes=", ".join(f"{k} {v}" for k, v in sorted((t.get("failure_classes") or {}).items())) or "-"))
    if card.get("recommended"):
        lines.append("")
        lines.append(f"Recommended: **{card['recommended']}** ({card.get('recommended_reason', '')}).")
    return "\n".join(lines)


def main(argv: Sequence[str] | None = None) -> int:
    """``python -m m7gtw_prompts.agent_eval run FILE``. Exit 0 when
    every target's pass rate reaches --min-pass-rate (default 0: report
    only), 1 when one does not, 2 on an error before or while running."""
    parser = argparse.ArgumentParser(prog="python -m m7gtw_prompts.agent_eval", description="Run an agent evaluation: tasks x targets x trials, recorded in m7gtw.")
    sub = parser.add_subparsers(dest="command", required=True)
    run = sub.add_parser("run", help="run a task file (.toml or .json)")
    run.add_argument("file")
    run.add_argument("--name", help="evaluation name (default: the file's name and the UTC time)")
    run.add_argument("--trials", type=int)
    run.add_argument("--target", action="append", help="run only this target label (repeatable)")
    run.add_argument("--task", action="append", help="run only this task id (repeatable)")
    run.add_argument("--concurrency", type=int)
    run.add_argument("--no-report", action="store_true", help="run locally without planning or recording in the gateway")
    run.add_argument("--keep-workspaces", action="store_true")
    run.add_argument("--no-details", action="store_true", help="do not send check details (command output tails, judge reasons)")
    run.add_argument("--json", help="write the whole report as JSON to this file")
    run.add_argument("--min-pass-rate", type=float, default=0.0)
    run.add_argument("--allow-insecure-http", action="store_true")
    args = parser.parse_args(argv)
    base, key = os.environ.get("GATEWAY_URL", ""), os.environ.get("GATEWAY_API_KEY", "")
    if not base or not key:
        print("set GATEWAY_URL and GATEWAY_API_KEY (the key of a team with evals:read and evals:write)", file=sys.stderr)
        return 2
    try:
        spec = load_task_file(args.file)
        tasks, targets = spec["tasks"], spec["targets"]
        if args.task:
            tasks = [t for t in tasks if t.id in set(args.task)]
        if args.target:
            targets = [t for t in targets if t.label in set(args.target)]
        name = args.name or f"{spec['name']} {_dt.datetime.now(_dt.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')}"

        def progress(o: TrialOutcome) -> None:
            print(f"{o.target.label} {o.task.id} t{o.trial}: {o.outcome}" + (f" ({o.failure_class})" if o.failure_class else ""), file=sys.stderr)

        runner = AgentEvalRunner(base, key, allow_insecure_http=args.allow_insecure_http, max_concurrency=args.concurrency or spec["max_concurrency"], keep_workspaces=args.keep_workspaces, report=not args.no_report, report_details=not args.no_details, on_trial=progress)
        report = runner.run(name=name, dataset=spec["dataset"], tasks=tasks, targets=targets, trials=args.trials or spec["trials"], description=spec["description"])
    except (AgentEvalError, OSError, ValueError) as error:
        print("agent evaluation refused: " + str(error), file=sys.stderr)
        return 2
    except (GatewayError, GatewayTransportError) as error:
        print(str(error), file=sys.stderr)
        return 2
    if args.json:
        Path(args.json).write_text(json.dumps(report, indent=2, default=str), encoding="utf-8")
    print(markdown_scorecard(report))
    if report.get("agent_eval"):
        print(f"\nagent evaluation {report['agent_eval']['id']}")
    rates = [t["pass_rate"] for t in report["scorecard"]["targets"]]
    return 0 if all(r >= args.min_pass_rate for r in rates) else 1


__all__ = ["AgentEvalRunner", "run_agent_eval", "Task", "Target", "Predicate", "Judge", "Command", "AgentRun", "ToolCall", "TrialContext", "TrialOutcome", "CheckResult", "AgentEvalError", "ModelCallError", "MaxTurnsExceeded", "load_task_file", "markdown_scorecard", "main"]

if __name__ == "__main__":
    sys.exit(main())
