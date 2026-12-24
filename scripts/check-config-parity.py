#!/usr/bin/env python3
"""Every operator parameter exists in the YAML, the admin API and the console.

AGENTS.md rule 5: operator parameters have YAML/API/console parity. This
check takes every terminal YAML key reachable from config.Config (the Go
structs' yaml tags, read by scripts/parameter_sources.py like the
configuration inventory's extractor) and looks for it on the other two sides:

  api      the admin API contract, api/openapi.yaml. A key is there when
           - it, or the key that holds it, is a definition of the typed
             parameter registry (web/src/parameterCatalog.generated.json,
             generated from internal/config and served by the admin API as
             the parameter catalog with each captured value), or
           - an OpenAPI schema named after the Go struct that declares it, or
             a struct that embeds it inline (AccessGroup; AlertChannel's
             AlertChannelView; InvitationEmail's InvitationEmailEnvelope; the
             reviewed SCHEMA_FAMILIES, such as NamedOIDCProvider's
             NamedOIDCPolicy and NamedOIDCTrust), has it as a property,
             nested objects included, or
           - an OpenAPI property named as the YAML key that holds it has it
             as a property ($ref, allOf/oneOf/anyOf, items and
             additionalProperties followed), or
           - for a top-level key, any OpenAPI property has its name.
  console  the console sources, web/src (non-test .ts/.tsx, without the API
           types in api.ts and *Types.ts and the examples of
           endpointCatalog.ts): the key is a registry definition (the console
           renders the generated catalog), or one console module uses the key
           as a field, a property access (x.field) or an object or form key
           (field: value, "field") or a destructured name, and names the key
           that holds it in its running code, read by scripts/console_fields.py
           (comments, strings and template text, type declarations, type
           literals and annotations left out): a settings parser or a form
           field that reads the API field of the same name.

Limits, by design: names are matched, not data flows. A key whose API field
or console code uses another name is reported (and is a finding: rule 5
wants one name end to end); a common key (`enabled`) under a common parent can
be found where another block uses it. docs/configuration-parity.md records,
domain by domain, what is deliberately kept out of the API or the console
(trust set at boot, secrets, the deployment environment); here each such key
sits in EXCEPTIONS with the statement of why, and an entry that no longer
matches a gap fails, so the list cannot rot. The gaps that remain when the
gate became blocking are held by a ratchet, scripts/config-parity-baseline.json
(the work list): a listed gap passes, a gap not listed fails, and a listed
path that is no longer a gap fails until its line is removed, and a line
added since the base commit fails (GATEWAY_PARITY_BASE_REF, which CI sets to
the pull request's base or the latest release tag; locally the merge base
with origin/main) unless a commit since the base explains it in a
'Parity-Baseline-Growth: <reason>' trailer, and the gate prints each added
line with the reason. Under GitHub Actions a missing or unresolvable base, a
base equal to HEAD or a base git cannot read fails the gate. --report prints every gap and exits 0. Static and offline, well under a second;
The built-in self-test proves each side fails on a
reintroduced gap.
"""
import json
import os
import re
import subprocess
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import console_fields  # noqa: E402
import parameter_sources as ps  # noqa: E402

# What each source held when the gate was written, far above zero: less
# means a source changed format (require_floors).
FLOORS = {"api": 900, "console": 900}
SURFACES = ("api", "console")
CATALOG = "web/src/parameterCatalog.generated.json"
# The ratchet: the parity gaps measured when the gate became blocking,
# one exact YAML key path per line, that are neither fixed nor excepted yet.
# They are the remaining work; the file may only shrink.
BASELINE = "scripts/config-parity-baseline.json"

# (surface, [exact YAML key paths], statement of why). The four groups are
# the rules of docs/configuration-parity.md; what is in none of them is a gap
# to close, held by the ratchet baseline below.
TRUST_STATEMENT = ("boot trust: docs/configuration-parity.md, 'Trust is set at boot. Who authenticates the console "
                   "(OIDC, token hashes), the network boundaries (MCP, alerts, JWT) and the Secrets change only through "
                   "configuration and a rollout. The console cannot widen its own security boundary.'")
SECRET_STATEMENT = ("a secret or environment reference: docs/configuration-parity.md, 'A secret is never read back.' The "
                    "key names a variable of the deployment environment; the API and the console show at most whether "
                    "it is configured, never its name in an editor or its value")
INFRASTRUCTURE_STATEMENT = ("infrastructure read at startup: docs/configuration-parity.md, Infrastructure and "
                            "version/listen/storage rows, 'Boot/rollout': the API and the console show a safe summary; a "
                            "change is a configuration rollout")
IDENTITY_STATEMENT = ("a declarative identity of the YAML: docs/configuration-parity.md, bootstrap keys row, 'Not managed "
                      "keys; the operator changes the YAML/Secret'; the managed keys, team policies and requirements of "
                      "the API and the console are their runtime counterparts")
CONNECTION_STATEMENT = ("connection trust of a log destination: docs/observability.md, 'Connection trust belongs to the "
                        "operator's YAML declarations. ... Runtime requests cannot select another endpoint, reference a new "
                        "environment variable, or rebind infrastructure identity. The API returns only template ID, one of "
                        "the six existing types and a sanitized target label'")
