package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

const followOnlyToken = "gw_follow_only_test_token"

// followFixture adds to the fixture's provider "a" two versions of the fam
// family, the newer one disabled, and the moving alias fam-latest; a second
// key is allowed only the moving alias, the test key only the canonical
// fam-1-0 besides public.
func followFixture(t *testing.T, upstream string) (*Server, *bytes.Buffer) {
	t.Helper()
	s := fixture(t, upstream)
	var logs bytes.Buffer
	var mu sync.Mutex
	s.log = slog.New(slog.NewJSONHandler(gatewaytest.LockedWriter{Mu: &mu, W: &logs}, nil))
	c := s.config.Load()
	c.Features["model_aliases"], c.Features["model_follows"] = true, true
	c.Models = append(c.Models,
		config.Model{ID: "fam-1-0", Targets: []config.Target{{Provider: "a", Model: "fam-1-0-20250101"}}},
		config.Model{ID: "fam-2-0", Targets: []config.Target{{Provider: "a", Model: "fam-2-0"}}, Disabled: true},
		config.Model{ID: "fam-latest", Follows: &config.ModelFollows{Family: "fam", Provider: "a"}},
	)
	addTestTextPrices(c, "a", "fam-1-0-20250101", "fam-2-0")
	c.Keys[0].AllowedModels = []string{"public", "fam-1-0"}
	hash := sha256.Sum256([]byte(followOnlyToken))
	c.Keys = append(c.Keys, config.Key{ID: "follow-only", Team: "platform", Principal: "moving-app", Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"fam-latest"}, Scopes: []string{"route:*"}})
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return s, &logs
}

func logLines(logs *bytes.Buffer, msg string) []map[string]any {
	var out []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var line map[string]any
		if json.Unmarshal([]byte(raw), &line) == nil && line["msg"] == msg {
			out = append(out, line)
		}
	}
	return out
}

func TestModelFollowsRequestReachesResolvedModelAndChangeIsLogged(t *testing.T) {
	var upstreamModels []string
	var mu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		upstreamModels = append(upstreamModels, body["model"].(string))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, logs := followFixture(t, upstream.URL)
	chat := func(token, model string) *httptest.ResponseRecorder {
		return call(s, "POST", "/v1/chat/completions", token, `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`)
	}
	if got := chat(followOnlyToken, "fam-latest"); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if line := lastRequestLog(t, logs); line["model"] != "fam-1-0" || line["requested_model"] != "fam-latest" {
		t.Fatal("request log", line)
	}
	// Access is by the moving name only: neither direction is implied.
	if got := chat(testToken, "fam-latest"); got.Code != 403 {
		t.Fatal("a canonical grant reached the moving alias", got.Code)
	}
	if got := chat(followOnlyToken, "fam-1-0"); got.Code != 403 {
		t.Fatal("the moving alias grant reached its canonical model", got.Code)
	}

	// The catalog moves: the newer declared version is enabled.
	previous := s.config.Load()
	next, err := cloneConfig(previous)
	if err != nil {
		t.Fatal(err)
	}
	for i := range next.Models {
		if next.Models[i].ID == "fam-2-0" {
			next.Models[i].Disabled = false
		}
	}
	if err := next.Validate(); err != nil {
		t.Fatal(err)
	}
	s.config.Store(next)
	s.noteFollowResolutions(previous, next, 7, false)
	if got := chat(followOnlyToken, "fam-latest"); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if line := lastRequestLog(t, logs); line["model"] != "fam-2-0" || line["requested_model"] != "fam-latest" {
		t.Fatal("request log after the change", line)
	}
	mu.Lock()
	got := strings.Join(upstreamModels, ",")
	mu.Unlock()
	if got != "fam-1-0-20250101,fam-2-0" {
		t.Fatal("upstream models", got)
	}
	changes := logLines(logs, "model_follow_resolution_changed")
	if len(changes) != 1 || changes[0]["alias"] != "fam-latest" || changes[0]["previous_model"] != "fam-1-0" || changes[0]["model"] != "fam-2-0" || changes[0]["upstream_model"] != "fam-2-0" || changes[0]["control_version"] != float64(7) {
		t.Fatal("change log", changes)
	}
	// Publishing the same resolution again is not a change.
	s.noteFollowResolutions(next, next, 8, false)
	if len(logLines(logs, "model_follow_resolution_changed")) != 1 {
		t.Fatal("an unchanged resolution was reported")
	}
	// A replica's first stored configuration differing from its YAML is its
	// first answer, logged as resolved, never a change or an alert.
	resolvedBefore := len(logLines(logs, "model_follow_resolved"))
	s.noteFollowResolutions(previous, next, 7, true)
	if len(logLines(logs, "model_follow_resolution_changed")) != 1 || len(logLines(logs, "model_follow_resolved")) != resolvedBefore+1 {
		t.Fatal("first stored configuration reported as a change")
	}

	// Flag off: the moving alias serves nothing, the rest is unchanged.
	off, _ := cloneConfig(next)
	off.Features["model_follows"] = false
	if err := off.Validate(); err != nil {
		t.Fatal(err)
	}
	s.config.Store(off)
	if got := chat(followOnlyToken, "fam-latest"); got.Code == 200 {
		t.Fatal("served with model_follows off", got.Code)
	}
	if got := chat(testToken, "fam-1-0"); got.Code != 200 {
		t.Fatal("canonical model changed with model_follows off", got.Code)
	}
}

