package gateway

import "testing"

func TestServerSpanNameNamesTheMethodOnce(t *testing.T) {
	for _, c := range [][3]string{
		{"GET", "GET /v1/models", "GET /v1/models"},
		{"POST", "POST /v1/chat/completions", "POST /v1/chat/completions"},
		{"GET", "unmatched", "GET unmatched"},
		{"HEAD", "GET /health/live", "HEAD /health/live"},
		{"GET", "/plain/pattern", "GET /plain/pattern"},
	} {
		if got := serverSpanName(c[0], c[1]); got != c[2] {
			t.Fatalf("%q %q: %q", c[0], c[1], got)
		}
	}
}
