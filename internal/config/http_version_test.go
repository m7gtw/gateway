package config

import "testing"

func TestProviderHTTPVersionPolicy(t *testing.T) {
	for _, tc := range []struct {
		p     Provider
		http1 bool
	}{
		{Provider{BaseURL: "https://api.openai.com/v1"}, false},
		{Provider{BaseURL: "https://generativelanguage.googleapis.com"}, true},
		{Provider{BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai"}, true},
		{Provider{BaseURL: "https://generativelanguage.googleapis.com", HTTPVersion: "http2"}, false},
		{Provider{BaseURL: "https://api.openai.com/v1", HTTPVersion: "http1"}, true},
	} {
		if tc.p.UsesHTTP1() != tc.http1 {
			t.Fatalf("%+v: http1=%t", tc.p, tc.p.UsesHTTP1())
		}
	}
	if validateHTTPVersion(Provider{ID: "p", HTTPVersion: "h3"}) == nil {
		t.Fatal("unknown http_version accepted")
	}
}
