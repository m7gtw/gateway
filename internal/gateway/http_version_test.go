package gateway

import (
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The provider's http_version decides the wire protocol: an HTTP/2-capable
// TLS provider is called on HTTP/1.1 when the policy says so (Google, by
// measurement) and on HTTP/2 otherwise.
func TestProviderHTTPVersionOnTheWire(t *testing.T) {
	var proto int
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto = r.ProtoMajor
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	for _, tc := range []struct {
		version string
		want    int
	}{{"http1", 1}, {"http2", 2}, {"", 2}} {
		s := fixture(t, srv.URL)
		pool := x509.NewCertPool()
		pool.AddCert(srv.Certificate())
		for _, c := range []*http.Client{s.client, s.clientHTTP1} {
			tr := c.Transport.(*http.Transport)
			if tr.TLSClientConfig == nil {
				tr.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
				if c == s.clientHTTP1 {
					tr.TLSClientConfig.NextProtos = []string{"http/1.1"}
				}
			}
			tr.TLSClientConfig.RootCAs = pool
		}
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Providers[0].HTTPVersion = tc.version })
		if got := chatJSON(s, `{"model":"public","messages":[{"role":"user","content":"x"}]}`); got.Code != 200 || proto != tc.want {
			t.Fatalf("http_version %q: status %d, upstream saw HTTP/%d", tc.version, got.Code, proto)
		}
	}
}
