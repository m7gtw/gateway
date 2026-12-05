import { test } from "node:test";
import assert from "node:assert/strict";
import {
  emptyParameters,
  parameterBody,
  pythonLiteral,
} from "../src/playgroundParameters.ts";
import {
  costFromHeader,
  resolvePlaygroundCost,
} from "../src/playgroundCost.ts";
import {
  decisionBody,
  decisionHeaders,
  parseDecisionAnswers,
  validateDecision,
  sendPlaygroundDecision,
} from "../src/playgroundDecisionClient.ts";
import { sendPlaygroundChat } from "../src/playgroundClient.ts";

const key = "synthetic-gateway-key-for-unit-test";

test("parameters: empty form sends nothing, set fields only", () => {
  assert.deepEqual(parameterBody(emptyParameters), { ok: true, body: {} });
  const r = parameterBody({
    ...emptyParameters,
    topP: "0.9",
    stop: "END\n\n###",
    seed: "42",
    reasoningEffort: "low",
    responseFormat: "json_schema",
    schemaName: "answer",
    schema: '{"type":"object","properties":{"ok":{"type":"boolean"}}}',
  });
  assert.equal(r.ok, true);
  assert.deepEqual(r.body, {
    top_p: 0.9,
    stop: ["END", "###"],
    seed: 42,
    reasoning_effort: "low",
    response_format: {
      type: "json_schema",
      json_schema: {
        name: "answer",
        schema: { type: "object", properties: { ok: { type: "boolean" } } },
        strict: true,
      },
    },
  });
  assert.deepEqual(
    parameterBody({ ...emptyParameters, responseFormat: "json_object" }).body,
    { response_format: { type: "json_object" } },
  );
});

test("parameters: invalid values are refused, never coerced", () => {
  for (const p of [
    { topP: "1.5" },
    { topP: "x" },
    { seed: "1.5" },
    { seed: "99999999999999999" },
    { stop: "a\nb\nc\nd\ne" },
    { stop: "x".repeat(65) },
    { reasoningEffort: "extreme" },
    { responseFormat: "json_schema", schemaName: "ok", schema: "[1]" },
    { responseFormat: "json_schema", schemaName: "ok", schema: "{" },
    { responseFormat: "json_schema", schemaName: "bad name", schema: "{}" },
  ])
    assert.equal(
      parameterBody({ ...emptyParameters, ...p }).ok,
      false,
      JSON.stringify(p),
    );
});

test("pythonLiteral renders JSON booleans and null as Python", () => {
  assert.equal(
    pythonLiteral({ a: true, b: null, c: [false, 1, "x"] }),
    '{\n    "a": True,\n    "b": None,\n    "c": [\n        False,\n        1,\n        "x"\n    ]\n}',
  );
});

test("chat client sends only offered parameter names", async () => {
  let sent;
  const fetcher = async (_url, init) => {
    sent = JSON.parse(init.body);
    return new Response(
      JSON.stringify({
        model: "m",
        choices: [{ message: { content: "hi" } }],
        usage: { prompt_tokens: 1, completion_tokens: 1 },
      }),
      {
        headers: {
          "Content-Type": "application/json",
          "X-Gateway-Cost-USD": "0.000017",
        },
      },
    );
  };
  const reply = await sendPlaygroundChat(
    {
      key,
      model: "m",
      messages: [{ role: "user", content: "hello" }],
      maxTokens: 64,
      requestID: "playground-1",
      signal: new AbortController().signal,
      parameters: { top_p: 0.5, model: "other", store: true, seed: 7 },
    },
    fetcher,
  );
  assert.equal(sent.model, "m");
  assert.equal(sent.store, false);
  assert.equal(sent.top_p, 0.5);
  assert.equal(sent.seed, 7);
  assert.equal(reply.costHeader, "0.000017");
});

