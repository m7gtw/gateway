"""A dual-era MCP server built with the official MCP Python SDK (2.x), for
TestMCPUpstreamOfficialSDK2026: the gateway connects to it as a client.

Usage: python -I mcp_sdk_server_2026.py <port>
It serves one tool, lookup(city), on http://127.0.0.1:<port>/mcp with JSON
responses, and answers both 2026-07-28 (stateless) and 2025-11-25.
"""

import sys

from mcp.server.mcpserver import MCPServer

server = MCPServer("sdk-upstream")


@server.tool()
def lookup(city: str) -> str:
    """Return a fixed synthetic result."""
    return "synthetic-sdk-tool-result"


if __name__ == "__main__":
    server.run("streamable-http", host="127.0.0.1", port=int(sys.argv[1]), json_response=True)
