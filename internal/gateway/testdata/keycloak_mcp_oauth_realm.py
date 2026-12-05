"""Configure a disposable Keycloak realm for TestMCPUserOAuthKeycloak.

Usage: python3 -I keycloak_mcp_oauth_realm.py [base URL, default http://127.0.0.1:58288] [gateway host]
against an ephemeral Keycloak 26.8 or later started with --features=cimd,
KC_BOOTSTRAP_ADMIN_USERNAME=admin and KC_BOOTSTRAP_ADMIN_PASSWORD=mcp-oauth-admin, and
trusting the CA of the gateway's test certificate (/opt/keycloak/conf/truststores).
Every identity and secret here is a synthetic fixture of that throwaway container;
it recreates the realm "mcp-oauth" and prints the issuer only.

The realm accepts OAuth Client ID Metadata Documents whose https URL is on the
gateway host (a client policy with the client-id-metadata-document executor) and
anonymous RFC 7591 registration whose redirect URIs are on that host (the realm's
Trusted Hosts registration policy, with client URIs checked).
"""
import json
import sys
import urllib.parse
import urllib.request

BASE = sys.argv[1] if len(sys.argv) > 1 else "http://127.0.0.1:58288"
GATEWAY_HOST = sys.argv[2] if len(sys.argv) > 2 else "host.docker.internal"
REALM = "mcp-oauth"


def call(method, path, body=None, token=None, form=None):
    data = None
    headers = {}
    if form is not None:
        data = urllib.parse.urlencode(form).encode()
        headers["Content-Type"] = "application/x-www-form-urlencoded"
    elif body is not None:
        data = json.dumps(body).encode()
        headers["Content-Type"] = "application/json"
    if token:
        headers["Authorization"] = "Bearer " + token
    req = urllib.request.Request(BASE + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req) as r:
            raw = r.read()
            return r.status, (json.loads(raw) if raw else None), r.headers
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode(), e.headers


_, tok, _ = call("POST", "/realms/master/protocol/openid-connect/token", form={"grant_type": "password", "client_id": "admin-cli", "username": "admin", "password": "mcp-oauth-admin"})
admin = tok["access_token"]
call("DELETE", f"/admin/realms/{REALM}", token=admin)
st, out, _ = call("POST", "/admin/realms", {"realm": REALM, "enabled": True, "accessTokenLifespan": 300}, admin)
assert st == 201, (st, out)

# Client ID Metadata Documents: only https URLs on the gateway host.
st, out, _ = call("PUT", f"/admin/realms/{REALM}/client-policies/profiles", {"profiles": [{"name": "mcp-cimd", "description": "MCP clients identified by a metadata document", "executors": [{"executor": "client-id-metadata-document", "configuration": {"cimd-allow-permitted-domains": [GATEWAY_HOST], "cimd-restrict-same-domain": "false"}}]}]}, admin)
assert st == 204, (st, out)
st, out, _ = call("PUT", f"/admin/realms/{REALM}/client-policies/policies", {"policies": [{"name": "mcp-cimd", "enabled": True, "conditions": [{"condition": "client-id-uri", "configuration": {"client-id-uri-scheme": ["https"], "client-id-uri-allow-permitted-domains": [GATEWAY_HOST]}}], "profiles": ["mcp-cimd"]}]}, admin)
assert st == 204, (st, out)

# Anonymous dynamic registration: redirect and client URIs on the gateway
# host only, from any sending address (the test runs behind a port forward).
st, comps, _ = call("GET", f"/admin/realms/{REALM}/components?type=org.keycloak.services.clientregistration.policy.ClientRegistrationPolicy", token=admin)
trusted = [c for c in comps if c["providerId"] == "trusted-hosts" and c.get("subType") == "anonymous"]
assert len(trusted) == 1, trusted
c = trusted[0]
c["config"]["trusted-hosts"] = [GATEWAY_HOST]
c["config"]["host-sending-registration-request-must-match"] = ["false"]
c["config"]["client-uris-must-match"] = ["true"]
st, out, _ = call("PUT", f"/admin/realms/{REALM}/components/{c['id']}", c, admin)
assert st == 204, (st, out)

st, out, _ = call("POST", f"/admin/realms/{REALM}/users", {"username": "alice", "enabled": True, "email": "alice@example.test", "emailVerified": True, "firstName": "Alice", "lastName": "Synthetic", "credentials": [{"type": "password", "value": "mcp-oauth-alice", "temporary": False}]}, admin)
assert st == 201, (st, out)
print(json.dumps({"issuer": BASE + "/realms/" + REALM}))
