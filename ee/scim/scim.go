// Package scim is the Enterprise identity provisioning, under the m7gtw
// Enterprise License: SCIM users (scim) and groups (scim_groups),
// and IdP groups to team membership (idp_team_sync). The
// core reaches the team sync of a federated sign-in and the SCIM error
// envelope through internal/eehooks.
package scim

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

const (
	scimUserSchema  = "urn:ietf:params:scim:schemas:core:2.0:User"
	scimListSchema  = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	scimErrorSchema = "urn:ietf:params:scim:api:messages:2.0:Error"
	scimPatchSchema = "urn:ietf:params:scim:api:messages:2.0:PatchOp"
	scimMaxResults  = 200
)

type module struct{ h eehooks.SCIMHost }

var errNoStorage = errors.New("no database configured")

func route(pattern string, handler func(*module) http.HandlerFunc) eehooks.SCIMRoute {
	return eehooks.SCIMRoute{Pattern: pattern, Handler: func(h eehooks.SCIMHost) http.HandlerFunc { return handler(&module{h: h}) }}
}

// SCIM lives outside /api/admin: the caller is the identity provider with its
// own bearer token, never a console session, and it can only create users with
// the minimal role and disable them. Roles and teams stay a console decision.
func init() {
	scim := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.SCIMRoute {
		return route(pattern, func(m *module) http.HandlerFunc { return m.scim(handler(m)) })
	}
	eehooks.SCIMRoutes = append(eehooks.SCIMRoutes,
		scim("GET /scim/v2/ServiceProviderConfig", func(m *module) http.HandlerFunc { return m.scimServiceProviderConfig }),
		scim("GET /scim/v2/Users", func(m *module) http.HandlerFunc { return m.scimListUsers }),
		scim("POST /scim/v2/Users", func(m *module) http.HandlerFunc { return m.scimCreateUser }),
		scim("GET /scim/v2/Users/{id}", func(m *module) http.HandlerFunc { return m.scimGetUser }),
		scim("PATCH /scim/v2/Users/{id}", func(m *module) http.HandlerFunc { return m.scimPatchUser }),
		scim("PUT /scim/v2/Users/{id}", func(m *module) http.HandlerFunc { return m.scimPutUser }),
		scim("DELETE /scim/v2/Users/{id}", func(m *module) http.HandlerFunc { return m.scimDeleteUser }),
	)
	eehooks.SCIMError = scimError
}

func scimError(w http.ResponseWriter, status int, scimType, detail string) {
	w.Header().Set("Content-Type", "application/scim+json")
	// gateway:problem-logged callers own failure causes before this JSON serialization primitive
	w.WriteHeader(status)
	body := map[string]any{"schemas": []string{scimErrorSchema}, "status": strconv.Itoa(status), "detail": detail}
	if scimType != "" {
		body["scimType"] = scimType
	}
	_ = json.NewEncoder(w).Encode(body)
}

// scimFailure owns unexpected storage failures while preserving the SCIM
// error envelope. A disconnected client and the operator emergency stop are
// distinct outcomes, just as on the ordinary gateway failure boundary.
func (m *module) scimFailure(w http.ResponseWriter, r *http.Request, status int, detail string, err error) {
	level, event, code := slog.LevelError, "scim_request_failed", "scim_storage_error"
	stopped, clientCanceled := m.h.Interrupted(r.Context())
	switch {
	case stopped != nil:
		level, event, code = slog.LevelInfo, "scim_request_stopped", "gateway_panic"
		status, detail = http.StatusServiceUnavailable, "The gateway is stopped by an administrator"
		err = stopped
	case clientCanceled:
		level, event, code = slog.LevelInfo, "client_closed_request", "client_closed_request"
		status, detail = corekit.StatusClientClosedRequest, "The client closed the request"
	}
	m.h.Log().LogAttrs(r.Context(), level, event, slog.Int("status", status), slog.String("code", code), slog.String("route", r.Pattern), slog.Any("error", err))
	// gateway:problem-logged scimFailure records the request cause or cancellation policy before SCIM serialization
	scimError(w, status, "", detail)
}

func scimJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/scim+json")
	w.Header().Set("Cache-Control", "no-store")
	// gateway:problem-logged callers own failure causes before this JSON serialization primitive
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (m *module) scim(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c := m.h.Config(r)
		if !c.Features["scim"] {
			scimError(w, 404, "", "SCIM provisioning is disabled")
			return
		}
		if m.h.Store() == nil {
			m.scimFailure(w, r, 503, "SCIM provisioning needs storage", errNoStorage)
			return
		}
		expected, _ := hex.DecodeString(config.Secret(c.Admin.SCIMSHA256Env))
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		digest := sha256.Sum256([]byte(token))
		if !ok || token == "" || len(expected) != sha256.Size || subtle.ConstantTimeCompare(digest[:], expected) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="scim"`)
			scimError(w, 401, "", "Invalid provisioning token")
			return
		}
		next(w, r)
	}
}

func (m *module) scimServiceProviderConfig(w http.ResponseWriter, r *http.Request) {
	scimJSON(w, 200, map[string]any{
		"schemas":               []string{"urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"},
		"patch":                 map[string]bool{"supported": true},
		"bulk":                  map[string]any{"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
		"filter":                map[string]any{"supported": true, "maxResults": scimMaxResults},
		"changePassword":        map[string]bool{"supported": false},
		"sort":                  map[string]bool{"supported": false},
		"etag":                  map[string]bool{"supported": false},
		"authenticationSchemes": []map[string]any{{"type": "oauthbearertoken", "name": "Bearer token", "description": "Provisioning token whose SHA-256 is in admin.scim_token_sha256_env", "primary": true}},
		"meta":                  map[string]string{"resourceType": "ServiceProviderConfig", "location": "/scim/v2/ServiceProviderConfig"},
	})
}

func scimResource(u store.SCIMUser) map[string]any {
	v := map[string]any{
		"schemas":  []string{scimUserSchema},
		"id":       u.ID,
		"userName": u.UserName,
		"active":   u.DisabledAt == nil,
		"meta":     map[string]any{"resourceType": "User", "created": u.CreatedAt, "location": "/scim/v2/Users/" + u.ID},
	}
	if u.ExternalID != "" {
		v["externalId"] = u.ExternalID
	}
	return v
}

// Only equality on userName or externalId: what Entra ID and Okta send to
// reconcile before creating. Anything richer is refused rather than ignored,
// because an ignored filter would return every user as a match.
var scimFilter = lazyregexp.New(`^(?i:(userName|externalId))\s+(?i:eq)\s+"((?:[^"\\]|\\.){1,255})"$`)

func (m *module) scimListUsers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var userName, externalID string
	if f := strings.TrimSpace(q.Get("filter")); f != "" {
		match := scimFilter.FindStringSubmatch(f)
		if match == nil {
			scimError(w, 400, "invalidFilter", `Only userName eq "..." or externalId eq "..." is supported`)
			return
		}
		value, err := strconv.Unquote(`"` + match[2] + `"`)
		if err != nil {
			scimError(w, 400, "invalidFilter", "Filter value is not a valid string")
			return
		}
		if strings.EqualFold(match[1], "userName") {
			userName = value
		} else {
			externalID = value
		}
	}
	start, count := 1, 100
	if v := q.Get("startIndex"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			scimError(w, 400, "invalidValue", "startIndex must be an integer")
			return
		}
		start = max(n, 1)
	}
	if v := q.Get("count"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			scimError(w, 400, "invalidValue", "count must be an integer")
			return
		}
		count = min(max(n, 0), scimMaxResults)
	}
	users, total, err := m.h.Store().ListSCIMUsers(r.Context(), userName, externalID, start-1, count)
	if err != nil {
		m.scimFailure(w, r, 500, "Could not list users", err)
		return
	}
	resources := make([]map[string]any, 0, len(users))
	for _, u := range users {
		resources = append(resources, scimResource(u))
	}
	scimJSON(w, 200, map[string]any{"schemas": []string{scimListSchema}, "totalResults": total, "startIndex": start, "itemsPerPage": len(resources), "Resources": resources})
}

