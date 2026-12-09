# Bounded transport for local login

[Console](console.md) · [Security](security.md) · [OIDC](oidc.md) · [OIDC logout](oidc-logout.md)

## Contract

`POST /api/v1/admin/login` accepts a single JSON object with `token`. `/api/admin/login` is the temporary alias. The token must still satisfy the existing limits and authentication; the transport protection does not grant a role, membership or inference scope. The `ui` flag still controls availability. This security fix has no independent toggle.

The public login admits at most **four concurrent requests per process** before reading the body. Saturation returns **503** with `login_busy`; there is no queue. The **10-second** budget covers reading and authentication. The whole body is at most **1,024 bytes**, including whitespace and any data after the object. Extra JSON, garbage after the object and unknown fields are rejected with **400**; trailing whitespace is still allowed.

Before reading, the server applies a [real read deadline](https://pkg.go.dev/net/http#ResponseController.SetReadDeadline). A context timeout alone does not interrupt a blocked socket read. HTTP wrappers must implement the operation or expose `Unwrap() http.ResponseWriter`; a transport without that support fails closed with **503** and `login_transport_unavailable`.

An invalid size or a partial read results in **400**, closes the connection and keeps an immediate deadline so that `net/http`'s draining of the body is bounded too. An admission rejection does not read the body. Only a fully consumed body allows the deadline to be cleared; a disconnect frees the slot. The byte limit uses [MaxBytesReader](https://pkg.go.dev/net/http#MaxBytesReader), without storing the body in a log, queue or database.

## Identity preserved

The existing validator authenticates the bootstrap token, the viewer token or a named user and issues the same signed HttpOnly/SameSite cookie. With `admin.token_login: false` the bootstrap and viewer tokens are not compared at all: they continue to the named-user lookup like any unknown value, so the 401 and its timing match a wrong token ([shared token sign-in](console.md#turn-off-the-shared-token-sign-in)). The optional `admin.token_bearer` path does not go through this transport; it has its own per-address failure limit. User lookups keep their state/role/team checks; CSRF and authorization of later endpoints do not change. The wrapper receives no provider credentials and does not turn an administrative cookie into an inference key. Login responses use `Cache-Control: no-store`.

The lockout after repeated wrong tokens (`admin.login_lockout`) runs inside this transport, after admission and before any token comparison: a locked-out client address gets **429** `login_locked_out` with `Retry-After`, the right token included ([lockout after failed sign-ins](console.md#lockout-after-failed-sign-ins)). This protection does not implement CAPTCHA, compromised-credential detection or a limit shared across replicas. OIDC start/callback and backchannel logout have their own contracts; they do not share this local login admission.

## Evidence and operations

`internal/gateway/login_regression_test.go` covers four parked readers, a fifth request rejected before the first byte is read, a transport without a deadline, an exceeded total body, extra JSON, a partial TCP connection, saturation, a disconnect and a valid login on both URLs. The TCP fixture observes the 10-second production budget and shortens only the effective deadline of the test socket; it does not change the production constant. Session, viewer, named user and OIDC logout regressions use real PostgreSQL and the race detector.

No database migration or change to Secrets/cookies is needed. A normal rollout swaps the handler; clients should treat 503 as temporary unavailability and not retry endlessly. A binary rollback restores the previous version of the input protection and its risks; it does not remove users or automatically invalidate existing sessions. Proxy/telemetry wrappers must be validated in the deployment environment, preserving `Unwrap` or a real deadline.
