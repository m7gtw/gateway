// MCP code mode example: find a tool, read its schema, then call
// it in a loop and keep only the summary. Send it as the "program" field of
// POST /v1/mcp/code/execute; the body of this file is the body of a
// function, so it ends with return. tools.search, tools.schema and
// tools.call are the only host operations; a refusal is an exception with
// a code (not_found, step_limit, key_refused...).
const [tool] = tools.search("open issues", 1);
if (!tool) return { error: "no issue tool is available to this key" };
const schema = tools.schema(tool.server_id, tool.tool);
const counts = {};
for (const label of ["bug", "security", "docs"]) {
  try {
    const answer = tools.call(tool.server_id, tool.tool, { label });
    counts[label] = JSON.parse(answer.content[0].text).count;
  } catch (e) {
    counts[label] = "unavailable: " + e.code;
  }
}
return { tool: tool.tool, takes: Object.keys(schema.input_schema.properties || {}), counts };
