import { PlaygroundError } from "./playgroundProtocol.ts";

// How a Playground request authenticates. A typed gateway
// key goes to the bearer route itself, without cookies, and its traffic is
// the application's (origin app). The console session sends the request
// to /api/admin/playground/<route> with the session cookie, the CSRF token
// and the team it runs as; the gateway builds the caller from the session
// and labels the request playground. The session stands in the key field
// as an in-memory marker that no typed key can produce (it starts with a
// control character the key field never keeps).

const sessionMarker = "\u0001console-session\u0001";

// Routes the session route serves; every other Playground feature keeps
// the typed key.
const sessionRoutes = new Set([
  "/v1/chat/completions",
  "/v1/responses",
  "/v1/messages",
  "/v1/embeddings",
  "/v1/images/generations",
  "/v1/images/edits",
  "/v1beta/interactions",
  "/v1/audio/speech",
  "/v1/audio/transcriptions",
  "/v1/decisions",
  "/v1beta/decisions",
  "/v1/systemone",
  "/v1/moderations",
  "/v1/rerank",
  "/v1/videos/generations",
]);

export function sessionCredential(team: string, csrf: string): string {
  return `${sessionMarker}${team}\u0001${csrf}`;
}

function sessionParts(key: string): { team: string; csrf: string } | null {
  if (!key.startsWith(sessionMarker)) return null;
  const [team, csrf] = key.slice(sessionMarker.length).split("\u0001", 2);
  return team && csrf ? { team, csrf } : null;
}

export function isSessionCredential(key: string): boolean {
  return sessionParts(key) !== null;
}

export function sessionRouteAvailable(path: string): boolean {
  return (
    sessionRoutes.has(path) ||
    /^\/a2a\/[a-z0-9_-]+(?:\/\.well-known\/agent-card\.json)?$/.test(path) ||
    /^\/v1beta\/interactions\/[\w.-]+(?:\/cancel)?$/.test(path) ||
    /^\/v1\/mcp\/servers\/[\w.-]+\/tools(?:\/call)?$/.test(path) ||
    /^\/v1\/video-jobs\/[a-f0-9]{32}\/refresh$/.test(path)
  );
}

// inferenceTarget is where and how one Playground request goes.
export function inferenceTarget(
  path: string,
  key: string,
): {
  url: string;
  credentials: RequestCredentials;
  headers: Record<string, string>;
} {
  const session = sessionParts(key);
  if (!session)
    return {
      url: path,
      credentials: "omit",
      headers: { Authorization: `Bearer ${key}` },
    };
  if (!sessionRouteAvailable(path))
    throw new PlaygroundError(
      "This feature needs a typed gateway key: open More and choose Test with a specific key.",
    );
  return {
    url: "/api/v1/admin/playground" + path,
    credentials: "same-origin",
    headers: {
      "X-CSRF-Token": session.csrf,
      "X-Gateway-Playground-Team": session.team,
    },
  };
}
