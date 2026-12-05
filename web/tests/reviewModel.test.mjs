import { test } from "node:test";
import assert from "node:assert/strict";
import {
  answersOf,
  automateLink,
  finalText,
  itemProgress,
  kappaBand,
  missingRequired,
  optionsOf,
  parseReviewHash,
  percent,
  reviewLink,
  stateLabel,
  targetsOf,
} from "../src/reviewModel.ts";

// The review model, without a browser.

const fields = [
  { name: "helpful", data_type: "boolean" },
  { name: "grade", data_type: "numeric", min: 1, max: 5 },
  { name: "tone", data_type: "categorical", categories: ["cold", "friendly"] },
  { name: "ideal", data_type: "text" },
];

test("a field's options are what a digit picks", () => {
  assert.deepEqual(optionsOf(fields[0]), [
    { value: "1", label: "Yes" },
    { value: "0", label: "No" },
  ]);
  assert.deepEqual(
    optionsOf(fields[2]).map((o) => o.value),
    ["cold", "friendly"],
  );
  assert.deepEqual(optionsOf(fields[1]), []);
  assert.deepEqual(optionsOf(fields[3]), []);
});

test("the form becomes typed answers and leaves empty fields out", () => {
  assert.deepEqual(
    answersOf(
      fields,
      { helpful: "0", grade: "4.5", tone: "friendly", ideal: "" },
      { grade: " clear ", tone: "" },
    ),
    [
      { name: "helpful", value: 0 },
      { name: "grade", value: 4.5, comment: "clear" },
      { name: "tone", string_value: "friendly" },
    ],
  );
  assert.deepEqual(answersOf(fields, { grade: "abc" }), []);
  assert.deepEqual(missingRequired(["helpful", "tone"], { helpful: "0" }), [
    "tone",
  ]);
  // "0" is an answer (No), not an empty field.
  assert.deepEqual(missingRequired(["helpful"], { helpful: "0" }), []);
});

test("final values, states and progress read as a person would say them", () => {
  assert.equal(finalText({ value: 1 }, fields[0]), "Yes");
  assert.equal(finalText({ value: 0 }, fields[0]), "No");
  assert.equal(finalText({ value: 3.14159 }, fields[1]), "3.142");
  assert.equal(finalText({ string_value: "cold" }, fields[2]), "cold");
  assert.equal(finalText({}, fields[1]), "—");
  assert.equal(stateLabel("tie"), "tie, not settled");
  assert.equal(stateLabel("agreed"), "unanimous");
  const item = {
    target_type: "trace",
    target_id: "t",
    status: "pending",
    annotators_required: 2,
    source: "manual",
    assignees: [],
    disagreement: false,
    unresolved: false,
    reviews: [
      { reviewer: "a", status: "completed" },
      { reviewer: "b", status: "in_progress" },
    ],
  };
  assert.equal(itemProgress(item), "1 of 2 reviews");
  assert.equal(
    itemProgress({ ...item, annotators_required: 1, reviews: [] }),
    "0 of 1 review",
  );
  assert.equal(percent(1, 4), "25%");
  assert.equal(percent(1, 3), "33%");
  assert.equal(percent(0.05, 1), "5%");
  assert.equal(percent(1, 40), "2.5%");
  assert.equal(percent(1, 0), "0%");
});

test("kappa is named by the usual bands", () => {
  assert.equal(kappaBand(-0.1), "worse than chance");
  assert.equal(kappaBand(0.2), "slight");
  assert.equal(kappaBand(0.41), "moderate");
  assert.equal(kappaBand(0.706), "substantial");
  assert.equal(kappaBand(0.81), "almost perfect");
  assert.equal(kappaBand(null), "");
});

test("a review address names a queue, a section or a query to automate", () => {
  assert.deepEqual(parseReviewHash(reviewLink("queue_ab12")), {
    queue: "queue_ab12",
  });
  assert.deepEqual(parseReviewHash("#/evals/review?section=calibration"), {
    section: "calibration",
  });
  assert.deepEqual(
    parseReviewHash(automateLink("status:error model:chat*", "spans")),
    {
      automate: { q: "status:error model:chat*", scope: "spans" },
      section: "automations",
    },
  );
  assert.deepEqual(parseReviewHash("#/evals/review"), {});
  assert.equal(parseReviewHash("#/evals/compare?runs=a,b"), null);
  assert.equal(parseReviewHash("#/evals/reviews"), null);
  // A queue ID that is not one is ignored, never sent.
  assert.deepEqual(parseReviewHash("#/evals/review?queue=a/b"), {});
  assert.deepEqual(parseReviewHash("#/evals/review?section=admin"), {});
});

test("rows become the targets of the kind a queue takes", () => {
  const rows = [
    {
      team_id: "t",
      root_request_id: "req-1",
      trace_id: "aa",
      session_id: "conv-1",
    },
    { team_id: "t", request_id: "req-2", trace_id: "aa", span_id: "s2" },
    { team_id: "t", request_id: "req-2", trace_id: "bb" },
  ];
  assert.deepEqual(targetsOf(rows, "request"), ["req-1", "req-2"]);
  assert.deepEqual(targetsOf(rows, "trace"), ["aa", "bb"]);
  assert.deepEqual(targetsOf(rows, "span"), ["aa/s2"]);
  assert.deepEqual(targetsOf(rows, "session"), ["conv-1"]);
});
