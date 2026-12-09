---
title: "Credentials redacted in provider errors"
description: "Provider error answers no longer relay a credential-named JSON field or the signature of a signed URL: the gateway replaces the value with [redacted]."
date: 2026-12-04
author: team
category: article
tags: [security, configuration]
docs:
  - title: Provider error redaction
    href: /docs/security/security/#provider-error-redaction
  - title: Credential-named fields and URL signatures
    href: /docs/security/security/#credential-named-fields-and-url-signatures
  - title: Provider error redaction on Data governance
    href: /docs/features/data-governance/#provider-error-redaction
draft: false
---

A provider's error answer sometimes repeats what it was sent: a connection string, a client secret, a signed URL. The gateway already scrubbed every provider error of the connection's own credential and of masked key shapes. The same scrubber now also redacts by field name and by URL parameter, so those values do not reach the caller.

## By field name

A JSON string value whose key contains a credential name becomes `[redacted]`. Keys compare in lowercase letters and digits, so `connectionString`, `connection_string` and `Connection-String` are the same name. An upstream error like this one:

```json
{"error": {"message": "storage unavailable", "connectionString": "AccountName=prod;AccountKey=abc123", "token_count": 3}}
```

reaches the client as:

```json
{"error": {"message": "storage unavailable", "connectionString": "[redacted]", "token_count": 3}}
```

It works at any depth, in event-stream error events, and one level down in JSON the provider quotes inside its message. Numbers, booleans and objects are relayed as they are.

The default list has 28 names, among them `password`, `secret`, `apikey`, `accountkey`, `subscriptionkey`, `connectionstring`, `authorization` and `accesstoken`. None is a bare `key` or `token`, so `token_count`, `token_type`, `cache_key` and `key_id` stay readable.

## By URL parameter

The value of a signature parameter is redacted too, and the rest of the URL stays: `sig` of an Azure SAS URL, `signature`, `X-Amz-Signature`, `X-Amz-Security-Token`, `X-Amz-Credential`, `X-Goog-Signature` and `X-Goog-Credential`, and any parameter whose name contains a listed name.

## The setting

The list is a boot setting. A list in the YAML replaces the default, and an empty list turns the field-name layer off.

```yaml
security:
  provider_errors:
    credential_field_names: [password, apikey, connectionstring]
```

The effective list shows read-only in `GET /config` and on **Data governance → Provider error redaction**.

## What it leaves

Both layers decide from the body alone. A secret under a name the list does not cover is relayed, unless the shape or credential layers catch it. A harmless value under a covered name, such as `"secret_type": "bearer"`, is redacted too. The security page lists [what the two layers leave](https://m7gtw.com/docs/security/security/#what-the-field-and-parameter-layers-leave).

There is no flag: this is part of the scrub that is always on, in both editions.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
