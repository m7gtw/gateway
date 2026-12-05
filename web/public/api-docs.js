// Swagger UI for /openapi.yaml. Writes to /api/v1/admin need the console
// session's CSRF token; it is read from the session endpoint, never stored.
(function () {
  let csrf;
  async function token() {
    if (csrf === undefined) {
      try {
        const r = await fetch("/api/v1/admin/session", { credentials: "same-origin" });
        csrf = r.ok ? (await r.json()).csrf_token || "" : "";
      } catch {
        csrf = "";
      }
    }
    return csrf;
  }
  window.ui = window.SwaggerUIBundle({
    url: "/openapi.yaml",
    dom_id: "#swagger",
    deepLinking: true,
    docExpansion: "list",
    filter: true,
    displayRequestDuration: true,
    persistAuthorization: false,
    validatorUrl: null,
    requestInterceptor: async (req) => {
      const admin = new URL(req.url, location.href).pathname.startsWith("/api/v1/admin/");
      if (admin && req.method && req.method.toUpperCase() !== "GET") {
        const value = await token();
        if (value) req.headers["X-CSRF-Token"] = value;
      }
      return req;
    },
  });
})();
