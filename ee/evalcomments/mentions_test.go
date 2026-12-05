package evalcomments

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	// The evaluation module links this module's routes and is their host.
	_ "github.com/m7gtw/gateway/ee/evals"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/store"
)

func TestMentionIDs(t *testing.T) {
	a, b := "usr_"+strings.Repeat("a", 32), "usr_"+strings.Repeat("b", 32)
	got := mentionIDs("@[Ana](user:" + a + ") then @[Bo B](user:" + b + "), @[Ana](user:" + a + ") again; @[x](user:usr_short) @Ana [Ana](user:" + a + "x")
	if len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("mentions %v", got)
	}
	if len(mentionIDs("@[](user:"+a+")")) != 0 || len(mentionIDs("@["+strings.Repeat("n", 81)+"](user:"+a+")")) != 0 {
		t.Fatal("a malformed token counted")
	}
}

func TestCanReadThread(t *testing.T) {
	m := &module{h: linkedHost(t)}
	c := &config.Config{Features: map[string]bool{}}
	now := time.Now()
	cases := []struct {
		u      store.ConsoleUser
		team   string
		target string
		want   bool
	}{
		{store.ConsoleUser{Role: "admin"}, "t1", "request", true},
		{store.ConsoleUser{Role: "viewer"}, "t1", "request", true},
		{store.ConsoleUser{Role: "team_viewer", TeamIDs: []string{"t1"}}, "t1", "request", true},
		{store.ConsoleUser{Role: "team_viewer", TeamIDs: []string{"t2"}}, "t1", "request", false},
		{store.ConsoleUser{Role: "team_admin", TeamIDs: []string{"t1"}, DisabledAt: &now}, "t1", "request", false},
		// operator has no evals:read; user needs granular_rbac.
		{store.ConsoleUser{Role: "operator", TeamIDs: []string{"t1"}}, "t1", "request", false},
		{store.ConsoleUser{Role: "user", TeamIDs: []string{"t1"}}, "t1", "request", false},
		// Prompts need prompt_scoped_read for everyone but global admins.
		{store.ConsoleUser{Role: "team_viewer", TeamIDs: []string{"t1"}}, "t1", "prompt", false},
		{store.ConsoleUser{Role: "admin"}, "t1", "prompt", true},
	}
	for i, tc := range cases {
		if got := m.canReadThread(c, tc.u, tc.team, tc.target); got != tc.want {
			t.Fatalf("case %d: %v", i, got)
		}
	}
	c.Features["granular_rbac"], c.Features["prompt_scoped_read"] = true, true
	if !m.canReadThread(c, store.ConsoleUser{Role: "user", TeamIDs: []string{"t1"}}, "t1", "request") || !m.canReadThread(c, store.ConsoleUser{Role: "team_viewer", TeamIDs: []string{"t1"}}, "t1", "prompt") {
		t.Fatal("flags did not widen")
	}
}

// linkedHost is the host the evaluation module hands this module where it
// links its routes, on a gateway with an empty configuration.
func linkedHost(t *testing.T) eehooks.EvalCommentsHost {
	t.Helper()
	var host eehooks.EvalCommentsHost
	link := eehooks.EvalCommentsRoutes[0].Handler
	eehooks.EvalCommentsRoutes[0].Handler = func(h eehooks.EvalCommentsHost) http.HandlerFunc {
		host = h
		return link(h)
	}
	defer func() { eehooks.EvalCommentsRoutes[0].Handler = link }()
	gateway.New(&config.Config{Version: 1, Features: map[string]bool{}}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	if host == nil {
		t.Fatal("the gateway linked no comment route")
	}
	return host
}
