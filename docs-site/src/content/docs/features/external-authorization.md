---
title: "External authorization"
description: "With external_authorization on, the gateway asks a service you run for one decision about every client request it has already admitted. The service can refus..."
---

With `external_authorization` on, the gateway asks a service you run for one decision about every client request it has already admitted. The service can refuse the request; it can never allow one the gateway's own policies refuse. A decision that does not arrive refuses the request too.

It is for teams that already keep authorization rules in a policy server, such as [Open Policy Agent](https://www.openpolicyagent.org/) (OPA), and want the same rules to apply to model, tool and agent traffic. If you do not run one, you do not need this: keys, team policies, organizations, rate limits and budgets already decide who may do what, and [m7gtw has no policy language of its own](/docs/features/conditional-routing/#why-there-is-no-policy-language).

## `external_authorization` flag

| Field | Value |
| --- | --- |
| What it does | Asks the service at `external_authorization.endpoint` for one decision per client request that counts in a key's limits, and refuses the request unless the answer is an explicit allow; an operator control |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | each counted request waits for one HTTP call of at most `timeout` (200 ms by default) before it goes on; a refusal answers `403 external_authorization_denied`, a missing decision `503 external_authorization_unavailable`; the decision is in the request event |
| When off | nothing is asked and nothing is recorded; a request costs one flag read more |
| Requires | `external_authorization.endpoint`: with the flag on and no endpoint the gateway does not start (`external_authorization requires external_authorization.endpoint`) |
| Change it | YAML only, then a restart. The flag and the block are boot trust: neither the console nor the API can turn the check off or point it elsewhere |

```yaml
features:
  external_authorization: true
external_authorization:
  endpoint: https://opa.internal:8181/v1/data/m7gtw/authz/allow
```

## Settings

| Field | Default | Bounds | What it does |
| --- | --- | --- | --- |
| `external_authorization.endpoint` | none; required with the flag | An absolute `https` URL, or `http` to a loopback address (`localhost`, `127.0.0.1`, `::1`); no credentials or fragment | The full URL the decision is asked at, with `POST` |
| `external_authorization.timeout` | `200ms` | `10ms` to `5s` | The longest one decision may take; past it the request is refused |
| `external_authorization.bearer_token_env` | empty | An environment variable name | The variable holding a bearer token sent to the service as `Authorization: Bearer …`; empty sends none |

`http` is accepted only on loopback, for a policy server that runs as a sidecar of the gateway: a decision in clear text across a network could be forged by whoever sits on it. A redirect from the service is never followed.

## What the gateway sends

One `POST` with `Content-Type: application/json`, the request's `X-Request-Id` and `traceparent`, and this body:

```json
{
  "input": {
    "request_id": "req_8f3c…",
    "key_id": "key_web_prod",
    "key_kind": "service_account",
    "principal": "web-backend",
    "team": "team_web",
    "organization": "org_acme",
    "operation": "chat",
    "method": "POST",
    "route": "POST /v1/chat/completions",
    "tags": {"env": "prod"}
  }
}
```

| Member | What it is |
| --- | --- |
| `request_id` | The request's ID, the one in the logs and the request event. It is the `X-Request-Id` the client sent when that was a valid one, so do not decide on it |
| `key_id`, `key_kind`, `principal` | The authenticated key, its kind (`service_account`, for example) and its principal |
| `team`, `organization` | The key's team and that team's organization; empty when there is none |
| `operation` | The gateway's name for the request when it is counted: an inference route's capability (`chat`, `messages`, `responses`, `embeddings`, and so on), or for other routes the family of their scope (`mcp`, `a2a`, `prompts`). It can be empty. To tell one route from another, use `route` |
| `method`, `route` | The HTTP method and the route's pattern (`POST /v1/mcp/servers/{id}/tools/call`), never the path or query the client sent |
| `tags` | The request's admitted [usage tags](/docs/features/usage-tags/); an empty object when there are none |

**The input holds no content.** There is no prompt, message, tool argument, body, header, credential, client address or model answer in it, and nothing else is added. The model alias is not in it either: the decision is taken when the request is admitted, before its body is read, and which models a key may use stays with the key's, the team's and the organization's model lists.

## What the service answers

The answer follows the OPA Data API: status `200` and a JSON object with `result`.

| Answer | Outcome |
| --- | --- |
| `{"result": true}` or `{"result": {"allow": true}}` | The request goes on |
| Any other JSON object: `{"result": false}`, `{"result": {"allow": false}}`, `{}` (an undefined rule), `"true"` as a string, a number, a list | Refused: `403 external_authorization_denied` |
| No decision: a timeout, a failed connection, a redirect, a status other than `200`, a body that is not a JSON object or is larger than 64 KiB | Refused: `503 external_authorization_unavailable` |

Only the boolean `true` allows, under the exact member names `result` and `allow`. The refusal the client gets is the gateway's own fixed text: nothing the service sent is passed on or logged.

## What it can and cannot do

- **It can only narrow.** The service is asked last: after the key was authenticated and the gateway's scopes, team policy, organization ceiling, concurrency caps and rate limits admitted the request. A request the gateway refuses on its own is never sent to the service, and an allow adds nothing: a model outside the key's list stays `403 model_forbidden`.
- **It fails closed.** There is no setting that lets requests through when the service is down. Run the service where the gateway can always reach it, a sidecar being the usual choice, and watch for `external_authorization_unavailable`.
- **A refused request counts.** The request took its concurrency slot and its place in the requests-per-minute counters before it was asked about, like all traffic, so a client that keeps sending refused requests spends its own limits. No budget is reserved and no provider is called.
- **One decision per request.** The calls the gateway makes inside a request with the client's key (a routing embedding, a guardrail's moderation check, the steps of an MCP ingress call or a code-mode program) belong to the request the service already allowed and are not asked again. The service sees the outer route, not the tool a program goes on to call. A realtime session is decided once, when it opens.
- **Which requests are asked about:** the ones that count in a key's limits ([request rate limits](/docs/features/rate-limits/)), a cancellation included. The model list, the MCP server list and a metrics scrape are not counted and not asked about. Console and admin API requests are not client traffic and are not asked about.
- **The flag is an Enterprise flag.** Like every Enterprise feature it is off without a valid licence, and then nothing is asked. If your policy must hold whatever happens to the licence, watch the flag's state as you watch the service.
- **No cache.** Every counted request is one call. Keep the policy cheap and the service close.

