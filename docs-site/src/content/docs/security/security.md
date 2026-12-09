---
title: "Product security controls"
description: "What the gateway does to protect keys, data and access, layer by layer, and what is left to whoever operates it. For an evaluation view (vendor, compliance),..."
---

What the gateway does to protect keys, data and access, layer by layer, and what is left to whoever operates it. For an evaluation view (vendor, compliance), start with the [trust center](/docs/security/trust/).

- When in doubt, the gateway denies, and a flag never grants permission.
- API keys are stored only as SHA-256; provider credentials saved through the console are encrypted with AES-256-GCM.
- Provider error answers are scrubbed so they never quote the connection's credential.

## The principle

When in doubt, the gateway denies. A flag turns on a feature, but it **never grants permission**. An unknown route or role is denied, even for an admin. If the database needed to decide is down, the response is `503`, not granted access.

**An administrator does not execute code on the server.** The console and the API configure providers, MCP, guardrails and alerts, but none of that starts a program or loads a plugin. The gateway only starts the `aws` and `az` CLIs, with a fixed subcommand, to read cloud credentials in development. A test in the release gate fails any new path.

## API keys

- Generated on the server with a CSPRNG, shown **once** (`Cache-Control: no-store`) and stored only as SHA-256, in the YAML or in PostgreSQL.
- Every key belongs to a team and has allowed models, route scopes and an expiration.
- **By default, valid managed keys are looked up in the database on every request**, and a found key is not positively cached: revocation takes effect on the next call, on all replicas.
  - **Managed credential cache.** The separate default-off [managed credential cache](/docs/features/managed-key-cache/) adds bounded verified positive snapshots for its restricted bearer profile. Its explicit TTL/stale window changes revocation latency, while financial/attribution-sensitive profiles, JWT/ephemeral issuing checks and administrative sessions remain live.
  - **Negative cache.** Only a bearer that matched no usable key is remembered by the existing negative cache, by its SHA-256 hash and for 5 seconds (at most 4,096 per replica), so a client repeating a wrong key does not reach the database each time.
  - **Negative cache after a change.** Creating or rotating a key clears that memory on the replica that does it; a key whose owner is reactivated through SCIM can take up to 5 seconds to work again on the other replicas.
  - **Database pool share.** Lookups that do reach the database use at most half the connection pool at once. Beyond that a request waits within its 2-second budget and gets 503 with `Retry-After: 1`, so a flood of distinct random bearers cannot starve usage, quota and configuration work.
- What a key can do is the intersection of the key with the team policy and the organization ceiling, checked on every request.
- Rotation with limited overlap (up to two active secrets): see [rotation](/docs/features/key-rotation/).

## Provider credentials

