import test from "node:test";
import assert from "node:assert/strict";
import { quotaPolicyError } from "../src/QuotaHelpers.ts";
test("six quota identities and explicit soft thresholds preserve decimal text", () => {
  for (const subject of [
    "key",
    "team",
    "model",
    "user",
    "project",
    "organization",
  ]) {
    assert.equal(
      quotaPolicyError({
        id: "quota_one",
        subject,
        subject_id:
          subject === "project" ? "team_one/exact_identity" : "exact_identity",
        budget_usd: "0.000001",
        budget_period: "month",
        soft_budget: true,
        alert_thresholds: [80, 100],
      }),
      "",
    );
  }
});
test("soft/alerts without budgets and duplicate/out-of-order thresholds are rejected", () => {
  for (const extra of [
    { soft_budget: true },
    { alert_thresholds: [80, 80] },
    { alert_thresholds: [100, 80] },
    { alert_thresholds: [0] },
    { alert_thresholds: [101] },
    { alert_thresholds: [1, 2, 3, 4, 5, 6] },
  ]) {
    assert.notEqual(
      quotaPolicyError({
        id: "quota_one",
        subject: "team",
        subject_id: "team_one",
        tpm: 10,
        ...extra,
      }),
      "",
    );
  }
});
test("public model identity is literal while financial identity remains canonical", () => {
  assert.equal(
    quotaPolicyError({
      id: "quota_one",
      subject: "model",
      subject_id: "Model Alias 1",
      tpm: 10,
    }),
    "",
  );
  assert.notEqual(
    quotaPolicyError({
      id: "quota_one",
      subject: "user",
      subject_id: "someone@example.com",
      tpm: 10,
    }),
    "",
  );
  assert.notEqual(
    quotaPolicyError({
      id: "quota_one",
      subject: "model",
      subject_id: " x ",
      tpm: 10,
    }),
    "",
  );
});

test("project budgets require a team-qualified project ID", () => {
  const policy = {
    id: "research",
    subject: "project",
    subject_id: "team_a/research",
    tpm: 10,
  };
  assert.equal(quotaPolicyError(policy), "");
  assert.match(
    quotaPolicyError({ ...policy, subject_id: "research" }),
    /team ID/,
  );
  assert.match(
    quotaPolicyError({ ...policy, subject_id: "org_a/team_a/research" }),
    /team ID/,
  );
  const list = { ...policy, subject: "subjects", subject_id: "" };
  assert.equal(
    quotaPolicyError({
      ...list,
      subjects: [
        { subject: "project", id: "team_a/research" },
        { subject: "project", id: "team_b/research" },
      ],
    }),
    "",
  );
  assert.notEqual(
    quotaPolicyError({
      ...list,
      subjects: [{ subject: "project", id: "research" }],
    }),
    "",
  );
});