ARTIFACT_STORAGE_STATEMENT = ("connection trust of the artifacts' object store: docs/artifacts.md, 'artifacts.storage "
                              "is read at start; a restart applies a change': it names the egress endpoint and the "
                              "credential source of a bucket that holds content, so a runtime request must not point "
                              "the gateway at another; the API and the console show its location and engine")
REDACTION_SERVICE_STATEMENT = ("connection trust of the detection service that receives clear text: "
                               "docs/content-capture.md, 'The service sees the clear text. Run it in your own network, "
                               "next to the gateway'; a runtime request must not redirect personal data to another "
                               "endpoint, so the operator's YAML declares it and the API and console set only the "
                               "per-team redaction block")
EXCEPTIONS = [
    ("console", ["event_webhooks.endpoints[].delete"],
     "YAML uses a versioned deletion declaration at startup. Settings → Webhooks retires the stored endpoint "
     "with the versioned Delete action, as documented in docs/alerting.md, 'Event webhook API'."),
    ("api", ["event_webhooks.endpoints[].delete"],
     "YAML declares a deletion as a versioned flag at startup; the admin API deletes with the method "
     "DELETE /api/v1/admin/event-webhooks/{id} and its version, not with a field, as documented in docs/alerting.md, "
     "'Event webhook API'."),
    ("api", ["event_webhooks.endpoints[].signing_secret_env"],
     "The name of the operator's environment variable that holds a declared endpoint's signing secret: a "
     "boot-trust reference the admin API never reads or sets. A console endpoint gets a generated secret, "
     "returned once by PUT and rotated by POST .../rotate, as documented in docs/alerting.md, 'Event webhook API'."),
    ("api", [
        "admin.jit.allowed_email_domains",
        "admin.jit.allowed_groups",
        "admin.jit.max_pending",
        "admin.jit.oidc_groups_claim",
        "admin.jit.require_approval",
        "admin.jit.saml_email_attribute",
        "admin.jit.saml_email_verified_attribute",
        "admin.jit.saml_groups_attribute",
        "admin.oidc.allow_loopback_http",
        "admin.oidc.allowed_endpoint_origins",
        "admin.oidc.client_id",
        "admin.oidc.issuer_url",
        "admin.oidc.label",
        "admin.oidc.post_logout_redirect_url",
        "admin.oidc.redirect_url",
        "admin.oidc.scopes",
        "admin.oidc.session_epoch",
        "admin.oidc.subject_users",
        "admin.session_previous_key_valid_until",
        "alerting.allow_loopback_http",
        "alerting.allowed_private_cidrs",
        "external_authorization.endpoint",
        "external_authorization.timeout",
        "extensions.http.allow_loopback_http",
        "extensions.http.allowed_private_cidrs",
        "extensions.trusted_keys[].id",
        "extensions.trusted_keys[].public_key",
        "jwt_auth.algorithms",
        "jwt_auth.allow_loopback_http",
        "jwt_auth.allowed_origins",
        "jwt_auth.allowed_private_cidrs",
        "jwt_auth.audience",
        "jwt_auth.clock_skew_seconds",
        "jwt_auth.issuer_url",
        "jwt_auth.jwks_url",
        "jwt_auth.max_ttl_seconds",
        "license.key",
        "log_destinations[].allow_insecure_http",
        "mcp_execution.allow_loopback_http",
        "mcp_execution.allowed_origins",
        "mcp_execution.allowed_private_cidrs",
        "secret_manager.allow_insecure_http",
        "server.forwarded_for_max_bytes",
        "server.forwarded_for_max_hops",
        "server.trusted_proxies",
        "skill_signing.trusted_keys[].id",
        "skill_signing.trusted_keys[].public_key",
    ], TRUST_STATEMENT),
    ("console", [
        "admin.invitation_email.allowed_private_cidrs",
        "admin.jit.allowed_email_domains",
        "admin.jit.allowed_groups",
        "admin.jit.max_pending",
        "admin.jit.oidc_groups_claim",
        "admin.jit.require_approval",
        "admin.jit.saml_email_attribute",
        "admin.jit.saml_email_verified_attribute",
        "admin.jit.saml_groups_attribute",
        "admin.oidc.allow_loopback_http",
        "admin.oidc.allowed_endpoint_origins",
        "admin.oidc.client_id",
        "admin.oidc.issuer_url",
        "admin.oidc.post_logout_redirect_url",
        "admin.oidc.redirect_url",
        "admin.oidc.scopes",
        "admin.oidc.session_epoch",
        "admin.oidc.subject_users",
        "admin.session_previous_key_valid_until",
        "alerting.allow_loopback_http",
        "alerting.allowed_private_cidrs",
        "external_authorization.endpoint",
        "external_authorization.timeout",
        "extensions.http.allow_loopback_http",
        "extensions.http.allowed_private_cidrs",
        "extensions.trusted_keys[].public_key",
        "jwt_auth.algorithms",
        "jwt_auth.allow_loopback_http",
        "jwt_auth.allowed_origins",
        "jwt_auth.allowed_private_cidrs",
        "jwt_auth.audience",
        "jwt_auth.clock_skew_seconds",
        "jwt_auth.issuer_url",
        "jwt_auth.jwks_url",
        "jwt_auth.max_ttl_seconds",
        "log_destinations[].allow_insecure_http",
        "mcp_execution.allow_loopback_http",
        "mcp_execution.allowed_origins",
        "mcp_execution.allowed_private_cidrs",
        "secret_manager.allow_insecure_http",
        "server.forwarded_for_max_bytes",
        "server.forwarded_for_max_hops",
        "server.trusted_proxies",
        "skill_signing.trusted_keys[].public_key",
    ], TRUST_STATEMENT),
    ("api", [
        "admin.invitation_email.password_env",
        "admin.oidc.client_secret_env",
        "admin.saml_service_provider.certificate_env",
        "admin.saml_service_provider.key_env",
        "admin.saml_service_provider.previous_certificate_env",
        "admin.saml_service_provider.previous_key_env",
        "admin.scim_token_sha256_env",
        "admin.session_key_env",
        "admin.session_previous_key_env",
        "admin.setup_token_env",
        "admin.token_sha256_env",
        "admin.viewer_token_sha256_env",
        "analytics_store.password_env",
        "analytics_store.tls.root_cert_file_env",
        "analytics_store.username_env",
        "cache_backend.key_env",
        "cache_backend.url_env",
        "external_authorization.bearer_token_env",
        "keys[].sha256_env",
        "license.key_env",
        "log_destinations[].api_key_env",
        "log_destinations[].auth_header_env",
        "log_destinations[].public_key_env",
        "log_destinations[].secret_key_env",
        "mcp_execution.servers[].credential_env",
        "mcp_execution.servers[].oauth.client_secret_env",
        "mcp_execution.servers[].client_credentials.client_secret_env",
        "mcp_execution.servers[].token_exchange.client_secret_env",
        "providers[].api_key_env",
        "proxy_pools[].members[].proxy_url_env",
        "secret_manager.api_key_env",
        "secret_manager.role_id_env",
        "secret_manager.secret_id_env",
        "secret_manager.token_env",
        "storage.content_encryption_key_env",
        "storage.content_encryption_previous_key_env",
        "storage.database.tls.client_cert_file_env",
        "storage.database.tls.client_key_file_env",
        "storage.database.tls.root_cert_file_env",
        "storage.database_url_env",
        "storage.provider_encryption_key_env",
        "storage.provider_encryption_previous_key_env",
    ], SECRET_STATEMENT),
    ("console", [
        "admin.invitation_email.password_env",
        "admin.oidc.client_secret_env",
        "admin.saml_service_provider.certificate_env",
        "admin.saml_service_provider.key_env",
        "admin.saml_service_provider.previous_certificate_env",
        "admin.saml_service_provider.previous_key_env",
        "admin.scim_token_sha256_env",
        "admin.session_key_env",
        "admin.session_previous_key_env",
        "admin.setup_token_env",
        "admin.token_sha256_env",
        "admin.viewer_token_sha256_env",
        "alerting.channels[].signing_secret_env",
        "analytics_store.password_env",
        "analytics_store.tls.root_cert_file_env",
        "analytics_store.username_env",
        "cache_backend.key_env",
        "cache_backend.url_env",
        "external_authorization.bearer_token_env",
        "keys[].sha256_env",
        "license.key_env",
        "log_destinations[].api_key_env",
        "log_destinations[].auth_header_env",
        "log_destinations[].public_key_env",
        "log_destinations[].secret_key_env",
        "mcp_execution.servers[].credential_env",
        "mcp_execution.servers[].oauth.client_secret_env",
        "mcp_execution.servers[].client_credentials.client_secret_env",
        "mcp_execution.servers[].token_exchange.client_secret_env",
        "proxy_pools[].members[].proxy_url_env",
        "secret_manager.api_key_env",
        "secret_manager.role_id_env",
        "secret_manager.secret_id_env",
        "secret_manager.token_env",
        "storage.content_encryption_key_env",
        "storage.content_encryption_previous_key_env",
        "storage.database.tls.client_cert_file_env",
        "storage.database.tls.client_key_file_env",
        "storage.database.tls.root_cert_file_env",
        "storage.database_url_env",
        "storage.provider_encryption_key_env",
        "storage.provider_encryption_previous_key_env",
    ], SECRET_STATEMENT),
    ("api", [
        "analytics_store.addresses",
        "analytics_store.copy.batch_size",
        "analytics_store.copy.gap_grace",
        "analytics_store.copy.interval",
        "analytics_store.copy.max_lag",
        "analytics_store.database",
        "analytics_store.dial_timeout",
        "analytics_store.engine",
        "analytics_store.max_open_connections",
        "analytics_store.query_timeout",
        "analytics_store.spans_retention_days",
        "analytics_store.tls.mode",
        "analytics_store.tls.server_name",
        "cache_backend.tls.ca_file",
        "cache_backend.tls.cert_file",
        "cache_backend.tls.enabled",
        "cache_backend.tls.key_file",
        "cache_backend.tls.server_name",
        "docs_site.dir",
        "docs_site.url",
        "gitops.prune",
        "gitops.source_of_truth",
        "routing_state.replica_ttl",
        "routing_state.sync_interval",
        "routing_state.timeout",
        "storage.database.auto_migrate",
        "storage.database.migration_lock_attempts",
        "storage.database.migration_lock_timeout",
        "telemetry.otlp.logs_endpoint",
        "telemetry.otlp.metrics_endpoint",
        "telemetry.otlp.metrics_interval",
        "telemetry.otlp.metrics_timeout",
        "telemetry.otlp.protocol",
        "telemetry.otlp.traces_endpoint",
    ], INFRASTRUCTURE_STATEMENT),
    ("console", [
        "analytics_store.addresses",
        "analytics_store.database",
        "analytics_store.dial_timeout",
        "analytics_store.engine",
        "analytics_store.max_open_connections",
        "analytics_store.query_timeout",
        "analytics_store.spans_retention_days",
        "analytics_store.tls.mode",
        "analytics_store.tls.server_name",
        "cache_backend.tls.ca_file",
        "cache_backend.tls.cert_file",
        "cache_backend.tls.enabled",
        "cache_backend.tls.key_file",
        "cache_backend.tls.server_name",
        "docs_site.dir",
        "docs_site.url",
        "durable_queues.poll_interval_ms",
        "gitops.prune",
        "gitops.source_of_truth",
        "routing_state.replica_ttl",
        "routing_state.sync_interval",
        "routing_state.timeout",
        "storage.database.auto_migrate",
        "storage.database.migration_lock_attempts",
        "storage.database.migration_lock_timeout",
        "telemetry.otlp.logs_endpoint",
        "telemetry.otlp.metrics_endpoint",
        "telemetry.otlp.metrics_interval",
        "telemetry.otlp.metrics_timeout",
        "telemetry.otlp.protocol",
        "telemetry.otlp.traces_endpoint",
    ], INFRASTRUCTURE_STATEMENT),
    ("api", [
        "keys[].sha256",
        "team_policies[].allowed_models",
        "team_policies[].scopes",
        "team_policies[].team",
        "team_requirements[].team",
    ], IDENTITY_STATEMENT),
    ("console", [
        "team_policies[].allowed_models",
        "team_policies[].scopes",
        "team_policies[].team",
        "team_requirements[].team",
    ], IDENTITY_STATEMENT),
    # The MCP execution trust profile of each server (its endpoint, OAuth
    # client, token exchange and machine identities (client credentials, AWS
    # SigV4), per-tool key grants, the OAuth
    # callback) and the secret store's CA bundle, like admin.oidc.* and
    # jwt_auth.* above: read-only display would still put the boundary in an
    # editor-shaped view, so they stay YAML-only.
    ("api", [
        "mcp_execution.oauth_redirect_url",
        "mcp_execution.servers[].endpoint_url",
        "mcp_execution.servers[].oauth.audience",
        "mcp_execution.servers[].oauth.client_id",
        "mcp_execution.servers[].oauth.metadata_document",
        "mcp_execution.servers[].oauth.omit_resource",
        "mcp_execution.servers[].oauth.reuse_from",
        "mcp_execution.servers[].oauth.scopes",
        "mcp_execution.servers[].token_exchange.allowed_key_ids",
        "mcp_execution.servers[].token_exchange.audience",
        "mcp_execution.servers[].token_exchange.client_id",
        "mcp_execution.servers[].token_exchange.issuer",
        "mcp_execution.servers[].token_exchange.jwks_url",
        "mcp_execution.servers[].token_exchange.scopes",
        "mcp_execution.servers[].token_exchange.subject_audience",
        "mcp_execution.servers[].token_exchange.token_endpoint",
        "mcp_execution.servers[].aws_sigv4.credential",
        "mcp_execution.servers[].aws_sigv4.profile",
        "mcp_execution.servers[].aws_sigv4.region",
        "mcp_execution.servers[].aws_sigv4.service",
        "mcp_execution.servers[].client_credentials.audience",
        "mcp_execution.servers[].client_credentials.client_auth",
        "mcp_execution.servers[].client_credentials.client_id",
        "mcp_execution.servers[].client_credentials.resource",
        "mcp_execution.servers[].client_credentials.scopes",
        "mcp_execution.servers[].client_credentials.token_endpoint",
        "mcp_execution.servers[].tools[].allowed_key_ids",
        "secret_manager.ca_file",
    ], TRUST_STATEMENT),
    ("console", [
        "mcp_execution.oauth_redirect_url",
        "mcp_execution.servers[].endpoint_url",
        "mcp_execution.servers[].oauth.audience",
        "mcp_execution.servers[].oauth.client_id",
        "mcp_execution.servers[].oauth.metadata_document",
        "mcp_execution.servers[].oauth.omit_resource",
        "mcp_execution.servers[].oauth.reuse_from",
        "mcp_execution.servers[].oauth.scopes",
        "mcp_execution.servers[].token_exchange.allowed_key_ids",
        "mcp_execution.servers[].token_exchange.audience",
        "mcp_execution.servers[].token_exchange.client_id",
        "mcp_execution.servers[].token_exchange.issuer",
        "mcp_execution.servers[].token_exchange.jwks_url",
        "mcp_execution.servers[].token_exchange.scopes",
        "mcp_execution.servers[].token_exchange.subject_audience",
        "mcp_execution.servers[].token_exchange.token_endpoint",
        "mcp_execution.servers[].client_credentials.audience",
        "mcp_execution.servers[].client_credentials.client_auth",
        "mcp_execution.servers[].client_credentials.client_id",
        "mcp_execution.servers[].client_credentials.resource",
        "mcp_execution.servers[].client_credentials.scopes",
        "mcp_execution.servers[].client_credentials.token_endpoint",
        "mcp_execution.servers[].tools[].allowed_key_ids",
        "secret_manager.ca_file",
    ], TRUST_STATEMENT),
    ("api", [
        "artifacts.storage.object_store.account_url",
        "artifacts.storage.object_store.allow_insecure_http",
        "artifacts.storage.object_store.bucket",
        "artifacts.storage.object_store.container",
        "artifacts.storage.object_store.credential",
        "artifacts.storage.object_store.endpoint",
        "artifacts.storage.object_store.engine",
        "artifacts.storage.object_store.prefix",
        "artifacts.storage.object_store.profile",
        "artifacts.storage.object_store.region",
    ], ARTIFACT_STORAGE_STATEMENT),
    ("console", [
        "artifacts.storage.object_store.account_url",
        "artifacts.storage.object_store.allow_insecure_http",
        "artifacts.storage.object_store.bucket",
        "artifacts.storage.object_store.container",
        "artifacts.storage.object_store.credential",
        "artifacts.storage.object_store.endpoint",
        "artifacts.storage.object_store.engine",
        "artifacts.storage.object_store.prefix",
        "artifacts.storage.object_store.profile",
        "artifacts.storage.object_store.region",
    ], ARTIFACT_STORAGE_STATEMENT),
    ("api", [
        "log_destinations[].account_url",
        "log_destinations[].bucket",
        "log_destinations[].container",
        "log_destinations[].credential",
        "log_destinations[].endpoint",
        "log_destinations[].profile",
        "log_destinations[].region",
        "log_destinations[].site",
    ], CONNECTION_STATEMENT),
    ("console", [
        "log_destinations[].account_url",
        "log_destinations[].bucket",
        "log_destinations[].container",
        "log_destinations[].credential",
        "log_destinations[].endpoint",
        "log_destinations[].profile",
        "log_destinations[].region",
        "log_destinations[].site",
    ], CONNECTION_STATEMENT),
    ("api", [
        "server.healthcheck_url",
    ], INFRASTRUCTURE_STATEMENT),
    ("console", [
        "prompts[].variable_roles",
    ], "edited in the console's prompt editor (web/src/PromptEditor.tsx, Variable roles JSON beside the messages and "
       "variable schema JSON, sent as variable_roles in the prompt definition); the editor names the definition it edits "
       "prompt, not the YAML list prompts, which this name match looks for"),
    ("console", [
        "server.healthcheck_url",
    ], INFRASTRUCTURE_STATEMENT),
    ("api", [
        "content_capture.redaction.language",
        "content_capture.redaction.threshold",
        "content_capture.redaction.timeout_ms",
        "content_capture.redaction.url",
    ], REDACTION_SERVICE_STATEMENT),
    ("console", [
        "content_capture.redaction.language",
        "content_capture.redaction.threshold",
        "content_capture.redaction.timeout_ms",
        "content_capture.redaction.url",
    ], REDACTION_SERVICE_STATEMENT),
]


