# Access and governance

Every app needs its own credential, every team its own ceiling, and every change an author. The gateway separates who calls the API (virtual keys) from who administers it (console users), and both are governed by teams and organizations.

## What exists

Each flag links to its reference block: default, what changes when it is on or off, what it requires and how to change it.

| Feature | What it does | Flag | Learn more |
|---|---|---|---|
| **Virtual keys** | Per-app credential, with team, models, route scopes, expiration, and revocation | [`identity_management`](access-control.md#identity_management-flag) | [Access control](access-control.md) |
| **Zero-downtime rotation** | A new key coexists with the old one until the switch | [`key_rotation`](key-rotation.md#key_rotation-flag) | [Rotation](key-rotation.md) |
| **Teams and team policy** | The model and route ceiling for all of a team's keys | [`team_management`](access-control.md#team_management-flag), [`team_policy_enforcement`](access-control.md#team_policy_enforcement-flag) | [Access control](access-control.md) |
| **Organizations** | Group teams under a model ceiling | [`organizations`](organizations.md#organizations-flag) | [Organizations](organizations.md) |
| **Access groups** | Reusable sets of models (`group:<id>`) | [`access_groups`](access-control.md#access_groups-flag) | [Access control](access-control.md) |
| **Users and roles** | Named users with global or per-team roles; invitations and bulk import | [`console_users`](access-control.md#console_users-flag), [`granular_rbac`](access-control.md#granular_rbac-flag), [`user_invitations`](access-control.md#user_invitations-flag) | [Access control](access-control.md) |
| **SSO** | OIDC login (Google, Keycloak, Okta...), group restriction, and federated logout | [`oidc_login`](oidc.md#oidc_login-flag), [`oidc_group_policy`](oidc-groups.md#oidc_group_policy-flag), [`oidc_backchannel_logout`](oidc-logout.md#oidc_backchannel_logout-flag) | [OIDC](oidc.md) |
| **SAML SSO** | SP-initiated SAML 2.0 login bound to existing local users, with trust editable from the API/console | [`saml_login`](saml.md#saml_login-flag), [`saml_management`](saml.md#saml_management-flag) | [SAML](saml.md) |
| **Federated MFA assurance** | Exact signed context/method proof and callback-time authentication freshness for configured OIDC/SAML login | [`federated_mfa`](federated-mfa.md#federated_mfa-flag) | [MFA policy](federated-mfa.md) |
| **SCIM** | User and group provisioning from the IdP | [`scim`](scim.md#scim-flag), [`scim_groups`](scim.md#scim_groups-flag) | [SCIM](scim.md) |
| **Inference JWT** | Apps authenticate with a token from your IdP, bound to a gateway identity | [`jwt_inference`](jwt-inference.md#jwt_inference-flag) | [JWT](jwt-inference.md) |
| **Plans** | An additional resource ceiling per team plan | [`plan_entitlements`](entitlements.md#plan_entitlements-flag) | [Plans](entitlements.md) |
| **Owners and workloads** | Who is accountable for each key | [`identity_ownership`](identity-ownership.md#identity_ownership-flag) | [Owners](identity-ownership.md) |
| **Audit** | Who changed keys, teams, providers, flags, and policies, with the `request_id` | [`audit_explorer`](security.md#audit_explorer-flag) | [Security](security.md) |
| **Legal holds** | Named, audited holds that suspend every destructive retention purge while active | [`legal_holds`](data-governance.md#legal_holds-flag) | [Data governance](data-governance.md#legal-holds) |
| **Audit retention** | Contractual minimum/maximum retention of the administrative audit log, purged in audited batches (by default at most 500 rows per audit table in each batch) | [`audit_retention`](data-governance.md#audit_retention-flag) | [Data governance](data-governance.md#audit-retention) |
| **Audit tamper evidence** | Every committed audit row sealed into a SHA-256 hash chain, verified on demand and kept verifiable across retention purges | [`audit_tamper_evidence`](data-governance.md#audit_tamper_evidence-flag) | [Data governance](data-governance.md#audit-tamper-evidence) |
| **End-user deletion** | Erase one declared end user's stored data within one team (dry run, durable idempotent jobs); financial records kept | [`end_user_deletion`](data-governance.md#end_user_deletion-flag) | [Data governance](data-governance.md#end-user-deletion) |
| **Content capture** | Opt-in, encrypted copy of a team's prompts and answers for audit; what each person reads follows their role's content permissions, and every read is audited | [`content_capture`](content-capture.md#content_capture-flag) | [Content capture](content-capture.md) |
| **Capture views and purposes** | One team policy keeps the request as received (audit), as sent after guardrail masking (evaluation), or both, per operation; the evaluation capture policies fold into it | [`content_capture_evaluation`](content-capture.md#content_capture_evaluation-flag) | [Content capture](content-capture.md#one-policy-for-audit-and-evaluation-content_capture_evaluation) |
| **Captured media store** | Images and audio of a captured request or answer kept as encrypted attachments beside the record, bounded per record and per team, expiring with it | [`content_capture_media`](content-capture.md#content_capture_media-flag) | [Content capture](content-capture.md#captured-images-and-audio-content_capture_media) |
| **Captured reasoning** | The model's reasoning kept as its own part of a record, streamed or buffered, shown only with `content_reasoning:read`; a judge reads it only when its evaluator asks | [`content_capture_reasoning`](content-capture.md#content_capture_reasoning-flag) | [Content capture](content-capture.md#the-models-reasoning-content_capture_reasoning) |
| **Redaction of stored content** | Personal data in what a team's records store replaced with typed markers numbered per record; the provider still gets the request as sent (Enterprise) | [`stored_content_redaction`](content-capture.md#stored_content_redaction-flag) | [Content capture](content-capture.md#redaction-of-stored-content-stored_content_redaction) |
| **Content visibility ladder** | Five content permissions bundled by the built-in roles from the top down; a custom role ceiling withholds any of them | (roles) | [Access control](access-control.md#content-visibility-follows-the-role) |
| **Secret vaults** | Credentials in Vault, Conjur, AWS, Google, or Azure | (configuration) | [Cryptography](cryptography.md) |

## The principle

A flag enables a feature, but it **never grants permission**. What a key can do is the intersection of its own scope, the team policy, and the organization ceiling. When in doubt, the gateway denies.
