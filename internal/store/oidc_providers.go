package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/controlrepo"
)

var ErrOIDCProviderInvalid = errors.New("invalid named OIDC provider policy")
var ErrOIDCProviderNotFound = errors.New("named OIDC provider not found")
var ErrOIDCProviderOverrideNotFound = errors.New("named OIDC provider override not found")
var ErrOIDCProviderBaseChanged = errors.New("named OIDC base changed")
var ErrOIDCProviderDisabled = errors.New("named OIDC provider management disabled")
var ErrOIDCProviderAuthority = errors.New("named OIDC authority unavailable")

type OIDCProviderTrust struct {
	IssuerURL              string   `json:"issuer_url"`
	ClientID               string   `json:"client_id"`
	ClientSecretEnv        string   `json:"client_secret_env"`
	RedirectURL            string   `json:"redirect_url"`
	AllowedEndpointOrigins []string `json:"allowed_endpoint_origins"`
	AllowLoopbackHTTP      bool     `json:"allow_loopback_http"`
	PostLogoutRedirectURL  string   `json:"post_logout_redirect_url"`
	RestartRequired        bool     `json:"restart_required"`
}
type OIDCProviderItem struct {
	ID         string                     `json:"id"`
	Generation int64                      `json:"generation"`
	Source     string                     `json:"source"`
	Declared   config.OIDCProviderPolicy  `json:"declared"`
	Effective  config.OIDCProviderPolicy  `json:"effective"`
	Override   *config.OIDCProviderPolicy `json:"override"`
	Trust      OIDCProviderTrust          `json:"trust"`
}
type OIDCProviderCatalog struct {
	Version               int64              `json:"version"`
	BaseFingerprint       string             `json:"base_fingerprint"`
	StoredBaseFingerprint string             `json:"stored_base_fingerprint"`
	BaseMismatch          bool               `json:"base_mismatch"`
	Items                 []OIDCProviderItem `json:"items"`
}
type OIDCProviderSnapshot = controlrepo.OIDCProviderSnapshot
type oidcProviderContextKey struct{}
type oidcProviderContext struct {
	c       *config.Config
	version int64
	base    []config.NamedOIDCProvider
}

func WithOIDCProviderContext(ctx context.Context, current *config.Config, version int64, base []config.NamedOIDCProvider) context.Context {
	return context.WithValue(ctx, oidcProviderContextKey{}, oidcProviderContext{current, version, config.CloneNamedOIDCProviders(base)})
}
func migrateNamedOIDC(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `CREATE SEQUENCE gateway_named_oidc_generation AS BIGINT;
 CREATE TABLE gateway_named_oidc_policy(id SMALLINT PRIMARY KEY CHECK(id=1),initialized BOOLEAN NOT NULL DEFAULT false,base_fingerprint TEXT NOT NULL DEFAULT '',base_body JSONB NOT NULL DEFAULT '[]',overrides JSONB NOT NULL DEFAULT '{}',CHECK(jsonb_typeof(base_body)='array' AND jsonb_array_length(base_body)<=8 AND octet_length(base_body::text)<=4194304),CHECK(jsonb_typeof(overrides)='object' AND octet_length(overrides::text)<=4194304));INSERT INTO gateway_named_oidc_policy(id)VALUES(1);
 CREATE TABLE gateway_named_oidc_generations(id TEXT PRIMARY KEY CHECK(length(id) BETWEEN 1 AND 64),generation BIGINT NOT NULL DEFAULT nextval('gateway_named_oidc_generation'),security_fingerprint TEXT NOT NULL CHECK(length(security_fingerprint)=64),changed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
 INSERT INTO gateway_schema_migrations(version)VALUES(128)`)
	return e
}

type oidcProviderState struct {
	initialized bool
	fingerprint string
	base        []config.NamedOIDCProvider
	overrides   map[string]config.OIDCProviderPolicy
}