def registry_keys(root):
    catalog = json.loads((root / CATALOG).read_text(encoding="utf-8"))
    return {p["key"] for p in catalog["parameters"]}


def in_registry(path, keys):
    return path in keys or any(path.startswith(k + ".") or path.startswith(k + "[]") or path.startswith(k + "{}") for k in keys)


# Go structs whose API schemas carry another name, listed exactly. Each
# entry is reviewed: the schemas named here are the struct's own API views.
SCHEMA_FAMILIES = {
    # A named OIDC provider is served as NamedOIDCPolicy (declared,
    # effective, override) and NamedOIDCTrust (its trust).
    "NamedOIDCProvider": ("NamedOIDCPolicy", "NamedOIDCTrust"),
    # Boot projects use the same fields as the team-scoped admin project schemas.
    "Project": ("TeamProject", "TeamProjectWrite"),
    # A declared event webhook endpoint is served as EventWebhookEndpoint.
    "EventWebhookDeclaration": ("EventWebhookEndpoint",),
}


def owner_properties(doc, schemas, owner):
    """Every property name, nested objects included, of the OpenAPI schemas
    named after the Go struct: the struct's name with or without its Config
    suffix, alone or followed by a role (AlertChannel: AlertChannelView;
    InvitationEmail: InvitationEmailSettings and InvitationEmailEnvelope;
    CacheBackendConfig: CacheBackendView), or an exact schema of SCHEMA_FAMILIES."""
    base = owner[:-len("Config")] if owner.endswith("Config") and len(owner) > len("Config") else owner
    families = SCHEMA_FAMILIES.get(owner, ())
    out = set()

    def collect(schema, depth):
        for name, sub in ps.schema_properties(doc, schema).items():
            out.add(name)
            if depth < 3:
                collect(sub, depth + 1)

    for name, schema in schemas.items():
        if (name == owner or (name.startswith(base) and name[len(base):][:1].isupper()) or name == base
                or name in families):
            collect(schema, 0)
    return out


