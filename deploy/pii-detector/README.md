# Reference detection service (stored-content redaction)

The strict level of `stored_content_redaction` sends each captured record's text to a detection service for names, street addresses and passports. This directory builds one: a multilingual GLiNER PII model (`urchade/gliner_multi_pii-v1`, Apache-2.0) on CPU, behind the analyzer contract of Microsoft Presidio.

```bash
docker build -t pii-detector:0.1.0 deploy/pii-detector
docker run -d --name pii-detector -p 8080:8080 pii-detector:0.1.0
```

Then point the gateway at it:

```yaml
content_capture:
  redaction:
    url: http://pii-detector:8080/analyze
```

- `POST /analyze` takes `{"text": "...", "language": "auto"}` and answers `[{"entity_type", "start", "end", "score"}]`, offsets in characters. `GET /health` answers when the model is loaded.
- The image is about 3.7 GB; the service uses about 1.7 GB of memory. On one recent laptop CPU, 7,000 characters took about 3 s. The model and the encoder's tokenizer are downloaded at build time, pinned to a revision, so the container runs with no network.
- It never logs request bodies. Run it in your own network: it receives the clear text.
- Settings (environment): `PII_THRESHOLD` (0.5), `PII_WINDOW_WORDS` (250), `PII_OVERLAP_WORDS` (30), `PII_MAX_BODY_BYTES` (8 MiB), `PORT` (8080).

The full description is in [content capture](https://m7gtw.com/docs/features/content-capture/#the-detection-service).