- In the YAML, they are references to environment variables. Through the console, they are stored **encrypted** in PostgreSQL with AES-256-GCM and a master key kept in the cluster Secret.
- No read returns the secret: only metadata.
- A blank key retains a credential only across static-key edits. A successful switch to identity/no-auth clears the local ciphertext; returning to static requires a fresh key. An explicit YAML revert can restore its declared reference. Invalid input, a stale version or denied access must not erase metadata/key material. See [provider edits](/docs/features/providers/#editing-a-connection).
- **The client's credential never reaches the provider.** The gateway replaces the client's `Authorization` with the connection's credential on every route.
- **No other client header reaches a provider unless the operator lists it.** Every other header, `anthropic-workspace-id` included, is forwarded only to a provider whose `forward_client_headers` names it ([forwarded client headers](/docs/features/providers/#forwarded-client-headers)). Credential, cookie, hop-by-hop, framing, tracing, gateway and AWS signing headers can never be listed.
  - **`anthropic-beta`** is the one built-in exception, on the Messages and token-count routes. It is forwarded to `anthropic` connections when it is a well-formed, comma-separated list of feature names of at most 1,024 characters, and dropped otherwise. It names API features and carries no credential, and without it Anthropic refuses request fields that clients such as Claude Code send.
  - **The realtime WebSocket handshake** is the exception that relays the client's other headers with the upgrade. It drops every credential, cookie, `X-Gateway-*`, `Proxy-*` and `x-amz-*` header and the connection's own auth header, so no client credential reaches the provider there either.
- Back up the database **together** with the master key; rotating the master key requires re-encrypting the records.
- Credentials can also come from secret stores (Vault, Conjur, AWS, Google, Azure): see [cryptography](/docs/security/cryptography/).

### Cloud credentials and custom endpoints

- A cloud identity is only presented to that cloud's official hosts: Entra ID tokens to Azure OpenAI/AI Foundry, Google tokens to Vertex AI, AWS signatures to `bedrock-runtime.<region>.amazonaws.com` (and SageMaker Runtime). A configuration typo cannot send them elsewhere.
- The one exception is explicit: a Bedrock connection with `custom_endpoint: true` (VPC interface endpoint, corporate proxy, test mock). It is accepted **only from the YAML**: the admin API and the console cannot set it, a console override keeps it only while it keeps the YAML URL, and a stored override never carries it. A console takeover therefore cannot point AWS credentials at another host.
- Why it matters: the custom host receives the SigV4-signed request, which AWS accepts again for several minutes (the signature's validity window), plus the session token in a header; with a Bedrock API key it receives the key itself. Point it only at a host you control, over https. Plain http needs a second flag, `allow_insecure_http`, and is limited to local hosts for tests and mocks.
- The signed request never follows a redirect (a provider redirect answers 502), a custom endpoint needs an explicit signing region, and its URL cannot carry a query, a fragment, user info, or a link-local or cloud metadata address ([providers](/docs/features/providers/#custom-endpoint)).
- On a signature mismatch AWS answers with the canonical request it expected, session token included. The gateway replaces every AWS authentication error of a SigV4 connection with a fixed message on every route, so that material never reaches an API client.
- **Provider errors never quote the connection's credential**, and never relay a credential-named field or a URL signature: see [provider error redaction](#provider-error-redaction).

## Provider error redaction

Some providers repeat the key they rejected: OpenAI's `401 invalid_api_key` says `Incorrect API key provided: sk-proj-****abcd`, the prefix and the last four characters. The gateway scrubs provider error answers so they never quote the connection's credential, and never relay a credential-named field or a URL signature.

### What is scanned and how the body is read

- **Which answers.** On every inference route, and on the realtime handshake, the gateway scrubs each provider answer with an error status (400 and above) before relaying or translating it. Successful answers are not scanned.
- **JSON text.** The body is read as JSON text: an escape counts as the character it stands for (`\/` is `/`, `+` is `+`, `…` is `…`, `\n` is a line break). A redaction replaces the escape together with the rest, so the body stays valid JSON.
- **Words.** A word is a run of letters, digits, `-`, `_`, `*` and `#`.
- **Layers.** Two layers, [by shape](#by-shape-whatever-the-credential) and [by the credential sent](#by-the-credential-sent-on-that-call), decide what becomes `[redacted]`. Anything either of them redacts is redacted, and redactions that touch become one `[redacted]`. Two more layers, [by field name and by URL parameter](#credential-named-fields-and-url-signatures), run in the same scrubber.

### By shape, whatever the credential

A word becomes `[redacted]` when any of these holds:

- it starts with a listed public prefix (below) and has at least 20 characters;
- it has two or more consecutive `*` or `#` and at least one other character (`sk-proj-****abcd`, `****wxyz`, `te***`, `***Kd3`, `te***-latest`, `####abcd`);
- it has at least one character other than `*` or `#` right before or right after a mask run. A mask run, raw or JSON-escaped, is two or more dots or one mask glyph: an ellipsis `…`, a bullet `•`, a black circle `●`, a middle dot `·` or a bullet operator `∙`. So `AIza…abcd` becomes `[redacted]…[redacted]`, `tenant-Q7x9... is` becomes `[redacted]... is` and `●●●●abcd` becomes `●●●●[redacted]`;
- it is joined by a single dot to a redacted JWT-looking word, so a JWT `eyJ….eyJ….signature` becomes `[redacted].[redacted].[redacted]`. The rule is transitive: every word of a single-dot chain that starts with a JWT-looking word goes, however many follow (`eyJ….a.b.c` becomes four `[redacted]` joined by its dots).

Dots and mask glyphs between words stay; stars and hashes inside a word go with it. A single `#` (`#12`, `a#b`) decides nothing, and `x` is not a mask character (`xxxx` and `0x1f` are too common).

The listed public prefixes are:

- `sk-`, with `sk-proj-`, `sk-svcacct-`, `sk-admin-`, `sk-ant-`, `sk-ant-api03-`, `sk-ant-admin01-` and `sk-or-v1-` listed for their length;
- `AIza`, `gsk_`, `xai-`, `fw_`, `hf_`, `r8_`, `pplx-`, `nvapi-` and `csk-`;
- `ABSK` and `bedrock-api-key-`, the starts of an Amazon Bedrock API key;
- `eyJ`, the start of a JWT.

### By the credential sent on that call

This layer compares the credential only through units a caller cannot guess. The credential is the value of each credential header the gateway set on the call, without a `Bearer`, `Token`, `Key` or `Basic` scheme. What is matched depends on its kind:

| Kind of credential | How it is matched |
| --- | --- |
| Structured or short-lived token | Only whole |
| Static key | Whole and, when it is at least twice the block length N, by aligned, non-overlapping blocks |
| Basic credentials | Only whole, and only with at least 16 unknown characters in the password (or the user, when the password is empty) |

#### Structured and short-lived tokens

These are matched **only whole**:

- an Entra ID or Google ADC access token (connections with `auth.type` `azure_entra` or `gcp_adc`);
- any JWT (a value that starts with `eyJ` and has two or more dots);
- any Amazon Bedrock API key (`ABSK…`, `bedrock-api-key-…`, including the `bedrock_*_api_key` presets).

Their text is largely predictable (a JWT header and claims, base64 of a fixed URL layout), so no piece of them is compared. A token longer than 8,192 characters is matched by its last 8,192, which hold a JWT's signature. The shape layer covers the pieces (`eyJ…`, `ABSK…`, `bedrock-api-key-…` words of 20 characters or more, and masks).

#### Static keys

A static key is matched whole and, when it is at least twice the block length N, by **aligned, non-overlapping blocks** of N characters.

- **Block length.** N is 24, or the key's public prefix plus 16 when that is longer, and at most 32 (at least 29 for `sk-ant-api03-` and 31 for `sk-ant-admin01-`).
- **Public prefix.** The longest listed prefix the key starts with or, when longer, the key up to its last `-` or `_` within its first 16 characters (an unlisted constant start such as `tenant-` or `acme_live_`).
- **Cutting.** The key is cut into ⌊length/N⌋ blocks: the first half aligned from its start (offsets 0, N, 2N…), the second half aligned from its end. The first and the last N characters are each a block, and the length mod N characters left over sit unmatched between the two halves.
- **Blocks left out.** A block in which fewer than 16 characters are neither the public prefix nor a known marker (`T3BlbkFJ`, the base64 of "OpenAI" that legacy and project OpenAI keys carry) is not matched. When a block is left out, the whole value is matched only if at least 16 of its unknown characters lie outside the matched blocks, since otherwise a caller who learned those blocks could complete the rest cheaply.
- **Short keys.** A key shorter than 2N is matched only whole, and a whole value only when it has at least 16 characters past its prefix and markers, as many as a block. The reason is that one request can test many whole values at once ([batched guesses](#batched-guesses)). A key with fewer is not matched at all.

#### Basic credentials

Basic credentials (the base64 of `user:password`) are matched **only whole**, and only when the password alone (or, when the password is empty, the user) holds at least 16 characters that are neither a public prefix nor a known marker. The public prefix is as for a key: a listed prefix, or the password up to its last `-` or `_` within its first 16 characters.

- **Why only the password counts.** A caller may know the user (an account name, an email address, a fixed `apikey`), so only the password counts as unknown. The exception is an empty password: a key sent as the user (`curl -u "KEY:"`) is the secret, and then the user counts instead.
- **Too few unknown characters.** With fewer such characters nothing of the credential is compared and only the shape layer applies.
- **Decoding.** The value is read as base64 in the standard or the URL alphabet, padded or not. A value that does not decode, or that decodes to anything but `user:password` text (valid UTF-8 without control characters, as RFC 7617 requires), is matched whole like a token, with the same 16-character minimum.
- **Why opaque values are matched whole.** An opaque token sent as Basic decodes to random bytes, and about one 32-character token in sixteen holds a `:` among them by chance.
- **Counting.** Characters are counted as Unicode characters, not bytes (`ç` is one character in two bytes).

:::caution[Human-chosen passwords]
A human-chosen password carries far less entropy than its length: 16 characters of words, names or dates are nowhere near 95 bits, so Basic credentials are not a safe whole value with a short or human password. Prefer a random password of 24 characters or more, or a token.
:::

### How a matched unit is redacted

- **Anywhere in the body.** A unit is found anywhere in the body, whatever surrounds it and across the `/`, `+`, `=` or `.` the credential contains. Every word it touches is redacted whole along with the separators it covers, so a full Bedrock-style secret key `a0FQ+SUt/...=` becomes one `[redacted]`.
- **Very long words.** In a word longer than 65,536 characters, the piece the unit ends in and every later piece of the word are redacted.
- **Exact match.** The match is exact (case matters) and never spans a space, a line break or a non-ASCII character; a credential that contains a space is matched part by part.
- **Signed schemes.** SigV4 and OCI send no reusable secret and rely on the shape layer and, for AWS, on the [fixed AWS error message](#cloud-credentials-and-custom-endpoints).
- **The rest of the answer.** The status, the headers the route relays and the rest of the body are unchanged, so the JSON shape and the `type`, `code` and `param` fields stay as the provider sent them. The provider's `Set-Cookie` is dropped.

The shape and credential layers do not recognize:

- a piece of a static key that contains no whole block (any piece of a key shorter than 2N, and elsewhere a piece of up to 2N−2 characters, or up to 2N−2 plus the leftover characters across the middle), and any piece of a structured token or of Basic credentials, that the provider prints with no mask or listed prefix touching it;
- a key or Basic password with fewer than 16 characters past its public structure, even whole;
- a visible end separated from its mask by another character (`sk-proj-**** abcd` keeps `abcd`);
- an end described in prose (`key ending in abcd`);
- a URL-encoded mask (`%2A`) and mask glyphs other than those listed;
- a credential the provider transforms.

### Streamed and compressed error answers

- **Streams stay streams.** An SSE error event is relayed as soon as it ends.
- **What is held back.** The scrubber holds back only:
  - a word that may still continue (at most 65,536 characters: a longer word is judged in pieces of that size, cut at fixed offsets from its start);
  - a dot that may start a mask;
  - each visible character until a space, a line break or another character outside visible ASCII arrives, or 8,191 more characters do (the longest whole value is 8,192).
- **Compressed answers.** An error answer that arrives compressed cannot be scanned, so its body is replaced with a withheld-body error in the provider's own dialect, carrying the marker `provider_error_encoded` (the status stays).
- **When an answer arrives compressed.** That happens when a connection sets `Accept-Encoding` as a fixed header, or when a provider labels an answer with a `Content-Encoding` the gateway did not ask for. Otherwise the gateway's HTTP client decodes compressed answers itself, and the realtime handshake no longer forwards the client's `Accept-Encoding`.

### Credential-named fields and URL signatures

Two more layers run in the same scrubber, on every provider error answer and in the same streamed pass. Both decide from the body alone, never from the credential, so they add no guessing oracle.

#### By field name

- **What is redacted.** A string value whose key contains one of the names in `security.provider_errors.credential_field_names` becomes `[redacted]`, and so does every string of an array under such a key (`"Authorization": ["Bearer …"]`, the shape of echoed HTTP headers).
- **Where it looks.** At any depth, in event-stream error events, one level down in JSON the provider quotes inside a string (`"message": "upstream: {\"password\": \"…\"}"`), and in Python-style mappings it quotes with single quotes (`{'api_key': '…'}`).
- **How keys compare.** In lowercase letters and digits, so `connectionString`, `connection_string` and `Connection-String` are all `connectionstring`, whatever their length.
- **Quotes cannot switch it off.** The layer does not count quotes to know whether it is inside a string, so a quote the provider reflects from the request cannot switch it off. It cuts the text at each quote and redacts the text between two quotes when the text two quotes earlier contains a name and the text in between is only whitespace and one `:` (and, for an array, a `[`).
- **Line breaks.** A raw line break ends a redacted value, since a JSON string cannot contain one.
- **Non-strings.** Numbers, booleans, `null` and objects are relayed as they are, so `"token_count": 3` stays readable.

The default list is `password`, `passwd`, `passphrase`, `secret`, `apikey`, `accesskey`, `privatekey`, `accountkey`, `sharedkey`, `subscriptionkey`, `licensekey`, `signingkey`, `encryptionkey`, `masterkey`, `connectionstring`, `authorization`, `credential`, `accesstoken`, `refreshtoken`, `sessiontoken`, `bearertoken`, `idtoken`, `sastoken`, `authtoken`, `apitoken`, `securitytoken`, `clienttoken` and `cookie`.

None is a bare `key` or `token`: `cache_key`, `key_id`, `token_count`, `token_type` and `token_expires` stay readable, which is why a name must have at least 6 letters and digits.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `security.provider_errors.credential_field_names` | The 28 names above | A list of at most 64 names, each 6 to 64 letters and digits once compared in lowercase; an empty list turns this layer off | A list in the YAML replaces the default. Read at boot and shown read-only in `GET /config` (`provider_errors`) and on **Data governance → Provider error redaction** |

```yaml
security:
  provider_errors:
    # Replaces the default list; [] turns the field-name layer off.
    credential_field_names: [password, apikey, connectionstring]
```

#### By URL or connection-string parameter

After a `?`, `&` (also written `&amp;`) or `;`, with or without a space in between, the value of these parameters is redacted up to the next `&`, `;`, quote, space or bracket, and the rest stays:

- `sig` (an Azure SAS URL), `signature`, `X-Amz-Signature`, `X-Amz-Security-Token`, `X-Amz-Credential`, `X-Goog-Signature` and `X-Goog-Credential`;
- any parameter whose name contains a listed name (`access_token=`, `AccountKey=`, `SharedAccessKey=`).

A parameter whose name contains a listed name is also redacted at the start of the body or right after a quote (`Password=…;Server=db`). JSON quoted inside a string never outlives that string: a raw quote ends whatever was open one level down, so the body stays valid JSON.

#### What the field and parameter layers leave

These are relayed unless the shape or credential layers catch them:

- a secret under a name the list does not cover;
- a number under a credential name;
- strings in nested arrays (`[["…"]]`) and strings after an object inside a named array;
- JSON quoted two levels deep;
- a URL-encoded nested URL (`%26sig%3D…`);
- a parameter under another name.

A value broken by a raw line break (invalid JSON) is redacted only up to the break. A harmless value under a covered name, or under any name that contains one (`"secret_type": "bearer"`, `SharedAccessKeyName=…`, `secretary=…`), is redacted too.

### Why a redaction is not a guessing oracle

**No redaction tells a caller whether its guess was right.** The presence of `[redacted]` is observable, so a provider that reflects client-chosen text into its error (OpenAI quotes an invalid field value back) could otherwise be used as an oracle. A caller sends a guess at a piece of the credential, the provider echoes it, and whether the gateway redacted it tells the caller if the guess was right.

The scrubber therefore compares the credential only with units a caller cannot guess, given everything it can know or predict.

- **Shape layer.** It reads only the body, so the right guess and a wrong guess of the same shape come out the same, both redacted or both untouched. That holds whatever the provider does to the value: adds its own text (`GUESS-latest`, `model-***Kd3`), masks it, truncates it or changes its case.
- **Credential layer.** It is as strong as its weakest unit, and the units are chosen so that this is a stated number. Every matched unit, a block or a whole value, holds at least 16 characters that are neither a public prefix, a known marker nor (for Basic credentials) the user. That is at least 64 bits for a hex key and about 95 bits for letters and digits (16 random characters of a 62-letter alphabet).
- **Blocks never overlap.** Learning one block (by sending all of it) tells nothing about any other: there is no chain in which a known window leaves the next with a single unknown character, which is what made the earlier overlapping windows as weak as the most predictable one.
- **Whole value and blocks.** The whole value contains the blocks, so learning a block leaves it the unknown characters of the others. The layer's strength is the smaller of its weakest block and the whole value of a key too short for blocks.

#### Batched guesses

One request can test many guesses at once: a provider that reflects a large body echoes every guess in it, and the position of a `[redacted]` tells which one matched.

- **Separated guesses.** A request tests about the body's length divided by the guess's length.
- **Unseparated guesses.** Up to one guess per character. In a body with no space or line break every offset starts another window, and a de Bruijn sequence packs a different guess at each one, for a unit with no public start (a key without a prefix matched whole, for example).

| Measure | Value |
| --- | --- |
| Worst case | About 2^20 guesses per MiB of reflected body |
| Requests to find 16 unknown letters and digits | About 2^75 |
| Requests to find 16 hex characters | About 2^44 |

That is why a whole value needs as many unknown characters as a block. With the earlier minimum of 8, a key with 8 to 15 unknown characters, or a Basic credential with a known user and a short password, could be tested thousands of candidates at a time (`alice:k9` was recovered in one request). Structured and short-lived tokens are compared only whole, because their pieces are mostly predictable text.

#### No timing or size channel

- **Fixed limits.** Where words end, the size of the pieces of a long word and how long output is held use one fixed alphabet and fixed limits, never the credential's own characters or length, so they carry nothing either.
- **No request input.** The scrubber is never given the client's request: with no short credential-dependent decision left there is nothing to exempt, and no work proportional to the request can depend on the credential.
- **Constant work per character.** The work per character does not depend on what the body shares with the credential. Each character advances one rolling hash per block length and one per whole value, and only a hash hit compares characters, without stopping at the first difference. A hit is a match, which the output shows anyway, or a collision under a hash base drawn at random per process.
- **Earlier matcher.** A Knuth-Morris-Pratt matcher used before did more work after text that matched more of a whole value's start, a timing channel per character around the block guarantee.
- **Repeated values.** A whole value that repeats itself in the body compares only the characters past its previous match, so the cost stays linear, and a match marks each held segment once.

#### Memory and measured cost

Memory is bounded per scrubber, whatever the body's size, but the 65,536-character limit counts characters, not bytes.

| Worst case | Memory |
| --- | --- |
| A held word of JSON escapes (`a` is six bytes) plus the 8,191 characters held after a cut piece | About 464 KiB of body |
| Every visible character between words is a pending segment until 8,191 more characters arrive (`a/a/…`) | About 330 KiB |
| One scrubber, with the relayed output, the read chunk and a 16 KiB hash ring | Well under 2 MiB |

Measured on this change, an 8 MiB error body of any shape took under 0.5 s and at most 896 KiB of buffers in all (464 KiB of body and 328 KiB of segments at most). The shapes measured were one 8 MiB word, one word of escaped letters, a separator every other character (raw or escaped), a mask every three characters, repeated genuine echoes, near misses of the credential and of a whole-only token, a credential that repeats itself, and one byte per read.

#### What remains

1. **Over-redaction**, accepted so that no short decision depends on the credential. Any word next to a mask-looking run goes, so prose such as `Loading...` or `wait..ok`, a range such as `1..10`, Markdown bold `**bold**`, an exponent `2**10`, `C##`, a word of 20 characters or more that starts with a listed prefix (`eyJ` included) and every word of a single-dot chain that follows one become `[redacted]`, in reflected text too. It only ever replaces text.
2. **Under-redaction of fragments.** A provider that prints a piece of a static key containing no whole block, or any piece of a structured token, with no mask or listed prefix touching it, relays it. Aligned blocks match a fragment only from about 2N characters (a key shorter than 2N only whole), and the leftover characters between the two halves are matched only as part of the whole key or of the word a block touches.
3. **Whole-only units.** A structured or predictable token (JWT, Entra or ADC token, Bedrock API key) and Basic credentials are compared only whole, so a provider that prints part of one unmasked relays that part unless a listed prefix or a mask touches it. Basic credentials whose password (or, with an empty password, user) has fewer than 16 characters past its public structure are not compared at all; a human-chosen password of 16 characters or more is still weaker than its length suggests.
4. **Predictability the gateway does not know weakens a block.** A hex key has 4 bits per character (16 hex characters are 64 bits). A constant start longer than 16 characters, or structure inside the key other than the listed prefixes and the `T3BlbkFJ` marker, leaves a block fewer unknown characters than 16.
5. **Unrecognized forms.** An end described in prose (`key ending in abcd`), a mask glyph not in the list (other Unicode bullets, squares or `x` runs) and a URL-encoded mask are not recognized.
6. **Transformed credentials.** A provider that transforms the credential itself (base64, a case change, Unicode normalization, URL encoding, or splitting it with spaces) defeats the units, and only what keeps a mask is still caught by shape.
7. **Guessable credentials.** A credential short enough to guess is not protected by any of this: a static key with fewer than 16 characters past its prefix and markers, or a Basic password with fewer than 16, is not matched at all, so only the shape layer applies to it.
8. **Pieces compose.** A fragment the provider prints unmasked (with no mask or listed prefix touching it, as in item 2) reveals those characters and leaves every block it overlaps with fewer unknown ones. Batched guesses (many per request, as above) can then complete them, block by block. This is inherent to matching non-overlapping blocks, and no provider known to the gateway prints an unmasked piece of a key.

:::note
The connection credential is the operator's, not the tenant's; a provider that quotes request input in its errors is still best avoided.
:::

## Tools that name a model

A provider tool such as the Anthropic advisor (`advisor_20260301`) or the Responses `image_generation` tool makes the provider call a second model inside one request. The gateway resolves that model through the caller's allowed models, team policy, organization ceiling and aliases exactly like the top-level `model`, and sends the provider's name for it.

It refuses the request before any provider call when that model is not allowed (`403 model_forbidden`, naming the tool), cannot be priced under a budget, or cannot be capped under a request ceiling. A tool that names a model on any other route, and on native passthrough, is refused. No flag turns the check off. See [tools that name a model](/docs/features/capabilities/#tools-that-name-a-model) and [passthrough](/docs/features/passthrough/#tools-that-name-a-model).

## Destinations and network (SSRF)

- Provider, MCP, alert and JWKS URLs are defined by administrators, never by the client.
- Where the gateway makes outbound calls to configured destinations (MCP, alerts, OAuth, JWKS), it validates **every** resolved IP and connects directly to the validated IP, does not follow redirects, and refuses loopback, link-local, cloud metadata and undeclared private networks.
- HTTP without TLS is accepted only for local destinations, with an explicit development option.
- In production, also control the cluster's network egress.

## Standalone readiness probe

The [healthcheck CLI](/docs/reference/cli/#healthcheck) accepts only operator-selected HTTP(S) targets with a validated authority and no credentials, query or fragment.

- It follows no redirects, attaches fresh correlation/W3C IDs, sends no provider authorization and emits only fixed failure categories/status plus IDs.
- Raw transport errors, target URLs and configuration filenames are never included.
- Internal addresses are intentionally allowed for this operator utility; its syntax validator is not the public-request outbound trust policy.
- No target is exposed in the read-only startup API/console summary.
- An explicit environment target bypasses file loading only for the standalone utility; full server startup still validates latent YAML.

## Custom permission ceilings

[Custom roles](/docs/features/custom-roles/) restrict an existing named-user role; they never grant administration, team membership or inference access. PostgreSQL authority is checked on each request and again under mutation locks. Configuration inventories use an explicit permission projection, and scheduled key activation rechecks withdrawn rights. Keep an unbound recovery administrator and upgrade all replicas before enabling this profile.

## Console

Captured-conversation [Playground handoffs](/docs/features/playground/#open-a-captured-conversation) are volatile and bound to the current console session/access generation. Logout invalidates them before awaiting the server; old asynchronous responses cannot populate another identity. A failed logout explicitly reports uncertain server revocation rather than claiming the session ended.

- Session in an `HttpOnly`, `SameSite=Strict` cookie, up to eight hours, `Secure` over HTTPS. The token is never kept in the browser.
- Every write requires the role's permission, `X-CSRF-Token` and the same origin.
- **Role, state and teams are re-read from PostgreSQL on every request**: deactivating someone or downgrading their role takes effect on the next request. A database failure denies the session.
- The CSP allows only the embedded scripts and styles, by hash. No `unsafe-inline`, `unsafe-eval` or resources from another origin.
- Configuration responses never include key hashes, secret variable names or credentials; URLs are returned without query and fragment.
- The bootstrap admin token exists for recovery: keep its value out of Git. Changing the session key ends all sessions; changing only the token hash blocks new logins, but does not drop cookies already issued.
- `admin.token_login: false` takes the shared admin and viewer tokens out of the console: their login is refused with the same 401 as a wrong token, and the cookies they opened stop working after the restart, so every console session belongs to a named user or SSO identity and the audit names the person. The gateway refuses to start with `false` and `console_users` off, so the switch cannot lock everyone out; recovery is `token_login: true` and a restart.
- A shared-token cookie is bound to the hash of the token that opened it: rotating the admin or viewer token ends its console sessions. Audit rows name the shared viewer `bootstrap_viewer`, distinct from `bootstrap_admin`.
- `admin.token_bearer` (default `false`) is the only way the shared token authenticates `/api/v1/admin/*` directly, as `Authorization: Bearer`. Off, the header is ignored. On, the call has the token's full role without a cookie or CSRF token (a cross-site `Origin` is refused), so it is guarded:
  - tokens shorter than 32 characters are refused;
  - after 10 failures per client address and minute, further wrong tokens answer 429 (the right token is always admitted, so the limit cannot lock automation out);
  - each failure is logged without the token and counted in `gateway_admin_bearer_failures_total`.

  Unlike the login endpoint, a Bearer answer does tell a valid token from a wrong one. Turn it on only for automation that needs it, and keep the token in a Secret. See [turning off the shared token sign-in](/docs/features/console/#turn-off-the-shared-token-sign-in).
- Team roles read only their own teams, with the filter applied in the database before pagination.

Roles and permissions: [keys, teams and roles](/docs/features/access-control/). SSO: [OIDC](/docs/features/oidc/).

## What is stored, and what never is

| Stored | Never stored |
| --- | --- |
| Metadata for each call: key, team, model, provider, status, duration, tokens, request and trace ID | Prompt, response and the `Authorization` header |
| Hashes of keys and tokens | Keys and tokens in plaintext |
| Encrypted provider credentials | Plaintext provider credentials in reads, logs or exports |
| Audit of administrative changes, with actor and request ID | Payloads in logs, traces or metrics |

The gateway keeps a reduced copy of a non-streamed response in memory while it is relayed (its structure and counters, at most the first 1 KiB of each text and the first 16 numbers of each list, 4 MiB at most), only to extract the usage counters and check what is priced, and then discards it. Exceptions are opt-in and explicit: [eval capture](/docs/features/evals/#evaluating-real-traffic-eval_capture) stores a sample of the traffic, **after** guardrail masking, encrypted and with an expiry.

Full inventory: [data handled](/docs/security/data-inventory/).

## Input limits

- Body of up to 1 MiB on chat and 8 MiB on the other routes, with per-process concurrency limits.
- Deadline to receive the whole request (30 s by default): see [HTTP read timeout](/docs/operate/http-input-limits/).
- A body that is too large gets `413`.
- Ambiguous JSON (duplicate keys, unknown fields where the contract is strict) is rejected.

## Audit

- Changes to keys, teams, users, providers, MCP, flags and policies are recorded with the actor and the request ID, in the same transaction as the change.
- With `audit_explorer`, global admins and viewers can browse it in **Logs → Admin audit**; with `audit_export`, they can download CSV (up to 10,000 events, protected against formulas).
- The audit trail is not immutable against a database administrator and does not record administrative reads.

### `audit_explorer` flag

| Field | Value |
| --- | --- |
| What it does | Lets the console search committed administrative audit events: **Logs → Admin audit** and `GET /api/v1/admin/audit` |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Global admins and viewers browse the audit with filters; identity details also show their recent audit to an unscoped session with `audit:read` |
| When off | `GET /api/v1/admin/audit` answers `404 feature_disabled` ("Audit explorer is disabled"); events are still recorded with each change |
| Requires | `ui` (otherwise `audit_explorer requires ui`) and PostgreSQL (otherwise startup fails with `PostgreSQL is required: ...`); without the store the route answers `503 storage_unavailable`. `audit_export` requires this flag |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/audit_explorer` when `feature_management` is on |

```yaml
features:
  audit_explorer: true
```

### `audit_export` flag

| Field | Value |
| --- | --- |
| What it does | Downloads the filtered administrative audit as CSV: `GET /api/v1/admin/audit/export` |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The CSV holds up to 10,000 events and is protected against formulas |
| When off | `GET /api/v1/admin/audit/export` answers `404 feature_disabled` ("Audit export is disabled"); browsing stays with `audit_explorer` |
| Requires | `audit_explorer` (otherwise `audit_export requires audit_explorer`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/audit_export` when `feature_management` is on |

```yaml
features:
  audit_explorer: true
  audit_export: true
```

## Guarantees of other features

- **Fallback** only happens before the first byte goes out; a transport error after the send may have incurred cost at the provider.
- **Cache:** a hit never bypasses revocation, team policy or RPM.
- **Guardrails:** the evaluated text never goes to logs; only counts.
- **MCP:** trust (endpoint, credential, grants) is set at boot; the console does not widen it. A tool call is never retried automatically.
- **Inference JWT:** claims never become permissions; everything comes from the bound key.
- **Budgets:** the subject comes from the authenticated key, never from the request body.
- **Skills and prompts:** they are untrusted text; do not store credentials in them.

## Operator responsibilities

- HTTPS at the ingress and `admin.allow_insecure_http: false`.
- Protect `/ui`, `/api/v1/admin`, `/metrics`, the Collector, Prometheus and Grafana on the network, and rate-limit login attempts at the edge.
- Backup, retention and access for PostgreSQL; protection of downloaded CSVs.
- Network egress control and review of the configured destinations.
- Cluster hardening: see [hardening](/docs/security/hardening/).

## Lifecycle configuration boundary

[Lifecycle values](/docs/operate/shutdown/) are validated and captured before database/exporters start; errors do not echo raw inputs. Read-only metadata exposes only allowlisted durations/defaults/sources and rollout requirements. The view flag grants no access or cancellation authority and does not disable shutdown. Readiness withdrawal, refused new operations and unfinished stream/receipt handling retain their existing authorization, correlation and proof boundaries.

## Go pre-main environment diagnostics

[Runtime policy](/docs/operate/runtime-configuration/) validates YAML with value-free errors and exposes no raw environment text through API/console/telemetry. Go itself reads `GOGC`/`GOMEMLIMIT` before application code. In particular, a malformed `GOMEMLIMIT` can print its value and abort before gateway redaction is installed. This behavior also precedes helper commands; the gateway does not claim to sanitize or recover that diagnostic. Native failure validation uses synthetic values and does not retain raw fatal output.

Secret-manager allowlist name validation reports the field and expected syntax without echoing an invalid private reference. The existing YAML validation and credential-resolution rules still apply; safe policy metadata contains no allowlist entries or destinations.

## Published prompt credentials

The default-off prompt API accepts a gateway bearer key with explicit `prompts:read` or `prompts:render` scope. It cannot use an administrator session to bypass the key boundary, and a matching console permission name grants no bearer authority. The key team is fixed by authentication; active owner, publication, immutable content identity and current YAML fingerprint are checked before content is returned. Drafts, historical selections, administrative provenance and foreign teams are not exposed. Team and organization feature-plan ceilings apply separately from the operational flags.

Template and variable data remain private. Render performs only bounded local string substitution, with no model, network, environment or template-code execution. All outcomes are private/no-store and telemetry records only metadata and correlation IDs. The server-side Python client refuses credential-bearing redirects, ignores ambient proxies, redacts credentials from its representation and exposes only finite error metadata. Safe exception fields/chains are a logging contract, not a claim that Python traceback-frame memory is erased. See [prompt API and client](/docs/features/prompt-registry/#published-prompt-api-and-python-client).

## Typed prompt schemas

`json_schema_v1` is an explicit, default-off local validation profile, not an executable schema/template system. Closed keyword and numeric preflight precede the pinned JSON Schema validator; remote/file loading, references, regular expressions, format/content execution, YAML aliases/merges and coercion are refused. Bounded schema/value trees, raw numeric lexemes and strict duplicate/Unicode parsing prevent silent reinterpretation and uncontrolled work.

Typed scoped/key reads use the same authorized publication snapshot and additional feature-plan ceiling; draft changes never authorize content or alter a published profile. Flag disable preserves administrative inspection/delete/revert for recovery while denying typed activation/render and scoped content. No schema, input values or rendered text enters telemetry. See [exact supported profile](/docs/features/prompt-registry/#typed-json-variables).

## Operator cryptographic key rotation

Default-off boot controls select a bounded current/previous keyring per purpose. Previous session verification has an explicit absolute cutoff and never replaces expiry, live authorization or revocation. Provider migration is explicit offline atomic maintenance, with current-key writes, authenticated legacy compatibility and matching backup/recovery requirements. The console/API expose safe read-only state, not keys or host-secret mutation. See [the procedure and limits](/docs/security/keyring-rotation/).

## Trusted source controls

The explicit [source-IP profile](/docs/security/source-ip-controls/) trusts forwarding only from configured immediate peers, rejects malformed trusted chains on protected paths, and applies key/admin CIDR ceilings before the relevant authorization/admission boundary. It does not turn a proxy header into identity or relax scopes/roles. Configure IdP/provisioner sources before activating the administrative perimeter. Request-IP collection is a separate default-off stdout/OTLP choice; it is not added to financial or SQL history.

## Static provider header safety

Provider credentials are validated before constructing a sent attempt: C0 bytes other than HTAB and DEL are refused in YAML-resolved, API/console and runtime scalar values. Failed admission never exposes the value. Runtime captures bind one operation to one resolved secret; cloud/no-auth authentication does not consume stale static material. Missing or invalid runtime material is a not-sent503 outcome, not evidence of provider failure or uncertain spend. See [provider setup](/docs/features/providers/) and [upgrade preparation](/docs/operate/operations/#provider-credential-validation).

## Active health and shared circuit state

[Destination checks](/docs/features/resilience/) require explicit operator flags and a fixed read-only path on an already configured provider. They use the primary identity and captured network trust, never client credentials or a client-selected host/body. HTTP metadata success grants no model access or inference certification.

Shared admission uses PostgreSQL version/token fences and denies before dispatch on storage failure; later completion-write failure does not replace a valid response. Namespace hashes stay private, status views require global permission, and probe payloads/authorization are never recorded. New health/shared edits retain live before/after role/license checks and global CAS; flags never grant permission.

## Managed key handoff

[Expiry and key policy](/docs/features/key-policy/) never impose a deadline: creation and rotation default to Never, with an optional user-selected duration or date. A prepared scheduled credential is hash-only, inactive and distinct from the current generation; possession confirmation precedes database-clock activation, which rechecks live authority and atomically starts any chosen overlap.

Secrets and confirmation nonces are shown once with no-store and remain volatile in the console. Historical reads and cancellation can reduce pending authority even when scheduling is disabled; cancel never changes the current credential. Expiry notices contain no credential material. See [rotation recovery](/docs/features/key-rotation/#scheduled-activation) for lost responses, blocked jobs and the bootstrap administrator's durable operator-intent profile.

## Named OIDC isolation

[Named OIDC providers](/docs/features/oidc-providers/) have boot-admitted trust slots, separate state/cookie/callback/runtime domains, explicit local subject links and persistent security generations. No email merge or global SCIM externalId fallback is allowed. Only the minimal safe login projection is anonymous. Private administration never returns secret values or credential fingerprints; immutable trust cannot be redirected to an arbitrary token host at runtime. The guide documents the conservative backchannel timestamp/skew fence after a security change and the distinction between local Keycloak qualification and vendor-account certification.

[Official named Google/Microsoft profiles](/docs/features/oidc-vendors/) have separate default-true admission switches behind the default-off named parent. False denies matching flows/sessions; restoration requires fresh login and preserves other providers. Google accepts only its documented bare issuer alias after signature verification; Microsoft requires the signed tenant GUID to match its exact organizational public-v2 issuer. Neither email, Microsoft object ID nor Graph membership grants local authority. Legacy singleton OIDC remains a separate operator-controlled path.

## Signed federated MFA assurance

The default-off [federated MFA policy](/docs/features/federated-mfa/) checks only signed, cryptographically verified context/method proof and authentication time before local session issuance or JIT effects. A request hint or SSO success alone is insufficient. Current per-provider SQL epochs fence flows, all federated session reads and RP logout across replicas; removal/restoration cannot revive earlier authority. A configured requirement with its flag off denies the affected login rather than bypassing MFA. Local recovery and local factors remain separate; Entra MFA vendor certification is not implied by Microsoft sign-in.

## See also

- [Trust center](/docs/security/trust/).
- [Threat model](/docs/security/threat-model/).
- [Security assessment](/docs/security/security-assessment/).