test("cost: header wins; malformed header ignored; reasons when unknown", async () => {
  const signal = new AbortController().signal;
  const base = {
    requestID: "r1",
    operation: "chat",
    model: "m",
    startedAt: Date.now(),
    streamed: false,
    signal,
    delays: [0],
  };
  assert.deepEqual(
    await resolvePlaygroundCost({
      ...base,
      features: {},
      canReadValuation: false,
      header: "0.0021",
    }),
    { state: "known", amountUSD: "0.0021", source: "header" },
  );
  assert.equal(costFromHeader("-1"), undefined);
  assert.equal(costFromHeader("1e-5"), undefined);
  const off = await resolvePlaygroundCost({
    ...base,
    features: {},
    canReadValuation: true,
    header: "abc",
  });
  assert.equal(off.state, "unknown");
  assert.match(off.reason, /usage_valuation/);
  const noRole = await resolvePlaygroundCost({
    ...base,
    features: { usage_valuation: true },
    canReadValuation: false,
    streamed: true,
  });
  assert.match(noRole.reason, /trailer/);
});

test("cost: valuation record by request ID, with its reason", async () => {
  const signal = new AbortController().signal;
  let url = "";
  const report = (items) => async (u) => {
    url = u;
    return new Response(JSON.stringify({ items }), {
      headers: { "Content-Type": "application/json" },
    });
  };
  const base = {
    features: { usage_valuation: true },
    canReadValuation: true,
    requestID: "r1",
    operation: "systemone",
    model: "jev",
    startedAt: Date.now(),
    streamed: false,
    signal,
    delays: [0],
  };
  const known = await resolvePlaygroundCost({
    ...base,
    fetcher: report([
      { request_id: "other", state: "known", amount_usd: "9" },
      { request_id: "r1", state: "known", amount_usd: "0.0000042000" },
    ]),
  });
  assert.deepEqual(known, {
    state: "known",
    amountUSD: "0.0000042",
    source: "valuation",
  });
  assert.match(url, /^\/api\/v1\/admin\/valuation\?/);
  assert.match(url, /operation=systemone/);
  assert.match(url, /model=jev/);
  const unknown = await resolvePlaygroundCost({
    ...base,
    fetcher: report([
      { request_id: "r1", state: "unknown", reason: "price_unavailable" },
    ]),
  });
  assert.match(unknown.reason, /unknown \(price_unavailable\)/);
  const hostile = await resolvePlaygroundCost({
    ...base,
    fetcher: report([
      { request_id: "r1", state: "<b>x</b>", reason: "<img src=x>" },
    ]),
  });
  assert.match(hostile.reason, /unknown \(not stated\)/);
  const missing = await resolvePlaygroundCost({
    ...base,
    fetcher: report([]),
  });
  assert.match(missing.reason, /no valuation record/);
  const failed = await resolvePlaygroundCost({
    ...base,
    fetcher: async () => new Response("", { status: 403 }),
  });
  assert.match(failed.reason, /HTTP 403/);
});

const questions = [
  { name: "refund", kind: "yesno", instructions: "Refund?", options: "" },
  {
    name: "tone",
    kind: "choice",
    instructions: "Tone?",
    options: "calm\nangry",
  },
  {
    name: "urgency",
    kind: "score",
    instructions: "Urgency?",
    options: "low\nmedium\nhigh",
  },
];
const png = "data:image/png;base64,iVBORw0KGgo=";

