"""Real loopback HTTP tests of the observability helpers; no provider or database."""
import gzip
import json
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
sys.path.insert(0, str(Path(__file__).resolve().parent))
from m7gtw_prompts.observability import GatewayError, ObservabilityClient
from test_client import TOKEN, server

TRACE = "4bf92f3577b34da6a3ce929d0e0e4736"
JSON = {"Content-Type": "application/json"}


class ObservabilityTests(unittest.TestCase):
    def test_ingest_read_and_page(self):
        def respond(call):
            path = call["path"]
            if path.startswith("/v1/traces?"):
                page = 2 if "cursor=c1" in path else 1
                return 200, JSON, {"data": [{"span_id": "s%d" % page}], "has_more": page == 1, "next_cursor": "c1"}
            if path.startswith("/v1/traces/"):
                return 200, JSON, {"trace_id": TRACE, "spans": []}
            return 200, JSON, {"partialSuccess": {"rejectedSpans": "1", "errorMessage": "x"}}
        with server(respond) as (base, calls):
            client = ObservabilityClient(base, TOKEN)
            out = client.ingest_spans({"resourceSpans": []}, gzip_body=True)
            self.assertEqual(out["partialSuccess"]["rejectedSpans"], "1")
            self.assertEqual(calls[0]["headers"]["Content-Encoding"], "gzip")
            self.assertEqual(json.loads(gzip.decompress(calls[0]["body"])), {"resourceSpans": []})
            client.ingest_spans(b"\x0a\x00")
            self.assertEqual(calls[1]["headers"]["Content-Type"], "application/x-protobuf")
            self.assertEqual(client.get_trace(TRACE, fields=["core", "evaluations"])["trace_id"], TRACE)
            self.assertIn("fields=core%2Cevaluations", calls[2]["path"])
            spans = list(client.iter_spans(q="span.kind:app", page_size=1))
            self.assertEqual([s["span_id"] for s in spans], ["s1", "s2"])
            self.assertEqual(calls[2]["headers"]["Authorization"], "Bearer " + TOKEN)
            with self.assertRaises(ValueError):
                client.get_trace("not-a-trace")

    def test_scores_evaluators_and_errors(self):
        def respond(call):
            if call["path"] == "/v1/evaluators/has%20order":
                return 403, JSON, {"error": {"code": "scope_forbidden", "message": "secret detail " + TOKEN}}
            if call["path"].startswith("/v1/evaluators"):
                return 200, JSON, {"name": "helpfulness", "version": 2}
            return 201, JSON, {"id": "sc_1"}
        with server(respond) as (base, calls):
            client = ObservabilityClient(base, TOKEN)
            client.submit_score("helpfulness", value=True, trace_id=TRACE, span_id="00f067aa0ba902b7")
            body = json.loads(calls[0]["body"])
            self.assertEqual(body, {"name": "helpfulness", "source": "api", "value": 1.0, "data_type": "boolean", "trace_id": TRACE, "span_id": "00f067aa0ba902b7"})
            client.submit_score("judge", value=0.5, run_item="run_1/item_1")
            self.assertEqual(json.loads(calls[1]["body"])["target"], {"type": "run_item", "id": "run_1/item_1"})
            self.assertEqual(client.put_evaluator("helpfulness", {"rule": {"type": "contains", "value": "x"}})["version"], 2)
            client.publish_evaluator("helpfulness", 2)
            self.assertEqual(json.loads(calls[3]["body"]), {"version": 2})
            with self.assertRaises(GatewayError) as err:
                client.get_evaluator("has order")
            self.assertEqual((err.exception.status, err.exception.code), (403, "scope_forbidden"))
            self.assertNotIn(TOKEN, str(err.exception))
            self.assertNotIn(TOKEN, repr(client))

    def test_run_experiment_links_items_and_scores(self):
        def respond(call):
            path = call["path"]
            if path.startswith("/v1/datasets/qa/items"):
                return 200, JSON, {"data": [{"id": "i1", "input": {"q": "2+2"}}, {"id": "i2", "input": {"q": "3+3"}}]}
            if path == "/v1/dataset-run-items":
                link = json.loads(call["body"])
                return 201, JSON, {"item": {"run_id": "run_9", "item_id": link["item_id"], "score_target": "run_9/" + link["item_id"]}}
            if path == "/v1/scores":
                return 201, JSON, {"id": "sc"}
            if path == "/v1/datasets/qa/runs/run_9":
                return 200, JSON, {"id": "run_9", "total": 2}
            return 404, JSON, {"error": {"code": "not_found"}}
        with server(respond) as (base, calls):
            client = ObservabilityClient(base, TOKEN)
            run = client.run_experiment("qa", "nightly", lambda inp: {"output": "4", "request_id": "req-1"}, {"exact": lambda item, out: out == "4"})
            self.assertEqual(run["id"], "run_9")
            links = [json.loads(c["body"]) for c in calls if c["path"] == "/v1/dataset-run-items"]
            self.assertEqual(links[0]["dataset_name"], "qa")
            self.assertEqual(links[1]["run_id"], "run_9")
            self.assertEqual(links[0]["request_id"], "req-1")
            scores = [json.loads(c["body"]) for c in calls if c["path"] == "/v1/scores"]
            self.assertEqual([s["target"]["id"] for s in scores], ["run_9/i1", "run_9/i2"])


if __name__ == "__main__":
    unittest.main()

