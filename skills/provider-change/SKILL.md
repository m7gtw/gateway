---
name: provider-change
description: Add or change how m7gtw talks to a model provider (a preset, a wire protocol, a translation between API dialects, a field the gateway adds or rewrites, streaming, errors, usage or pricing), covering every case such a change must prove, from the dialect envelopes to one real call within the spend ceiling.
---

# Provider change

A provider change is any change to what the gateway sends to a provider or reads back from it. A stand-in proves the gateway's logic; only a real call proves the integration, so a provider change needs both. Use this skill with [gateway change](../gateway-change/SKILL.md), which covers the general cycle, and the [gateway package guide](../../internal/gateway/AGENTS.md), which holds the request-path contracts (passthrough, network profiles, credential pools, no automatic replay of a started stream).

## Where provider code lives

| Part | Code | Proving tests |
| --- | --- | --- |
| Presets: base URL, key variable, protocol, per-provider quirks | `internal/config/provider_presets.go` (curated); `provider_presets_generated.go` is generated, never edited | `TestProviderPresetsAreWellFormed`, `TestApplyPreset` |
| Wire protocols and their authentication options | `internal/config/provider_protocols.go`, `provider_auth.go` | `TestProviderProtocolCatalogParity`, `TestProviderAuthConsumedOptions` |
| Dialect translation: ingress `chat`, `responses`, `messages`, `generate_content`; upstream `openai`, `openai-responses`, `anthropic`, `gemini`, `cohere`, `bedrock` | `internal/gateway/translate_ingress.go`, `translate_chunks.go`, `ingress_*.go`, the per-provider adapters (`anthropic_chat.go`, `gemini_chat.go`, `cohere_chat.go`, `bedrock.go`, `responses_chat.go`) | `TestTranslationMatrix*` (fakes in `translation_fakes_test.go`), `TestStreamTranslationGolden` |
| Usage from JSON answers and streams | `internal/gateway/usage.go`, `stream_usage.go` | `stream_usage_test.go` with recorded streams in `testdata/stream-usage/`, `TestTranslatedUsageRecorded` |
| Pricing and valuation | the price catalogs and `internal/usagerepo/valuation.go` | `TestGeneratedPresetPricingUsesCostMapKey`, `TestStreamValuationGolden`, `TestValuationGolden` |
| Error relay | `internal/config/provider_errors.go` (`security.provider_errors`) and the dialect encoders | `TestTranslationMatrixUpstreamErrors`, `TestTranslationMatrixMidStreamError`, `TestTranslationMatrixConnectionCut`, `TestProviderErrorPolicyYAML` |

## The cases a change covers

Name the cases the change touches in its description, with the test that proves each; "not applicable" needs a reason.

