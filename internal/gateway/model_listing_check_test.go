package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestModelListingWarnings(t *testing.T) {
	for _, tc := range []struct {
		name        string
		model       string
		fetchError  bool
		stale       bool
		passthrough bool
		wantCalls   int
		want        []modelListingWarning
	}{
		{name: "listed", model: "gpt-5.4-nano", wantCalls: 1},
		{
			name:      "missing",
			model:     "gpt-4.1-nano",
			wantCalls: 1,
			want: []modelListingWarning{{
				TargetIndex: 1,
				Provider:    "openai",
				Model:       "gpt-4.1-nano",
				Code:        "model_not_listed",
				Message:     "openai does not list this model",
			}},
		},
		{name: "wildcard", model: "*"},
		{name: "passthrough label", model: "resource-label", passthrough: true},
		{name: "listing error", model: "gpt-4.1-nano", fetchError: true, wantCalls: 1},
		{name: "stale on listing error", model: "gpt-4.1-nano", stale: true, wantCalls: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &config.Config{
				Providers: []config.Provider{{
					ID: "openai", Protocol: "openai", BaseURL: "https://provider.example/v1",
					Auth: &config.ProviderAuth{Type: "none"},
				}},
			}
			// Use the connection parser, auth and cache, with a transport
			// that cannot contact the network.
			s := &Server{catalogCache: make(map[string]catalogSnapshot)}
			calls := 0
			s.catalogClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodGet || r.URL.String() != "https://provider.example/v1/models" {
					t.Fatalf("unexpected listing request %s %s", r.Method, r.URL)
				}
				if tc.fetchError || (tc.stale && calls > 1) {
					return nil, errors.New("listing unavailable")
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"gpt-5.4-nano"}]}`)),
				}, nil
			})}
			ctx := context.Background()
			if tc.stale {
				if _, _, err := s.discoverConnection(ctx, &c.Providers[0]); err != nil {
					t.Fatal(err)
				}
				entry := s.catalogCache["connection:openai"]
				entry.FetchedAt = entry.FetchedAt.Add(-time.Hour)
				s.catalogCache["connection:openai"] = entry
			}
			check := newModelListingCheck(c)
			alias := config.Model{ID: "nano", Targets: []config.Target{
				{Provider: "openai", Model: "*"},
				{Provider: "openai", Model: tc.model},
			}}
			if tc.passthrough {
				alias.Passthrough = &config.PassthroughPolicy{}
			}
			for range 2 {
				got := check.warnings(ctx, s, alias)
				if len(got) != len(tc.want) || (len(got) == 1 && got[0] != tc.want[0]) {
					t.Fatalf("warnings = %+v, want %+v", got, tc.want)
				}
			}
			if calls != tc.wantCalls {
				t.Fatalf("listing requests = %d, want %d", calls, tc.wantCalls)
			}
		})
	}
}

func TestModelListingWarningsCheckOtherConnectionsAfterListingError(t *testing.T) {
	c := &config.Config{
		Providers: []config.Provider{
			{ID: "slow", Protocol: "openai", BaseURL: "https://slow.example/v1", Auth: &config.ProviderAuth{Type: "none"}},
			{ID: "fast", Protocol: "openai", BaseURL: "https://fast.example/v1", Auth: &config.ProviderAuth{Type: "none"}},
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	s := &Server{catalogCache: make(map[string]catalogSnapshot)}
	s.catalogClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host {
		case "slow.example":
			if d, ok := r.Context().Deadline(); !ok || !d.Before(deadline) {
				t.Fatalf("first connection can exhaust the write budget: %v", d)
			}
			return nil, context.DeadlineExceeded
		case "fast.example":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"listed"}]}`)),
			}, nil
		default:
			t.Fatalf("unexpected listing request %s", r.URL)
			return nil, nil
		}
	})}
	got := newModelListingCheck(c).warnings(ctx, s, config.Model{Targets: []config.Target{
		{Provider: "slow", Model: "missing"},
		{Provider: "fast", Model: "missing"},
	}})
	if len(got) != 1 || got[0].Provider != "fast" || got[0].TargetIndex != 1 {
		t.Fatalf("warnings = %+v, want a warning only for the second target", got)
	}
}

func TestModelListingWarningsUseCurrentProviderProject(t *testing.T) {
	p := config.Provider{
		ID: "openai", Protocol: "openai", BaseURL: "https://provider.example/v1",
		Auth:    &config.ProviderAuth{Type: "none"},
		Headers: map[string]string{"OpenAI-Project": "project-one"},
	}
	s := &Server{catalogCache: make(map[string]catalogSnapshot)}
	s.catalogClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `{"data":[{"id":"old-model"}]}`
		if r.Header.Get("OpenAI-Project") == "project-two" {
			body = `{"data":[{"id":"new-model"}]}`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})}
	ctx := context.Background()
	if _, _, err := s.discoverConnection(ctx, &p); err != nil {
		t.Fatal(err)
	}
	p.Headers = map[string]string{"OpenAI-Project": "project-two"}
	c := &config.Config{Providers: []config.Provider{p}}
	got := newModelListingCheck(c).warnings(ctx, s, config.Model{Targets: []config.Target{
		{Provider: p.ID, Model: "old-model"},
		{Provider: p.ID, Model: "new-model"},
	}})
	if len(got) != 1 || got[0].Model != "old-model" {
		t.Fatalf("warnings = %+v, want a warning only for the previous project's model", got)
	}
}
