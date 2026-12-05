package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestIdentityDetailPostgresSnapshotScopesHistoryAndTombstones(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	_, e := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) VALUES('team_one','One','console'),('team_two','Two','console'); INSERT INTO gateway_managed_keys(id,alias,kind,principal,team_id,allowed_models,scopes,secret_sha256) VALUES('key_one','Key','virtual','same-name','team_one','{public}','{route:chat}',decode(repeat('ab',32),'hex')); INSERT INTO gateway_console_users(id,name,role,token_sha256) VALUES('usr_one','same-name','viewer',decode(repeat('cd',32),'hex'))`)
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now().UTC()
	f := IdentityDetailRead{Kind: "keys", ID: "key_one", From: now.Add(-time.Hour), To: now.Add(time.Minute), Summary: true, Recent: true, Audit: true}
	for i := 0; i < 52; i++ {
		if e = s.Record(ctx, UsageEvent{At: now, RequestID: "repeated", TraceID: "abcdef", Principal: "same-name", KeyID: "key_one", Team: "team_one", Operation: "chat", Model: "public", Provider: "mock", Status: 200, DurationMS: 1}); e != nil {
			t.Fatal(e)
		}
	}
	if e = s.Record(ctx, UsageEvent{At: now, RequestID: "repeated", Principal: "same-name", KeyID: "key_one", Team: "team_two", Operation: "chat", Model: "public", Provider: "mock", Status: 500}); e != nil {
		t.Fatal(e)
	}
	if _, e = s.pool.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) SELECT 'key.create','key_one','admin','history' FROM generate_series(1,51); INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES('model.upsert','key_one','admin','unrelated',1)`); e != nil {
		t.Fatal(e)
	}
	v, e := s.IdentityDetail(ctx, f)
	if e != nil {
		t.Fatal(e)
	}
	if v.Summary.Requests != 52 || v.Summary.Errors != 0 || len(v.Recent) != 50 || !v.RecentMore || len(v.Audit) != 50 || !v.AuditMore {
		t.Fatalf("bad bounded history: %+v", v)
	}
	for _, a := range v.Audit {
		if a.Action != "key.create" {
			t.Fatal("wrong entity family")
		}
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), "abababab") || strings.Contains(string(raw), "key_hash") || strings.Contains(string(raw), "token_sha256") {
		t.Fatal("credential leakage")
	}
	for _, scope := range [][]string{{}, {"team_two"}} {
		f.TeamIDs = scope
		if _, e = s.IdentityDetail(ctx, f); !errors.Is(e, ErrIdentityNotFound) {
			t.Fatalf("scope bypass %v %v", scope, e)
		}
	}
	f.TeamIDs = []string{"team_one"}
	v, e = s.IdentityDetail(ctx, f)
	if e != nil || len(v.Audit) != 0 || v.Summary.Requests != 52 {
		t.Fatal("scoped read", e)
	}
	f.Kind = "users"
	f.ID = "usr_one"
	if _, e = s.IdentityDetail(ctx, f); !errors.Is(e, ErrIdentityNotFound) {
		t.Fatal("scoped console user")
	}
	f.TeamIDs = nil
	v, e = s.IdentityDetail(ctx, f)
	if e != nil || v.User == nil || v.Summary != nil || len(v.Recent) != 0 {
		t.Fatal("inferred user ownership", e)
	}
	f.Kind = "keys"
	f.ID = "key_one"
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_managed_keys SET revoked_at=now(),deleted_at=now() WHERE id='key_one'`); e != nil {
		t.Fatal(e)
	}
	v, e = s.IdentityDetail(ctx, f)
	if e != nil || v.Key.Status != "deleted" || v.Summary.Requests != 52 {
		t.Fatal("global tombstone history", e)
	}
	f.TeamIDs = []string{"team_one"}
	if _, e = s.IdentityDetail(ctx, f); !errors.Is(e, ErrIdentityNotFound) {
		t.Fatal("scoped tombstone disclosed", e)
	}
	f.TeamIDs = nil
	f.Kind = "teams"
	f.ID = "team_one"
	v, e = s.IdentityDetail(ctx, f)
	if e != nil || v.Summary.Requests != 52 {
		t.Fatal("team history should not depend on current keys", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_teams SET deleted_at=now() WHERE id='team_one'`); e != nil {
		t.Fatal(e)
	}
	v, e = s.IdentityDetail(ctx, f)
	if e != nil || v.Team.Status != "deleted" {
		t.Fatal("global deleted team", e)
	}
	f.TeamIDs = []string{"team_one"}
	if _, e = s.IdentityDetail(ctx, f); !errors.Is(e, ErrIdentityNotFound) {
		t.Fatal("scoped deleted team", e)
	}
}
