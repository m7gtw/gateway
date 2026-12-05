"""Configure a disposable Keycloak realm for TestMCPTokenExchangeKeycloak.

Usage: python3 -I keycloak_exchange_realm.py [base URL, default http://127.0.0.1:58443]
against an ephemeral Keycloak started with KC_BOOTSTRAP_ADMIN_USERNAME=admin and
KC_BOOTSTRAP_ADMIN_PASSWORD=cc-exchange-admin. Every identity and secret here is a
synthetic fixture of that throwaway container; it recreates the realm "exchange" and
prints the issuer and endpoints only.
"""
import json
import sys
import urllib.parse
import urllib.request

BASE = sys.argv[1] if len(sys.argv) > 1 else "http://127.0.0.1:58443"
REALM = "exchange"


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


_, tok, _ = call("POST", "/realms/master/protocol/openid-connect/token", form={"grant_type": "password", "client_id": "admin-cli", "username": "admin", "password": "cc-exchange-admin"})
admin = tok["access_token"]
call("DELETE", f"/admin/realms/{REALM}", token=admin)
st, out, _ = call("POST", "/admin/realms", {"realm": REALM, "enabled": True, "accessTokenLifespan": 300}, admin)
assert st == 201, (st, out)


def audience_mapper(name, client):
    return {"name": name, "protocol": "openid-connect", "protocolMapper": "oidc-audience-mapper", "config": {"included.client.audience": client, "access.token.claim": "true", "id.token.claim": "false"}}


# Client scope carrying the resource audience; optional, so it is downscoping.
st, out, h = call("POST", f"/admin/realms/{REALM}/client-scopes", {"name": "mcp-tools", "protocol": "openid-connect", "attributes": {"include.in.token.scope": "true"}, "protocolMappers": [audience_mapper("aud-mcp-resource", "mcp-resource")]}, admin)
assert st == 201, (st, out)
scope_id = h["Location"].rsplit("/", 1)[1]
st, out, h = call("POST", f"/admin/realms/{REALM}/client-scopes", {"name": "mcp-admin", "protocol": "openid-connect", "attributes": {"include.in.token.scope": "true"}}, admin)
admin_scope = h["Location"].rsplit("/", 1)[1]

clients = {
    "mcp-resource": {"clientId": "mcp-resource", "publicClient": False, "standardFlowEnabled": False, "directAccessGrantsEnabled": False, "secret": "cc-exchange-resource-secret"},
    "m7gtw": {"clientId": "m7gtw", "publicClient": False, "standardFlowEnabled": False, "directAccessGrantsEnabled": False, "serviceAccountsEnabled": False, "secret": "cc-exchange-gateway-secret", "attributes": {"standard.token.exchange.enabled": "true"}},
    "agent-app": {"clientId": "agent-app", "publicClient": True, "standardFlowEnabled": False, "directAccessGrantsEnabled": True, "protocolMappers": [audience_mapper("aud-gateway", "m7gtw")]},
    "other-app": {"clientId": "other-app", "publicClient": True, "standardFlowEnabled": False, "directAccessGrantsEnabled": True},
}
ids = {}
for name, c in clients.items():
    st, out, h = call("POST", f"/admin/realms/{REALM}/clients", c, admin)
    assert st == 201, (name, st, out)
    ids[name] = h["Location"].rsplit("/", 1)[1]
for name in ("agent-app", "m7gtw", "other-app"):
    for sid in (scope_id, admin_scope):
        st, out, _ = call("PUT", f"/admin/realms/{REALM}/clients/{ids[name]}/optional-client-scopes/{sid}", None, admin)
        assert st == 204, (name, st, out)
st, out, h = call("POST", f"/admin/realms/{REALM}/users", {"username": "alice", "enabled": True, "email": "alice@example.test", "emailVerified": True, "firstName": "Alice", "lastName": "Synthetic", "credentials": [{"type": "password", "value": "cc-exchange-alice", "temporary": False}]}, admin)
assert st == 201, (st, out)
print(json.dumps({"issuer": BASE + "/realms/" + REALM, "token_endpoint": BASE + f"/realms/{REALM}/protocol/openid-connect/token", "jwks": BASE + f"/realms/{REALM}/protocol/openid-connect/certs"}))
