package gateway

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
)

// The call site's link decides the origin of an in-process
// call, ahead of the caller's key; the link belongs to one call, so a
// nested call never inherits it; and the Playground's session caller
// never reaches a nested call.
func TestRequestOriginLinks(t *testing.T) {
	origin := func(ctx context.Context, key string) string {
		r := httptest.NewRequest("POST", "/v1/chat/completions", nil).WithContext(ctx)
		return requestOrigin(r, &usageState{keyID: key})
	}
	internal := func(ctx context.Context, key string) context.Context {
		return context.WithValue(ctx, internalCallerKey{}, &config.Key{ID: key})
	}
	parent := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	for name, tc := range map[string]struct {
		ctx  context.Context
		key  string
		want string
	}{
		"helper as an experiment's key": {innerCallLink(asHelper(context.Background(), evaltypes.HelperGuardrail, "p"), internal(context.Background(), "eval:run_1")), "eval:run_1", "helper"},
		"fallback keeps app":            {innerCallLink(asFallbackAttempt(context.Background(), parent), internal(context.Background(), "k")), "k", "app"},
		"batch line":                    {innerCallLink(asBatchLine(context.Background(), "b1"), internal(context.Background(), "k")), "k", "app"},
		"unlinked internal call":        {innerCallLink(context.Background(), internal(context.Background(), "k")), "k", "helper"},
		"a link is not inherited":       {innerCallLink(context.Background(), internal(context.WithValue(context.Background(), callLinkKey{}, &callLink{origin: "playground"}), "k")), "k", "helper"},
		"session playground traced":     {context.WithValue(context.Background(), playgroundOriginKey{}, true), "playground:u", "playground"},
		"session playground untraced":   {context.WithValue(context.Background(), playgroundCallerKey{}, &config.Key{ID: "playground:u"}), "playground:u", "app"},
		"a client":                      {context.Background(), "k", "app"},
	} {
		if got := origin(tc.ctx, tc.key); got != tc.want {
			t.Errorf("%s: origin %q, want %q", name, got, tc.want)
		}
	}
	// A fallback of a session Playground request keeps playground.
	pg := parent.WithContext(context.WithValue(context.Background(), playgroundOriginKey{}, true))
	if got := origin(innerCallLink(asFallbackAttempt(context.Background(), pg), internal(context.Background(), "playground:u")), "playground:u"); got != "playground" {
		t.Errorf("playground fallback attempt: %q", got)
	}
}

func TestPlaygroundKeyIDKeepsLongTeamPrincipalsDistinct(t *testing.T) {
	team := strings.Repeat("a", 128)
	first := playgroundKeyID(team, "usr_first")
	second := playgroundKeyID(team, "usr_second")
	if first == second || len(first) > 128 || len(second) > 128 || first != playgroundKeyID(team, "usr_first") {
		t.Fatal("Playground key IDs must be distinct, bounded and stable")
	}
	if got := playgroundKeyID("team", "usr_first"); got != "playground:team:usr_first" {
		t.Fatalf("existing Playground key ID changed: %q", got)
	}
}