test("decision bodies follow each native format", () => {
  assert.deepEqual(
    decisionBody("gemini_decisions", "d", "text", questions, ""),
    {
      model: "d",
      input: "text",
      questions: {
        refund: { type: "noul", instructions: "Refund?" },
        tone: {
          type: "choice",
          instructions: "Tone?",
          criteria: { calm: null, angry: null },
        },
        urgency: {
          type: "score",
          instructions: "Urgency?",
          criteria: ["low", "medium", "high"],
        },
      },
    },
  );
  const s1 = decisionBody("systemone", "jev", "text", questions, png);
  assert.equal(s1.state, "text\n{img1}");
  assert.deepEqual(s1.assets, {
    "{img1}": { type: "image", format: "png", data_base64: "iVBORw0KGgo=" },
  });
  assert.deepEqual(s1.questions.tone.criteria, {
    calm: "calm",
    angry: "angry",
  });
  assert.deepEqual(decisionHeaders("systemone", png), {
    "TypeSafe-Danger-Zone-Images": "true",
  });
  assert.deepEqual(decisionHeaders("gemini_decisions", png), {});
  const gem = decisionBody(
    "gemini_decisions",
    "d",
    "t",
    questions,
    png,
    "<b64>",
  );
  assert.deepEqual(gem.input, [
    { type: "text", text: "t" },
    { type: "image", data: "<b64>", mime_type: "image/png" },
  ]);
  const oai = decisionBody("decisions", "o", "t", questions, "");
  assert.deepEqual(oai.questions[1], {
    type: "choice",
    name: "tone",
    instructions: "Tone?",
    choices: [{ value: "calm" }, { value: "angry" }],
  });
  assert.deepEqual(oai.questions[2].levels, [
    { label: "low" },
    { label: "medium" },
    { label: "high" },
  ]);
});

test("decision validation names the first problem", () => {
  assert.equal(validateDecision("systemone", "x", questions, ""), "");
  assert.match(
    validateDecision("systemone", "", questions, ""),
    /shared input/,
  );
  assert.match(
    validateDecision("systemone", "x", [questions[0], questions[0]], ""),
    /repeated/,
  );
  assert.match(
    validateDecision(
      "systemone",
      "x",
      [{ ...questions[1], options: "one" }],
      "",
    ),
    /2 to 32/,
  );
  assert.match(validateDecision("decisions", "x", questions, png), /text only/);
  assert.match(
    validateDecision(
      "systemone",
      "x",
      questions,
      "data:image/webp;base64,AAAA",
    ),
    /PNG, JPEG/,
  );
});

test("decision answers parse probabilities and never invent values", () => {
  const keyed = parseDecisionAnswers("gemini_decisions", questions, {
    answers: {
      refund: { type: "noul", noul: 0.9, confidence: 0.9 },
      tone: {
        type: "choice",
        choice: "angry",
        probabilities: { angry: 0.7, calm: 0.3 },
        confidence: 0.7,
      },
      urgency: {
        type: "score",
        score: 1.6,
        probabilities: { 0: 0.1, 1: 0.2, 2: 0.7 },
        confidence: 2,
      },
    },
  });
  assert.equal(keyed[0].answer, "yes");
  assert.equal(keyed[0].probability, 0.9);
  assert.equal(keyed[1].answer, "angry");
  assert.deepEqual(keyed[1].probabilities[0], {
    label: "angry",
    probability: 0.7,
  });
  assert.equal(keyed[2].answer, "high");
  assert.equal(keyed[2].probabilities[0].label, "high");
  assert.equal(keyed[2].confidence, undefined);
  const listed = parseDecisionAnswers("decisions", questions, {
    answers: [
      { type: "predicate", name: "refund", probability: 0.2 },
      {
        type: "choice",
        name: "tone",
        choice: "calm",
        probabilities: [
          { value: "calm", probability: 0.8 },
          { value: "angry", probability: 0.2 },
        ],
      },
      {
        type: "score",
        name: "urgency",
        score: 0.1,
        probabilities: [{ value: 0, label: "low", probability: 0.9 }],
      },
    ],
  });
  assert.equal(listed[0].answer, "no");
  assert.equal(listed[1].answer, "calm");
  assert.equal(listed[2].answer, "low");
  const missing = parseDecisionAnswers("systemone", questions, { answers: {} });
  assert.equal(missing[0].answer, undefined);
  assert.deepEqual(missing[0].probabilities, []);
  assert.throws(() => parseDecisionAnswers("systemone", questions, {}));
});