func readOIDCProviderState(ctx context.Context, tx pgx.Tx) (oidcProviderState, error) {
	var s oidcProviderState
	var raw, over []byte
	e := tx.QueryRow(ctx, `SELECT initialized,base_fingerprint,base_body,overrides FROM gateway_named_oidc_policy WHERE id=1`).Scan(&s.initialized, &s.fingerprint, &raw, &over)
	if e != nil {
		return s, e
	}
	if len(raw) == 0 || raw[0] != '[' || len(over) == 0 || over[0] != '{' || json.Unmarshal(raw, &s.base) != nil || json.Unmarshal(over, &s.overrides) != nil || s.overrides == nil || len(s.base) > 8 || len(s.overrides) > 8 {
		return s, ErrOIDCProviderAuthority
	}
	if s.initialized && config.NamedOIDCProvidersFingerprint(s.base) != s.fingerprint {
		return s, ErrOIDCProviderAuthority
	}
	seen := map[string]bool{}
	for _, p := range s.base {
		if seen[p.ID] {
			return s, ErrOIDCProviderAuthority
		}
		seen[p.ID] = true
	}
	for id, p := range s.overrides {
		if !seen[id] || config.ValidateOIDCProviderPolicy(p) != nil {
			return s, ErrOIDCProviderAuthority
		}
	}
	return s, nil
}
func (s oidcProviderState) effective(base []config.NamedOIDCProvider) []config.NamedOIDCProvider {
	out := config.CloneNamedOIDCProviders(base)
	for i, p := range out {
		if v, ok := s.overrides[p.ID]; ok {
			out[i] = p.WithPolicy(v)
		}
	}
	return out
}
func oidcProviderSnapshot(ctx context.Context, tx pgx.Tx) (*OIDCProviderSnapshot, error) {
	s, e := readOIDCProviderState(ctx, tx)
	if e != nil {
		return nil, e
	}
	return &OIDCProviderSnapshot{BaseFingerprint: s.fingerprint, Overrides: s.overrides}, nil
}
func reconcileOIDCProviderGenerations(ctx context.Context, tx pgx.Tx, providers []config.NamedOIDCProvider, features map[string]bool) error {
	ids := []string{}
	for _, p := range providers {
		ids = append(ids, p.ID)
		_, e := tx.Exec(ctx, `INSERT INTO gateway_named_oidc_generations(id,security_fingerprint)VALUES($1,$2) ON CONFLICT(id) DO UPDATE SET generation=nextval('gateway_named_oidc_generation'),security_fingerprint=EXCLUDED.security_fingerprint,changed_at=clock_timestamp() WHERE gateway_named_oidc_generations.security_fingerprint<>EXCLUDED.security_fingerprint`, p.ID, namedOIDCGenerationFingerprint(p, features))
		if e != nil {
			return e
		}
	}
	_, e := tx.Exec(ctx, `DELETE FROM gateway_named_oidc_generations WHERE NOT(id=ANY($1::text[]))`, ids)
	return e
}
func (s *Store) EnsureOIDCProviderBase(ctx context.Context, base []config.NamedOIDCProvider, expected int64, features map[string]bool) error {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var v int64
	if e = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&v); e != nil {
		return e
	}
	if v != expected {
		return ErrConflict
	}
	state, e := readOIDCProviderState(ctx, tx)
	if e != nil {
		return e
	}
	if !state.initialized {
		raw, _ := json.Marshal(base)
		if base == nil {
			raw = []byte("[]")
		}
		if _, e = tx.Exec(ctx, `UPDATE gateway_named_oidc_policy SET initialized=true,base_body=$1,base_fingerprint=$2 WHERE id=1`, raw, config.NamedOIDCProvidersFingerprint(base)); e != nil {
			return e
		}
	}
	if e = reconcileOIDCProviderGenerations(ctx, tx, state.effective(base), features); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
