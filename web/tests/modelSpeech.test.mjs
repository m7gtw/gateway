import test from "node:test";
import assert from "node:assert/strict";
import {
  speechAlias,
  speechProblem,
  voiceOptions,
  voicesFromText,
  voicesToText,
  withSpeech,
} from "../src/modelSpeech.ts";
import {
  listSpeechVoices,
  speechVoicePattern,
} from "../src/playgroundMediaClient.ts";

const alias = { id: "tts", capabilities: ["audio_speech"], targets: [] };

test("an untouched speech alias saves without a speech block", () => {
  assert.equal(speechAlias(alias), true);
  assert.equal(speechAlias({ id: "chat", targets: [] }), false);
  assert.equal("speech" in withSpeech(alias, {}), false);
  assert.equal("speech" in withSpeech(alias, { delivery: "stream" }), false);
  // The limit belongs to buffer delivery and goes away with it.
  assert.equal(
    "speech" in withSpeech(alias, { delivery: undefined, buffer_max_mib: 8 }),
    false,
  );
  assert.deepEqual(
    withSpeech(alias, { delivery: "buffer", buffer_max_mib: 8, voices: [] })
      .speech,
    { delivery: "buffer", buffer_max_mib: 8 },
  );
  assert.deepEqual(withSpeech(alias, { voices: ["a"] }).speech, {
    voices: ["a"],
  });
});

test("declared voices are a comma-separated list without duplicates", () => {
  assert.deepEqual(voicesFromText(" af_heart, bm_george ,, af_heart"), [
    "af_heart",
    "bm_george",
  ]);
  assert.deepEqual(voicesFromText(""), []);
  assert.equal(voicesToText(["a", "b"]), "a, b");
  assert.equal(voicesToText(undefined), "");
});

test("the form refuses what the server would", () => {
  const withSettings = (speech) => ({ ...alias, speech });
  assert.equal(speechProblem(alias), "");
  assert.equal(
    speechProblem(withSettings({ delivery: "buffer", buffer_max_mib: 256 })),
    "",
  );
  assert.match(
    speechProblem(withSettings({ buffer_max_mib: 257 })),
    /1-256 MiB/,
  );
  assert.match(speechProblem(withSettings({ buffer_max_mib: 1.5 })), /MiB/);
  assert.match(speechProblem(withSettings({ voices: ["a b"] })), /Voice "a b"/);
  assert.match(
    speechProblem(withSettings({ voices: Array(257).fill("a") })),
    /At most 256/,
  );
  assert.match(
    speechProblem({ id: "chat", targets: [], speech: { voices: ["a"] } }),
    /audio_speech/,
  );
});

test("the voice picker lists one alias's voices once, with their details", () => {
  const voices = [
    {
      id: "Joanna",
      name: "Joanna",
      model: "tts",
      provider: "polly",
      provider_model: "neural",
      languages: ["en-US", "es-US", "fr-FR"],
      gender: "female",
      source: "provider",
    },
    {
      id: "21m00Tcm4TlvDq8ikWAM",
      name: "Rachel",
      model: "tts",
      provider: "eleven",
      provider_model: "eleven_v3",
      source: "provider",
    },
    {
      id: "Joanna",
      model: "tts",
      provider: "polly-2",
      provider_model: "neural",
      source: "provider",
    },
    {
      id: "alloy",
      model: "other",
      provider: "openai",
      provider_model: "tts-1",
      source: "built_in",
    },
  ];
  assert.deepEqual(voiceOptions(voices, "tts"), [
    { id: "Joanna", label: "Joanna · en-US, es-US · female" },
    { id: "21m00Tcm4TlvDq8ikWAM", label: "Rachel (21m00Tcm4TlvDq8ikWAM)" },
  ]);
});

test("every provider's voice names fit the Playground's pattern", () => {
  for (const voice of [
    "alloy",
    "21m00Tcm4TlvDq8ikWAM",
    "Joanna",
    "en-US-Ava:DragonHDLatestNeural",
    "Kore",
    "af_heart",
  ])
    assert.equal(speechVoicePattern.test(voice), true, voice);
  for (const voice of ["", "a b", '"><x>', "-leading"])
    assert.equal(speechVoicePattern.test(voice), false, voice);
});

test("voice discovery sends the typed key, keeps valid voices and fails quiet", async () => {
  const key = "gw_" + "a".repeat(64);
  const calls = [];
  const answer = (status, body) => async (url, init) => {
    calls.push({ url, init });
    return new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    });
  };
  const signal = new AbortController().signal;
  const voices = await listSpeechVoices(
    { key, model: "tts one", signal },
    answer(200, {
      object: "list",
      data: [{ id: "Joanna" }, { id: "bad id" }, null, { name: "no id" }],
      unavailable: [],
    }),
  );
  assert.deepEqual(voices, [{ id: "Joanna" }]);
  assert.equal(calls[0].url, "/v1/audio/voices?model=tts%20one");
  assert.equal(calls[0].init.headers.Authorization, `Bearer ${key}`);
  assert.equal(calls[0].init.credentials, "omit");
  assert.deepEqual(
    await listSpeechVoices({ key, model: "tts", signal }, answer(404, {})),
    [],
  );
  assert.deepEqual(
    await listSpeechVoices({ key, model: "tts", signal }, async () => {
      throw new Error("network");
    }),
    [],
  );
});
