// The app document the upstream serves; the client compares what the gateway returns with it.
export const VIEW_URI = "ui://weather/view.html";
export const VIEW_HTML = `<!doctype html><html><head><meta charset="utf-8"><title>Weather</title></head>
<body><h1 id="t">Weather</h1><script type="module">
// A real app would import App from @modelcontextprotocol/ext-apps; the
// document's content is not what this test checks.
document.getElementById("t").textContent = "Weather app loaded";
</script></body></html>`;
