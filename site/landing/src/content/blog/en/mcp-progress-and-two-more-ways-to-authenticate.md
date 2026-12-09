---
title: "MCP progress, and two more ways to authenticate"
description: "Relay an MCP server's progress notifications to the caller, and reach MCP servers behind OAuth client credentials or AWS IAM, each behind its own flag."
date: 2026-12-04
author: team
category: article
tags: [mcp, configuration, feature-flags]
docs:
  - title: Progress notifications
    href: /docs/features/mcp-ingress/#progress-notifications
  - title: OAuth client credentials
    href: /docs/features/mcp-execution/#oauth-client-credentials
  - title: AWS SigV4
    href: /docs/features/mcp-execution/#aws-sigv4
  - title: MCP composition
    href: /docs/features/mcp-composition/
draft: false
---

Three additions to the gateway's MCP support, each behind its own flag: a long tool call can report progress to the caller, and the gateway can reach MCP servers that expect an OAuth client credentials token or an AWS IAM signature.

## Progress notifications

Put a `progressToken` in the call's `_meta` and accept `text/event-stream`:

```json
{"jsonrpc": "2.0", "id": 2, "method": "tools/call",
 "params": {"name": "export", "arguments": {}, "_meta": {"progressToken": "job-7"}}}
```

With `mcp_progress_relay` on, the gateway asks the upstream server for progress under a token of its own and relays each `notifications/progress` under your token, before the result. The answer is an event stream with one `message` event per notification and a last one holding the JSON-RPC response.

The server never sees your token. At most 256 notifications are relayed per call, with messages cut to 1,024 characters. If no notification arrives, the answer stays one `application/json` message. The same applies on the MCP ingress and on `/v1/mcp`.

## OAuth client credentials

For an MCP server whose authorization server issues tokens to services. The gateway gets one token for the server and uses it for every caller its grants admit; the tool grants still decide who may call what.

```yaml
features:
  mcp_execution: true
  mcp_client_credentials: true
mcp_execution:
  allowed_origins: [https://mcp.example.com, https://auth.example.com]
  servers:
    - id: knowledge
      endpoint_url: https://mcp.example.com/mcp
      auth: client_credentials
      client_credentials:
        token_endpoint: https://auth.example.com/oauth/token
        client_id: m7gtw
        client_secret_env: MCP_KNOWLEDGE_CLIENT_SECRET
        scopes: [tools.read, tools.call]
```

The token is cached per server and replica and renewed one minute before it expires. Concurrent calls share one token request. After a `400`, `401` or `403` from the token endpoint, the gateway waits 30 seconds before asking again, doubling up to 10 minutes, so a wrong secret does not hammer the authorization server.

## AWS SigV4

For an MCP server behind AWS IAM, such as Amazon Bedrock AgentCore Gateway. The gateway signs every request with its own AWS identity, so no bearer token exists.

```yaml
features:
  mcp_execution: true
  mcp_aws_sigv4: true
mcp_execution:
  allowed_origins: [https://example-gateway.gateway.bedrock-agentcore.us-east-1.amazonaws.com]
  servers:
    - id: agentcore
      endpoint_url: https://example-gateway.gateway.bedrock-agentcore.us-east-1.amazonaws.com/mcp
      auth: aws_sigv4
      aws_sigv4:
        region: us-east-1
```

The server's origin goes in `mcp_execution.allowed_origins`, as for any MCP server. Credentials come from the environment, IRSA, EKS Pod Identity or ECS, an EC2 role or the AWS CLI. The gateway does not call `AssumeRole` itself: give it the role through IRSA or Pod Identity.

The three flags are off by default and in the Community edition. `mcp_progress_relay` requires `mcp_ingress`; `mcp_client_credentials` and `mcp_aws_sigv4` require `mcp_execution`.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