1. **Capability declared before dispatch.** The route, media, limits and upstream path are declared ([capabilities](https://m7gtw.com/docs/features/capabilities/)); a request the target cannot serve is refused before anything is sent, and a translation that loses information says so in its canonical loss report and the `X-Gateway-Translation` header ([protocol translation](https://m7gtw.com/docs/features/protocol-translation/)).
2. **Every dialect envelope.** A new upstream or ingress dialect joins `upstreamDialects` or `ingressDialects` in `translation_fakes_test.go`, with a fake of its API, so every cell of the matrix runs: text and a tool call, JSON and SSE. Each answer reads in the ingress's own shape with the same text, tool call and usage the provider reported (cached tokens wherever the dialect can carry them). A changed field is checked in every cell it reaches, not only in the dialect that prompted the change.
3. **Streaming.** The stream answers `text/event-stream`, ends with the ingress's own terminal event, and carries usage the way that dialect reports it. A provider error in the middle of a stream reaches the client in the ingress's error shape; a cut connection is never reported as a complete answer; a client that leaves ends the provider connection (`TestTranslatedStreamClientCancel`). A started stream is never replayed. A change to how bytes are translated updates the translation golden (below) and reads every changed line of its diff.
4. **Errors.** A provider error before the answer comes back with its status in the ingress's error shape, for every cell. Credential-looking fields of a provider error are relayed as `[redacted]` under `security.provider_errors`. A refusal before any work is a known zero; a send without an answer, or an answer with a status that may come after work, is unknown, never estimated and never retried as if nothing had been sent.
5. **Usage.** Input, output, cached and reasoning tokens are read from the provider's own fields, in JSON and in the stream; a count the provider did not report stays unknown, never zero. One usage record per provider send, fallbacks included.
6. **Pricing.** A preset's prices resolve through its pricing key; a new priced unit or field gets a valuation golden case at a published-shaped price, and the test names the price page it was taken from (`SourceURL`), so a unit a thousand times off shows in the diff.
7. **A new member reaches every list.** A new protocol, preset, parameter or dialect is a new member of an enumerated set: follow [identity keys and enumerated sets](../gateway-change/SKILL.md#identity-keys-and-enumerated-sets) and check every guard, telemetry table, OpenAPI enum and docs table that lists its siblings.
8. **Documentation.** The provider and capability pages on the site, the OpenAPI when a route or field changes, and a CHANGELOG entry.

## Recordings and goldens

- **Record the real answer once.** Keep the raw bytes a real call returned (a JSON body or an SSE stream) under `internal/gateway/testdata/`, with every credential removed, volatile IDs replaced and the model renamed when its name is not the point, and a comment saying what was recorded and when. Replay it in a deterministic test, as `TestValuationOfARecordedResponsesStream` does with `testdata/stream-usage/openai-responses-text-2026-11.sse`. A recording never holds a key, an account ID or a person's content, and never a credential-shaped literal.
- **Goldens change only on purpose.** Regenerate on the reference build, then read every changed line of the diff:

  ```sh
  go test ./internal/gateway -run '^TestStreamTranslationGolden$' -update-stream-translation-golden
  go test ./internal/gateway -run '^TestStreamValuationGolden$' -update-stream-valuation-golden
  go test ./internal/usagerepo -run '^TestValuationGolden$' -update-valuation-golden
  ```

  A golden line that changed and that nobody can explain is a defect, not an update.

## One real call within the ceiling

A change to how the gateway talks to a provider is verified with real calls to that provider before it is reported done.

- **The fewest calls and tokens that prove the point.** State the count and the expected cost in the test's comment, as `TestCostSurfacesRealOpenAI` does ("Two calls of a few tokens each"), and stay within the spend ceiling set for the change; report the count and the cost with it.
- **The shape of a real-call test.** It lives in a `*_realcall_test.go` file and reaches the provider only through `internal/realcall`: the session runs only with `GATEWAY_TEST_REAL_CALLS=1` and a `GATEWAY_TEST_REAL_CALL_TASK`, charges each billable call to that task's ledger at its plan's bound, and refuses a call past `GATEWAY_TEST_REAL_CALL_CEILING_USD` before it is sent. Every variable of a live run carries the `GATEWAY_TEST_REAL_` prefix, which the gate's fixture refuses (`reject_paid_opt_ins` in `scripts/test_services.py`), so a paid call never runs inside a gate; `TestPaidCallsGoThroughTheSession` fails a test that reads a key or decides to spend on its own. Keys come from the environment or, with `GATEWAY_TEST_REAL_KEYS_FILE`, the keys file as data; a key never reaches argv, a log, a trace, a screenshot or a recording. A recorded call replays offline in the fast gate; re-record with `python3 scripts/record-provider-calls.py --task <task> --keys-file <keys file>`.
- **What the real call proves.** That the provider accepts the request the gateway now sends and that the gateway reads its real answer: the status, the text or tool call, the usage fields and, for a stream, the terminal event. Keep what it returned as a recording (above) so the deterministic tests replay the same shape.

Usage, valuation and anything a caller is billed also follow the [money-path change skill](../money-path-change/SKILL.md).

## Verify

```sh
go test ./internal/config -run 'Provider|Preset' -count=1
go test ./internal/usagerepo -run '^TestValuationGolden$' -count=1
python3 scripts/with-test-services.py -- go test ./internal/gateway -run 'TestTranslationMatrix|TestTranslated|TestStreamTranslationGolden|TestStreamValuationGolden|TestValuationOfARecorded|StreamUsage' -count=1 -v
GATEWAY_TEST_REAL_CALLS=1 GATEWAY_TEST_REAL_CALL_TASK=<task> GATEWAY_TEST_REAL_KEYS_FILE=<keys file> go test ./internal/gateway -run '^<RealCallTest>$' -count=1 -v
```

The gateway package embeds the console build (`npm --prefix web ci && npm --prefix web run build` first), and its usage tests that write to PostgreSQL skip without the owned fixture. Read the `-v` output: a `--- SKIP` line means a test did not run, and is not a pass.

## The review record

What a provider change touches of usage, pricing and valuation (`internal/gateway/usage*.go`, `stream_usage*.go`, `valuation_*.go`, `internal/usagerepo/`) is on the list of sensitive paths (`scripts/sensitive-paths.txt`, area `money`), so the pull request's description carries the record of its review by a second reader, and the integration pipeline and the CI refuse the change without it ([AGENTS](../../AGENTS.md) rule 2, [CI](../../docs/ci.md#sensitive-paths-and-the-review-record)):

```markdown
## Review record

- Reviewer: who read it and did not write it (a second agent that did not write the change counts)
- Read: what they read, naming the money area
- Result: the verdict, and what was found and settled
```

The review itself follows the [change review](../change-review/SKILL.md) skill; a provider change that stays outside those paths needs no record in the description, and still gets its second reader. The reviewer checks how usage is read from each dialect's answer and stream, and that an unknown count stays unknown.
