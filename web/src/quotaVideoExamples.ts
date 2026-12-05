import type { Endpoint } from "./endpointCatalog";
const quote = (v: string) => `'${v.replaceAll("'", "'\\''")}'`;
export function quotaVideoExampleFor(
  endpoint: Endpoint,
  origin: string,
): string {
  let path = endpoint.path;
  let prepare = `set -eu
BASE_URL=${quote(origin)}
: "\${GATEWAY_API_KEY:?Set GATEWAY_API_KEY with route:video and the permitted video model}"`;
  let body = "",
    header = "";
  if (path === "/v1/videos/generations") {
    prepare += `\n: "\${GATEWAY_VIDEO_MODEL:?Set an enabled Runway video alias}"\n: "\${VIDEO_IDEMPOTENCY_KEY:?Set a stable unique URL-safe key of 16–128 characters for this intent}"`;
    header = ' -H "Idempotency-Key: $VIDEO_IDEMPOTENCY_KEY"';
    body = `jq -n --arg model "$GATEWAY_VIDEO_MODEL" '{model:$model,promptText:"A city at dusk",ratio:"1280:720",duration:5}'`;
  } else if (path.includes("{id}")) {
    prepare += `\n: "\${GATEWAY_VIDEO_JOB_ID:?Set the gateway job ID belonging to this inference key}"\nVIDEO_JOB_ID=$(printf '%s' "$GATEWAY_VIDEO_JOB_ID" | jq -sRr @uri)`;
    path = path.replace("{id}", "$VIDEO_JOB_ID");
    if (endpoint.method !== "GET") {
      prepare += `\n# Read current ownership-authorized metadata; refresh never resubmits generation.\nVIDEO_VERSION=$(curl --fail-with-body -sS -H "Authorization: Bearer $GATEWAY_API_KEY" "$BASE_URL/v1/video-jobs/$VIDEO_JOB_ID" | jq -er .version)`;
      body = `jq -n --argjson version "$VIDEO_VERSION" '{version:$version}'`;
    }
  }
  const command = `curl --fail-with-body -sS -X ${endpoint.method} -H "Authorization: Bearer $GATEWAY_API_KEY"${header}${body ? " -H 'Content-Type: application/json' --data-binary @-" : ""} "$BASE_URL${path}"`;
  return `${prepare}\n${body ? body + " | " : ""}${command}`;
}
