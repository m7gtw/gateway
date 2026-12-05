"""Interoperability probe for the MCP ingress with the official MCP Python SDK.

Usage: python -I mcp_sdk_client.py <endpoint URL> <tool name> [<tool name> ...]
The gateway key is read from MCP_TEST_KEY. The last output line is a JSON
report; nothing secret is printed. Used by TestMCPIngressOfficialPythonSDK and
TestMCPComposedOfficialPythonSDK when GATEWAY_MCP_SDK_PYTHON is set.
"""

import asyncio
import importlib.metadata
import json
import os
import sys

from mcp import ClientSession
from mcp.client.streamable_http import streamablehttp_client
from mcp.shared.exceptions import McpError


async def main(url: str, tools: list[str]) -> dict:
    headers = {"Authorization": "Bearer " + os.environ["MCP_TEST_KEY"]}
    report: dict = {"sdk": importlib.metadata.version("mcp")}
    async with streamablehttp_client(url, headers=headers) as (read, write, _):
        async with ClientSession(read, write) as session:
            init = await session.initialize()
            report["protocol_version"] = init.protocolVersion
            report["server"] = init.serverInfo.name
            report["capabilities"] = sorted(k for k, v in init.capabilities.model_dump().items() if v is not None)
            listed = await session.list_tools()
            report["tools"] = sorted(t.name for t in listed.tools)
            calls = {}
            for name in tools:
                result = await session.call_tool(name, {"city": "Lisbon"})
                calls[name] = {"is_error": result.isError, "text": result.content[0].text if result.content else ""}
            report["calls"] = calls
            report["call_text"] = calls[tools[0]]["text"] if tools else ""
            await session.send_ping()
            try:
                await session.call_tool("not-a-granted-tool", {})
                report["unknown_tool_error"] = ""
            except McpError as e:
                report["unknown_tool_error"] = str(e.error.code)
            try:
                await session.list_resources()
                report["resources_error"] = ""
            except McpError as e:
                report["resources_error"] = str(e.error.code)
    return report


if __name__ == "__main__":
    print(json.dumps(asyncio.run(main(sys.argv[1], sys.argv[2:]))))
