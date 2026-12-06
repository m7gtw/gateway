import assert from "node:assert/strict";
import test from "node:test";
import {
  databaseBoundsBody,
  databaseBoundsDraft,
  describeSource,
  describeWarning,
  readDatabaseSettings,
  savePinsDerivedAdmin,
  validBound,
} from "../src/databaseBounds.ts";

const names = [
  "admission_timeout",
  "admin_timeout",
  "background_timeout",
  "lock_timeout",
  "admission_reserved_connections",
  "admin_max_connections",
  "background_max_connections",
];

function snapshot() {
  return {
    version: 7,
    process_instance_id: "gw-1",
    manageable: true,
    override: {
      admission_timeout: "4s",
      admin_timeout: "12s",
      background_timeout: "6s",
    },
    settings: names.map((name, i) => ({
      key: `storage.database.${name}`,
      kind: i < 4 ? "duration" : "integer",
      value: i < 4 ? "5s" : "2",
      source: i === 0 ? "yaml" : i === 2 ? "default" : "derived",
      default: i < 3 ? "5s" : "derived",
      minimum: i < 3 ? "250ms" : "1",
      maximum: i < 3 ? "30s" : "8",
      yaml: i === 0 ? "3s" : null,
      desired: i === 0 ? "4s" : "5s",
      desired_source: i === 0 ? "console" : "derived",
      editable: i < 3,
      reload_to_apply: true,
      derived_from:
        i === 1
          ? "storage.database.admission_timeout"
          : i > 2
            ? "storage.database.max_connections"
            : null,
    })),
    warnings: [
      {
        check: "statement_timeout_below_step_bound",
        setting: "storage.database.statement_timeout",
        value: "3s",
        bound: "storage.database.admin_timeout",
        bound_value: "5s",
      },
    ],
    desired_warnings: [],
    pending_restart: true,
    restart_required: true,
  };
}

test("reads the database settings view", () => {
  const state = readDatabaseSettings(snapshot());
  assert.ok(state);
  assert.equal(state.settings.length, 7);
  assert.equal(state.settings[0].label, "Request admission timeout");
  assert.equal(state.settings[0].desired_source, "console");
  assert.equal(state.override.admin_timeout, "12s");
  assert.deepEqual(databaseBoundsDraft(state), {
    admission_timeout: "4s",
    admin_timeout: "5s",
    background_timeout: "5s",
  });
  assert.equal(
    describeSource(state.settings[1], state.settings[1].source),
    "derived from admission_timeout",
  );
  assert.equal(describeSource(state.settings[0], "yaml"), "yaml");
  assert.equal(
    describeWarning(state.warnings[0]),
    "statement_timeout 3s against admin_timeout 5s (statement timeout below step bound)",
  );
});

// A save writes all three bounds: an admin_timeout the next restart would
// derive is pinned at the value shown, and the panel says so first.
test("says when a save pins a derived admin_timeout", () => {
  const state = readDatabaseSettings(snapshot());
  assert.equal(savePinsDerivedAdmin(state), true);
  const explicit = snapshot();
  explicit.settings[1].desired_source = "yaml";
  explicit.settings[1].derived_from = null;
  explicit.settings[1].yaml = "5s";
  assert.equal(savePinsDerivedAdmin(readDatabaseSettings(explicit)), false);
});

test("refuses an inconsistent view whole", () => {
  const broken = [
    (s) => s.settings.pop(),
    (s) => (s.settings[1].key = "storage.database.other"),
    (s) => (s.settings[3].editable = true),
    (s) => (s.settings[0].reload_to_apply = false),
    (s) => (s.settings[2].source = "environment"),
    (s) => (s.override = { admission_timeout: "4s", admin_timeout: "12s" }),
    (s) => (s.override.background_timeout = "31s"),
    (s) => (s.warnings = [{ check: "x" }]),
    (s) => (s.restart_required = false),
    (s) => (s.settings[1].derived_from = 7),
    (s) => (s.version = -1),
  ];
  for (const breakIt of broken) {
    const s = snapshot();
    breakIt(s);
    assert.equal(readDatabaseSettings(s), null, breakIt.toString());
  }
  const none = snapshot();
  none.override = null;
  assert.ok(readDatabaseSettings(none));
});

test("validates each bound and builds the complete body", () => {
  for (const ok of ["250ms", "2s", "1500ms", "30s", " 5s "])
    assert.equal(validBound(ok), true, ok);
  for (const bad of ["", "0s", "-1s", "249ms", "31s", "1m", "soon", "5"])
    assert.equal(validBound(bad), false, bad);
  assert.equal(
    databaseBoundsBody(3, {
      admission_timeout: " 2s",
      admin_timeout: "10s",
      background_timeout: "5s",
    }),
    JSON.stringify({
      version: 3,
      database: {
        admission_timeout: "2s",
        admin_timeout: "10s",
        background_timeout: "5s",
      },
    }),
  );
  assert.equal(
    databaseBoundsBody(3, {
      admission_timeout: "2s",
      admin_timeout: "0s",
      background_timeout: "5s",
    }),
    null,
  );
});
