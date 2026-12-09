---
title: "Feature flags and data integrity"
description: "A feature flag changes what the gateway does or unlocks a feature. It never makes the gateway record or show a wrong value. With a flag on or off, the usage,..."
---

A feature flag changes what the gateway does or unlocks a feature. It never makes the gateway record or show a wrong value. With a flag on or off, the usage, cost and budget data the gateway keeps is either correct or marked as unknown: never a zero that stands for "not measured".

A few flags keep that data complete. Their default is the value that keeps it, whatever the edition, and turning one away from it is announced.

## The flags that keep data complete

| Flag | Default | If you change it |
| --- | --- | --- |
| [`usage_analytics`](/docs/features/analytics-experience/#usage_analytics-flag) | On when a PostgreSQL database is configured | Off, served requests leave no usage row: no tokens, cost or request log entry |
| [`usage_valuation`](/docs/features/usage-valuation/#usage_valuation-flag) | On when a database is configured | Off, no request served meanwhile gets a cost |
| [`durable_usage`](/docs/features/durable-usage/#durable_usage-flag) | On when a database is configured | Off, budgets and token limits cannot run, and budget reservations are not recorded |
| [`stream_usage`](/docs/features/stream-usage/#stream_usage-flag) | On | Off, usage a provider reports inside a stream is discarded: tokens and cost stay unknown |
| [`manual_price_catalog`](/docs/features/pricing/#manual_price_catalog-flag) | On | Off, models priced only by your `price_book` get an unknown cost |
| [`budget_limits`](/docs/features/budgets-and-tpm/#budget_limits-flag) | Off | Turned off while budgets are in use, nothing is limited meanwhile; on again, the requests served meanwhile are charged at their measured cost, except any it cannot price, which it logs |

A gateway without a database has nowhere to record usage, so the first three stay off there; that is a supported mode, not a loss.

## What happens when you change one

1. **At start-up and on a change at run time**, the gateway logs `feature_integrity_risk` at warning level, naming the flag and its risk.
2. **In the console**, **Settings & sources → Feature flags** shows the risk under the flag, highlighted while the flag is away from its safe value.
3. **The flag's docs block** carries a "Data integrity" warning with the same risk.

An explicit value in your YAML or from the console always wins: the gateway announces the risk, it does not override your choice.

## Unknown is not zero

When a value cannot be measured, the gateway records it as unknown, and every total says how much it covers:

- The analytics summary reports `token_reports` and `calls`: how many of the calls reported tokens. Both count every call, helper calls and fallback attempts included, so the share never passes 100%.
- The valuation summary reports `coverage`: how many requests have a known, partial or unknown cost, and `known_amount_usd` sums only the known ones.

Read a total together with its coverage before comparing periods.

## How each flag was classified

Every flag of the catalog has a class, set from a test, not from its description:

1. `scripts/flag-integrity-audit.py` runs the gateway binary with the shipped configuration against PostgreSQL and a local upstream that reports known usage.
2. For each flag it changes only that flag (with the flags it requires, or the flags that depend on it), sends the same requests (chat and chat streams with and without usage, Responses and its stream, Messages and its stream through an Anthropic-protocol provider, embeddings, images, speech, transcription, and an MCP tool call in the services profile) and compares what was recorded with the shipped configuration.
3. It runs in three profiles: the shipped configuration, a USD budget on the team, and `services`, which runs for real what the remaining flags need: a local MCP server speaking both protocol revisions (with an MCP tool call through the gateway), an OIDC and JWT issuer, SAML and skill-signing keys, SCIM, and Redis and a Vault dev server in containers.

Every flag of the catalog is exercised; there is no "untested" class.

The classes are:

| Class | Meaning |
| --- | --- |
| `free` | On or off, the same data is recorded for the same traffic, or only labels whose meaning does not change |
| `integrity_on` | Off, data the gateway should record is lost or unknown |
| `integrity_after_use` | Safe off while unused; turned off after use, its records understate what happened meanwhile |

Run it yourself:

```sh
python3 scripts/flag-integrity-audit.py --work /tmp/flag-audit --only stream_usage
python3 scripts/flag-integrity-audit.py --work /tmp/flag-audit-budget --profile budget
python3 scripts/flag-integrity-audit.py --work /tmp/flag-audit-services --profile services --only mcp_execution
```

You should see one line per flag, and `report.json` in the work folder with every difference. It needs Docker and Go.
