"""Unit tests of the agent evaluation runner: checks, harnesses
against local stand-ins (a stand-in model, stand-ins of the two agent SDK
modules), classification, recording and the command line. Loopback only."""
import io
import json
import os
from pathlib import Path
import re
import sys
import tempfile
import types
import unittest
from contextlib import redirect_stdout, redirect_stderr
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
sys.path.insert(0, str(Path(__file__).resolve().parent))
from m7gtw_prompts import agent_eval as ae
from agent_eval_standin import answer
from test_client import TOKEN, server

JSON = {"Content-Type": "application/json"}
TRACEPARENT = re.compile(r"00-([0-9a-f]{32})-[0-9a-f]{16}-01\Z")
PY = sys.executable


def tasks():
    return [
        ae.Task("capital", "What is the capital of France?", expected="Paris", checks=[ae.Predicate("contains", "Paris"), ae.Judge(criteria="Names the capital", model="judge")]),
        ae.Task("write", "Write done into answer.txt", checks=[ae.Command([PY, "-c", "import sys; sys.exit(0 if open('answer.txt').read().strip() == 'done' else 3)"], timeout_s=20)]),
        ae.Task("number", "What is six times seven?", checks=[ae.Predicate("regex", r"\b42\b")]),
    ]


class FakeGateway:
    """The gateway's agent evaluation API and chat completions, in memory."""

    def __init__(self):
        self.plan, self.results, self.chats = None, {}, []

    def __call__(self, call):
        path, body = call["path"], json.loads(call["body"] or b"null")
        if call["headers"].get("Authorization") != "Bearer " + TOKEN:
            return 401, JSON, {"error": {"code": "unauthorized"}}
        if path == "/v1/chat/completions":
            self.chats.append((next((v for k, v in call["headers"].items() if k.lower() == "traceparent"), ""), body))
            return 200, JSON, answer(body)
        if path == "/v1/agent-evals":
            self.plan = body
            return 201, JSON, {"id": "aev_1", "targets": [dict(t, run_id="run_" + t["label"]) for t in body["targets"]]}
        if path == "/v1/agent-evals/aev_1/results":
            for r in body["results"]:
                self.results[(r["target"], r["task_id"], r["trial"])] = r
            return 200, JSON, {"recorded": len(body["results"]), "created": len(body["results"])}
        if path.startswith("/v1/agent-evals/aev_1"):
            targets = []
            for t in self.plan["targets"]:
                mine = [r for r in self.results.values() if r["target"] == t["label"]]
                passed = sum(r["outcome"] == "pass" for r in mine)
                planned = len(self.plan["tasks"]) * self.plan["trials"]
                targets.append({"label": t["label"], "planned": planned, "passed": passed, "pass_rate": passed / planned, "pass_at_k": 0, "pass_all_k": 0, "errors": 0, "missing": planned - len(mine), "failure_classes": {}})
            return 200, JSON, {"agent_eval": {"id": "aev_1"}, "scorecard": {"targets": targets}}
        if path == "/v1/evaluators/helpful":
            return 200, JSON, {"name": "helpful", "judge_model": "judge", "prompt": "Judge {{input}} Answer: {{output}}", "output": {"data_type": "boolean", "pass": {"op": "eq", "value": 1}}}
        return 404, JSON, {"error": {"code": "not_found"}}