test("decision client: route, headers, hidden error bodies, cost header", async () => {
  let call;
  const ok = async (url, init) => {
    call = { url, init };
    return new Response(
      JSON.stringify({
        model: "jev",
        answers: { refund: { type: "noul", noul: 0.6, confidence: 0.6 } },
        usage: { input_tokens: 9, output_tokens: 0 },
      }),
      {
        headers: {
          "Content-Type": "application/json",
          "X-Request-Id": "req-1",
          "X-Gateway-Cost-USD": "0.0000004",
        },
      },
    );
  };
  const input = {
    key,
    format: "systemone",
    model: "jev",
    text: "I want my money back",
    questions: [questions[0]],
    image: png,
    requestID: "playground-2",
    signal: new AbortController().signal,
  };
  const out = await sendPlaygroundDecision(input, ok);
  assert.equal(call.url, "/v1/systemone");
  assert.equal(call.init.credentials, "omit");
  assert.equal(call.init.headers["TypeSafe-Danger-Zone-Images"], "true");
  assert.equal(out.requestID, "req-1");
  assert.equal(out.inputTokens, 9);
  assert.equal(out.costHeader, "0.0000004");
  assert.equal(out.answers[0].answer, "yes");
  await assert.rejects(
    sendPlaygroundDecision(
      input,
      async () =>
        new Response('{"error":{"message":"sk-live-secret"}}', { status: 422 }),
    ),
    (e) =>
      !String(e.message).includes("sk-live") && /422|refused/.test(e.message),
  );
});

test("review: OpenAI answers match by name and type only; unknown choices stay unreported", () => {
  const out = parseDecisionAnswers("decisions", questions, {
    answers: [
      { type: "choice", name: "renamed", choice: "calm" },
      { type: "predicate", name: "tone", probability: 0.9 },
      { type: "score", name: "urgency", score: 1 },
    ],
  });
  assert.equal(out[0].answer, undefined);
  assert.equal(out[0].probability, undefined);
  assert.equal(out[1].answer, undefined);
  assert.equal(out[2].answer, "medium");
  const invented = parseDecisionAnswers("gemini_decisions", questions, {
    answers: { tone: { type: "choice", choice: "furious", confidence: 0.5 } },
  });
  assert.equal(invented[1].answer, undefined);
  assert.equal(invented[1].confidence, 0.5);
});

test("review: valuation lookup follows pages and names an undisplayable known amount", async () => {
  const signal = new AbortController().signal;
  const offsets = [];
  const fetcher = async (u) => {
    const offset = new URL(u, "http://x").searchParams.get("offset");
    offsets.push(offset);
    const items =
      offset === "50"
        ? [{ request_id: "r1", state: "known", amount_usd: "0.5" }]
        : [{ request_id: "other", state: "known", amount_usd: "1" }];
    return new Response(
      JSON.stringify({ items, has_more: offset === "0", next_offset: 50 }),
      { headers: { "Content-Type": "application/json" } },
    );
  };
  const base = {
    features: { usage_valuation: true },
    canReadValuation: true,
    requestID: "r1",
    operation: "chat",
    model: "m",
    startedAt: Date.now(),
    streamed: false,
    signal,
    delays: [0],
  };
  assert.deepEqual(await resolvePlaygroundCost({ ...base, fetcher }), {
    state: "known",
    amountUSD: "0.5",
    source: "valuation",
  });
  assert.deepEqual(offsets, ["0", "50"]);
  const odd = await resolvePlaygroundCost({
    ...base,
    fetcher: async () =>
      new Response(
        JSON.stringify({
          items: [{ request_id: "r1", state: "known", amount_usd: "-1" }],
        }),
        { headers: { "Content-Type": "application/json" } },
      ),
  });
  assert.equal(odd.state, "unknown");
  assert.match(odd.reason, /cannot be displayed/);
});