# Console files that declare shapes or show examples rather than use a field:
# the API types, the endpoint explorer's examples and type-only modules.
CONSOLE_DECLARATIONS = re.compile(r"(^|/)(api|endpointCatalog|endpointExampleTemplates|endpointReference)\.ts$|Types?\.ts$|(^|/)types\.ts$")
def console_uses(text):
    """(field names a console module reads or writes, identifiers of its
    running code): scripts/console_fields.py, which leaves out comments,
    strings and template text (keeping ${...} code), type declarations,
    type literals and annotations."""
    return console_fields.analyze(text)


def console_files(root):
    """{file: (fields, identifiers)} for the non-test console modules,
    without the declaration and example files."""
    out = {}
    for path in sorted((root / "web/src").rglob("*")):
        rel = path.relative_to(root).as_posix()
        if path.suffix in (".ts", ".tsx") and ".test." not in path.name and path.is_file() and not CONSOLE_DECLARATIONS.search(rel):
            out[rel] = console_uses(path.read_text(encoding="utf-8"))
    return out


def gaps_of(root):
    keys = [k for k in ps.yaml_paths(root) if k.terminal]
    registry = registry_keys(root)
    doc = ps.openapi(root)
    names, pairs = ps.property_pairs(doc)
    schemas = (doc.get("components") or {}).get("schemas") or {}
    owner_props = {}
    console = console_files(root)
    gaps = {}
    for key in keys:
        plain = ps.plain_path(key.path).split(".")
        leaf = plain[-1]
        parent = plain[-2] if len(plain) > 1 else None
        group = re.split(r"[.\[{]", key.path)[0]
        registered = in_registry(key.path, registry)
        if not registered:
            for owner in key.owners:
                if owner not in owner_props:
                    owner_props[owner] = owner_properties(doc, schemas, owner)
            api = any(leaf in owner_props[o] for o in key.owners) or ((parent, leaf) in pairs if parent else leaf in names)
            if not api:
                gaps[("api", key.path)] = {"group": group, "note": f"{key.owner}, {key.file}:{key.line}"}
            ui = any(leaf in fields and (parent is None or parent in idents) for fields, idents in console.values())
            if not ui:
                gaps[("console", key.path)] = {"group": group, "note": f"{key.owner}, {key.file}:{key.line}"}
    return gaps, {"api": len(keys), "console": len(keys)}


