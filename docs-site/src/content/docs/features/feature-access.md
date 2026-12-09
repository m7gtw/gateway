---
title: "Access and governance"
description: "Every app needs its own credential, every team its own ceiling, and every change an author. The gateway separates who calls the API (virtual keys) from who a..."
---

Every app needs its own credential, every team its own ceiling, and every change an author. The gateway separates who calls the API (virtual keys) from who administers it (console users), and both are governed by teams and organizations.

## What exists

Each flag links to its reference block: default, what changes when it is on or off, what it requires and how to change it.

| Feature | What it does | Flag | Learn more |
|---|---|---|---|
| **Virtual keys** | Per-app credential, with team, models, route scopes, expiration, and revocation | [`identity_management`](/docs/features/access-control/#identity_management-flag) | [Access control](/docs/features/access-control/) |
| **Zero-downtime rotation** | A new key coexists with the old one until the switch | [`key_rotation`](/docs/features/key-rotation/#key_rotation-flag) | [Rotation](/docs/features/key-rotation/) |
| **Teams and team policy** | The model and route ceiling for all of a team's keys | [`team_management`](/docs/features/access-control/#team_management-flag), [`team_policy_enforcement`](/docs/features/access-control/#team_policy_enforcement-flag) | [Access control](/docs/features/access-control/) |
| **Organizations** | Group teams under a model ceiling | [`organizations`](/docs/features/organizations/#organizations-flag) | [Organizations](/docs/features/organizations/) |
| **Access groups** | Reusable sets of models (`group:<id>`) | [`access_groups`](/docs/features/access-control/#access_groups-flag) | [Access control](/docs/features/access-control/) |
| **Users and roles** | Named users with global or per-team roles; invitations and bulk import | [`console_users`](/docs/features/access-control/#console_users-flag), [`granular_rbac`](/docs/features/access-control/#granular_rbac-flag), [`user_invitations`](/docs/features/access-control/#user_invitations-flag) | [Access control](/docs/features/access-control/) |
| **SSO** | OIDC login (Google, Keycloak, Okta...), group restriction, and federated logout | [`oidc_login`](/docs/features/oidc/#oidc_login-flag), [`oidc_group_policy`](/docs/features/oidc-groups/#oidc_group_policy-flag), [`oidc_backchannel_logout`](/docs/features/oidc-logout/#oidc_backchannel_logout-flag) | [OIDC](/docs/features/oidc/) |
| **SAML SSO** | SP-initiated SAML 2.0 login bound to existing local users, with trust editable from the API/console | [`saml_login`](/docs/features/saml/#saml_login-flag), [`saml_management`](/docs/features/saml/#saml_management-flag) | [SAML](/docs/features/saml/) |
| **Federated MFA assurance** | Exact signed context/method proof and callback-time authentication freshness for configured OIDC/SAML login | [`federated_mfa`](/docs/features/federated-mfa/#federated_mfa-flag) | [MFA policy](/docs/features/federated-mfa/) |
| **SCIM** | User and group provisioning from the IdP | [`scim`](/docs/features/scim/#scim-flag), [`scim_groups`](/docs/features/scim/#scim_groups-flag) | [SCIM](/docs/features/scim/) |
| **Inference JWT** | Apps authenticate with a token from your IdP, bound to a gateway identity | [`jwt_inference`](/docs/features/jwt-inference/#jwt_inference-flag) | [JWT](/docs/features/jwt-inference/) |
| **Plans** | An additional resource ceiling per team plan | [`plan_entitlements`](/docs/features/entitlements/#plan_entitlements-flag) | [Plans](/docs/features/entitlements/) |
| **Owners and workloads** | Who is accountable for each key | [`identity_ownership`](/docs/features/identity-ownership/#identity_ownership-flag) | [Owners](/docs/features/identity-ownership/) |
| **Audit** | Who changed keys, teams, providers, flags, and policies, with the `request_id` | [`audit_explorer`](/docs/security/security/#audit_explorer-flag) | [Security](/docs/security/security/) |
| **Legal holds** | Named, audited holds that suspend every destructive retention purge while active | [`legal_holds`](/docs/features/data-governance/#legal_holds-flag) | [Data governance](/docs/features/data-governance/#legal-holds) |
| **Audit retention** | Contractual minimum/maximum retention of the administrative audit log, purged in audited batches (by default at most 500 rows per audit table in each batch) | [`audit_retention`](/docs/features/data-governance/#audit_retention-flag) | [Data governance](/docs/features/data-governance/#audit-retention) |
| **Audit tamper evidence** | Every committed audit row sealed into a SHA-256 hash chain, verified on demand and kept verifiable across retention purges | [`audit_tamper_evidence`](/docs/features/data-governance/#audit_tamper_evidence-flag) | [Data governance](/docs/features/data-governance/#audit-tamper-evidence) |
| **End-user deletion** | Erase one declared end user's stored data within one team (dry run, durable idempotent jobs); financial records kept | [`end_user_deletion`](/docs/features/data-governance/#end_user_deletion-flag) | [Data governance](/docs/features/data-governance/#end-user-deletion) |
| **Content capture** | Opt-in, encrypted copy of a team's prompts and answers for audit; what each person reads follows their role's content permissions, and every read is audited | [`content_capture`](/docs/features/content-capture/#content_capture-flag) | [Content capture](/docs/features/content-capture/) |
| **Capture views and purposes** | One team policy keeps the request as received (audit), as sent after guardrail masking (evaluation), or both, per operation; the evaluation capture policies fold into it | [`content_capture_evaluation`](/docs/features/content-capture/#content_capture_evaluation-flag) | [Content capture](/docs/features/content-capture/#one-policy-for-audit-and-evaluation-content_capture_evaluation) |
| **Captured media store** | Images and audio of a captured request or answer kept as encrypted attachments beside the record, bounded per record and per team, expiring with it | [`content_capture_media`](/docs/features/content-capture/#content_capture_media-flag) | [Content capture](/docs/features/content-capture/#captured-images-and-audio-content_capture_media) |
| **Captured reasoning** | The model's reasoning kept as its own part of a record, streamed or buffered, shown only with `content_reasoning:read`; a judge reads it only when its evaluator asks | [`content_capture_reasoning`](/docs/features/content-capture/#content_capture_reasoning-flag) | [Content capture](/docs/features/content-capture/#the-models-reasoning-content_capture_reasoning) |
| **Redaction of stored content** | Personal data in what a team's records store replaced with typed markers numbered per record; the provider still gets the request as sent (Enterprise) | [`stored_content_redaction`](/docs/features/content-capture/#stored_content_redaction-flag) | [Content capture](/docs/features/content-capture/#redaction-of-stored-content-stored_content_redaction) |
| **Content visibility ladder** | Five content permissions bundled by the built-in roles from the top down; a custom role ceiling withholds any of them | (roles) | [Access control](/docs/features/access-control/#content-visibility-follows-the-role) |
| **Secret vaults** | Credentials in Vault, Conjur, AWS, Google, or Azure | (configuration) | [Cryptography](/docs/security/cryptography/) |

## The principle

A flag enables a feature, but it **never grants permission**. What a key can do is the intersection of its own scope, the team policy, and the organization ceiling. When in doubt, the gateway denies.