func (s *Store) OIDCProviderCatalog(ctx context.Context, base []config.NamedOIDCProvider) (OIDCProviderCatalog, error) {
	out := OIDCProviderCatalog{BaseFingerprint: config.NamedOIDCProvidersFingerprint(base), Items: []OIDCProviderItem{}}
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	state, e := readOIDCProviderState(ctx, tx)
	if e != nil {
		return out, e
	}
	out.StoredBaseFingerprint = state.fingerprint
	out.BaseMismatch = !state.initialized || state.fingerprint != out.BaseFingerprint
	if e = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&out.Version); e != nil {
		return out, e
	}
	effective := state.effective(base)
	for i, p := range base {
		item := OIDCProviderItem{ID: p.ID, Source: "yaml", Declared: p.Policy(), Effective: effective[i].Policy(), Trust: OIDCProviderTrust{p.IssuerURL, p.ClientID, p.ClientSecretEnv, p.RedirectURL, append([]string{}, p.AllowedEndpointOrigins...), p.AllowLoopbackHTTP, p.PostLogoutRedirectURL, true}}
		if v, ok := state.overrides[p.ID]; ok {
			v = config.CloneOIDCProviderPolicy(v)
			item.Override = &v
			item.Source = "console"
		}
		e = tx.QueryRow(ctx, `SELECT generation FROM gateway_named_oidc_generations WHERE id=$1`, p.ID).Scan(&item.Generation)
		if errors.Is(e, pgx.ErrNoRows) {
			return out, ErrOIDCProviderAuthority
		}
		if e != nil {
			return out, e
		}
		if item.Generation < 1 {
			return out, ErrOIDCProviderAuthority
		}
		out.Items = append(out.Items, item)
	}
	return out, tx.Commit(ctx)
}
func (s *Store) writeOIDCProviders(ctx context.Context, id string, value *config.OIDCProviderPolicy, expected int64, expectedBase, request string, adopt bool) (int64, error) {
	v, ok := ctx.Value(oidcProviderContextKey{}).(oidcProviderContext)
	if !ok || v.c == nil {
		return 0, ErrOIDCProviderInvalid
	}
	if value != nil && config.ValidateOIDCProviderPolicy(*value) != nil {
		return 0, ErrOIDCProviderInvalid
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return 0, e
	}
	defer tx.Rollback(ctx)
	if e = keySecurityAdmin(ctx, tx); e != nil {
		return 0, e
	}
	var version int64
	if e = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); e != nil {
		return 0, e
	}
	if version != expected || version != v.version {
		return version, ErrConflict
	}
	if !v.c.Features["oidc_provider_management"] {
		return version, ErrOIDCProviderDisabled
	}
	state, e := readOIDCProviderState(ctx, tx)
	if e != nil {
		return version, e
	}
	fp := config.NamedOIDCProvidersFingerprint(v.base)
	if expectedBase != fp || !adopt && state.fingerprint != fp {
		return version, ErrOIDCProviderBaseChanged
	}
	if e = checkEntitlementGrant(ctx, tx, []string{"oidc_provider_management", "oidc_providers"}, []string{"oidc_provider_management", "oidc_providers"}); e != nil {
		return version, e
	}
	action := "oidc_provider.set"
	if adopt {
		action = "oidc_provider.adopt_base"
		allowed := map[string]bool{}
		for _, p := range v.base {
			allowed[p.ID] = true
		}
		for key := range state.overrides {
			if !allowed[key] {
				delete(state.overrides, key)
			}
		}
		state.base = config.CloneNamedOIDCProviders(v.base)
		state.fingerprint = fp
		state.initialized = true
	} else {
		found := false
		for _, p := range v.base {
			if p.ID == id {
				found = true
			}
		}
		if !found {
			return version, ErrOIDCProviderNotFound
		}
		if value == nil {
			action = "oidc_provider.revert"
			if _, ok := state.overrides[id]; !ok {
				return version, ErrOIDCProviderOverrideNotFound
			}
			delete(state.overrides, id)
		} else {
			for _, uid := range value.SubjectUsers {
				var exists bool
				if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_console_users WHERE id=$1)`, uid).Scan(&exists); e != nil {
					return version, e
				}
				if !exists {
					return version, ErrOIDCProviderInvalid
				}
			}
			state.overrides[id] = config.CloneOIDCProviderPolicy(*value)
		}
	}
	candidate := *v.c
	candidate.Admin = v.c.Admin
	candidate.Admin.OIDCProviders = state.effective(v.base)
	if e = candidate.ValidateNamedOIDCProviders(); e != nil {
		return version, ErrOIDCProviderInvalid
	}
	raw, _ := json.Marshal(state.base)
	if state.base == nil {
		raw = []byte("[]")
	}
	over, _ := json.Marshal(state.overrides)
	if _, e = tx.Exec(ctx, `UPDATE gateway_named_oidc_policy SET initialized=$1,base_fingerprint=$2,base_body=$3,overrides=$4 WHERE id=1`, state.initialized, state.fingerprint, raw, over); e != nil {
		return version, e
	}
	if e = reconcileOIDCProviderGenerations(ctx, tx, candidate.Admin.OIDCProviders, candidate.Features); e != nil {
		return version, e
	}
	version++
	if _, e = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); e != nil {
		return version, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version)VALUES($1,$2,$3,$4,$5)`, action, id, auditActor(ctx), request, version); e != nil {
		return version, e
	}
	return version, tx.Commit(ctx)
}
func (s *Store) SetOIDCProvider(ctx context.Context, id string, value *config.OIDCProviderPolicy, expected int64, expectedBase, request string) (int64, error) {
	return s.writeOIDCProviders(ctx, id, value, expected, expectedBase, request, false)
}
func (s *Store) AdoptOIDCProviderBase(ctx context.Context, base []config.NamedOIDCProvider, expected int64, expectedBase, request string) (int64, error) {
	v, ok := ctx.Value(oidcProviderContextKey{}).(oidcProviderContext)
	if !ok || config.NamedOIDCProvidersFingerprint(base) != config.NamedOIDCProvidersFingerprint(v.base) {
		return 0, ErrOIDCProviderInvalid
	}
	return s.writeOIDCProviders(ctx, "", nil, expected, expectedBase, request, true)
}