def read_baseline(root):
    """{surface: [path]} of the ratchet baseline; a missing file is empty."""
    path = root / BASELINE
    if not path.is_file():
        return {}
    data = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(data, dict) or any(s not in SURFACES or not isinstance(v, list) for s, v in data.items()):
        raise SystemExit(f"config parity: {BASELINE} must map api and console to lists of YAML key paths")
    for surface, names in data.items():
        if names != sorted(set(names)):
            raise SystemExit(f"config parity: {BASELINE} {surface} must be sorted and without duplicates")
    return data


def apply_baseline(gaps, baseline):
    """The ratchet: a gap listed in the baseline is known work and
    passes; a listed path that is no longer a gap fails until its line is
    removed, so the baseline only shrinks; any gap not listed fails."""
    known = {(surface, name) for surface, names in baseline.items() for name in names}
    open_gaps = {k: v for k, v in gaps.items() if k not in known}
    stale = [f"{surface} {name!r} is no longer a gap: remove its line from {BASELINE} (the baseline only shrinks)"
             for surface, name in sorted(known - set(gaps))]
    return open_gaps, stale


def _git(root, *args):
    """(stdout, ok) of a git command run in root."""
    try:
        result = subprocess.run(["git", "-C", str(root), *args], capture_output=True, text=True, timeout=20)
    except (OSError, subprocess.SubprocessError):
        return "", False
    return result.stdout.strip(), result.returncode == 0