func (m *module) scimGetUser(w http.ResponseWriter, r *http.Request) {
	u, ok := m.scimLoad(w, r)
	if ok {
		scimJSON(w, 200, scimResource(u))
	}
}

func (m *module) scimLoad(w http.ResponseWriter, r *http.Request) (store.SCIMUser, bool) {
	u, err := m.h.Store().SCIMUserByID(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrIdentityNotFound) {
		scimError(w, 404, "", "User not found")
		return u, false
	}
	if err != nil {
		m.scimFailure(w, r, 500, "Could not read user", err)
		return u, false
	}
	return u, true
}

func scimText(v string, limit int) bool {
	return v == strings.TrimSpace(v) && utf8.RuneCountInString(v) >= 1 && utf8.RuneCountInString(v) <= limit && strings.IndexFunc(v, unicode.IsControl) < 0
}

type scimUserInput struct {
	Schemas    []string `json:"schemas"`
	UserName   string   `json:"userName"`
	ExternalID string   `json:"externalId"`
	Active     *bool    `json:"active"`
}

func decodeSCIM(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		scimError(w, 400, "invalidSyntax", "Body must be a SCIM JSON object up to 64 KiB")
		return false
	}
	return true
}

func (m *module) scimCreateUser(w http.ResponseWriter, r *http.Request) {
	var in scimUserInput
	if !decodeSCIM(w, r, &in) {
		return
	}
	if !scimText(in.UserName, 128) || (in.ExternalID != "" && !scimText(in.ExternalID, 255)) {
		scimError(w, 400, "invalidValue", "userName (1-128) and externalId (1-255) must be printable text")
		return
	}
	if in.Active != nil && !*in.Active {
		scimError(w, 400, "invalidValue", "Users are created active; disable them afterwards")
		return
	}
	// The console token is random and never shown: a provisioned user signs in
	// through the identity provider, so nothing here can be used as a secret.
	digest := sha256.Sum256([]byte(corekit.RandomHex(32)))
	u, err := m.h.Store().CreateSCIMUser(r.Context(), in.UserName, in.ExternalID, digest[:], m.h.RequestID(r))
	if errors.Is(err, store.ErrSCIMConflict) {
		scimError(w, 409, "uniqueness", "userName or externalId already provisioned")
		return
	}
	if err != nil {
		m.scimFailure(w, r, 500, "Could not create user", err)
		return
	}
	w.Header().Set("Location", "/scim/v2/Users/"+u.ID)
	scimJSON(w, 201, scimResource(u))
}

// scimActive reads the boolean IdPs send as true/false or, in Entra ID's
// case, as the strings "True"/"False".
func scimActive(raw json.RawMessage) (bool, bool) {
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b, true
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch strings.ToLower(s) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	return false, false
}

func (m *module) scimPatchUser(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Schemas    []string `json:"schemas"`
		Operations []struct {
			Op    string          `json:"op"`
			Path  string          `json:"path"`
			Value json.RawMessage `json:"value"`
		} `json:"Operations"`
	}
	if !decodeSCIM(w, r, &in) {
		return
	}
	if len(in.Operations) == 0 || len(in.Operations) > 20 {
		scimError(w, 400, "invalidSyntax", "PatchOp needs 1-20 Operations")
		return
	}
	var active *bool
	for _, op := range in.Operations {
		if !strings.EqualFold(op.Op, "replace") && !strings.EqualFold(op.Op, "add") {
			scimError(w, 400, "mutability", "Only replace of active is supported")
			return
		}
		raw := op.Value
		if op.Path == "" {
			var obj map[string]json.RawMessage
			if json.Unmarshal(op.Value, &obj) != nil {
				scimError(w, 400, "invalidValue", "Operation value must be an object when path is empty")
				return
			}
			var found bool
			for k, v := range obj {
				if !strings.EqualFold(k, "active") {
					// Profile attributes the console does not keep are accepted
					// and dropped; they never map to a role or team.
					continue
				}
				raw, found = v, true
			}
			if !found {
				continue
			}
		} else if !strings.EqualFold(op.Path, "active") {
			continue
		}
		v, ok := scimActive(raw)
		if !ok {
			scimError(w, 400, "invalidValue", "active must be a boolean")
			return
		}
		active = &v
	}
	m.scimSetActive(w, r, active)
}