class RunnerTests(unittest.TestCase):
    def test_three_tasks_two_targets_three_trials(self):
        gw = FakeGateway()
        with server(gw) as (base, _):
            runner = ae.AgentEvalRunner(base, TOKEN, max_concurrency=4)
            report = runner.run(name="suite", dataset="agent-tasks", tasks=tasks(), targets=[ae.Target("strong", "model", "public", {"max_turns": 4, "secret_path": "/x"}), ae.Target("weak", "model", "weak")], trials=3)
        self.assertEqual(len(gw.results), 18)
        self.assertEqual(gw.plan["trials"], 3)
        self.assertEqual([t["id"] for t in gw.plan["tasks"]], ["capital", "write", "number"])
        self.assertEqual(gw.plan["tasks"][0]["input"], "What is the capital of France?")
        self.assertEqual(gw.plan["tasks"][0]["metadata"]["checks"][1]["kind"], "judge")
        # Only the reported settings leave the client.
        self.assertEqual(gw.plan["targets"][0]["settings"], {"max_turns": 4})
        strong = {k: v for k, v in gw.results.items() if k[0] == "strong"}
        self.assertTrue(all(r["outcome"] == "pass" for r in strong.values()), strong)
        weak_capital = [gw.results[("weak", "capital", n)] for n in (1, 2, 3)]
        self.assertEqual({r["outcome"] for r in weak_capital}, {"fail"})
        self.assertEqual({r["failure_class"] for r in weak_capital}, {"wrong_answer"})
        self.assertEqual(gw.results[("weak", "write", 1)]["outcome"], "pass")
        # One trace per trial, every model call of the trial in it, and
        # the judge calls in a trace of their own.
        traces = {r["trace_id"] for r in gw.results.values()}
        self.assertEqual(len(traces), 18)
        judges = {r["judge_trace_id"] for r in gw.results.values() if "judge_trace_id" in r}
        self.assertEqual(len(judges), 6)
        self.assertFalse(traces & judges)
        seen = set()
        for parent, body in gw.chats:
            m = TRACEPARENT.fullmatch(parent)
            self.assertIsNotNone(m, parent)
            seen.add(m.group(1))
        self.assertEqual(seen, traces | judges)
        write = gw.results[("strong", "write", 2)]
        self.assertEqual(write["tool_calls"], 1)
        self.assertEqual(write["checks"][0]["kind"], "command")
        self.assertTrue(write["checks"][0]["passed"])
        self.assertEqual(report["scorecard"]["targets"][0]["passed"], 9)
        self.assertEqual(len(report["outcomes"]), 18)

    def test_evaluator_placeholders_are_not_expanded_twice(self):
        gw = FakeGateway()
        seen = []
        def spy(call):
            if call["path"] == "/v1/chat/completions":
                seen.append(json.loads(call["body"])["messages"][0]["content"])
            return gw(call)
        def custom(ctx):
            return ae.AgentRun(text="{{expected_output}}")
        with server(spy) as (base, _):
            task = ae.Task("capital", "What is the capital of France?", expected="Paris", checks=[ae.Judge(evaluator="helpful")])
            report = ae.AgentEvalRunner(base, TOKEN, report=False).run(name="x", dataset="d", tasks=[task], targets=[ae.Target("c", "custom", run=custom)])
        self.assertEqual(report["outcomes"][0]["outcome"], "fail")
        self.assertIn("Answer: {{expected_output}}", seen[0])

    def test_colliding_labels_get_their_own_workspaces(self):
        gw = FakeGateway()
        with server(gw) as (base, _):
            report = ae.AgentEvalRunner(base, TOKEN, report=False).run(name="x", dataset="d", tasks=[ae.Task("x", "What is six times seven?"), ae.Task("4-x", "What is six times seven?")], targets=[ae.Target("gpt-4", "model", "public"), ae.Target("gpt", "model", "public")])
        self.assertEqual([o["outcome"] for o in report["outcomes"]], ["pass"] * 4)

    def test_model_harness_stops_at_its_deadline(self):
        gw = FakeGateway()
        with server(gw) as (base, _):
            task = ae.Task("write", "Write done into answer.txt", timeout_s=0.0001, checks=[ae.Predicate("file_exists", path="answer.txt")])
            report = ae.AgentEvalRunner(base, TOKEN, report=False).run(name="x", dataset="d", tasks=[task], targets=[ae.Target("m", "model", "public")])
        self.assertEqual(report["outcomes"][0]["failure_class"], "timeout")
        self.assertLessEqual(len(gw.chats), 1)  # no call starts after the deadline

    def test_evaluator_judge_and_local_run(self):
        gw = FakeGateway()
        with server(gw) as (base, _):
            runner = ae.AgentEvalRunner(base, TOKEN, report=False)
            task = ae.Task("capital", "What is the capital of France?", checks=[ae.Judge(evaluator="helpful")])
            report = runner.run(name="x", dataset="d", tasks=[task], targets=[ae.Target("strong", "model", "public"), ae.Target("weak", "model", "weak")], trials=2)
        self.assertIsNone(gw.plan)
        self.assertFalse(gw.results)
        by = {t["label"]: t for t in report["scorecard"]["targets"]}
        self.assertEqual(by["strong"]["passed"], 2)
        self.assertEqual(by["weak"]["failure_classes"], {"wrong_answer": 2})

    def test_interrupted_trials_are_recorded_as_errors(self):
        gw = FakeGateway()
        seen = []

        def stop(o):
            seen.append(o)
            raise KeyboardInterrupt

        with server(gw) as (base, _):
            runner = ae.AgentEvalRunner(base, TOKEN, max_concurrency=1, on_trial=stop)
            with self.assertRaises(KeyboardInterrupt):
                runner.run(name="x", dataset="d", tasks=tasks(), targets=[ae.Target("strong", "model", "public")], trials=2)
        self.assertEqual(len(gw.results), 6)
        errors = [r for r in gw.results.values() if r["outcome"] == "error"]
        self.assertGreaterEqual(len(errors), 4)
        self.assertEqual({r["failure_class"] for r in errors}, {"interrupted"})

    def test_provider_refusal_is_an_error(self):
        def refuse(call):
            if call["path"] == "/v1/chat/completions":
                return 429, JSON, {"error": {"code": "rate_limited", "message": "slow down " + TOKEN}}
            return FakeGateway()(call)
        with server(refuse) as (base, _):
            report = ae.AgentEvalRunner(base, TOKEN, report=False).run(name="x", dataset="d", tasks=tasks()[:1], targets=[ae.Target("strong", "model", "public")])
        out = report["outcomes"][0]
        self.assertEqual((out["outcome"], out["failure_class"]), ("error", "provider_error"))
        self.assertNotIn(TOKEN, json.dumps(report))


