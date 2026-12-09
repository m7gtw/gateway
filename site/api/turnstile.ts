// Server-side Turnstile check: every question and every message needs
// a fresh token, verified with the secret, for the expected action and one
// of the site's own hosts. Cloudflare's documented test secrets are accepted
// only on a local run.

const VERIFY = "https://challenges.cloudflare.com/turnstile/v0/siteverify";
const TEST_SECRET = "1x0000000000000000000000000000000AA";

export async function verifyTurnstile(
  secret: string | undefined,
  token: string,
  action: "ask" | "contact",
  ip: string | null,
  hostOk: (host: string) => boolean,
  local: boolean,
  fetcher: typeof fetch = fetch,
): Promise<boolean> {
  if (!secret || !token || token.length > 2048) return false;
  if (secret === TEST_SECRET && !local) return false;
  const form = new FormData();
  form.append("secret", secret);
  form.append("response", token);
  if (ip) form.append("remoteip", ip);
  try {
    const res = await fetcher(VERIFY, { method: "POST", body: form });
    if (!res.ok) return false;
    const data = (await res.json()) as { success?: boolean; action?: string; hostname?: string };
    if (data.success !== true) return false;
    // The test secret answers with a fixed hostname and no action.
    if (secret === TEST_SECRET) return true;
    return data.action === action && typeof data.hostname === "string" && hostOk(data.hostname);
  } catch {
    return false;
  }
}