func (m *module) scimPutUser(w http.ResponseWriter, r *http.Request) {
	var in scimUserInput
	if !decodeSCIM(w, r, &in) {
		return
	}
	u, ok := m.scimLoad(w, r)
	if !ok {
		return
	}
	if in.UserName != u.UserName || (in.ExternalID != "" && in.ExternalID != u.ExternalID) {
		scimError(w, 400, "mutability", "userName and externalId are immutable")
		return
	}
	m.scimSetActive(w, r, in.Active)
}

// scimSetActive applies the only mutable attribute. Entra ID and Okta
// reactivate the same resource (Okta never deletes), so a disable made through
// SCIM is undone here with the same role, teams and keys. A disable made by a
// console administrator is not the IdP's to undo.
func (m *module) scimSetActive(w http.ResponseWriter, r *http.Request, active *bool) {
	u, ok := m.scimLoad(w, r)
	if !ok {
		return
	}
	if active != nil && *active && u.DisabledAt != nil {
		err := m.h.Store().ReactivateSCIMUser(r.Context(), u.ID, m.h.RequestID(r))
		// The owner's keys become valid again without a new secret.
		m.h.ForgetUnknownKeys()
		if errors.Is(err, store.ErrSCIMNotReactivatable) {
			scimError(w, 400, "mutability", "User was disabled by a console administrator; only the console can restore it")
			return
		}
		if err != nil {
			m.scimFailure(w, r, 500, "Could not reactivate user", err)
			return
		}
		if u, ok = m.scimLoad(w, r); ok {
			scimJSON(w, 200, scimResource(u))
		}
		return
	}
	if active != nil && !*active && u.DisabledAt == nil {
		if err := m.h.Store().DisableConsoleUser(m.guardLastAdministrator(r), u.ID, "scim", m.h.RequestID(r)); errors.Is(err, store.ErrLastAdministrator) {
			refuseLastAdministrator(w)
			return
		} else if err != nil && !errors.Is(err, store.ErrIdentityNotFound) {
			m.scimFailure(w, r, 500, "Could not disable user", err)
			return
		}
		m.h.ForgetUnknownKeys()
		if u, ok = m.scimLoad(w, r); !ok {
			return
		}
	}
	scimJSON(w, 200, scimResource(u))
}

func (m *module) scimDeleteUser(w http.ResponseWriter, r *http.Request) {
	u, ok := m.scimLoad(w, r)
	if !ok {
		return
	}
	if u.DisabledAt == nil {
		if err := m.h.Store().DisableConsoleUser(m.guardLastAdministrator(r), u.ID, "scim", m.h.RequestID(r)); errors.Is(err, store.ErrLastAdministrator) {
			refuseLastAdministrator(w)
			return
		} else if err != nil && !errors.Is(err, store.ErrIdentityNotFound) {
			m.scimFailure(w, r, 500, "Could not disable user", err)
			return
		}
	}
	m.h.ForgetUnknownKeys()
	w.WriteHeader(204)
}

// guardLastAdministrator is the request's context with the store's
// last-administrator guard when the gateway has no shared admin token: an
// identity provider that deactivates or deletes the only active global
// administrator would leave a console nobody can open.
func (m *module) guardLastAdministrator(r *http.Request) context.Context {
	if m.h.Config(r).SharedAdminTokenConfigured() {
		return r.Context()
	}
	return store.WithLastAdministratorGuard(r.Context())
}

func refuseLastAdministrator(w http.ResponseWriter) {
	scimError(w, 409, "", "last_administrator: this user is the gateway's only active administrator and no shared admin token is configured; create another administrator first")
}
