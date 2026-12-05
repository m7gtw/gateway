import assert from "node:assert/strict";
import test from "node:test";
import { validIdentityDetail } from "../src/identityDetailContract.ts";
import { reviewDetail } from "./identityDetailsRegression.fixture.mjs";

test("independent detail contract binds contextual team to the selected managed key", () => {
  const positive = reviewDetail();
  assert.equal(validIdentityDetail(positive, "keys", positive.id), true);
  for (const mutate of [
    (data) => (data.team.id = "foreign_team"),
    (data) => (data.team.source = {}),
    (data) => (data.team.name = ["invalid"]),
    (data) => (data.team.version = -1),
    (data) => (data.key.team = "foreign_team"),
  ]) {
    const data = reviewDetail();
    mutate(data);
    assert.equal(validIdentityDetail(data, "keys", data.id), false);
  }
});
