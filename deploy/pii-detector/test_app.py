"""Tests of the reference detection service with a stand-in for the model:
the labels an operator adds, the entities filter of a request, the offsets
and the HTTP contract. The model itself is exercised by the image build."""

import http.client
import json
import os
import tempfile
import threading
import unittest
from http.server import ThreadingHTTPServer

import app


class FakeModel:
    """Answers one span per occurrence of a phrase it knows, for the labels
    it is asked, and records what it was asked."""

    def __init__(self, phrases):
        self.phrases = phrases  # phrase -> label
        self.asked = []

    def predict_entities(self, text, labels, threshold=0.5):
        self.asked.append(list(labels))
        spans = []
        for phrase, label in self.phrases.items():
            start = text.find(phrase)
            while start >= 0 and label in labels:
                spans.append({"start": start, "end": start + len(phrase), "label": label, "score": 0.9})
                start = text.find(phrase, start + 1)
        return spans


class LabelsTest(unittest.TestCase):
    def test_defaults_without_configuration(self):
        self.assertEqual(app.configured_labels({}), app.DEFAULT_LABELS)

    def test_environment_adds_overrides_and_removes(self):
        labels = app.configured_labels({"PII_LABELS": json.dumps({"employee badge number": "BADGE_ID", "person": "FULL_NAME", "iban": None})})
        self.assertEqual(labels["employee badge number"], "BADGE_ID")
        self.assertEqual(labels["person"], "FULL_NAME")
        self.assertNotIn("iban", labels)
        self.assertEqual(labels["cpf"], "BR_CPF")

    def test_file_then_environment(self):
        with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False) as f:
            json.dump({"project codename": "CODENAME", "contract number": "CONTRACT"}, f)
        self.addCleanup(os.unlink, f.name)
        labels = app.configured_labels({"PII_LABELS_FILE": f.name, "PII_LABELS": '{"contract number": "CONTRACT_ID"}'})
        self.assertEqual(labels["project codename"], "CODENAME")
        self.assertEqual(labels["contract number"], "CONTRACT_ID")

    def test_wrong_entries_are_refused_by_name(self):
        for raw, part in [
            ("[1]", "must be a JSON object"),
            ("{", "PII_LABELS:"),
            ('{"badge": "badge_id"}', "upper-case entity type"),
            ('{"badge": 7}', "upper-case entity type"),
            ('{"": "BADGE_ID"}', "1-100 characters"),
            ('{" badge": "BADGE_ID"}', "1-100 characters"),
            (json.dumps({"x" * 101: "BADGE_ID"}), "1-100 characters"),
            (json.dumps({f"label {i}": "EXTRA" for i in range(app.MAX_LABELS)}), "labels in all"),
            (json.dumps({label: None for label in app.DEFAULT_LABELS}), "labels in all"),
        ]:
            with self.assertRaises(ValueError) as caught:
                app.configured_labels({"PII_LABELS": raw})
            self.assertIn(part, str(caught.exception), raw[:40])
        with self.assertRaises(ValueError) as caught:
            app.configured_labels({"PII_LABELS_FILE": "/nonexistent/labels.json"})
        self.assertIn("PII_LABELS_FILE:", str(caught.exception))


class ServiceTest(unittest.TestCase):
    def setUp(self):
        self.model = FakeModel({"Maria Silva": "person", "B-48213": "employee badge number", "Curitiba": "street address"})
        self.saved = (app.LABELS, app.model)
        app.LABELS = app.configured_labels({"PII_LABELS": '{"employee badge number": "BADGE_ID"}'})
        app.model = self.model
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), app.Handler)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.port = self.server.server_address[1]

    def tearDown(self):
        self.server.shutdown()
        self.server.server_close()
        app.LABELS, app.model = self.saved

    def call(self, method, path, body=None):
        # Only the loopback server this test started: a fixed host, no URL
        # built from input.
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=10)
        try:
            data = None if body is None else json.dumps(body).encode()
            conn.request(method, path, body=data, headers={"Content-Type": "application/json"})
            resp = conn.getresponse()
            return resp.status, json.loads(resp.read())
        finally:
            conn.close()

    def post(self, body):
        return self.call("POST", "/analyze", body)

    def test_an_operator_label_is_found_with_character_offsets(self):
        text = "Olá, ação ☀️: crachá B-48213 de Maria Silva."
        status, found = self.post({"text": text})
        self.assertEqual(status, 200)
        by_type = {f["entity_type"]: f for f in found}
        self.assertEqual(set(by_type), {"BADGE_ID", "PERSON"})
        badge = by_type["BADGE_ID"]
        self.assertEqual(text[badge["start"] : badge["end"]], "B-48213")
        self.assertEqual(text[by_type["PERSON"]["start"] : by_type["PERSON"]["end"]], "Maria Silva")
        self.assertIn("employee badge number", self.model.asked[-1])

    def test_entities_narrow_what_the_model_is_asked(self):
        status, found = self.post({"text": "crachá B-48213 de Maria Silva em Curitiba", "entities": ["BADGE_ID", "LOCATION"]})
        self.assertEqual(status, 200)
        self.assertEqual(sorted(f["entity_type"] for f in found), ["BADGE_ID", "LOCATION"])
        self.assertEqual(sorted(self.model.asked[-1]), ["employee badge number", "street address"])
        # An entity type no label reports is refused by name, not answered
        # as "nothing found", and the model is not called.
        calls = len(self.model.asked)
        status, answer = self.post({"text": "Maria Silva", "entities": ["PERSON", "US_SSN"]})
        self.assertEqual(status, 400)
        self.assertIn("US_SSN", answer["error"])
        self.assertNotIn("PERSON,", answer["error"])
        self.assertIn("BADGE_ID", answer["entities"])
        self.assertEqual(len(self.model.asked), calls)
        # An empty list is every entity, as without the field.
        status, found = self.post({"text": "crachá B-48213 de Maria Silva", "entities": []})
        self.assertEqual((status, sorted(f["entity_type"] for f in found)), (200, ["BADGE_ID", "PERSON"]))

    def test_health_lists_the_entity_types(self):
        status, health = self.call("GET", "/health")
        self.assertEqual(status, 200)
        self.assertEqual(health["status"], "ok")
        self.assertIn("BADGE_ID", health["entities"])
        self.assertIn("PERSON", health["entities"])

    def test_malformed_requests_answer_400(self):
        for body in [{"text": 7}, {"nothing": "here"}, ["text"], {"text": "a", "entities": "PERSON"}, {"text": "a", "entities": [1]}, {"text": "a", "score_threshold": "high"}]:
            self.assertEqual(self.post(body)[0], 400, body)


if __name__ == "__main__":
    unittest.main()
