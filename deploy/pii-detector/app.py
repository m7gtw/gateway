"""Reference detection service for the strict level of stored-content
redaction.

It speaks the analyzer contract of Microsoft Presidio, so the gateway can
use it, a Presidio analyzer or any compatible service through
content_capture.redaction.url:

    POST /analyze  {"text": "...", "language": "auto"}
    -> [{"entity_type": "PERSON", "start": 9, "end": 21, "score": 0.93}]

Offsets count characters (Unicode code points), as Presidio does. The model
is urchade/gliner_multi_pii-v1 (Apache-2.0), multilingual, on CPU. GLiNER
reads at most 384 words at a time, so the text is read in overlapping
windows of words; a span the model caps at 12 words (a long street
address) is still found in pieces.
"""

import json
import os
import re
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from gliner import GLiNER

MODEL = os.environ.get("PII_MODEL", "/models/gliner_multi_pii-v1")
THRESHOLD = float(os.environ.get("PII_THRESHOLD", "0.5"))
WINDOW_WORDS = int(os.environ.get("PII_WINDOW_WORDS", "250"))
OVERLAP_WORDS = int(os.environ.get("PII_OVERLAP_WORDS", "30"))
MAX_BODY = int(os.environ.get("PII_MAX_BODY_BYTES", str(8 << 20)))
PORT = int(os.environ.get("PORT", "8080"))

# The labels asked of the model and the entity types they are reported as.
LABELS = {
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

model = GLiNER.from_pretrained(MODEL, local_files_only=True)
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


def analyze(text, threshold):
    found = {}
    for start, end in windows(text):
        with model_lock:
            spans = model.predict_entities(text[start:end], list(LABELS), threshold=threshold)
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
            self._send(200, {"status": "ok", "model": os.path.basename(MODEL)})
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
        except (ValueError, KeyError, TypeError):
            self._send(400, {"error": "send {\"text\": \"...\"}"})
            return
        self._send(200, analyze(text, threshold))

    def log_message(self, fmt, *args):
        # Never log request bodies: they hold the personal data.
        pass


if __name__ == "__main__":
    ThreadingHTTPServer(("0.0.0.0", PORT), Handler).serve_forever()