// Read one current shared version/generation; authority never comes from a cookie alone.
func (s *Store) NamedOIDCGeneration(ctx context.Context, id, baseFingerprint, securityFingerprint string) (generation, version int64, err error) {
	err = s.pool.QueryRow(ctx, `SELECT g.generation,c.version FROM gateway_named_oidc_generations g CROSS JOIN gateway_named_oidc_policy p CROSS JOIN gateway_control_state c WHERE g.id=$1 AND p.id=1 AND c.id=1 AND p.initialized AND p.base_fingerprint=$2 AND g.security_fingerprint=$3`, id, baseFingerprint, securityFingerprint).Scan(&generation, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrOIDCProviderAuthority
	}
	return
}

// The 30s skew is the existing verifier tolerance. A current-generation TX
// excludes prior tolerated-future logout assertions, including same-second edits.
func namedOIDCLogoutFloor(changed time.Time) time.Time {
	v := changed.Add(30 * time.Second)
	floor := v.Truncate(time.Second)
	if floor.Before(v) {
		floor = floor.Add(time.Second)
	}
	return floor
}
func (s *Store) ApplyNamedOIDCLogout(ctx context.Context, id, baseFingerprint string, generation int64, event OIDCLogoutEvent) error {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var version int64
	if e = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR SHARE`).Scan(&version); e != nil {
		return e
	}
	var changed time.Time
	var current int64
	if e = tx.QueryRow(ctx, `SELECT g.generation,g.changed_at FROM gateway_named_oidc_generations g CROSS JOIN gateway_named_oidc_policy p WHERE g.id=$1 AND p.id=1 AND p.initialized AND p.base_fingerprint=$2 FOR SHARE OF g`, id, baseFingerprint).Scan(&current, &changed); e != nil {
		return e
	}
	if current != generation || event.IssuedAt.Before(namedOIDCLogoutFloor(changed)) {
		return ErrOIDCLogoutInvalid
	}
	if e = applyOIDCLogoutInTx(ctx, tx, event); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

func namedOIDCGenerationFingerprint(p config.NamedOIDCProvider, features map[string]bool) string {
	return config.NamedOIDCAuthenticationFingerprint(p, features)
}

func (s *Store) CreateNamedOIDCFederatedSession(ctx context.Context, id string, generation int64, subject string, session OIDCFederatedSession) error {
	v, ok := ctx.Value(oidcProviderContextKey{}).(oidcProviderContext)
	if !ok || v.c == nil || len(session.SessionHash) != 64 || len(session.IssuerKey) != 64 || len(session.TrustFingerprint) != 32 || len(session.SubjectHash) != 64 {
		return ErrOIDCProviderAuthority
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var role string
	var active bool
	if e = tx.QueryRow(ctx, `SELECT role,disabled_at IS NULL AND (sessions_not_before IS NULL OR sessions_not_before<=$2) FROM gateway_console_users WHERE id=$1 FOR NO KEY UPDATE`, session.UserID, session.CallbackStartedAt).Scan(&role, &active); e != nil {
		return e
	}
	if !active {
		return ErrIdentityNotFound
	}
	var version int64
	if e = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR SHARE`).Scan(&version); e != nil {
		return e
	}
	if version != v.version {
		return ErrConflict
	}
	if e = checkFederatedMFAProof(ctx, tx); e != nil {
		return e
	}
	// Under actor then control locks, current role/custom restrictions and membership
	// cannot be changed by another administrative writer before issuance commits.
	u := &ConsoleUser{}
	custom := customRoleUserData{}
	args := append([]any{&u.ID, &u.Role, &u.TeamIDs}, custom.targets()...)
	if e = tx.QueryRow(ctx, `SELECT u.id,u.role,COALESCE(`+effectiveTeamsSQL+`,ARRAY[]::text[])`+customRoleUserColumns+` FROM gateway_console_users u`+customRoleUserJoins+` WHERE u.id=$1 AND u.disabled_at IS NULL`, session.UserID).Scan(args...); e != nil {
		return e
	}
	applyCustomRoleUser(ctx, u, custom)
	if u.CustomRoleID != "" && !u.CustomRoleValid {
		return ErrCustomRoleDenied
	}

	if len(u.TeamIDs) > 0 {
		rows, lockErr := tx.Query(ctx, `SELECT id FROM gateway_teams WHERE id=ANY($1::text[]) AND deleted_at IS NULL ORDER BY id FOR SHARE`, u.TeamIDs)
		if lockErr != nil {
			return lockErr
		}
		active := []string{}
		for rows.Next() {
			var team string
			if lockErr = rows.Scan(&team); lockErr != nil {
				rows.Close()
				return lockErr
			}
			active = append(active, team)
		}
		lockErr = rows.Err()
		rows.Close()
		if lockErr != nil {
			return lockErr
		}
		u.TeamIDs = active
	}
	allowed := role == "admin" || role == "viewer" || role == "operator" && v.c.Features["granular_rbac"] || (role == "user" || role == "team_admin" || role == "team_viewer") && v.c.Features["team_scoped_console"] && len(u.TeamIDs) > 0 && (role != "user" || v.c.Features["granular_rbac"]) && (role != "team_admin" || v.c.Features["team_admin_console"])
	if !allowed {
		return ErrTeamForbidden
	}
	if !v.c.Features["oidc_providers"] || !v.c.Features["oidc_login"] || !v.c.Features["ui"] || !v.c.Features["console_users"] {
		return ErrOIDCProviderAuthority
	}
	state, e := readOIDCProviderState(ctx, tx)
	if e != nil {
		return e
	}
	if !state.initialized || state.fingerprint != config.NamedOIDCProvidersFingerprint(v.base) {
		return ErrOIDCProviderBaseChanged
	}
	linked := false
	expectedSecurity := ""
	for _, p := range state.effective(state.base) {
		if p.ID == id && !p.Disabled && config.NamedOIDCProviderEnabled(p, v.c.Features) && p.SubjectUsers[subject] == session.UserID {
			linked = true
			expectedSecurity = config.NamedOIDCAuthenticationFingerprint(p, v.c.Features)
		}
	}
	if !linked {
		return ErrIdentityNotFound
	}
	var current int64
	if e = tx.QueryRow(ctx, `SELECT generation FROM gateway_named_oidc_generations WHERE id=$1 AND security_fingerprint=$2 FOR SHARE`, id, expectedSecurity).Scan(&current); e != nil {
		return e
	}
	if current != generation {
		return ErrOIDCProviderAuthority
	}
	if e = oidcLogoutTransaction(ctx, tx); e != nil {
		return e
	}
	if role == "user" || role == "team_admin" || role == "team_viewer" {
		var member bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_effective_user_teams m JOIN gateway_teams t ON t.id=m.team_id WHERE m.user_id=$1 AND m.team_id=ANY($2::text[]) AND t.deleted_at IS NULL)`, session.UserID, u.TeamIDs).Scan(&member); e != nil {
			return e
		}
		if !member {
			return ErrTeamForbidden
		}
	}
	if e = createOIDCFederatedSessionInTx(ctx, tx, session, true); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

// The adopted trust, not labels or local user IDs, selects the vendor. Control
// is already held by SetFeatureOverride. Drift denies auth until base adoption;
// adoption/reconciliation separately advances changed trust generations.
func advanceNamedOIDCVendorGenerations(ctx context.Context, tx pgx.Tx, feature string) error {
	state, err := readOIDCProviderState(ctx, tx)
	if err != nil {
		return err
	}
	ids := namedOIDCVendorIDs(state.base, feature)
	_, err = tx.Exec(ctx, `UPDATE gateway_named_oidc_generations SET generation=nextval('gateway_named_oidc_generation'),changed_at=clock_timestamp() WHERE id=ANY($1::text[])`, ids)
	return err
}
func namedOIDCVendorIDs(providers []config.NamedOIDCProvider, feature string) []string {
	ids := []string{}
	for _, p := range providers {
		vendor, _ := config.NamedOIDCVendor(p.IssuerURL)
		if vendor != "" && vendor+"_oidc_login" == feature {
			ids = append(ids, p.ID)
		}
	}
	return ids
}
