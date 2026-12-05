package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// A video job keeps the key owner it was created with, and its polls
// are attributed to it after the key's owner changes; without the flag the
// polling key's current owner applies, as before.
func TestVideoJobOwnerFromCreationPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "POST" {
			w.Write([]byte(`{"id":"` + videoAuthorProviderID + `"}`))
			return
		}
		w.Write([]byte(`{"id":"` + videoAuthorProviderID + `","status":"RUNNING"}`))
	}))
	defer upstream.Close()
	s, _, dsn := videoAuthorFixture(t, upstream.URL)
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Features["identity_ownership"], c.Features["video_job_owner"] = true, true
		c.Workloads = []config.Workload{{ID: "creator", Team: "platform", Name: "Creator"}, {ID: "later", Team: "platform", Name: "Later"}}
		c.Keys[0].Owner = &config.KeyOwner{Kind: config.OwnerKindWorkload, ID: "creator"}
	}
	created := videoAuthorCall(s, "POST", "/v1/videos/generations", videoAuthorBody, "video_owner_intent_1")
	if created.Code != 202 {
		t.Fatal(created.Code, created.Body.String())
	}
	j := videoAuthorJob(t, created)
	if j.OwnerKind != "workload" || j.OwnerID != "creator" {
		t.Fatalf("job owner %+v", j)
	}
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Keys[0].Owner = &config.KeyOwner{Kind: config.OwnerKindWorkload, ID: "later"}
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	pollOwner := func() string {
		t.Helper()
		videoAuthorReady(t, dsn, j.ID)
		got := videoAuthorCall(s, "POST", "/v1/video-jobs/"+j.ID+"/refresh", `{"version":`+jsonNumber(j.Version)+`}`, "")
		if got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		var polled struct {
			Version int64 `json:"version"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &polled)
		j.Version = polled.Version
		var owner string
		if err := conn.QueryRow(context.Background(), `SELECT coalesce(owner_id,'') FROM gateway_usage_events WHERE operation LIKE 'video%' ORDER BY id DESC LIMIT 1`).Scan(&owner); err != nil {
			t.Fatal(err)
		}
		return owner
	}
	if owner := pollOwner(); owner != "creator" {
		t.Fatalf("poll attributed to %q, want the creation owner", owner)
	}
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Features["video_job_owner"] = false
	}
	if owner := pollOwner(); owner != "later" {
		t.Fatalf("flag off: poll attributed to %q, want the current owner", owner)
	}
	// With the flag off the job view hides the stored owner.
	if got := videoAuthorCall(s, "GET", "/v1/video-jobs/"+j.ID, "", ""); got.Code != 200 || strings.Contains(got.Body.String(), "creator") {
		t.Fatal("owner shown with the flag off", got.Code, got.Body.String())
	}
}
