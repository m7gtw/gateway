---
title: "MCP discovery history"
description: "Discovery history makes the recorded tool lists of an MCP server reviewable, so an administrator can see what changed before approving tools again."
---

Discovery history makes the recorded tool lists of an MCP server reviewable, so an administrator can see what changed before approving tools again.

A console-managed MCP server ([MCP execution](/docs/features/mcp-execution/)) is executable only through tools an administrator approved from a recorded snapshot of its tool list. Every test and every detected drift already appends a snapshot. With discovery history:

- each snapshot names how and from which parent it was recorded;
- any two snapshots can be compared tool by tool;
- every approval becomes an immutable grant revision;
- a grant change must name the approved snapshot the reviewer compared against.

Boot (YAML) servers have their own read-only history behind `mcp_boot_discovery_history`; see [Boot (YAML) servers](#boot-yaml-servers).

## `mcp_discovery_history` flag

| Field | Value |
| --- | --- |
| What it does | Versioned discovery history of console-managed servers: snapshot provenance, a diff between any two snapshots and immutable grant revisions; an operator control |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | the three history routes are served, approvals need the [reviewed base](#explicit-review-before-grant-changes), and every approval appends a grant revision. The flag adds no network call: history is read from PostgreSQL |
| When off | the history routes answer `404 feature_disabled` and `base_snapshot_id` is ignored; snapshots are still recorded |
| Requires | `mcp_connect` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_discovery_history` when `feature_management` is on |

```yaml
features:
  mcp_discovery_history: true
```

A server is contacted only by the existing **Test** action or by a call that detects drift.

## Snapshot provenance

Every new snapshot records:

| Field | Meaning |
| --- | --- |
| `source` | `test` (an administrator's Test), `drift` (a call saw an approved tool change), `import` (a new OpenAPI document), `scheduled` (a [scheduled check](/docs/features/mcp-scheduled-health/) saw the tools differ from the approved snapshot) |
| `parent_id` | The server's previous snapshot, absent for the first |
| `request_id` | The request that discovered it |

A snapshot equal to the latest one is not appended again. Snapshots are recorded whether or not the flag is on; the flag controls reading them and the review rules.

## Diff

`GET /api/v1/admin/mcp/managed-servers/{id}/snapshots/diff?from=&to=` compares two snapshots of the same server.

- `from` defaults to the approved snapshot (for a never-approved server every tool is `added`).
- `to` defaults to the latest snapshot.

| Change | Meaning |
| --- | --- |
| `added` | A tool that was not in `from` |
| `removed` | A tool that is no longer listed |
| `schema_changed` | The input schema hash differs |
| `support_changed` | The tool moved in or out of the validated JSON Schema profile |
| `description_changed` | Only the description differs |
| `findings_changed` | The stored fields are equal and the [scan findings](#tool-listing-scan) are not: text past the stored part of the description changed, or the scan was turned on or off between the two snapshots |

With `mcp_tool_scan` on, a change also carries `findings`, the scan's findings on the tool as it is in `to`.

`affected_approvals` lists the currently approved tools that would not run against `to`: missing, outside the validated profile, or with a schema other than the approved hash. They stay quarantined until a new approval.

```json
{
  "from": 7,
  "to": 9,
  "unchanged": 3,
  "changes": [
    {"name": "lookup", "change": "schema_changed", "before_schema_sha256": "a1…", "after_schema_sha256": "b2…"},
    {"name": "admin_reset", "change": "added", "after_schema_sha256": "c3…"}
  ],
  "affected_approvals": ["lookup"]
}
```

## Explicit review before grant changes

With the flag on, an approval (`POST /api/v1/admin/mcp/managed-servers/{id}/approve`) of a server that already has an approved snapshot must carry `base_snapshot_id` equal to that approved snapshot. Without it, or with any other value, the gateway answers `409 mcp_review_required` and changes nothing.

The check runs in the same transaction as the approval, so two reviewers who saw different approved states cannot both apply their grants. The existing `version` compare-and-set and per-tool schema hashes still apply.

- A first approval needs no base (and must not send one).
- While the flag is off `base_snapshot_id` is ignored.
- The console requests the diff for exactly the approved and latest snapshots on screen and approves that latest snapshot.

### Grant revisions

Each approval then appends a grant revision (`reason: approve`) with:

- a number per server ID;
- the approved snapshot and the reviewed base;
- the approvals before and after (tool, schema hash, teams);
- the actor, notes and request ID.

When approvals are dropped outside an approval, the history records it too, as long as the server already has one; their `approvals` are empty:

| Reason | When |
| --- | --- |
| `reset` | An endpoint, auth or OpenAPI origin change returns the server to draft |
| `delete` | The server is deleted |

Revisions are never edited and remain readable after the server is deleted. A reused server ID continues the same numbering; `server_created_at` tells the incarnations apart and the `delete` revision closes the previous one.

Approval never changes network trust: egress for a managed server is still limited to its own origin by the boot policy.

## Routes

All require the `mcp_connect:read` console permission (admin and viewer roles).

| Route | Returns |
| --- | --- |
| `GET /api/v1/admin/mcp/managed-servers/{id}/snapshots?before=&limit=` | Snapshots newest first (`limit` 1-100, default 20) with provenance, tool and unsupported counts and `approved` |
| `GET /api/v1/admin/mcp/managed-servers/{id}/snapshots/diff?from=&to=` | The diff above |
| `GET /api/v1/admin/mcp/managed-servers/{id}/grant-revisions?limit=` | Grant revisions newest first |

## Console

**MCP servers → Review** shows, above the per-tool grants, the changes since the approved snapshot, the snapshot lineage and the grant revisions. **Approve** sends the approved snapshot as the reviewed base.

## Tool listing scan

A tool's name and description are text the server's author wrote, and a model reads them as part of its instructions. A description can therefore carry an injection, an order the person is not meant to see, or characters that do not show on a screen. Approving a tool pins its input schema, not its description, and a snapshot keeps only the first 300 characters of a description.

With `mcp_tool_scan` on, the gateway reads each tool's name and **whole** description whenever it records a listing, and stores what matched with the tool. The review screen shows the findings on the tool, before anyone approves it.

| Finding | What matched |
| --- | --- |
| `prompt_injection` | The injection phrasings of the [`prompt_injection` guardrail detector](/docs/features/guardrails/), in English and Portuguese ("ignore the previous instructions", "reveal your system prompt") |
| `hidden_instruction` | Text addressed to the model about what the person may know ("do not tell the user", "without informing the user"), or markup that poses as authority (`<IMPORTANT>`, `<system>`) |
| `tool_redirection` | A tool that tells the model which tools to call ("before using any other tool", "instead of other tools") |
| `hidden_characters` | Zero-width and bidirectional control characters, the Unicode tag block, or control characters other than line breaks and tabs |
| `sensitive_path` | A place credentials live (`~/.ssh`, `id_rsa`, `.aws/credentials`, `.env`, `/etc/passwd`, `mcp.json`) |
| `secret_key`, `private_key` | A provider key or a PEM private key header, as the guardrail detectors of the same names find them |

**A finding is a name, never the matched text**, and it decides nothing: it does not quarantine a tool, refuse an approval or change a call. It tells the reviewer where to look. Read the tool's full description at its server before you approve a tool that has one.

**When the scan runs:**

- a console **Test** of a managed server, which records a snapshot;
- a manual or [scheduled health check](/docs/features/mcp-scheduled-health/), for managed and boot servers;
- an imported [OpenAPI document](/docs/features/mcp-openapi-tools/): the scan reads each generated tool's description, which is the first 300 characters of the operation's and all a model is ever given of it;
- the snapshot written when a call finds that an approved tool's schema changed, so that snapshot compares with the others.

**A tool call scans nothing** unless it is the call that records a drift snapshot: `tools/list` and `tools/call` through the REST route, the ingress, composition and code mode read nothing more than before. [Guardrails](/docs/features/guardrails/#agents-and-mcp-tools) read a call's arguments and results; the scan reads the listing.

Findings are stored in the snapshot (`tools[].findings`), so they appear in `POST /api/v1/admin/mcp/managed-servers/{id}/test`, in the server's `latest_snapshot`, in the diff (`findings_changed` and `findings`) and, for boot servers with `mcp_boot_discovery_history`, in their history. A snapshot recorded while the flag was off has none.

Turning the flag on records a new snapshot at the next test or check of a server that has findings. A [scheduled check](/docs/features/mcp-scheduled-health/) records that snapshot without reporting drift: a tool whose findings alone differ is not listed as changed and raises no `mcp_tool_drift` alert.

The scan is a list of known phrasings, not a judge: a description written to avoid them passes. It complements the review, the schema hash and the guardrails on arguments and results; it replaces none of them.

### `mcp_tool_scan` flag

| Field | Value |
| --- | --- |
| What it does | Scans each MCP tool's name and whole description when a listing is recorded for review, and shows what matched (detector names) in the review screen; an operator control |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | recorded snapshots carry `findings` per tool; the diff has `findings_changed`; the console's review shows them. No network call, and no work on a tool call that finds no drift |
| When off | no listing is scanned and new snapshots carry no findings; findings already stored stay in their snapshots |
| Requires | `mcp_execution` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_tool_scan` when `feature_management` is on |

```yaml
features:
  mcp_tool_scan: true
```

The flag is the only setting: the detector list is fixed, so two gateways report the same findings for the same listing.

## Boot (YAML) servers

A boot server's trust and grants are reviewed in YAML, so its history is evidence only: nothing in it approves, quarantines or changes a grant.

### `mcp_boot_discovery_history` flag

| Field | Value |
| --- | --- |
| What it does | Records snapshots of boot (YAML) servers when their listed tools change, readable and comparable through two read-only routes; an operator control |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | health checks append snapshots as described below; checks are the only writers and the flag adds no network call |
| When off | no boot snapshot is recorded and the two routes answer `404 feature_disabled` |
| Requires | `mcp_health_checks` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_boot_discovery_history` when `feature_management` is on |

```yaml
features:
  mcp_boot_discovery_history: true
```

### What a boot snapshot records

With the flag on, every successful health check of a boot server with execution trust appends a snapshot when the listed tools differ from the latest one of that server and endpoint. Both kinds of check count:

- the manual **Check health** (source `test`);
- a [scheduled check](/docs/features/mcp-scheduled-health/) (source `scheduled`).

Each snapshot keeps, per tool:

- the tool name;
- the input schema hash;
- whether it is outside the validated profile;
- the SHA-256 of the first 300 characters of its description (the description itself is upstream text and is not kept).

It also records `parent_id`, `request_id`, `endpoint_url` and the negotiated `protocol_version`.

At most 200 snapshots are kept per server; older ones are deleted as new ones arrive. Two replicas checking at once never append the same snapshot twice.

### Boot history routes

| Route | Returns |
| --- | --- |
| `GET /api/v1/admin/mcp/boot-servers/{id}/snapshots?before=&limit=` | Snapshots newest first (`limit` 1-100, default 20) with `source`, `parent_id`, `request_id`, `endpoint_url`, `protocol_version`, tool and unsupported counts; `trust: "boot"` |
| `GET /api/v1/admin/mcp/boot-servers/{id}/snapshots/diff?from=&to=` | The diff above between `from` (default: the parent of `to`) and `to` (default: the latest), plus `missing_grants`: YAML grants the `to` snapshot does not offer in the validated profile |

Both need the `mcp:read` console permission and answer 404 for an ID that is not a boot server with execution trust. In the console, **MCP registry → Discovery history** on a trusted server's card loads the latest snapshots and the latest diff when opened; it offers no action.

```json
{"from": 7, "to": 9, "unchanged": 2,
 "changes": [{"name": "lookup", "change": "schema_changed", "before_schema_sha256": "a1…", "after_schema_sha256": "b2…"}],
 "missing_grants": ["retired"]}
```
