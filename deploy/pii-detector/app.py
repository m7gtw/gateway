"""Reference detection service for the strict level of stored-content
redaction and for presidio guardrails.

It speaks the analyzer contract of Microsoft Presidio, so the gateway can
use it, a Presidio analyzer or any compatible service through
content_capture.redaction.url or a guardrail's provider.endpoint:

    POST /analyze  {"text": "...", "language": "auto", "entities": ["PERSON"]}
    -> [{"entity_type": "PERSON", "start": 9, "end": 21, "score": 0.93}]

entities is optional: when sent and not empty, only those entity types are
looked for, and a type no label reports is refused with 400.

Offsets count characters (Unicode code points), as Presidio does. The model
is urchade/gliner_multi_pii-v1 (Apache-2.0), multilingual, on CPU. GLiNER
reads at most 384 words at a time, so the text is read in overlapping
windows of words; a span the model caps at 12 words (a long street
address) is still found in pieces.
"""

import json
import os
import re
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

MODEL = os.environ.get("PII_MODEL", "/models/gliner_multi_pii-v1")
THRESHOLD = float(os.environ.get("PII_THRESHOLD", "0.5"))
WINDOW_WORDS = int(os.environ.get("PII_WINDOW_WORDS", "250"))
OVERLAP_WORDS = int(os.environ.get("PII_OVERLAP_WORDS", "30"))
MAX_BODY = int(os.environ.get("PII_MAX_BODY_BYTES", str(8 << 20)))
PORT = int(os.environ.get("PORT", "8080"))

# The labels asked of the model and the entity types they are reported as.
# The model takes its labels as words at run time, so an operator adds an
# entity by describing it: PII_LABELS (a JSON object) or PII_LABELS_FILE (a
# file holding one) maps each description to the entity type it is reported
# as, on top of the ones below; null removes one of them.
DEFAULT_LABELS = {
    "person": "PERSON",
    "street address": "LOCATION",
    "passport number": "PASSPORT",
    "national id number": "ID_NUMBER",
    "tax identification number": "ID_NUMBER",
    "health insurance number": "ID_NUMBER",
    "driver's license number": "ID_NUMBER",
    "phone number": "PHONE_NUMBER",
    "email": "EMAIL_ADDRESS",
    "credit card number": "CREDIT_CARD",
    "iban": "IBAN_CODE",
    "cpf": "BR_CPF",
    "cnpj": "BR_CNPJ",
}

MAX_LABELS = 64
MAX_LABEL_CHARS = 100
ENTITY = re.compile(r"[A-Z][A-Z0-9_]{1,39}")  # what a presidio guardrail accepts in provider.entities


def merge_labels(base, extra, source):
    """Returns base with the operator's labels applied; raises ValueError
    naming the source and the entry that is wrong."""
    if not isinstance(extra, dict):
        raise ValueError(f"{source} must be a JSON object of label to entity type")
    out = dict(base)
    for label, entity in extra.items():
        name = label.strip()
        if not name or len(name) > MAX_LABEL_CHARS or name != label:
            raise ValueError(f"{source}: label {label!r} must be 1-{MAX_LABEL_CHARS} characters without surrounding spaces")
        if entity is None:
            out.pop(label, None)
        elif not isinstance(entity, str) or not ENTITY.fullmatch(entity):
            raise ValueError(f"{source}: label {label!r} needs an upper-case entity type such as BADGE_ID, or null to remove it")
        else:
            out[label] = entity
    if not out or len(out) > MAX_LABELS:
        raise ValueError(f"{source}: 1-{MAX_LABELS} labels in all, got {len(out)}")
    return out


