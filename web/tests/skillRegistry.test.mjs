import test from "node:test";
import assert from "node:assert/strict";
import {
  newSkill,
  skillError,
  skillGuard,
  validSkillDetail,
  validSkillPage,
  validSkillVersion,
} from "../src/skillRegistry.ts";
const skill = () => ({
  ...newSkill(),
  id: "review-request",
  team: "team_owner",
  name: "Review requests",
  allowed_teams: ["team_reader"],
});
const entry = () => ({
  id: "review-request",
  team: "team_owner",
  name: "Review requests",
  description: "",
  version: 3,
  current_revision: 2,
  published_revision: 1,
  revision_count: 2,
  source: "console",
  disabled: false,
  deleted: false,
  base_fingerprint: "a".repeat(64),
  current_base_fingerprint: "b".repeat(64),
  base_changed: false,
  references_active: true,
  owner_active: true,
  content_hash: "c".repeat(64),
});
const detail = () => ({
  entry: entry(),
  skill: skill(),
  files_sha256: "d".repeat(64),
});
test("skill edits capture the reviewed current YAML fingerprint and never silently publish", () => {
  const value = skill();
  assert.equal(value.published, false);
  assert.deepEqual(skillGuard(entry()), {
    version: 3,
    base_fingerprint: "b".repeat(64),
  });
});
test("skill bundles require safe bounded text and explicit entrypoint", () => {
  assert.equal(skillError(skill()), "");
  for (const mutate of [
    (v) => (v.files[0].path = "../SKILL.md"),
    (v) => (v.files[0].path = "scripts/run.sh"),
    (v) => v.files.push({ ...v.files[0] }),
    (v) => (v.files[0].content = "é".repeat(8193)),
    (v) => (v.files[0].content = "\u0000"),
    (v) => (v.files[0].content = "\ud800"),
    (v) => v.allowed_teams.push("team_reader"),
    (v) =>
      (v.provenance = {
        source_url: "http://example.org",
        immutable_ref: "a".repeat(40),
      }),
    (v) =>
      (v.provenance = {
        source_url: "https://user:password@example.org",
        immutable_ref: "a".repeat(40),
      }),
  ]) {
    const bad = skill();
    mutate(bad);
    assert.notEqual(skillError(bad), "");
  }
});
test("scoped skill detail requires explicit grant, active references and exact owner/id binding", () => {
  assert.equal(
    validSkillDetail(detail(), "review-request", ["team_reader"]),
    true,
  );
  assert.equal(
    validSkillDetail(detail(), "review-request", ["team_owner"]),
    false,
  );
  for (const mutate of [
    (v) => (v.skill.id = "foreign"),
    (v) => (v.skill.team = "team_foreign"),
    (v) => (v.skill.allowed_teams = ["team_foreign"]),
    (v) => (v.entry.references_active = false),
    (v) => (v.entry.disabled = true),
    (v) => (v.entry.published_revision = null),
    (v) => (v.files_sha256 = {}),
    (v) => (v.skill.files = null),
  ]) {
    const bad = detail();
    mutate(bad);
    assert.equal(
      validSkillDetail(bad, "review-request", ["team_reader"]),
      false,
    );
  }
});
test("skill inventory and revisions reject malformed metadata and foreign requested versions", () => {
  const page = {
    items: [entry()],
    total: 1,
    limit: 50,
    offset: 0,
    truncated: false,
  };
  assert.equal(validSkillPage(page, 50, 0), true);
  assert.equal(validSkillPage({ ...page, items: [null] }, 50, 0), false);
  assert.equal(validSkillPage({ ...page, offset: 50 }, 50, 0), false);
  const revision = {
    revision: 1,
    content_hash: "c".repeat(64),
    files_sha256: "d".repeat(64),
    source: "console",
    skill: skill(),
  };
  assert.equal(
    validSkillVersion(revision, "review-request", "team_owner", 1, [
      "team_reader",
    ]),
    true,
  );
  assert.equal(
    validSkillVersion(revision, "review-request", "team_owner", 2, [
      "team_reader",
    ]),
    false,
  );
});
