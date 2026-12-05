// JavaScript guardrail example, the same rules as the Go,
// AssemblyScript and Rust examples: deny a request that mentions a forbidden
// project code name and redact strings that look like internal ticket
// references (TCK- followed by 3 to 8 digits).
//
// The gateway calls guardrail(request) once per check, in a fresh
// JavaScript instance. request is {hook, stage, texts, model, team_id}; the
// function returns a verdict object synchronously:
//   {action: "allow"}
//   {action: "deny", reason: "label"}
//   {action: "redact", texts: [one replacement per text], reason: "label"}
// Sign this file and manifest.json with extsign and upload it with
// "source" instead of "module_base64".

const TICKET = /\bTCK-[0-9]{3,8}\b/g;

function guardrail(request) {
  const redacted = [];
  let changed = false;
  for (const text of request.texts) {
    if (text.toLowerCase().includes("project bluebird")) {
      return { action: "deny", reason: "codename" };
    }
    const next = text.replace(TICKET, "[TICKET]");
    changed = changed || next !== text;
    redacted.push(next);
  }
  if (changed) {
    return { action: "redact", texts: redacted, reason: "ticket_reference" };
  }
  return { action: "allow" };
}
