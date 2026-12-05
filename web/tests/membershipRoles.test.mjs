import assert from "node:assert/strict";
import test from "node:test";
import { membershipPayload } from "../src/membershipRoles.ts";

test("per-team roles are sent only for team administrators under the flag", () => {
  assert.deepEqual(membershipPayload(false, "team_admin", ["a"], {}), {});
  assert.deepEqual(membershipPayload(true, "team_viewer", ["a"], {}), {});
  assert.deepEqual(
    membershipPayload(true, "team_admin", ["a", "b"], { b: "member" }),
    {
      memberships: [
        { team_id: "a", role: "admin" },
        { team_id: "b", role: "member" },
      ],
    },
  );
  // Roles of teams no longer selected are never sent.
  assert.deepEqual(
    membershipPayload(true, "team_admin", ["a"], { a: "member", z: "admin" }),
    { memberships: [{ team_id: "a", role: "member" }] },
  );
});