# A commit between the base and HEAD that carries this trailer, with its
# reason, may add lines to the baseline: a re-measurement by a stricter
# matcher, reviewed with the change. The gate prints every added line.
GROWTH_TRAILER = "Parity-Baseline-Growth"
# Pathspecs relative to the repository's top: git resolves a plain pathspec
# against the working directory, and the gate may run in a subdirectory of a
# monorepo (gateway/), where "gateway/scripts/..." would name gateway/gateway/scripts
# and read as absent, comparing nothing. `git show rev:path` is already
# relative to the top.
TOP = ":(top)"


class _Absent(dict):
    """The baseline of a tree that lacks the file: empty, and told apart from
    a file holding {}."""


ABSENT = _Absent()


class Ratchet:
    """What the baseline is compared with. failures: what makes the gate
    fail; notes: what it prints on success.

    The base is GATEWAY_PARITY_BASE_REF when set (CI sets a pull request's
    base commit), else the merge base with the pull request's target or
    origin/main when that is not HEAD (a local branch), else the latest
    v[0-9]* tag behind HEAD (a push to main, the full suite). When the base
    predates the baseline file, the commit that introduced it is the base,
    so a push before the first tag that holds the file still compares."""

    def __init__(self, root, environ=os.environ, base=None):
        self.root, self.failures, self.notes = root, [], []
        ci = environ.get("GITHUB_ACTIONS") == "true"
        explicit = environ.get("GATEWAY_PARITY_BASE_REF", "").strip()
        head, ok = _git(root, "rev-parse", "--verify", "-q", "HEAD^{commit}")
        self.head = head if ok else None
        prefix, ok_prefix = _git(root, "rev-parse", "--show-prefix")
        self.prefix = prefix if ok_prefix else ""
        if not ok or not ok_prefix:
            self.base = None
            if ci or explicit or base:
                self.failures.append("the parity ratchet cannot read HEAD: is this a git checkout with its history?")
            else:
                self.notes.append("no git history, so the baseline is not compared with a base")
            return
        if base is None and explicit:
            base, ok = _git(root, "rev-parse", "--verify", "-q", explicit + "^{commit}")
            if not ok:
                self.base = None
                self.failures.append(f"GATEWAY_PARITY_BASE_REF={explicit} does not resolve to a commit: fetch the history and tags (fetch-depth 0)")
                return
            if base == head:
                self.base = None
                self.failures.append(f"the parity ratchet base {base[:12]} is HEAD itself: it would compare the baseline with itself")
                return
        elif base is None:
            base = self._derived_base(environ, head)
        self.base = base or None
        if self.base is None:
            if ci:
                self.failures.append("no base commit for the parity ratchet under GitHub Actions: fetch the history and tags "
                                     "(fetch-depth 0) or set GATEWAY_PARITY_BASE_REF")
            else:
                self.notes.append("no base commit to compare the baseline with (set GATEWAY_PARITY_BASE_REF)")

    def _derived_base(self, environ, head):
        for ref in (["origin/" + environ["GITHUB_BASE_REF"]] if environ.get("GITHUB_BASE_REF") else []) + ["origin/main"]:
            if _git(self.root, "rev-parse", "--verify", "-q", ref + "^{commit}")[1]:
                merge_base, ok = _git(self.root, "merge-base", "HEAD", ref)
                if ok and merge_base and merge_base != head:
                    return merge_base
                break
        for rev in ("HEAD", "HEAD^"):
            tag, ok = _git(self.root, "describe", "--tags", "--abbrev=0", "--match", "v[0-9]*", rev)
            if not ok:
                return None
            commit, ok = _git(self.root, "rev-parse", "--verify", "-q", tag + "^{commit}")
            if ok and commit != head:
                return commit
        return None

    def _baseline_at(self, rev):
        """The baseline at a revision, ABSENT when that tree lacks the file,
        None when git fails or the file is not JSON."""
        listing, ok = _git(self.root, "ls-tree", "--name-only", rev, "--", TOP + self.prefix + BASELINE)
        if not ok:
            return None
        if not listing:
            return ABSENT
        text, ok = _git(self.root, "show", f"{rev}:{self.prefix}{BASELINE}")
        try:
            return json.loads(text) if ok else None
        except ValueError:
            return None

    def before(self):
        """The baseline at the base, moving the base to the commit that
        introduced the file when the base predates it; None when there is
        nothing to compare (the file is new at HEAD, noted) or git failed (a
        failure)."""
        at = self._baseline_at(self.base)
        if at is None:
            self.failures.append(f"git could not read the tree or {BASELINE} of the parity ratchet base {self.base[:12]}")
            return None
        if at is not ABSENT:
            return at
        intro, ok = _git(self.root, "log", "--diff-filter=A", "--format=%H", f"{self.base}..HEAD", "--", TOP + self.prefix + BASELINE)
        if not ok:
            self.failures.append(f"git could not find the commit that introduced {BASELINE} after {self.base[:12]}")
            return None
        intro = intro.splitlines()[-1] if intro else ""
        if not intro or intro == self.head:
            self.notes.append(f"{BASELINE} is absent at the base {self.base[:12]} and new at HEAD, so nothing to compare")
            return None
        self.notes.append(f"{BASELINE} is absent at the base {self.base[:12]}: compared from {intro[:12]}, which introduced it")
        self.base = intro
        at = self._baseline_at(intro)
        if at is None:
            self.failures.append(f"git could not read {BASELINE} at {intro[:12]}")
        return at

    def history(self, start):
        """{(surface, path): reason or None} for every line at HEAD, walking
        each commit since the base (merges excluded, each compared with its
        first parent): a line's state is set by the last commit that added
        it, a reason when that commit carries a Parity-Baseline-Growth
        trailer, None when it does not. Lines of the base start explained.
        A trailer therefore covers only the lines its own commit adds: a line
        removed and re-added later needs the trailer again."""
        state = {(surface, name): "present at the base" for surface in SURFACES for name in start.get(surface, [])}
        log, ok = _git(self.root, "log", "--reverse", "--topo-order", "--full-history", "--no-merges",
                       "--format=%H%x00%(trailers:key=" + GROWTH_TRAILER + ",valueonly,separator=%x20)",
                       f"{self.base}..HEAD", "--", TOP + self.prefix + BASELINE)
        if not ok:
            self.failures.append(f"git could not read the commits since the parity ratchet base {self.base[:12]}")
            return state
        for line in log.splitlines():
            sha, _, reason = line.partition("\0")
            after, before = self._baseline_at(sha), self._baseline_at(sha + "^")
            if after is None or before is None:
                self.failures.append(f"git could not read {BASELINE} at {sha[:12]} or its parent")
                continue
            for surface in SURFACES:
                then, now = set(before.get(surface, [])), set(after.get(surface, []))
                for name in now - then:
                    state[(surface, name)] = reason.strip() or None
                for name in then - now:
                    state.pop((surface, name), None)
        return state

    def compare(self, now):
        """Every line of the current baseline must be present at the base or
        added last by a commit with a trailer; the explained additions are
        printed with their reason. A line the working tree adds (not yet
        committed) is unexplained."""
        if self.base is None:
            return self
        before = self.before()
        if before is None:
            return self
        state = self.history(before)
        base = set((surface, name) for surface in SURFACES for name in before.get(surface, []))
        current = [(surface, name) for surface in SURFACES for name in now.get(surface, [])]
        explained = [(k, state[k]) for k in current if state.get(k) and k not in base]
        unexplained = [k for k in current if not state.get(k)]
        if not explained and not unexplained:
            self.notes.append(f"not grown since {self.base[:12]}")
        for reason in sorted({r for _, r in explained}):
            lines = ", ".join(f"{s} {n}" for (s, n), r in explained if r == reason)
            self.notes.append(f"added since {self.base[:12]} under {GROWTH_TRAILER} ({reason}): {lines}")
        self.failures += [f"{surface} {name!r} was added to {BASELINE} since {self.base[:12]} by no commit with a "
                          f"'{GROWTH_TRAILER}: <reason>' trailer: the baseline only shrinks; give the key its API field and "
                          f"console control or an exception with its statement, or explain a re-measurement in that trailer"
                          for surface, name in unexplained]
        return self


