package gateway

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

const passthroughEvent = "data: {\"n\":1}\n\n"

// passthroughKeepaliveRun calls a passthrough alias whose provider answers
// with contentType after the client read `first` blocks, and returns what the
// client received. The provider is silent until released.
func passthroughKeepaliveRun(t *testing.T, optIn bool, contentType, body string, interval string) string {
	t.Helper()
	release := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(200)
		http.NewResponseController(w).Flush()
		limit := testwait.NewDeadline(t, r, "release")
		defer limit.Stop()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		case <-limit.C:
		}
		io.WriteString(w, body)
	}))
	defer origin.Close()
	s := passthroughFixture(t, origin.URL, &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/native", ClientKeepalive: optIn})
	s.config.Load().Network.ClientKeepaliveInterval = interval
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	req, _ := http.NewRequest("POST", gateway.URL+"/v1/passthrough/public", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+testToken)
	waits := !(optIn && strings.HasPrefix(contentType, "text/event-stream") && interval != "")
	if waits {
		// The provider answers at once: the bytes must arrive exactly as it
		// sent them. Whether a comment would be written during silence is
		// keepaliveFor's decision (TestKeepaliveForReadsTheAlias) and
		// sseKeepalive's, which writes only into a 200 event stream.
		close(release)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got strings.Builder
	if !waits {
		// The provider is idle: the first thing the client reads is a comment.
		reader := bufio.NewReader(resp.Body)
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		got.WriteString(line)
		close(release)
		rest, _ := io.ReadAll(reader)
		got.Write(rest)
		return got.String()
	}
	all, _ := io.ReadAll(resp.Body)
	return string(all)
}

// An alias that opted in gets comments while its provider is idle and the
// provider's bytes unchanged; one that did not gets today's behavior; a body
// that is not an event stream is never touched.
func TestPassthroughKeepaliveIsAnOptInOfTheAlias(t *testing.T) {
	got := passthroughKeepaliveRun(t, true, "text/event-stream", passthroughEvent, "1s")
	if !strings.HasPrefix(got, ": keepalive") || strings.ReplaceAll(got, ": keepalive\n\n", "") != passthroughEvent {
		t.Fatalf("opted in: %q", got)
	}
	if got := passthroughKeepaliveRun(t, false, "text/event-stream", passthroughEvent, "1s"); got != passthroughEvent {
		t.Fatalf("not opted in: %q", got)
	}
	if got := passthroughKeepaliveRun(t, true, "application/json", `{"ok":true}`, "1s"); got != `{"ok":true}` {
		t.Fatalf("a body that is not SSE: %q", got)
	}
	// Opted in with no interval: nothing is written.
	if got := passthroughKeepaliveRun(t, true, "text/event-stream", passthroughEvent, ""); got != passthroughEvent {
		t.Fatalf("no interval: %q", got)
	}
}

func TestKeepaliveForReadsTheAlias(t *testing.T) {
	c := &config.Config{Models: []config.Model{
		{ID: "on", Passthrough: &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/x", ClientKeepalive: true}},
		{ID: "off", Passthrough: &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/x"}},
		{ID: "plain"},
	}}
	for path, want := range map[string]bool{"/v1/passthrough/on": true, "/v1/passthrough/on/sub/path": true, "/v1/passthrough/off": false, "/v1/passthrough/plain": false, "/v1/passthrough/missing": false, "/v1/chat/completions": true, "/api/admin/config": false} {
		if keepaliveFor(c, path) != want {
			t.Errorf("keepaliveFor(%q) = %v", path, !want)
		}
	}
}