func TestModelFollowsBootLogAndAlertText(t *testing.T) {
	s, logs := followFixture(t, "http://localhost:12345/v1")
	s.noteFollowResolutions(nil, s.config.Load(), 0, true)
	resolved := logLines(logs, "model_follow_resolved")
	if len(resolved) != 1 || resolved[0]["model"] != "fam-1-0" || resolved[0]["serving"] != true {
		t.Fatal("boot log", resolved)
	}
	c := s.config.Load()
	for _, tc := range []struct {
		detail map[string]string
		want   string
	}{
		{map[string]string{"model": "fam-2-0", "upstream_model": "fam-2-0", "provider": "a", "previous_model": "fam-1-0"}, "moving model alias fam-latest now serves fam-2-0 (upstream fam-2-0 on a), previously fam-1-0."},
		{map[string]string{"previous_model": "fam-1-0", "reason": "no_eligible_model"}, "moving model alias fam-latest no longer resolves (was fam-1-0, no_eligible_model)"},
	} {
		raw, _ := json.Marshal(tc.detail)
		text := alertText(c, alertPayload{Event: followChangeEvent, Operational: &store.AlertEvent{Event: followChangeEvent, Subject: "fam-latest", Detail: raw}})
		if !strings.Contains(text, tc.want) {
			t.Fatal(text)
		}
	}
}

func TestModelFollowsChangeEventAndAdminViewPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, databaseURL := isolatedPostgresStore(t)
	receiver := &alertReceiver{}
	hook := httptest.NewServer(receiver)
	defer hook.Close()
	t.Setenv("TEST_FOLLOW_HOOK", hook.URL+"/follow")
	s, cookie := adminFixture(t)
	c := s.base
	for _, flag := range []string{"admin_model_editor", "model_aliases", "model_follows", "alert_channels"} {
		c.Features[flag] = true
	}
	c.Alerting = config.AlertingConfig{AllowLoopbackHTTP: true, Channels: []config.AlertChannel{{ID: "follow", Name: "Follow", Kind: "webhook", URLEnv: "TEST_FOLLOW_HOOK", Events: []string{followChangeEvent}}}}
	t.Setenv("TEST_MODEL_DATABASE_URL", databaseURL)
	c.Storage.DatabaseURLEnv = "TEST_MODEL_DATABASE_URL"
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, c.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	s.runAlertDispatch(ctx)
	csrf := strings.Split(cookie, ".")[1]
	put := func(model config.Model) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"version": s.version.Load(), "model": model})
		if got := adminProviderRequest(s, "PUT", "/api/admin/models/"+model.ID, cookie, csrf, string(body)); got.Code != 200 {
			t.Fatal(model.ID, got.Code, got.Body.String())
		}
	}
	provider := c.Providers[0].ID
	put(config.Model{ID: "fam-1-0", Targets: []config.Target{{Provider: provider, Model: "fam-1-0"}}})
	put(config.Model{ID: "fam-2-0", Targets: []config.Target{{Provider: provider, Model: "fam-2-0"}}, Disabled: true})
	put(config.Model{ID: "fam-latest", Follows: &config.ModelFollows{Family: "fam", Provider: provider}, Targets: []config.Target{}})
	view := func() map[string]any {
		t.Helper()
		got := adminProviderRequest(s, "GET", "/api/admin/config", cookie, "", "")
		var body struct {
			Models []map[string]any `json:"models"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &body) != nil {
			t.Fatal(got.Code, got.Body.String())
		}
		for _, m := range body.Models {
			if m["id"] == "fam-latest" {
				return m
			}
		}
		t.Fatal("moving alias missing from the admin view")
		return nil
	}
	resolution := view()["follow_resolution"].(map[string]any)
	if resolution["model"] != "fam-1-0" || resolution["serving"] != true || len(resolution["candidates"].([]any)) != 2 {
		t.Fatal("admin view", resolution)
	}
	// The newer version is enabled through the model API: one event.
	before := s.config.Load()
	put(config.Model{ID: "fam-2-0", Targets: []config.Target{{Provider: provider, Model: "fam-2-0"}}})
	if resolution := view()["follow_resolution"].(map[string]any); resolution["model"] != "fam-2-0" {
		t.Fatal("admin view after the change", resolution)
	}
	// Another replica publishing the same control version records nothing
	// new: the key names the change and the control version.
	s.noteFollowResolutions(before, s.config.Load(), s.version.Load(), false)
	deadline := time.Now().Add(3 * time.Second)
	for receiver.count() < 1 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		s.runAlertDispatch(ctx)
	}
	time.Sleep(200 * time.Millisecond)
	s.runAlertDispatch(ctx)
	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	if len(receiver.bodies) != 1 || !strings.Contains(string(receiver.bodies[0]), "moving model alias fam-latest now serves fam-2-0") || !strings.Contains(string(receiver.bodies[0]), `"previous_model":"fam-1-0"`) {
		t.Fatalf("events %d %s", len(receiver.bodies), bytes.Join(receiver.bodies, []byte("\n")))
	}
}
