// Shared shell fragments for the endpoint explorer's session-authenticated
// recipes. Callers provide the token variable and manage their temporary files.
export function consoleLogin(
  token = "GATEWAY_ADMIN_TOKEN",
  jqOption: "-r" | "-er" = "-er",
): string {
  return `CSRF_TOKEN=$(printf '%s' "$${token}" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq ${jqOption} .csrf_token)`;
}

export const consoleWriteHeaders = `-b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json'`;

// Static examples substitute the real console origin when displayed.
export const endpointExampleOrigin = "https://endpoint-catalog.invalid";
export const shellQuote = (value: string) =>
  `'${value.replaceAll("'", "'\\''")}'`;