class CheckTests(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.ws = Path(self.dir.name)
        (self.ws / "out.txt").write_text("hello world\n")
        self.task = ae.Task("t", "p")
        self.target = ae.Target("a", "model", "m")

    def tearDown(self):
        self.dir.cleanup()

    def outcome(self, text="The answer is 42", calls=()):
        return ae.TrialOutcome(self.task, self.target, 1, self.ws, ae.AgentRun(text=text, tool_calls=list(calls)))

    def test_predicates(self):
        o = self.outcome(calls=[ae.ToolCall("write_file", "{}")])
        cases = [("contains", "42", None, True), ("not_contains", "42", None, False), ("equals", "The answer is 42", None, True), ("regex", r"\d+", None, True),
                 ("file_exists", None, "out.txt", True), ("file_exists", None, "missing.txt", False), ("file_contains", "world", "out.txt", True),
                 ("file_equals", "hello world", "out.txt", True), ("tool_called", "write_file", None, True), ("max_tool_calls", 0, None, False)]
        for op, value, path, want in cases:
            self.assertEqual(ae.run_predicate(ae.Predicate(op, value, path), o).passed, want, op)
        self.assertIsNone(ae.run_predicate(ae.Predicate("file_exists", path="../etc/passwd"), o).passed)
        self.assertTrue(ae.run_predicate(ae.Predicate(fn=lambda out: out.text.endswith("42")), o).passed)

    def test_command_timeout_environment_and_missing_binary(self):
        o = self.outcome()
        with patch.dict(os.environ, {"GATEWAY_API_KEY": TOKEN, "OPENAI_API_KEY": "x", "KEEP_ME": "1", "GIT_AUTHOR_NAME": "ci", "X_AUTH_TOKEN": "y"}):
            probe = ae.Command([PY, "-c", "import os,sys; e=os.environ; sys.exit(0 if 'GATEWAY_API_KEY' not in e and 'OPENAI_API_KEY' not in e and 'X_AUTH_TOKEN' not in e and e.get('KEEP_ME') == '1' and e.get('GIT_AUTHOR_NAME') == 'ci' else 1)"])
            self.assertTrue(ae.run_command(probe, o).passed)
        with patch.dict(os.environ, {"UNRELATED_SETTING": "prefix-" + TOKEN}):
            probe = ae.Command([PY, "-c", "import os,sys; sys.exit(1 if any('" + TOKEN + "' in v for v in os.environ.values()) else 0)"])
            self.assertTrue(ae.run_command(probe, o, TOKEN).passed)
        slow = ae.run_command(ae.Command([PY, "-c", "import time; time.sleep(5)"], timeout_s=0.3), o)
        self.assertFalse(slow.passed)
        self.assertIn("timed out", slow.detail)
        self.assertIsNone(ae.run_command(ae.Command(["/nonexistent/agent-eval-binary"]), o).passed)
        failing = ae.run_command(ae.Command([PY, "-c", "import sys; print('bad', file=sys.stderr); sys.exit(4)"]), o)
        self.assertEqual((failing.passed, failing.detail), (False, "exit 4: bad"))
        self.assertTrue(ae.run_command(ae.Command([PY, "-c", "print('ok')"], stdout_contains="ok"), o).passed)

    def test_classification(self):
        o = self.outcome(calls=[ae.ToolCall("read_file", '{"path":"x"}')] * 3)
        o.checks = [ae.CheckResult("c", "predicate", False)]
        ae.classify(o)
        self.assertEqual((o.outcome, o.failure_class), ("fail", "tool_misuse"))
        o = self.outcome()
        o.checks = [ae.CheckResult("c", "command", False)]
        ae.classify(o)
        self.assertEqual(o.failure_class, "command_failed")
        o.checks = [ae.CheckResult("c", "judge", None)]
        ae.classify(o)
        self.assertEqual((o.outcome, o.failure_class), ("error", "check_error"))
        o.checks = [ae.CheckResult("c", "judge", None), ae.CheckResult("d", "predicate", False)]
        ae.classify(o)
        self.assertEqual(o.outcome, "fail")
        o = self.outcome()
        o.failure = "max_turns"
        ae.classify(o)
        self.assertEqual((o.outcome, o.failure_class), ("fail", "max_turns"))
        o.failure = "timeout"
        ae.classify(o)
        self.assertEqual((o.outcome, o.failure_class), ("error", "timeout"))

    def test_workspace_confinement(self):
        ws = ae.Workspace(self.ws)
        with self.assertRaises(ValueError):
            ws.write_file("../escape.txt", "x")
        with self.assertRaises(ValueError):
            ws.read_file("/etc/hosts")
        self.assertEqual(ae._call_tool(ws, "write_file", '{"path": "../../x", "content": "y"}')[1], True)
        self.assertEqual(ae._call_tool(ws, "write_file", '{"path": "sub/a.txt", "content": "y"}'), ("wrote sub/a.txt", False))
        self.assertIn("sub/a.txt", ws.list_files())


class FakeSDKTests(unittest.TestCase):
    """The two SDK harnesses against stand-ins of the SDK modules: what each
    passes to its SDK (gateway URL, key as a bearer, the trial's
    traceparent, no user settings, tracing off) and how it reads back."""

    def run_target(self, target, modules, check):
        gw = FakeGateway()
        with patch.dict(sys.modules, modules), server(gw) as (base, _):
            report = ae.AgentEvalRunner(base, TOKEN, report=False).run(name="x", dataset="d", tasks=[ae.Task("write", "Write done into answer.txt", checks=[check])], targets=[target])
        return report["outcomes"][0], base

    def test_claude_agent_sdk(self):
        sdk = types.ModuleType("claude_agent_sdk")
        seen = {}

        class Options:
            def __init__(self, **kw):
                self.__dict__.update(kw)
        for name in ("AssistantMessage", "UserMessage", "ResultMessage", "TextBlock", "ToolUseBlock", "ToolResultBlock"):
            setattr(sdk, name, type(name, (), {"__init__": lambda self, **kw: self.__dict__.update(kw)}))
        sdk.ClaudeAgentOptions = Options

        async def query(prompt, options):
            seen["prompt"], seen["options"] = prompt, options
            Path(options.cwd, "answer.txt").write_text("done\n")
            yield sdk.AssistantMessage(content=[sdk.ToolUseBlock(name="Write", input={"file_path": "answer.txt"}), sdk.TextBlock(text="working")])
            yield sdk.UserMessage(content=[sdk.ToolResultBlock(is_error=False)])
            yield sdk.ResultMessage(subtype="success", is_error=False, result="Done.")
        sdk.query = query
        out, base = self.run_target(ae.Target("claude", "claude_agent_sdk", "sonnet", {"max_turns": 3}), {"claude_agent_sdk": sdk}, ae.Predicate("file_contains", "done", "answer.txt"))
        self.assertEqual(out["outcome"], "pass", out)
        self.assertEqual(out["tool_calls"], 1)
        self.assertEqual(out["output"], "Done.")
        opts = seen["options"]
        env = opts.env
        self.assertEqual(env["ANTHROPIC_BASE_URL"], base)
        self.assertEqual(env["ANTHROPIC_AUTH_TOKEN"], TOKEN)
        self.assertEqual(env["ANTHROPIC_API_KEY"], "")
        self.assertEqual(env["ANTHROPIC_CUSTOM_HEADERS"], "traceparent: 00-" + out["trace_id"] + env["ANTHROPIC_CUSTOM_HEADERS"][48:])
        self.assertTrue(env["CLAUDE_CONFIG_DIR"].endswith(".claude"))
        self.assertEqual((opts.setting_sources, opts.max_turns, opts.model), ([], 3, "sonnet"))
        self.assertTrue(opts.cwd.endswith("trial-00000"))

    def test_claude_agent_sdk_max_turns(self):
        sdk = types.ModuleType("claude_agent_sdk")
        for name in ("AssistantMessage", "UserMessage", "ResultMessage", "TextBlock", "ToolUseBlock", "ToolResultBlock"):
            setattr(sdk, name, type(name, (), {"__init__": lambda self, **kw: self.__dict__.update(kw)}))
        sdk.ClaudeAgentOptions = lambda **kw: types.SimpleNamespace(**kw)

        async def query(prompt, options):
            yield sdk.ResultMessage(subtype="error_max_turns", is_error=True, result=None)
        sdk.query = query
        out, _ = self.run_target(ae.Target("claude", "claude_agent_sdk", "sonnet"), {"claude_agent_sdk": sdk}, ae.Predicate("contains", "x"))
        self.assertEqual((out["outcome"], out["failure_class"]), ("fail", "max_turns"))

    def test_openai_agents_sdk(self):
        agents, openai = types.ModuleType("agents"), types.ModuleType("openai")
        seen = {"tracing": None}
        agents.set_tracing_disabled = lambda v: seen.__setitem__("tracing", v)
        agents.function_tool = lambda f: f
        agents.exceptions = types.SimpleNamespace(MaxTurnsExceeded=type("MaxTurnsExceeded", (Exception,), {}))
        openai.APIStatusError = type("APIStatusError", (Exception,), {})
        openai.APIConnectionError = type("APIConnectionError", (Exception,), {})

        def client(**kw):
            seen["client"] = kw
            return kw
        openai.AsyncOpenAI = client
        agents.OpenAIChatCompletionsModel = lambda model, openai_client: ("chat", model)
        agents.OpenAIResponsesModel = lambda model, openai_client: ("responses", model)

        class Agent:
            def __init__(self, **kw):
                self.__dict__.update(kw)
        agents.Agent = Agent

        class Runner:
            @staticmethod
            async def run(agent, prompt, max_turns):
                seen["agent"], seen["max_turns"] = agent, max_turns
                write = next(t for t in agent.tools if t.__name__ == "write_file")
                write("answer.txt", "done\n")
                write("../escape", "x")
                item = types.SimpleNamespace(type="tool_call_item", raw_item=types.SimpleNamespace(name="write_file", arguments='{"path":"answer.txt"}'))
                item2 = types.SimpleNamespace(type="tool_call_item", raw_item=types.SimpleNamespace(name="write_file", arguments='{"path":"../escape"}'))
                return types.SimpleNamespace(final_output="written", new_items=[item, item2, types.SimpleNamespace(type="message_output_item")])
        agents.Runner = Runner
        out, base = self.run_target(ae.Target("oai", "openai_agents_sdk", "public", {"max_turns": 5, "api": "responses"}), {"agents": agents, "openai": openai}, ae.Predicate("file_contains", "done", "answer.txt"))
        self.assertIs(seen["tracing"], True)
        self.assertEqual(seen["client"]["base_url"], base + "/v1")
        self.assertEqual(seen["client"]["api_key"], TOKEN)
        self.assertEqual(seen["client"]["default_headers"]["traceparent"][3:35], out["trace_id"])
        self.assertEqual(seen["agent"].model, ("responses", "public"))
        self.assertEqual(seen["max_turns"], 5)
        self.assertEqual((out["outcome"], out["tool_calls"]), ("pass", 2))

    def test_missing_sdk_is_an_error(self):
        with patch.dict(sys.modules, {"agents": None}):
            out, _ = self.run_target(ae.Target("oai", "openai_agents_sdk", "public"), {}, ae.Predicate("contains", "x"))
        self.assertEqual((out["outcome"], out["failure_class"]), ("error", "harness_unavailable"))


class FileAndCLITests(unittest.TestCase):
    TOML = '''
name = "suite"
dataset = "agent-tasks"
trials = 2

[[targets]]
label = "strong"
kind = "model"
model = "public"

[[targets]]
label = "weak"
kind = "model"
model = "weak"

[[tasks]]
id = "capital"
prompt = "What is the capital of France?"
[[tasks.checks]]
kind = "predicate"
op = "contains"
value = "Paris"
'''

    def test_task_file_and_command_line(self):
        with tempfile.TemporaryDirectory() as d:
            path = Path(d, "agent-eval-tasks.toml")
            path.write_text(self.TOML)
            spec = ae.load_task_file(path)
            self.assertEqual((spec["name"], spec["trials"], len(spec["targets"]), spec["tasks"][0].checks[0].op), ("suite", 2, 2, "contains"))
            bad = Path(d, "agent-eval-bad.json")
            bad.write_text(json.dumps({"tasks": [{"id": "a", "prompt": "p", "checks": [{"kind": "command", "argv": "rm -rf /"}]}]}))
            with self.assertRaises(ae.AgentEvalError):
                ae.load_task_file(bad)
            bad.write_text(json.dumps({"targets": [{"label": "c", "kind": "custom"}]}))
            with self.assertRaises(ae.AgentEvalError):
                ae.load_task_file(bad)
            bad.write_text(json.dumps({"tasks": [{"id": "a", "prompt": "p", "shell": True}]}))
            with self.assertRaises(ae.AgentEvalError):
                ae.load_task_file(bad)
            gw = FakeGateway()
            with server(gw) as (base, _):
                out, err = io.StringIO(), io.StringIO()
                with patch.dict(os.environ, {"GATEWAY_URL": base, "GATEWAY_API_KEY": TOKEN}), redirect_stdout(out), redirect_stderr(err):
                    code = ae.main(["run", str(path), "--min-pass-rate", "0.9", "--json", str(Path(d, "agent-eval-report.json"))])
                self.assertEqual(code, 1)
                self.assertIn("| strong | 2/2 |", out.getvalue())
                self.assertIn("| weak | 0/2 |", out.getvalue())
                self.assertTrue(gw.plan["name"].startswith("suite 20"))
                self.assertTrue(json.loads(Path(d, "agent-eval-report.json").read_text())["outcomes"])
                self.assertNotIn(TOKEN, out.getvalue() + err.getvalue())
                with patch.dict(os.environ, {"GATEWAY_URL": base, "GATEWAY_API_KEY": TOKEN}), redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
                    self.assertEqual(ae.main(["run", str(path), "--target", "strong", "--name", "only strong"]), 0)
                self.assertEqual([t["label"] for t in gw.plan["targets"]], ["strong"])
            with patch.dict(os.environ, {"GATEWAY_URL": "", "GATEWAY_API_KEY": ""}), redirect_stderr(io.StringIO()):
                self.assertEqual(ae.main(["run", str(path)]), 2)

    def test_plan_validation(self):
        r = ae.AgentEvalRunner("http://127.0.0.1:9", TOKEN)
        for tasks_, targets in [([], [ae.Target("a", "model", "m")]), ([ae.Task("a b", "p")], [ae.Target("a", "model", "m")]), ([ae.Task("a", "p")], [ae.Target("a", "nope", "m")]),
                                ([ae.Task("a", "p")], [ae.Target("a", "custom")]), ([ae.Task("a", "p", files={"../x": "y"})], [ae.Target("a", "model", "m")])]:
            with self.assertRaises((ae.AgentEvalError, ValueError)):
                r.run(name="x", dataset="d", tasks=tasks_, targets=targets)
        self.assertNotIn(TOKEN, repr(r))


if __name__ == "__main__":
    unittest.main()
