import assert from "node:assert/strict";
import test from "node:test";
import {
  requestFailed,
  requestOutcomeNote,
  requestOutcomeTitle,
  routingTargetNote,
} from "../src/requestOutcome.ts";

// A stream the provider cut keeps the 200 the client received; the
// log row is still a failure and says why.
test("a cut stream is a failed request although its status is 200", () => {
  const cut = { status: 200, error_code: "stream_interrupted" };
  assert.equal(requestFailed(cut), true);
  assert.equal(requestOutcomeNote(cut), "interrupted");
  assert.equal(
    requestOutcomeNote({ status: 200, error_code: "stream_aborted" }),
    "aborted",
  );
  const left = { status: 200, error_code: "client_closed_stream" };
  assert.equal(requestFailed(left), true);
  assert.equal(requestOutcomeNote(left), "client closed");
  assert.match(requestOutcomeTitle(left), /client stopped reading/);
  assert.equal(requestOutcomeTitle({ status: 200 }), undefined);
  assert.equal(requestFailed({ status: 200 }), false);
  assert.equal(requestOutcomeNote({ status: 200 }), "");
  // An error status already says it failed; its own code is not a note.
  const refused = { status: 403, error_code: "model_forbidden" };
  assert.equal(requestFailed(refused), true);
  assert.equal(requestOutcomeNote(refused), "");
  assert.equal(
    requestOutcomeNote({ status: 502, error_code: "stream_interrupted" }),
    "",
  );
});

// Routing status names the applied strategy, and each target shows
// what that strategy ranks it by.
test("a routing target is described by the alias strategy", () => {
  const target = { index: 1, selected: 7, in_flight: 3 };
  const first = "first choice of 7";
  assert.equal(
    routingTargetNote("least_busy", target),
    `in flight 3 · ${first}`,
  );
  assert.equal(
    routingTargetNote("least_busy", { index: 0, selected: 0 }),
    "in flight 0 · first choice of 0",
  );
  assert.equal(routingTargetNote("smooth_weighted", target), first);
  assert.equal(
    routingTargetNote("cost", target),
    `cheapest first, then position 2 · ${first}`,
  );
  assert.equal(
    routingTargetNote("latency", target),
    `declared position 2 · ${first}`,
  );
  assert.equal(
    routingTargetNote("adaptive", target),
    `declared position 2 · ${first}`,
  );
  assert.equal(
    routingTargetNote("ordered", target),
    `ordered priority 2 · ${first}`,
  );
});
