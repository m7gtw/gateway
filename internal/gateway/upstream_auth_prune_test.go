package gateway

import (
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func gcpProvider(id, scope string) *config.Provider {
	return &config.Provider{ID: id, Protocol: "openai", BaseURL: "https://example.org/v1", Auth: &config.ProviderAuth{Type: "gcp_adc", Scope: scope}}
}

// Every changed provider or credential configuration used to leave its old
// token source in the map for the life of the process.
func TestUpstreamAuthSourcesArePrunedAndBounded(t *testing.T) {
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	a := &upstreamAuth{now: func() time.Time { return now }}
	live := gcpProvider("live", "scope-a")
	first := a.source(live)
	if a.source(live) != first {
		t.Fatal("same configuration did not share its source")
	}
	// A rotated configuration gets a fresh source; the old one ages out.
	rotated := gcpProvider("live", "scope-b")
	if a.source(rotated) == first {
		t.Fatal("changed configuration reused the old source")
	}
	for i := 0; i < 4; i++ {
		now = now.Add(20 * time.Minute)
		a.source(rotated) // in use: never idle
	}
	a.source(gcpProvider("other", "scope-a"))
	if _, ok := a.sources[authKey(live)]; ok {
		t.Fatal("idle source survived the prune")
	}
	if _, ok := a.sources[authKey(rotated)]; !ok {
		t.Fatal("a source in use was pruned")
	}
	// Bounded even when nothing is idle: the least recently used goes.
	for i := 0; i < 2*upstreamAuthMax; i++ {
		now = now.Add(time.Millisecond)
		a.source(gcpProvider("p"+strconv.Itoa(i), "s"))
	}
	if len(a.sources) > upstreamAuthMax {
		t.Fatalf("sources %d over the bound %d", len(a.sources), upstreamAuthMax)
	}
	if _, ok := a.sources[authKey(gcpProvider("p"+strconv.Itoa(2*upstreamAuthMax-1), "s"))]; !ok {
		t.Fatal("the newest source was evicted")
	}
}

func authKey(p *config.Provider) string {
	return p.ID + "\x00" + p.AuthType() + "\x00" + p.Auth.Credential + "\x00" + p.Auth.Scope + "\x00" + p.Auth.Region + "\x00" + p.Auth.Profile + "\x00" + p.Auth.Compartment + "\x00" + p.Auth.TokenURL + "\x00" + p.Auth.ClientID
}

func TestUpstreamAuthSourcesConcurrent(t *testing.T) {
	a := &upstreamAuth{}
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 64; i++ {
				a.source(gcpProvider("p"+strconv.Itoa((g*64+i)%(upstreamAuthMax+40)), "s"))
			}
		}()
	}
	wg.Wait()
	if len(a.sources) > upstreamAuthMax {
		t.Fatalf("sources %d over the bound", len(a.sources))
	}
}