def check(root=ps.ROOT, exceptions=None, baseline=None, base=None, environ=os.environ):
    """Returns (open gaps, stale exceptions, stale or added baseline lines
    and ratchet failures, checked counts). Exceptions apply first; the
    baseline then holds what remains, and may not have grown since the base
    commit (Ratchet), unless the baseline is given directly."""
    gaps, checked = gaps_of(root)
    if root == ps.ROOT:
        ps.require_floors("config parity", checked, FLOORS)
    open_gaps, stale = ps.apply_exceptions(gaps, EXCEPTIONS if exceptions is None else exceptions)
    open_gaps, stale_baseline = apply_baseline(open_gaps, read_baseline(root) if baseline is None else baseline)
    ratchet = Ratchet(root, environ, base).compare(read_baseline(root)) if baseline is None else None
    check.notes = ratchet.notes if ratchet else []
    return open_gaps, stale + stale_baseline + (ratchet.failures if ratchet else []), checked


check.notes = []


def main(argv):
    return ps.gate_main(argv, "config parity", check, SURFACES,
                        "config parity: give the parameter its admin API field (api/openapi.yaml) and its console "
                        "control under the same name (AGENTS.md rule 5), or add it to EXCEPTIONS in "
                        "scripts/check-config-parity.py with the statement of why; never add a gap to "
                        + BASELINE + ", which only shrinks",
                        note=lambda: f"{sum(len(v) for v in read_baseline(ps.ROOT).values())} known gaps held by {BASELINE} "
                                     f"of known work; " + "; ".join(check.notes))


