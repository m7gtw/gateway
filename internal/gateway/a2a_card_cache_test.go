package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func namedCardAgent(t *testing.T, name string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"name":"` + name + `","version":"1.0","protocolVersion":"0.3.0","url":"http://internal.example/rpc","preferredTransport":"JSONRPC"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Cards were cached by agent ID only, so moving an agent to a new URL
// kept serving the old endpoint's card for five minutes.
func TestAgentCardCacheFollowsAgentConfiguration(t *testing.T) {
	before, after := namedCardAgent(t, "Before"), namedCardAgent(t, "After")
	s := fixture(t, "http://localhost:1/v1")
	c := s.config.Load()
	c.Features["a2a_agents"] = true
	c.Agents = []config.Agent{{ID: "echo", Name: "Echo", URL: before.URL + "/rpc", Teams: []string{"platform"}}}
	c.Keys[0].Team = "platform"
	c.Keys[0].Scopes = append(c.Keys[0].Scopes, "agents:invoke")
	name := func() string {
		got := call(s, "GET", "/a2a/echo/.well-known/agent-card.json", testToken, "")
		var card map[string]any
		json.Unmarshal(got.Body.Bytes(), &card)
		n, _ := card["name"].(string)
		return n
	}
	if got := name(); got != "Before" {
		t.Fatal(got)
	}
	c.Agents[0].URL = after.URL + "/rpc"
	if got := name(); got != "After" {
		t.Fatal("stale card after the agent URL changed:", got)
	}
	// A credential change is a different entry too.
	t.Setenv("CARD_AGENT_TOKEN", "one")
	c.Agents[0].AuthHeader, c.Agents[0].SecretEnv = "Authorization", "CARD_AGENT_TOKEN"
	first := agentCardKey(&c.Agents[0])
	t.Setenv("CARD_AGENT_TOKEN", "two")
	if agentCardKey(&c.Agents[0]) == first {
		t.Fatal("credential rotation reuses the cached card")
	}
}

func TestAgentCardCacheIsBoundedAndPrunes(t *testing.T) {
	var cards agentCards
	var wg sync.WaitGroup
	for i := range agentCardLimit + 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := fmt.Sprintf("a%03d\x00k", i)
			cards.put(key, map[string]any{"i": i})
			cards.get(key)
		}()
	}
	wg.Wait()
	if len(cards.entries) != agentCardLimit {
		t.Fatal("size", len(cards.entries))
	}
	// Expired entries are pruned first, not every live card at once.
	cards.mu.Lock()
	n := 0
	for k, e := range cards.entries {
		if n < 10 {
			e.at = time.Now().Add(-agentCardTTL)
			cards.entries[k] = e
		}
		n++
	}
	cards.mu.Unlock()
	cards.put("fresh\x00k", map[string]any{})
	if len(cards.entries) != agentCardLimit-10+1 {
		t.Fatal("expired entries were not pruned", len(cards.entries))
	}
	if _, ok := cards.get("fresh\x00k"); !ok {
		t.Fatal("new entry missing")
	}
	cards.put("echo\x00one", map[string]any{})
	cards.put("echo\x00two", map[string]any{})
	cards.put("echoes\x00one", map[string]any{})
	cards.forget("echo")
	if _, ok := cards.get("echo\x00one"); ok {
		t.Fatal("forget kept an entry")
	}
	if _, ok := cards.get("echo\x00two"); ok {
		t.Fatal("forget kept an entry")
	}
	if _, ok := cards.get("echoes\x00one"); !ok {
		t.Fatal("forget removed another agent's entry")
	}
}
