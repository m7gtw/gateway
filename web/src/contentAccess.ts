// The content ladder: what a person reads of captured content
// follows the content permissions of their role. The server decides every
// read; these labels only say, in the console, what each permission is.
export const contentPermissionLabels: Record<string, string> = {
  "content_structure:read":
    "Content: structure (record metadata and span shape, no text)",
  "content_sent:read":
    "Content: sent view (the request after guardrails and the answer, as text)",
  "content_reasoning:read": "Content: reasoning (the model's reasoning part)",
  "content_media:read": "Content: media (captured images and audio)",
  "content_received:read":
    "Content: received view (the request as the client sent it)",
  // Evaluators: the team's evaluator actions.
  "evaluators:publish":
    "Evaluators: publish, pause, backfill and run evaluators of the team on chosen traffic",
  "evaluators:test":
    "Evaluators: test an evaluator on real traffic from the editor",
};

export const contentPermissionShort: Record<string, string> = {
  "content_structure:read": "Structure",
  "content_sent:read": "Sent view",
  "content_reasoning:read": "Reasoning",
  "content_media:read": "Media",
  "content_received:read": "Received view",
};

export const contentRoleLabels: Record<string, string> = {
  admin: "Administrator",
  org_admin: "Organization admin",
  team_admin: "Team administrator",
  operator: "Operator",
  team_viewer: "Team viewer",
  user: "User",
  viewer: "Viewer",
};

export const contentLevelLabels: Record<string, string> = {
  received: "the whole record, received view included",
  sent: "the sent view, reasoning and media",
  text: "the sent view as text",
  structure: "metadata only",
  none: "nothing",
};

export type LadderRung = {
  role: string;
  scope: string;
  permissions: string[];
};
