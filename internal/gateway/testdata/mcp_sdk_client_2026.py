"""Interoperability probe for MCP revision 2026-07-28 with the official MCP
Python SDK (the 2.x line, which negotiates 2026-07-28).

Usage: python -I mcp_sdk_client_2026.py <endpoint URL> <mode> <tool name>...
<mode> is the SDK connect mode: auto (probe server/discover, fall back to
initialize for a legacy server), legacy or 2026-07-28. The gateway key is
read from MCP_TEST_KEY. The last output line is a JSON report; nothing secret
is printed. Used by TestMCPIngressOfficialSDK2026 when
GATEWAY_MCP_SDK_PYTHON_2026 is set.
"""

import asyncio
import importlib.metadata
import json
import os
import sys

import httpx2
from mcp import Client
from mcp.client.streamable_http import streamable_http_client
from mcp.shared.exceptions import MCPError


async def main(url: str, mode: str, tools: list[str]) -> dict:
    headers = {"Authorization": "Bearer " + os.environ["MCP_TEST_KEY"]}
    report: dict = {"sdk": importlib.metadata.version("mcp"), "mode": mode}
    async with httpx2.AsyncClient(headers=headers, timeout=30) as http:
        transport = streamable_http_client(url, http_client=http)
        async with Client(transport, mode=mode, cache=None) as client:
            report["protocol_version"] = client.protocol_version
            listed = await client.list_tools()
            report["tools"] = sorted(t.name for t in listed.tools)
            calls = {}
            for name in tools:
                result = await client.call_tool(name, {"city": "Lisbon"})
                calls[name] = result.content[0].text if result.content else ""
            report["calls"] = calls
            try:
                await client.call_tool("not-a-granted-tool", {})
                report["unknown_tool_error"] = ""
            except MCPError as e:
                report["unknown_tool_error"] = str(e.code)
    return report


if __name__ == "__main__":
    print(json.dumps(asyncio.run(main(sys.argv[1], sys.argv[2], sys.argv[3:]))))
