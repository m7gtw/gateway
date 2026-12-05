import test from "node:test";
import assert from "node:assert/strict";
import { validSkillDetail, validSkillVersion } from "../src/skillRegistry.ts";
import { skillFixture } from "./browser/skill-fixture.mjs";

test("independent scoped skill responses must redact every unrelated grant", () => {
  const value = skillFixture({ scoped: true });
  assert.equal(
    validSkillDetail(value.detail, value.skill.id, ["team_reader"]),
    true,
  );
  assert.equal(
    validSkillVersion(value.version, value.skill.id, value.skill.team, 1, [
      "team_reader",
    ]),
    true,
  );
  for (const mutate of [
    (v) => v.skill.allowed_teams.push("team_foreign"),
    (v) => {
      v.declared_base = structuredClone(v.skill);
    },
  ]) {
    const bad = structuredClone(value.detail);
    mutate(bad);
    assert.equal(validSkillDetail(bad, value.skill.id, ["team_reader"]), false);
  }
  const badVersion = structuredClone(value.version);
  badVersion.skill.allowed_teams.push("team_foreign");
  assert.equal(
    validSkillVersion(badVersion, value.skill.id, value.skill.team, 1, [
      "team_reader",
    ]),
    false,
  );
  // Global viewers may review complete explicit grants and a declared base.
  assert.equal(
    validSkillDetail(skillFixture().detail, value.skill.id, null),
    true,
  );
});
