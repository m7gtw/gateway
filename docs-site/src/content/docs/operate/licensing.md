---
title: "Enterprise license activation"
description: "A definitive enterprise license is a vendor-signed, canonical payload and Ed25519 signature verified locally. Verification makes no network call."
---

A definitive enterprise license is a vendor-signed, canonical payload and Ed25519 signature verified locally. Verification makes no network call.

- The vendor compiles its public-key catalog before building; the default catalog is empty.
- Private signing keys stay outside the repository, runtime configuration, images and provider credential files.
- A license supplies availability only: it enables no operational flag, assigns no role and grants no route access.

## What a license does and does not do

Enable `enterprise_license` at boot and provide `license.key` or `license.key_env` in YAML.

- An absent license supplies no enterprise availability.
- A valid license supplies availability without enabling operational flags, assigning roles, granting route access or weakening budgets.
- Commercial free/enterprise allocation and plan ceilings are a separate contract; activation metadata alone does not implement them.

### Activating from the console or the API

With `license_management`, UI, PostgreSQL and the existing control encryption key configured, a global administrator can activate a key in Settings or use the versioned `/api/v1/admin/license` API ([steps](#activate-a-key-through-the-api)).

- Mutations require the current configuration version, administrative session and CSRF token.
- Keys are encrypted with a distinct authentication domain before persistence; GET returns status and a fingerprint, never the token.
- A DELETE removes the override and restores YAML.
- Invalid or future activation requests, and expired definitive keys, fail before configuration changes.

Re-presenting a terminal trial follows the retained-state behavior described below.

### When a key expires

A signed YAML or existing key can become expired without stopping existing authorized traffic: requests keep flowing, but the Enterprise features switch off ([without a licence](/docs/operate/editions/#without-a-licence)). There is no paid-license grace period. Authentication, authorization and quota failures still deny requests.

The separately enabled fourteen-day trial uses the same verifier plus a durable PostgreSQL activation ledger, as described below.

:::note[No tamper-proofing claim]
Offline signatures cannot prevent an administrator from modifying the binary or manipulating the host clock; no such guarantee is made.
:::

## Configuration defaults

Three flags and two keys control licensing. Authorized configuration readers see safe status without activation inputs when management is unavailable. Enabling a flag supplies no administrative permission.

The vendor trust catalog starts empty, so production activation requires a vendor public-key build; private signing keys never belong in that catalog.

### `enterprise_license` flag

| Field | Value |
| --- | --- |
| What it does | Offline vendor-signed enterprise license availability; never grants operational flags or identity |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | The key from `license.key` or `license.key_env` is captured at startup and verified against the compiled trust catalog; a key that does not verify stops the startup with `invalid enterprise license`. A valid key supplies availability only |
| When off | No license is read and no enterprise availability is supplied; the status reports `disabled`, and `/api/v1/admin/license` answers `404 feature_disabled` |
| Requires | A vendor build whose `internal/license/trust-keys.json` holds the public key that signed the license |
| Change it | Restart only (startup flag) |

```yaml
features:
  enterprise_license: true
license:
  key: ""      # or key_env: the name of the variable that holds the signed token
```

### `enterprise_trial` flag

| Field | Value |
| --- | --- |
| What it does | Durable vendor-signed fourteen-day trial |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | A `temp-` trial token can be activated, from the YAML or the API; storage for the activation ledger is initialized even without console management ([fourteen-day trial](#fourteen-day-trial)) |
| When off | A trial token is refused: at startup with `trial activation requires enterprise_trial`, through the API with `422 trial_disabled` |
| Requires | `enterprise_license` (otherwise `enterprise_trial requires enterprise_license`) and PostgreSQL |
| Change it | Restart only (startup flag); the flag catalog, API and console show it as a boot option |

```yaml
features:
  enterprise_license: true
  enterprise_trial: true
```

### `license_management` flag

| Field | Value |
| --- | --- |
| What it does | Versioned enterprise license activation for a global administrator, from Settings or `/api/v1/admin/license` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | GET, PUT and DELETE on `/api/v1/admin/license` work for a global administrator; keys are stored encrypted in PostgreSQL |
| When off | The license comes only from the YAML; `/api/v1/admin/license` answers `404 feature_disabled` (`License management disabled`) |
| Requires | `enterprise_license`, `ui`, PostgreSQL and the control encryption key (otherwise `license_management requires enterprise_license, ui and control encryption`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/license_management` when `feature_management` is on |

```yaml
features:
  enterprise_license: true
  ui: true
  license_management: true
```

### License keys

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `license.key` | empty | A signed license token, at most 8192 bytes; mutually exclusive with `key_env` | Explicit signed YAML activation |
| `license.key_env` | empty | An environment variable name, at most 128 characters | Environment reference for the signed activation, never an added trust key; it resolves like every credential (environment, `<NAME>_FILE`, [secret manager](/docs/operate/secret-managers/)) |

Setting both keys, or an oversized one, is refused with `license requires one bounded key or key_env`. Do not commit an activation key: prefer `key_env`.

### Generate keys and issue a license

Use the offline vendor tool with explicit outside-repository files.

1. Generate a key pair:

   ```sh
   go run ./cmd/license keygen -kid vendor-2026 -private-key /secure/vendor.key -public-key /secure/public-keys.json
   ```

2. Issue a license:

   ```sh
   go run ./cmd/license issue -kid vendor-2026 -license-id customer-001 -customer "Customer Inc." -expires 2027-12-01 -private-key /secure/vendor.key -out /secure/customer-001.license -register /secure/issued.csv
   ```

   You should see: no output and exit code 0. The new file holds the signed token.

3. Copy only the public catalog to `internal/license/trust-keys.json` before building.

Outputs are created with mode0600 and never overwrite files.

If it fails, the tool prints `license issuance failed:` followed by the cause:

| Message | Cause |
| --- | --- |
| `cannot create private issuance output` | The output file already exists or cannot be created |
| `distinct explicit key output files required` | `keygen` needs both `-private-key` and `-public-key`, and they must differ |
| `private key requires a regular protected0600file` | The private key file is not a regular file of mode 0600, at most 1024 bytes |
| `invalid enterprise license` | An ID is not 1–128 letters, digits, `_` or `-`, or the claims are inconsistent (for example a trial with `-expires-at`) |

The tool's flags:

| Flag | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `-kid` | none | 1–128 letters, digits, `_` or `-` | The trusted key ID |
| `-private-key` | none | A file path, never key text | Private key file: written by `keygen`, read by `issue` |
| `-public-key` | none | A new file path | Public key catalog written by `keygen` |
| `-license-id` | none | 1–128 letters, digits, `_` or `-` | The license ID |
| `-kind` | `enterprise` | `enterprise`, `trial` | A trial lasts 14 days after first activation |
| `-not-before` | `0` | UTC Unix seconds | Earliest activation |
| `-expires-at` | `0` (perpetual) | UTC Unix seconds, after `-not-before`; `0` for a trial | Expiry of a definitive license |
| `-expires` | none | A date `YYYY-MM-DD` | The same expiry as a date: the license is valid through the end of that day, UTC; set it or `-expires-at`, not both |
| `-customer` | none | Free text | The customer's name, written to `-register` only, never into the license |
| `-register` | none | A file path | A CSV that gets one line per issued license: when, license ID, customer, kind, signing key, validity and the token's fingerprint (never the token); created with mode 0600 if missing |
| `-out` | none | A new file path | License output written by `issue` |

To rotate keys:

1. Overlap old and new public keys until customers have replacement licenses.
2. Then build and roll out a catalog without the retired key.

Offline verification has no remote revocation service.

### Activate a key through the API

This is what **Settings** does for a global administrator. Each call needs the administrative session; PUT and DELETE also need the CSRF token.

1. Read the current status and configuration version:

   ```sh
   curl -sS -b "$COOKIE_FILE" "$GATEWAY/api/v1/admin/license"
   ```

   You should see: `{"version": <n>, "license": {...}}`, with `status` `absent` when no key is configured.

2. Send the key with that version:

   ```sh
   jq -n --argjson version 7 --rawfile key /secure/customer.license '{version: $version, key: ($key | rtrimstr("\n"))}' |
     curl -sS -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' \
       -X PUT --data @- "$GATEWAY/api/v1/admin/license"
   ```

   You should see: the new `version` and the license status. A definitive key shows `status: valid`, `enterprise_available: true`, `source: console`, its `license_id` and `fingerprint`; a trial adds `kind: trial`, `activated_at` and `expires_at`. The token itself is never returned.

3. To return to the YAML key, send `DELETE` with the current version only:

   ```sh
   curl -sS -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' \
     -X DELETE -d '{"version": 8}' "$GATEWAY/api/v1/admin/license"
   ```

If it fails:

| Answer | Cause |
| --- | --- |
| `404 feature_disabled` | `enterprise_license` or `license_management` is off |
| `403 role_forbidden` | The session is not a global administrator |
| `400 invalid_license` | The body has a field other than `version` and `key`, or lacks a nonnegative `version` (and `key` for PUT) |
| `422 invalid_license` | The signature, the activation period or the trial identity is invalid; an expired definitive key is refused here |
| `422 trial_disabled` | A trial token while `enterprise_trial` is off |
| `409 version_conflict` | The configuration changed since you read the version: read it again and retry |
| `404 override_not_found` | DELETE with no managed license override |
| `503 storage_unavailable` or `503 encryption_unavailable` | PostgreSQL or the control encryption key is not available |

### License status values

| `status` | Meaning |
| --- | --- |
| `disabled` | `enterprise_license` is off |
| `absent` | No key is configured |
| `unavailable` | The key does not verify, or a trial's durable state is not available |
| `not_yet_valid` | Before the license's `not_before` |
| `valid` | Enterprise availability (`enterprise_available: true`) |
| `expired` | At or after expiry |
| `activation_required` | A verified trial token that has not been activated durably |
| `clock_rollback` | A trial whose database clock went back ([terminal states](#terminal-states)) |

## Fourteen-day trial

### The trial token

A vendor issues `kind: trial` using the same protected signing tool. Its signed token has a `temp-` prefix; adding or removing the prefix invalidates the kind/signature contract. A definitive key keeps its unprefixed format.

A trial has no editable duration or absolute expiry claim: its product policy is exactly 1,209,600 seconds from first successful durable activation. `not_before` can constrain earliest activation.

```sh
go run ./cmd/license issue -kind trial -kid vendor-2026 -license-id trial-customer-001 \
  -private-key /secure/vendor.key -out /secure/customer-trial.license
```

### Turning trials on

Enable `features.enterprise_license` and `features.enterprise_trial` at boot ([flag](#enterprise_trial-flag)). The trial flag defaults to `false`, requires PostgreSQL and initializes storage even without console management.

Use the existing private YAML `license.key`/`key_env`, or the same versioned activation API and console. API activation additionally requires `license_management`, its existing UI/encryption prerequisites, session/CSRF and administrator permission. The operational flags themselves do not turn on because a trial was activated.

### First activation

The first successful activation inserts one ledger row keyed by the signed license ID. Trial-writing transactions force local `synchronous_commit=on`, even when the connection default is off; PostgreSQL server/storage durability remains an operator responsibility.

Managed activation, encrypted override, optimistic version and audit commit together. A stale version or late transaction failure cannot consume a new trial. YAML activation occurs during the initial control refresh before serving. Signature verification alone reports `activation_required` and grants no availability.

### Replays and re-issues

- Replaying a token, restoring YAML, restarting the process or switching to a definitive key and back reuses the original activation/expiry.
- The trial row is never removed by the activation API.
- Re-signing different claims under the same trial ID is rejected; a vendor that intentionally issues another trial must use a new ID.
- Re-presenting an already activated terminal trial may save its override but does not restore availability or extend the period.
- Definitive expired activation requests remain invalid.

### Clock, expiry and restore boundary

PostgreSQL supplies the shared activation/observation clock. Row locking serializes replicas; time is sampled again after the lock so waiting behind another replica is not mistaken for a rollback.

Refresh observes trial state even when configuration version did not change. First activation and terminal expiry/rollback transitions are audited atomically, with the request ID when observed by an HTTP request and a system actor for background work.

#### Terminal states

| Observation | Persisted state |
| --- | --- |
| At or after expiry | `expired` |
| A database clock earlier than its durable high-water | `clock_rollback` |

Both states are terminal for that token. Correcting the clock, replaying the token or restarting cannot revive the row.

Protected configuration changes recheck current durable state; a database failure denies those changes. Existing inference does not gain a licensing database lookup or lose its authentication, quota and authorization checks.

:::caution[A clock correction can end a trial early]
The backwards-clock rule deliberately favors safe denial: a real database clock correction can end a trial early. Diagnose time synchronization and install a definitive license; no hidden grace period or automatic ledger reset is provided. There is no paid-license grace period either.
:::

#### What an offline process cannot detect

An offline process cannot detect every action by an administrator who controls the binary, database, clock and backups. Moving the signed token to a fresh database or restoring the entire database to an earlier state can discard its history; preventing that requires an external authority or protected monotonic hardware, neither claimed here.

Keep trial state in normal database backups and restore it together with configuration/audit. Local validation does not certify managed hosting or resistance to a hostile platform owner.

## Enterprise classification at build time

`internal/config/edition/enterprise.json` is a separate vendor build input. Its default is `{"version":1,"features":{}}`: **no free/enterprise cutoff has been chosen**.

This catalog does not enable flags, grant identity or alter team plans. It is distinct from `edition/defaults.json`, which selects operational defaults, and from the public signing-key catalog.

Each selected feature names the existing administrative mutation permissions that belong to its commercial package. The vendor must use known feature IDs and actual registered mutation actions; malformed, duplicate or unknown actions are rejected. The three licensing flags themselves cannot be classified. One action may cover several routes, so review that scope before classifying it. Example of a deliberately classified test edition:

```json
{"version":1,"features":{"prompt_management":["prompts:manage"]}}
```

### What a classification restricts

With such classification, an absent/disabled/expired license or terminal trial makes those administrative actions read-only.

- Reads stay available under existing permissions.
- License replacement/reversion, emergency stop and explicit identity revocation/deletion remain available for recovery; creating a new identity is not a revocation exception.
- A disabled licensing flag cannot bypass a compiled classification.
- The shipped empty catalog changes no current feature's commercial availability.

This is a control-plane mutation boundary. It neither edits YAML files outside the process nor turns an ordinary runtime setting into vendor licensing authority. Inference continues with its existing captured configuration and controls; complete per-feature plan/organization ceilings remain their separate delivery task.

## Safe status and operations

The `/api/v1/admin/license` GET/PUT/DELETE and the configuration summary expose the trial fields: `kind: trial`, `activated_at`, effective `expires_at`, and `configuration_read_only` on a terminal trial.

`valid` means availability; `activation_required`, `expired` and `clock_rollback` do not ([all status values](#license-status-values)). The console shows the trial period and terminal explanation while preserving renewal/reversion controls. No response returns the signed token.

The flag catalog, API and console show `enterprise_trial` as a boot option; changing it requires a rollout. Keep the vendor public trust catalog available for every build; never add private signing keys or customer tokens to images, source or evidence.

## Classified feature and plan activation

The empty-by-default vendor catalog also classifies new plan grants and operational activation. Its feature IDs do not grant a tenant role; operator and tenant applicability are explicit in the [plan catalog](/docs/features/entitlements/#feature-applicability).

New classified plan rights, assignments, broadening reverts and removal of organization ceilings require available activation at the locked transaction boundary. A shared control-version guard serializes against managed license changes; terminal trial state is locked too. Free/restrictive actions are not blocked by this new-grant check; the existing classified administrative permission policy still applies.

### What is stored and what survives expiry

PostgreSQL stores the approved effective YAML plan bases and the active classified flag IDs.

- Unchanged approved activation survives license expiry/restart; new activation is checked first.
- Dormant YAML plans stay dormant while plan enforcement is off.
- Feature activation, YAML approval, version and request-correlated audit commit together, so a refusal cannot leave an unusable override that prevents renewal.
- A nonempty classified edition needs PostgreSQL approval storage even when classified flags are off; the shipped empty classification changes no default behavior.

This is offline verification with durable local state, not a network licensing dependency or protection against an operator restoring the entire database/binary.

The license never becomes a per-request availability dependency for established inference. Plan revocation and ordinary scopes, ownership, quotas and security checks still take effect. [Operational profile and recovery](/docs/features/entitlements/#license-and-activation).

## Field-scoped provider pool configuration

The optional provider pool/cooldown classifications use their feature IDs inside the whole-provider transaction, rather than classifying every scalar provider through a shared permission.

- Parent availability bounds any pool mutation.
- Child additionally protects effective custom cooldown/status changes and new/enabled entries while cooldown is active.
- Equivalent duration spelling, status ordering or unchanged child settings do not block free weight/secret/primary edits.
- Other existing classifications, including `provider_management`, keep their broad permission policy.

PUT and delete/revert use the existing version/trial lock order and readonly/recovery rules; established inference never depends on license availability. The console receives only two additional write-capability booleans, not a new licensing authority or a chosen commercial cutoff. See [provider pools](/docs/features/provider-credentials/).