def _self_test():
    import sys
    import unittest
    import parameter_gate_fixture as fx  # noqa: E402

    parity = sys.modules[__name__]

    CONFIG = "internal/config/config.go"

    NEW_KEY = fx.replace('URLEnv string `yaml:"url_env"`', 'URLEnv string `yaml:"url_env"`\n\tPoolSize int `yaml:"pool_size"`')

    GAPS = [("api", "cache_backend.pool_size"), ("console", "cache_backend.pool_size")]

    class CheckConfigParity(unittest.TestCase):

        def gaps(self, changes=None, exceptions=()):
            gaps, stale, _ = parity.check(fx.tree(self, changes), list(exceptions), environ={})
            return sorted(gaps), stale

        def test_a_tree_in_parity_passes(self):
            self.assertEqual(self.gaps(), ([], []))

        def test_a_key_in_neither_side_is_reported_on_both(self):
            self.assertEqual(self.gaps({CONFIG: NEW_KEY}), (GAPS, []))

        ONE = '{\n "api": [\n  "cache_backend.pool_size"\n ],\n "console": [\n  "cache_backend.pool_size"\n ]\n}\n'

        TWO = ONE.replace('"cache_backend.pool_size"\n ],\n "console"', '"cache_backend.pool_size",\n  "cache_backend.weight"\n ],\n "console"')

    suite = unittest.TestSuite([
        CheckConfigParity('test_a_key_in_neither_side_is_reported_on_both'),
        CheckConfigParity('test_a_tree_in_parity_passes'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main(sys.argv[1:]))
