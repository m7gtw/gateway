---
title: "OCR"
description: "The gateway extracts the text of PDFs and images as markdown, page by page, with Mistral OCR (directly or on Azure AI Foundry). POST /v1/ocr follows the Mist..."
---

The gateway extracts the text of PDFs and images as markdown, page by page, with Mistral OCR (directly or on Azure AI Foundry). `POST /v1/ocr` follows the Mistral format.

- The alias declares the `ocr` capability and the key needs `route:ocr`.
- The document arrives as an HTTPS URL, fetched by the provider, or as a data URL. The gateway never fetches the document.

## `ocr` flag

| Field | Value |
| --- | --- |
| What it does | Serves document OCR at `/v1/ocr` (Mistral OCR shape) through models with the `ocr` capability; documents by https or data URL |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | `POST /v1/ocr` is served, with quota and ledger as for other inference |
| When off | `POST /v1/ocr` answers `404 feature_disabled` |
| Requires | nothing else |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/ocr` when `feature_management` is on |

```yaml
features:
  ocr: true
```

## How to enable it

```yaml
providers:
  - id: foundry
    preset: azure_mistral_ocr          # or mistral (api.mistral.ai)
    base_url: https://{resource}.services.ai.azure.com/providers/mistral/azure
models:
  - id: reader
    capabilities: [ocr]
    targets: [{provider: foundry, model: ocr}]   # deployment name
vector_stores:
  ocr_model: reader     # PDFs and images enter vector stores through OCR
```

## Guardrails

The extracted text passes the output guardrails of the alias: `pages[].markdown`, `pages[].images[].image_annotation` and `document_annotation` are masked or blocked like an answer; a finding in a page field the gateway does not know withholds the answer. The document itself is not text and is not inspected. See [routes and fields each stage reads](/docs/features/guardrails/#routes-and-fields-each-stage-reads).

## In vector stores

With `vector_stores.ocr_model`, a PDF or image (up to 20 MiB) attached to a vector store is converted to text by the gateway's own `/v1/ocr`:
- **As the caller:** the key needs `route:ocr` and the OCR alias, and quota and ledger apply.
- **Indexing:** the markdown pages are joined and indexed.
- **Binary upload:** `/v1/files` accepts binary content only for PDFs and images with `purpose` `assistants` or `user_data`.

## See also

- [Vector stores](/docs/features/vector-stores/).
- [Providers](/docs/features/providers/).
