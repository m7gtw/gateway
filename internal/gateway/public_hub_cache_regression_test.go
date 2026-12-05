package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"

	"github.com/m7gtw/gateway/internal/config"
)

func TestPublicHubReviewCachePolicyManagementWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	s := f.server
	s.base.Features["public_model_hub"] = true
	s.base.Features["ui"] = true
	// Boot-only YAML changes require a new server, not a same-version refresh.
	s = New(s.base, s.log)
	s.SetStore(f.db, 0)
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	read := func() (string, config.PublicHubListings, config.HubCachePolicy) {
		t.Helper()
		w := adminGet(s, "/api/v1/admin/hub/listings", f.cookie)
		var view struct {
			Source   string                   `json:"source"`
			Listings config.PublicHubListings `json:"listings"`
			Defaults config.HubCachePolicy    `json:"cache_defaults"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &view) != nil {
			t.Fatal("cache policy view", w.Code, w.Body.String())
		}
		return view.Source, view.Listings, view.Defaults
	}
	if source, listings, defaults := read(); source != "default" || listings.Cache != nil || defaults != (config.HubCachePolicy{}).Effective() {
		t.Fatal("default cache policy provenance", source)
	}
	body := fmt.Sprintf(`{"version":%d,"listings":{"mcp_servers":[],"agents":[],"skills":[],"cache":{"ttl":"45s","error_ttl":"0s","read_timeout":"125ms"}}}`, s.version.Load())
	if w := adminProviderRequest(s, "PUT", "/api/v1/admin/hub/listings", f.cookie, f.csrf, body); w.Code != 200 {
		t.Fatal("cache policy update", w.Code, w.Body.String())
	}
	if source, listings, _ := read(); source != "console" || listings.CachePolicy().TTL != "45s" || listings.CachePolicy().ErrorTTL != "0s" || listings.CachePolicy().ReadTimeout != "125ms" {
		t.Fatal("managed cache policy not applied", source)
	}
	if w := adminProviderRequest(s, "PUT", "/api/v1/admin/hub/listings", f.cookie, f.csrf, body); w.Code != 409 {
		t.Fatal("stale cache policy write accepted", w.Code)
	}
	if w := adminProviderRequest(s, "DELETE", "/api/v1/admin/hub/listings", f.cookie, f.csrf, fmt.Sprintf(`{"version":%d}`, s.version.Load())); w.Code != 200 {
		t.Fatal("cache policy revert", w.Code)
	}
	s.base.PublicHub.Cache = &config.HubCachePolicy{TTL: "90s"}
	s = New(s.base, s.log)
	s.SetStore(f.db, 0)
	if source, listings, _ := read(); source != "yaml" || listings.CachePolicy().TTL != "90s" {
		t.Fatal("cache-only YAML source lost", source)
	}
}

// Counterexample: cancellation is a request outcome, not
// a reusable database failure for the next healthy anonymous caller.
func TestPublicHubReviewCanceledFillDoesNotPoisonOthers(t *testing.T) {
	f := newRotationFixture(t)
	c := f.server.config.Load()
	c.Features["skill_registry"] = true
	c.PublicHub.Skills = []config.HubListing{{ID: "absent-review-skill", Published: true}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := f.server.cachedHubSkills(ctx, c); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled query lost its cause", err)
	}
	if _, replayed, err := f.server.cachedHubSkills(context.Background(), c); err != nil || replayed {
		t.Fatal("canceled request poisoned a healthy caller", replayed, err)
	}
	// Cancellation also wins on an already warm cache hit.
	if _, _, err := f.server.cachedHubSkills(ctx, c); !errors.Is(err, context.Canceled) {
		t.Fatal("cache hit concealed cancellation", err)
	}
}

func TestPublicHubReviewDisabledPreviewMatchesPublicEndpoint(t *testing.T) {
	f := newRotationFixture(t)
	s := f.server
	for _, flag := range []string{"public_model_hub", "ui", "a2a_agents"} {
		s.base.Features[flag] = true
	}
	s.base.Features["public_hub_agents"] = false
	s.base.Agents = []config.Agent{{ID: "preview-agent", Name: "Preview agent", URL: "https://agent.example/a2a", Teams: []string{"platform"}}}
	s.base.PublicHub.Agents = []config.HubListing{{ID: "preview-agent", Published: true}}
	for _, enabled := range []bool{false, true} {
		s.base.Features["public_hub_agents"] = enabled
		s = New(s.base, s.log)
		s.SetStore(f.db, 0)
		if err := s.RefreshControl(context.Background()); err != nil {
			t.Fatal(err)
		}
		view := adminGet(s, "/api/v1/admin/hub/listings", f.cookie)
		var got struct {
			Preview map[string][]publicHubAgent `json:"preview"`
		}
		if view.Code != 200 || json.Unmarshal(view.Body.Bytes(), &got) != nil {
			t.Fatal("admin preview unavailable", view.Code)
		}
		public := adminGet(s, "/v1/hub/agents", "")
		if !enabled && (len(got.Preview["agents"]) != 0 || public.Code != 404) {
			t.Fatal("disabled listing advertised as public", public.Code)
		}
		if enabled && (len(got.Preview["agents"]) != 1 || public.Code != 200) {
			t.Fatal("enabled listing missing from public preview", public.Code)
		}
	}
}

func TestPublicHubReviewInvalidationFencesAnOldFill(t *testing.T) {
	var cache publicHubSkillCache
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, _ = cache.read(context.Background(), "same-policy", (config.HubCachePolicy{}).Effective(), func(context.Context) ([]publicHubSkill, error) {
			close(entered)
			<-release
			return []publicHubSkill{{ID: "old-revision"}}, nil
		})
	}()
	<-entered
	cache.reset()
	close(release)
	<-done
	loads := 0
	items, _, err := cache.read(context.Background(), "same-policy", (config.HubCachePolicy{}).Effective(), func(context.Context) ([]publicHubSkill, error) {
		loads++
		return []publicHubSkill{{ID: "new-revision"}}, nil
	})
	if err != nil || loads != 1 || len(items) != 1 || items[0].ID != "new-revision" {
		t.Fatal("invalidated fill restored old content", items, loads, err)
	}
}

func TestPublicHubReviewPanickingFillReleasesWaiters(t *testing.T) {
	var cache publicHubSkillCache
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected the loader panic to reach the handler's recovery")
			}
		}()
		_, _, _ = cache.read(context.Background(), "panic", (config.HubCachePolicy{}).Effective(), func(context.Context) ([]publicHubSkill, error) {
			panic("synthetic loader failure")
		})
	}()
	if cache.filling != nil {
		t.Fatal("panicking fill left the cache permanently busy")
	}
	if _, _, err := cache.read(context.Background(), "healthy", (config.HubCachePolicy{}).Effective(), func(context.Context) ([]publicHubSkill, error) { return []publicHubSkill{}, nil }); err != nil {
		t.Fatal(err)
	}
}

// Waiting on a fill must not ignore the caller deadline or require its
// producer to finish. Virtual time/barriers make this independent of speed.
func TestPublicHubReviewFollowerCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Server{}
		c := &config.Config{}
		flight := make(chan struct{})
		s.hubSkills.filling = flight
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, _, err := s.cachedHubSkills(ctx, c)
			done <- err
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		default:
			t.Fatal("follower stayed blocked on an unfinished fill")
		}
		// Cancellation never takes ownership of or closes the leader's flight.
		select {
		case <-flight:
			t.Fatal("follower closed another request's fill")
		default:
		}
		close(flight)
	})
}

func TestPublicHubReviewLookupDeadlineIncludesWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache publicHubSkillCache
		flight := make(chan struct{})
		cache.filling = flight
		done := make(chan error, 1)
		go func() {
			_, _, err := cache.read(context.Background(), "waiting", config.HubCachePolicy{ReadTimeout: "100ms"}.Effective(), func(context.Context) ([]publicHubSkill, error) {
				t.Error("waiter became a loader before the existing fill completed")
				return nil, nil
			})
			done <- err
		}()
		// The synctest clock advances while both goroutines are durably blocked.
		if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("lookup deadline did not cover the wait", err)
		}
		close(flight)
	})
}
