# Reference detection service

The strict level of `stored_content_redaction` sends each captured record's text to a detection service for names, street addresses and passports, and a `presidio` guardrail can block or mask what such a service finds. This directory builds one: a multilingual GLiNER PII model (`urchade/gliner_multi_pii-v1`, Apache-2.0) on CPU, behind the analyzer contract of Microsoft Presidio.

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

Or use it as the analyzer of a guardrail (`mode: mask` needs `features.guardrail_presidio_mask`):

```yaml
guardrails:
  - id: names
    name: Names and addresses
    mode: mask
    provider:
      type: presidio
      endpoint: http://pii-detector:8080
      entities: [PERSON, LOCATION]
```

- `POST /analyze` takes `{"text": "...", "language": "auto"}` and answers `[{"entity_type", "start", "end", "score"}]`, offsets in characters. An optional `"entities": ["PERSON"]` asks the model only for the labels of those types; a type no label reports answers `400` naming it, so a guardrail that lists it fails its check instead of finding nothing. `GET /health` answers when the model is loaded, with the entity types it reports.
- **Your own entities.** The model takes its labels as words. `PII_LABELS='{"employee badge number": "BADGE_ID"}'` adds a label and the entity type it is reported as; `PII_LABELS_FILE` names a file with the same JSON object; `null` removes a built-in label. A label is 1 to 100 characters, an entity type is upper case, and 1 to 64 labels are kept in all. A wrong entry stops the service at start and names it.
- The image is about 3.7 GB; the service uses about 1.7 GB of memory. On one recent laptop CPU, 7,000 characters took about 3 s. The model and the encoder's tokenizer are downloaded at build time, pinned to a revision, so the container runs with no network.
- It never logs request bodies. Run it in your own network: it receives the clear text.
- Settings (environment): `PII_LABELS`, `PII_LABELS_FILE`, `PII_THRESHOLD` (0.5), `PII_WINDOW_WORDS` (250), `PII_OVERLAP_WORDS` (30), `PII_MAX_BODY_BYTES` (8 MiB), `PORT` (8080).

The full description is in [content capture](https://m7gtw.com/docs/features/content-capture/#the-detection-service) and [guardrails](https://m7gtw.com/docs/features/guardrails/#masking-with-presidio).
