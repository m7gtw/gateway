import assert from "node:assert/strict";
import test from "node:test";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor } from "../src/endpointReference.ts";
import {
  alertChannelPayload,
  alertURLProblem,
  alertDigestProblem,
  effectiveAlertDigest,
} from "../src/alertChannels.ts";

const draft = {
  id: "ops",
  name: " Ops ",
  kind: "slack",
  events: ["quota_budget_threshold"],
  disabled: false,
  url: "",
  signing_secret: "ignored-for-slack-1234",
  clear_signing_secret: false,
};

test("payload omits an untyped URL and never sends secrets for slack", () => {
  assert.deepEqual(alertChannelPayload(draft, 3), {
    version: 3,
    channel: {
      id: "ops",
      name: "Ops",
      kind: "slack",
      events: ["quota_budget_threshold"],
      disabled: false,
    },
  });
  const hook = alertChannelPayload(
    { ...draft, kind: "webhook", url: " https://h.example.com/x " },
    3,
  );
  assert.equal(hook.url, "https://h.example.com/x");
  assert.equal(hook.signing_secret, "ignored-for-slack-1234");
  const clear = alertChannelPayload(
    {
      ...draft,
      kind: "webhook",
      signing_secret: "",
      clear_signing_secret: true,
    },
    3,
  );
  assert.equal(clear.clear_signing_secret, true);
});

test("URL checks mirror the server for common mistakes", () => {
  assert.equal(alertURLProblem("", true), "A URL is required");
  assert.equal(alertURLProblem("", false), "");
  assert.match(alertURLProblem("http://h.example.com", true), /https/);
  assert.match(
    alertURLProblem("https://u:p@h.example.com", true),
    /credentials/,
  );
  assert.match(alertURLProblem("https://h.example.com/#x", true), /fragment/);
  assert.equal(alertURLProblem("https://h.example.com/a?sig=1", true), "");
});

test("channel example reads the webhook URL from stdin, never argv", () => {
  const entry = endpoints.find(
    (e) => e.method === "PUT" && e.path === "/api/v1/admin/alert-channels/{id}",
  );
  const example = exampleFor(
    entry,
    { version: 2, models: [], features: {} },
    "https://g.example.com",
  );
  assert.match(example, /printf '%s' "\$ALERT_WEBHOOK_URL" \| jq -Rs/);
  assert.match(example, /--data-binary @-/);
  assert.doesNotMatch(example, /--data-raw/);
});

test("email destinations require smtp(s), a port and from/to", () => {
  const p = (v) => alertURLProblem(v, true, "email");
  assert.match(p("https://h.example.com"), /smtps/);
  assert.match(p("smtps://h.example.com?from=a@b.c&to=d@e.f"), /port/);
  assert.match(p("smtps://h.example.com:465"), /from=/);
  assert.equal(p("smtps://u:p@h.example.com:465?from=a@b.c&to=d@e.f"), "");
});

test("pagerduty destinations need an integration routing key", () => {
  const p = (v) => alertURLProblem(v, true, "pagerduty");
  assert.match(p("https://events.pagerduty.com/v2/enqueue"), /routing_key/);
  assert.equal(
    p(
      "https://events.pagerduty.com/v2/enqueue?routing_key=R0123456789abcdef0123456789abcde",
    ),
    "",
  );
});

test("digest policy preserves absent legacy bodies and stages disabled/default policy explicitly", () => {
  assert.equal(
    Object.hasOwn(alertChannelPayload(draft, 3).channel, "digest"),
    false,
  );
  assert.deepEqual(effectiveAlertDigest(), {
    enabled: false,
    interval: "24h",
    max_alerts: 100,
  });
  assert.deepEqual(
    effectiveAlertDigest({ enabled: true, interval: "", max_alerts: 0 }),
    { enabled: true, interval: "24h", max_alerts: 100 },
  );
  const policy = { enabled: true, interval: "1h30m", max_alerts: 250 };
  const payload = alertChannelPayload({ ...draft, digest: policy }, 3);
  assert.deepEqual(payload.channel.digest, policy);
  payload.channel.digest.enabled = false;
  assert.equal(policy.enabled, true);
  assert.equal(
    alertDigestProblem({ enabled: false, interval: "", max_alerts: 0 }),
    "",
  );
});

test("digest bounds reject invalid limits even for a paused policy and keep Go duration boundaries", () => {
  for (const interval of ["1m", "168h", "1h30m", "+60s", "60000000000ns"])
    assert.equal(
      alertDigestProblem({ enabled: true, interval, max_alerts: 500 }),
      "",
      interval,
    );
  for (const interval of [
    "59.999999999s",
    "168h1ns",
    "1m0.5s",
    "60s1ns",
    "-1h",
    "24 hours",
    "Infinity",
    "1d",
  ])
    assert.match(
      alertDigestProblem({ enabled: false, interval, max_alerts: 1 }),
      /interval/,
      interval,
    );
  for (const max_alerts of [-1, 1.5, 501, NaN, Infinity, "100", null]) {
    assert.match(
      alertDigestProblem({ enabled: true, max_alerts }),
      /whole number/,
    );
    assert.throws(() =>
      alertChannelPayload(
        { ...draft, digest: { enabled: true, max_alerts } },
        3,
      ),
    );
  }
  assert.match(alertDigestProblem({ enabled: "true" }), /true or false/);
});

test("rotation and overlap end apply only to generic webhooks", () => {
  const hook = { ...draft, kind: "webhook", signing_secret: "" };
  const rotate = alertChannelPayload(
    {
      ...hook,
      signing_secret: "whsec_new_0123456789",
      rotate_signing_secret: true,
    },
    4,
  );
  assert.equal(rotate.rotate_signing_secret, true);
  assert.equal(rotate.signing_secret, "whsec_new_0123456789");
  // Without a new secret a rotation flag is never sent.
  assert.equal(
    alertChannelPayload({ ...hook, rotate_signing_secret: true }, 4)
      .rotate_signing_secret,
    undefined,
  );
  const end = alertChannelPayload({ ...hook, end_signing_overlap: true }, 4);
  assert.equal(end.end_signing_overlap, true);
  // Clearing the secret already drops any overlap.
  const clear = alertChannelPayload(
    { ...hook, clear_signing_secret: true, end_signing_overlap: true },
    4,
  );
  assert.equal(clear.end_signing_overlap, undefined);
  assert.equal(clear.clear_signing_secret, true);
  const slack = alertChannelPayload(
    { ...draft, signing_secret: "", end_signing_overlap: true },
    4,
  );
  assert.equal(slack.end_signing_overlap, undefined);
});
