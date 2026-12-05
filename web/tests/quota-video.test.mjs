import { test } from "node:test";
import assert from "node:assert/strict";
import { validVideoJob } from "../src/QuotaVideoJobsTypes.ts";
const job = {
  id: "a".repeat(32),
  model: "video-test",
  team_id: "platform",
  state: "queued",
  seconds: 5,
  variant: "runway_gen45_mp4",
  version: 2,
  request_id: "synthetic-video",
  trace_id: "b".repeat(32),
  created_at: "2026-10-24T06:00:00Z",
  updated_at: "2026-10-24T06:00:00Z",
};
test("video metadata validates bounded lifecycle and physical units", () => {
  for (const state of [
    "submitting",
    "queued",
    "running",
    "succeeded",
    "failed",
    "cancelled",
    "deleted",
    "unknown",
  ])
    assert.equal(validVideoJob({ ...job, state }), true);
  for (const patch of [
    { id: "../secret" },
    { state: "FUTURE" },
    { seconds: 1 },
    { seconds: 11 },
    { seconds: 2.5 },
    { variant: "tokens" },
    { version: 0 },
    { version: 1.5 },
    { reservation_id: "not-an-id" },
    { created_at: "invalid" },
  ])
    assert.equal(validVideoJob({ ...job, ...patch }), false);
  assert.equal(validVideoJob(null), false);
});

test("video output links reject script schemes, userinfo and local addresses", async () => {
  const { validVideoOutput } = await import("../src/QuotaVideoJobsTypes.ts");
  assert.equal(
    validVideoOutput("https://synthetic.example/video.mp4?signature=temporary"),
    true,
  );
  for (const value of [
    "javascript:alert(1)",
    "http://synthetic.example/a",
    "https://user:secret@synthetic.example/a",
    "https://localhost/a",
    "https://127.0.0.1/a",
    "https://[::1]/a",
    "https://synthetic.example/a\nprivate",
    "https://synthetic.example/a#fragment",
  ])
    assert.equal(validVideoOutput(value), false, value);
});
test("video metadata reads enforce byte limit and strict UTF-8 before JSON", async () => {
  const { readVideoMetadata } = await import("../src/QuotaVideoJobsTypes.ts");
  assert.deepEqual(
    await readVideoMetadata(new Response(JSON.stringify(job))),
    job,
  );
  let cancelled = false;
  const response = new Response(
    new ReadableStream({
      start(c) {
        c.enqueue(new Uint8Array(131073));
      },
      cancel() {
        cancelled = true;
      },
    }),
  );
  await assert.rejects(readVideoMetadata(response), /128 KiB/);
  assert.equal(cancelled, true);
  await assert.rejects(
    readVideoMetadata(new Response(new Uint8Array([0xff, 0xfe]))),
  );
});