## Where the decision is recorded

| Where | What |
| --- | --- |
| [Request event](/docs/features/request-events/) | `external_authorization`: `decision` (`allowed`, `denied` or `unavailable`) and `duration_ms`; omitted when the service was not asked |
| Request log and request event | `error_code` `external_authorization_denied` or `external_authorization_unavailable`, with status 403 or 503 |
| Structured log | `external_authorization_failed` with the class of the failure (no service text) when no decision came |

## Example policy for Open Policy Agent

This policy lets through everything the gateway admitted, except two things: MCP tool calls from teams that are not on a list, and requests tagged as production from a sandbox organization.

```rego
package m7gtw.authz

import rego.v1

default allow := false

allow if not denied

denied if {
	input.route == "POST /v1/mcp/servers/{id}/tools/call"
	not input.team in data.m7gtw.tool_teams
}

denied if {
	input.organization == "org_sandbox"
	input.tags.env == "prod"
}
```

Load the list as data, for example `{"m7gtw": {"tool_teams": ["team_web", "team_platform"]}}`, and point the gateway at the rule:

```yaml
external_authorization:
  endpoint: http://127.0.0.1:8181/v1/data/m7gtw/authz/allow
  timeout: 100ms
```

1. Start OPA beside the gateway: `opa run --server --addr 127.0.0.1:8181 policy.rego data.json`.
2. Ask it what the gateway will ask: `curl -s -X POST http://127.0.0.1:8181/v1/data/m7gtw/authz/allow -d '{"input":{"team":"team_web","route":"POST /v1/chat/completions","tags":{}}}'` answers `{"result":true}`.
3. Set the flag and the block, and restart the gateway.
4. Send a request and read its request event: `"external_authorization":{"decision":"allowed","duration_ms":2}`.

`default allow := false` matters: without it an undefined rule answers `{}`, which the gateway refuses as well, but the policy then says nothing about why.

Any service that answers in this shape works; OPA is the one the example uses.

## Limits

- The latency of every counted request grows by one call to the service. Measure it on your own network before turning the flag on for production traffic.
- The service sees identifiers of keys, teams and organizations. Treat its logs like the gateway's own.
- The policy cannot read the prompt, the model or the arguments, by design. Use [guardrails](/docs/features/guardrails/) for content, model lists for models and [argument conditions](/docs/features/mcp-execution/#argument-conditions) for tool arguments.