def configured_labels(environ):
    """The labels of this process: the defaults, then PII_LABELS_FILE, then
    PII_LABELS."""
    labels = dict(DEFAULT_LABELS)
    path = environ.get("PII_LABELS_FILE", "")
    if path:
        try:
            with open(path, encoding="utf-8") as f:
                extra = json.load(f)
        except (OSError, ValueError) as err:
            raise ValueError(f"PII_LABELS_FILE: {err}") from None
        labels = merge_labels(labels, extra, "PII_LABELS_FILE")
    raw = environ.get("PII_LABELS", "")
    if raw:
        try:
            extra = json.loads(raw)
        except ValueError as err:
            raise ValueError(f"PII_LABELS: {err}") from None
        labels = merge_labels(labels, extra, "PII_LABELS")
    return labels


LABELS = dict(DEFAULT_LABELS)
model = None
model_lock = threading.Lock()  # the model is not safe to call concurrently
WORD = re.compile(r"\S+")


def windows(text):
    """Yields (start, end) character ranges of overlapping word windows."""
    words = [m.span() for m in WORD.finditer(text)]
    if not words:
        return
    step = max(1, WINDOW_WORDS - OVERLAP_WORDS)
    i = 0
    while True:
        chunk = words[i : i + WINDOW_WORDS]
        yield chunk[0][0], chunk[-1][1]
        if i + WINDOW_WORDS >= len(words):
            return
        i += step


def analyze(text, threshold, entities=None):
    """Findings in text. entities, when given and not empty, keeps the
    labels of those entity types only, so the model is asked for nothing
    else; do_POST refused the types no label reports."""
    asked = [label for label, entity in LABELS.items() if not entities or entity in entities]
    found = {}
    for start, end in windows(text):
        with model_lock:
            spans = model.predict_entities(text[start:end], asked, threshold=threshold)
        for s in spans:
            entity = LABELS.get(s["label"])
            if entity is None:
                continue
            key = (start + s["start"], start + s["end"], entity)
            found[key] = max(found.get(key, 0.0), float(s["score"]))
    return [
        {"entity_type": e, "start": a, "end": b, "score": round(score, 4)}
        for (a, b, e), score in sorted(found.items())
    ]


class Handler(BaseHTTPRequestHandler):
    def _send(self, status, body):
        raw = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):
        if self.path == "/health":
            self._send(200, {"status": "ok", "model": os.path.basename(MODEL), "entities": sorted(set(LABELS.values()))})
        else:
            self._send(404, {"error": "not found"})

    def do_POST(self):
        if self.path != "/analyze":
            self._send(404, {"error": "not found"})
            return
        length = int(self.headers.get("Content-Length") or 0)
        if length <= 0 or length > MAX_BODY:
            self._send(413, {"error": "body missing or too large"})
            return
        try:
            req = json.loads(self.rfile.read(length))
            text = req["text"]
            if not isinstance(text, str):
                raise ValueError
            threshold = float(req.get("score_threshold", THRESHOLD))
            entities = req.get("entities")
            if entities is not None and not (isinstance(entities, list) and all(isinstance(e, str) for e in entities)):
                raise ValueError
        except (ValueError, KeyError, TypeError, AttributeError):
            self._send(400, {"error": "send {\"text\": \"...\"}, with entities as a list of entity types when present"})
            return
        # An entity type no label reports would be looked for by nobody: the
        # caller is told, instead of an answer that reads as "nothing found".
        unknown = sorted(set(entities or []) - set(LABELS.values()))
        if unknown:
            self._send(400, {"error": "no label reports " + ", ".join(unknown) + "; add one with PII_LABELS", "entities": sorted(set(LABELS.values()))})
            return
        self._send(200, analyze(text, threshold, set(entities or [])))

    def log_message(self, fmt, *args):
        # Never log request bodies: they hold the personal data.
        pass


def main():
    global LABELS, model
    try:
        LABELS = configured_labels(os.environ)
    except ValueError as err:
        # A label the operator wrote wrong stops the service at start, with
        # the entry named, instead of silently detecting less.
        sys.exit(f"pii-detector: {err}")
    from gliner import GLiNER  # imported here so the labels are checked before the model loads

    model = GLiNER.from_pretrained(MODEL, local_files_only=True)
    ThreadingHTTPServer(("0.0.0.0", PORT), Handler).serve_forever()


if __name__ == "__main__":
    main()
