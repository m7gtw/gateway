import assert from "node:assert/strict";
import test from "node:test";
import {
  bootPolicyBody,
  bootPolicyDraft,
  bootPolicySpecs,
  draftBootPolicy,
  readBootPolicy,
  readBootPolicyState,
} from "../src/bootPolicyState.ts";
const policy = () =>
  Object.fromEntries(
    bootPolicySpecs.map((p) => [
      p.key,
      p.kind === "integer" ? Number(p.default) : p.default,
    ]),
  );
const sources = (source = "yaml") =>
  Object.fromEntries(bootPolicySpecs.map((p) => [p.key, source]));
const snapshot = () => ({
  version: 4,
  process_instance_id: "a".repeat(32),
  override: null,
  desired: policy(),
  desired_sources: sources(),
  applied: policy(),
  applied_sources: sources(),
  pending_restart: false,
  restart_required: true,
});
test("startup policy separates owned applied state from stored raw desire and restart provenance", () => {
  const v = {
    ...snapshot(),
    override: policy(),
    desired_sources: sources("console"),
    pending_restart: true,
  };
  const out = readBootPolicyState(v);
  assert.deepEqual(out, v);
  v.applied.read_timeout = "5s";
  v.desired_sources.idle_timeout = "yaml";
  assert.equal(out.applied.read_timeout, "30s");
  assert.equal(out.desired_sources.idle_timeout, "console");
  const reverted = {
    ...snapshot(),
    applied_sources: sources("console"),
    pending_restart: true,
  };
  assert.ok(readBootPolicyState(reverted));
  assert.ok(readBootPolicyState({ ...snapshot(), version: 99 }));
  const unknown = {
    ...snapshot(),
    desired: null,
    desired_sources: null,
    applied: null,
    applied_sources: null,
    pending_restart: null,
  };
  assert.deepEqual(readBootPolicyState(unknown), unknown);
  assert.equal(readBootPolicyState({ ...unknown, desired: policy() }), null);
});
test("captured environment priority masks raw choices without fabricating restart need", () => {
  const raw = { ...policy(), read_timeout: "1m" },
    actual = { ...policy(), read_timeout: "45s" },
    src = { ...sources("console"), read_timeout: "environment" };
  assert.ok(
    readBootPolicyState({
      ...snapshot(),
      override: raw,
      desired: actual,
      applied: actual,
      desired_sources: src,
      applied_sources: src,
    }),
  );
  const equalButUnadopted = {
    ...snapshot(),
    override: policy(),
    desired_sources: sources("console"),
  };
  assert.equal(readBootPolicyState(equalButUnadopted), null);
  assert.ok(
    readBootPolicyState({ ...equalButUnadopted, pending_restart: true }),
  );
});
test("closed startup projection rejects private fields, impossible sources and inconsistent pending state", () => {
  for (const v of [
    null,
    {},
    [],
    { ...snapshot(), version: -1 },
    { ...snapshot(), version: 2 ** 54 },
    { ...snapshot(), process_instance_id: "PRIVATE" },
    { ...snapshot(), database_url: "PRIVATE" },
    { ...snapshot(), restart_required: false },
    { ...snapshot(), pending_restart: true },
  ])
    assert.equal(readBootPolicyState(v), null);
  for (const k of Object.keys(snapshot())) {
    const v = snapshot();
    delete v[k];
    assert.equal(readBootPolicyState(v), null);
  }
  for (const field of ["desired_sources", "applied_sources"]) {
    const v = snapshot();
    v[field].idle_timeout = "environment";
    assert.equal(readBootPolicyState(v), null);
  }
  const impossible = {
    ...snapshot(),
    desired_sources: sources("default"),
    desired: { ...policy(), read_timeout: "5s" },
  };
  assert.equal(readBootPolicyState(impossible), null);
  assert.equal(
    readBootPolicyState({ ...snapshot(), override: policy() }),
    null,
  );
});
test("three raw Go durations preserve empty defaults and exact existing bounds", () => {
  assert.ok(
    readBootPolicy(
      { read_timeout: "", read_header_timeout: "", idle_timeout: "" },
      true,
    ),
  );
  assert.equal(
    readBootPolicy({
      read_timeout: "",
      read_header_timeout: "",
      idle_timeout: "",
    }),
    null,
  );
  assert.ok(
    readBootPolicy(
      {
        read_timeout: "5s" + "0ns".repeat(200),
        read_header_timeout: "1s",
        idle_timeout: "30m",
      },
      true,
    ),
  );
  for (const change of [
    { read_timeout: "0s" },
    { read_timeout: "4s" },
    { read_timeout: "5m1ns" },
    { read_header_timeout: "0s" },
    { read_header_timeout: "61s" },
    { idle_timeout: "30m1ns" },
    { idle_timeout: null },
    { healthcheck_url: "PRIVATE" },
    { read_timeout: 30 },
  ])
    assert.equal(readBootPolicy({ ...policy(), ...change }, true), null);
});
test("listen backlog: raw zero or omission is the default, bounds are Windows SOMAXCONN_HINT", () => {
  assert.deepEqual(
    bootPolicySpecs.map((p) => p.key),
    ["read_timeout", "read_header_timeout", "idle_timeout", "listen_backlog"],
  );
  const durations = {
    read_timeout: "",
    read_header_timeout: "",
    idle_timeout: "",
  };
  assert.equal(readBootPolicy(durations, true).listen_backlog, 0);
  assert.equal(
    readBootPolicy({ ...durations, listen_backlog: 0 }, true).listen_backlog,
    0,
  );
  assert.deepEqual(readBootPolicy(policy()), policy());
  assert.equal(
    readBootPolicy({ ...policy(), listen_backlog: 0 }),
    null,
    "applied zero",
  );
  const applied = {
    read_timeout: "30s",
    read_header_timeout: "5s",
    idle_timeout: "1m",
  };
  assert.equal(
    readBootPolicy(applied),
    null,
    "applied state always names the backlog",
  );
  for (const value of [200, 4096, 65535])
    assert.equal(
      readBootPolicy({ ...policy(), listen_backlog: value }).listen_backlog,
      value,
    );
  for (const value of [199, 65536, -1, 1.5, "4096", null, Number.NaN, 2 ** 60])
    assert.equal(
      readBootPolicy({ ...policy(), listen_backlog: value }, true),
      null,
      String(value),
    );
  // An override stored without the backlog keeps the YAML-independent console
  // default; desired must then be the compiled default under console source.
  const console = Object.fromEntries(
    bootPolicySpecs.map((p) => [p.key, "console"]),
  );
  const state = {
    version: 1,
    process_instance_id: "b".repeat(32),
    override: durations,
    desired: policy(),
    desired_sources: console,
    applied: { ...policy(), listen_backlog: 8192 },
    applied_sources: { ...console, listen_backlog: "yaml" },
    pending_restart: true,
    restart_required: true,
  };
  assert.equal(readBootPolicyState(state).override.listen_backlog, 0);
  assert.equal(
    readBootPolicyState({
      ...state,
      desired: { ...policy(), listen_backlog: 8192 },
    }),
    null,
  );
  assert.equal(readBootPolicyState({ ...state, pending_restart: false }), null);
  const same = {
    ...state,
    applied: policy(),
    applied_sources: console,
    pending_restart: false,
  };
  assert.ok(readBootPolicyState(same));
  assert.equal(
    readBootPolicyState({
      ...same,
      applied: { ...policy(), listen_backlog: 300 },
    }),
    null,
    "a backlog difference is a pending restart",
  );
  for (const field of ["desired_sources", "applied_sources"])
    assert.equal(
      readBootPolicyState({
        ...same,
        [field]: { ...console, listen_backlog: "environment" },
      }),
      null,
    );
});
test("editor drafts keep typed text and convert only canonical decimals", () => {
  assert.deepEqual(
    bootPolicyDraft({ ...policy(), listen_backlog: 0 }).listen_backlog,
    "",
  );
  // A desired/applied state carries the normalized 4096; the editor seeds
  // from it, and a save must not turn it into a stored explicit backlog.
  assert.equal(bootPolicyDraft(policy()).listen_backlog, "");
  assert.equal(
    bootPolicyDraft({ ...policy(), listen_backlog: 8192 }).listen_backlog,
    "8192",
  );
  assert.equal(draftBootPolicy(bootPolicyDraft(policy())).listen_backlog, 0);
  const draft = bootPolicyDraft(policy());
  assert.equal(
    draftBootPolicy({ ...draft, listen_backlog: "4096" }).listen_backlog,
    0,
    "a typed default is the same choice as empty",
  );
  assert.deepEqual(JSON.parse(JSON.stringify(draftBootPolicy(draft))), {
    read_timeout: "30s",
    read_header_timeout: "5s",
    idle_timeout: "1m",
    listen_backlog: 0,
  });
  assert.equal(
    draftBootPolicy({ ...draft, listen_backlog: "" }).listen_backlog,
    0,
  );
  assert.equal(
    draftBootPolicy({ ...draft, listen_backlog: "0" }).listen_backlog,
    0,
  );
  assert.equal(
    draftBootPolicy({ ...draft, listen_backlog: "300" }).listen_backlog,
    300,
  );
  for (const text of [
    "199",
    "65536",
    "1e3",
    " 300",
    "300 ",
    "+300",
    "0300",
    "3.5",
    "abc",
  ])
    assert.equal(
      draftBootPolicy({ ...draft, listen_backlog: text }),
      null,
      text,
    );
  assert.equal(draftBootPolicy({ ...draft, read_timeout: "0s" }), null);
});

test("the saved body keeps the three-field shape unless a non-default backlog is chosen", () => {
  const durations = {
    read_timeout: "30s",
    read_header_timeout: "5s",
    idle_timeout: "1m",
  };
  const saved = (text) =>
    JSON.stringify(
      bootPolicyBody(
        draftBootPolicy({ ...bootPolicyDraft(policy()), listen_backlog: text }),
      ),
    );
  for (const text of ["", "0", "4096"])
    assert.equal(saved(text), JSON.stringify(durations), text);
  assert.equal(
    saved("8192"),
    JSON.stringify({ ...durations, listen_backlog: 8192 }),
  );
});
