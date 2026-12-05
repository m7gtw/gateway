export function skillFixture({ scoped = false } = {}) {
  const skill = {
    id: "review-request",
    team: "team_owner",
    name: "Request review and release readiness",
    description:
      "Reusable instructions with an explicit publication lifecycle.",
    disabled: false,
    published: false,
    allowed_teams: ["team_reader"],
    files: [
      {
        path: "SKILL.md",
        content:
          '# Request review\n\nReview authorization, request correlation and failure recovery.\n\n<img src="https://synthetic.invalid/image" onerror="alert(1)">\n\nThis is stored text, never executable content.',
      },
      {
        path: "references/checklist.md",
        content:
          "# Checklist\n\n- Verify scope isolation.\n- Inspect the request journey.\n",
      },
    ],
    provenance: {
      source_url: "https://example.org/synthetic/skills",
      immutable_ref: "a".repeat(40),
    },
  };
  const entry = {
    id: skill.id,
    team: skill.team,
    name: skill.name,
    description: skill.description,
    version: scoped ? 0 : 4,
    current_revision: scoped ? 1 : 2,
    published_revision: 1,
    revision_count: scoped ? 1 : 2,
    source: "console",
    disabled: false,
    deleted: false,
    base_fingerprint: "a".repeat(64),
    current_base_fingerprint: "b".repeat(64),
    base_changed: false,
    owner_active: true,
    references_active: true,
    content_hash: "c".repeat(64),
  };
  const revision = {
    revision: 1,
    content_hash: "c".repeat(64),
    files_sha256: "d".repeat(64),
    source: "console",
    created_at: "2026-10-24T12:00:00Z",
  };
  return {
    skill,
    entry,
    detail: {
      entry,
      skill,
      files_sha256: "d".repeat(64),
      ...(!scoped ? { declared_base: { ...skill, published: true } } : {}),
    },
    history: {
      entry,
      items: scoped ? [revision] : [{ ...revision, revision: 2 }, revision],
    },
    version: { ...revision, skill },
    page: { items: [entry], total: 1, limit: 50, offset: 0, truncated: false },
  };
}
