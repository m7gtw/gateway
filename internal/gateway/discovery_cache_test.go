package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

// With more than 16 connections behind wildcard aliases the catalog cache
// evicted listings it had just fetched, so every /v1/models call ran
// discovery against every provider again.
func TestWildcardDiscoveryCachesMoreThanSixteenConnections(t *testing.T) {
	var mu sync.Mutex
	hits := map[string]int{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		w.Write([]byte(`{"data":[{"id":"m"}]}`))
	}))
	defer upstream.Close()
	s := fixture(t)
	c := s.config.Load()
	c.Features["provider_model_discovery"] = true
	const connections = 40
	for i := range connections {
		id := fmt.Sprintf("p%02d", i)
		c.Providers = append(c.Providers, config.Provider{ID: id, Protocol: "openai", BaseURL: upstream.URL + "/" + id + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
		c.Models = append(c.Models, config.Model{ID: id + "/*", Targets: []config.Target{{Provider: id, Model: "*"}}})
	}
	c.Keys[0].AllowedModels = []string{"*"}
	listed := func() int {
		got := call(s, "GET", "/v1/models", testToken, "")
		var out struct {
			Data []struct{ ID string } `json:"data"`
		}
		json.Unmarshal(got.Body.Bytes(), &out)
		n := 0
		for _, m := range out.Data {
			if strings.HasSuffix(m.ID, "/m") {
				n++
			}
		}
		return n
	}
	for round := range 3 {
		if n := listed(); n != connections {
			t.Fatal("round", round, "listed", n)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(hits) != connections {
		t.Fatal("connections fetched", len(hits))
	}
	for path, n := range hits {
		if n != 1 {
			t.Fatal("listing refetched", path, n)
		}
	}
}

// Refreshes serialized per listing format ("openai"), so one slow
// OpenAI-compatible provider held back the discovery of every other one.
func TestConnectionDiscoverySlowSourceDoesNotBlockOthers(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		holdLimit := testwait.NewDeadline(t, r, "release")
		defer holdLimit.Stop()
		select {
		case <-release:
		case <-r.Context().Done():
		case <-holdLimit.C:
		}
		w.Write([]byte(`{"data":[{"id":"slow"}]}`))
	}))
	defer slow.Close()
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[{"id":"fast"}]}`))
	}))
	defer fast.Close()
	s := fixture(t, slow.URL+"/v1", fast.URL+"/v1")
	c := s.config.Load()
	done := make(chan error, 1)
	go func() {
		_, _, err := s.discoverConnection(context.Background(), &c.Providers[0])
		done <- err
	}()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	snapshot, _, err := s.discoverConnection(ctx, &c.Providers[1])
	close(release)
	if err != nil || len(snapshot.Models) != 1 || snapshot.Models[0].ID != "fast" {
		t.Fatal("fast connection waited for the slow one:", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// The same connection still refreshes once at a time: concurrent callers
	// of one entry share one fetch.
	s.catalogMu.Lock()
	s.catalogCache = map[string]catalogSnapshot{}
	s.catalogMu.Unlock()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := s.discoverConnection(context.Background(), &c.Providers[1]); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}

// The cache stays bounded: past the limit the oldest snapshot is evicted.
func TestCatalogCacheStaysBounded(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[{"id":"m"}]}`))
	}))
	defer upstream.Close()
	s := fixture(t)
	for i := range catalogCacheLimit + 10 {
		p := &config.Provider{ID: fmt.Sprintf("b%03d", i), Protocol: "openai", BaseURL: upstream.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"}
		if _, _, err := s.discoverConnection(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
	s.catalogMu.Lock()
	defer s.catalogMu.Unlock()
	if len(s.catalogCache) != catalogCacheLimit {
		t.Fatal("cache size", len(s.catalogCache))
	}
	if _, ok := s.catalogCache["connection:b000"]; ok {
		t.Fatal("oldest snapshot was not evicted")
	}
}
