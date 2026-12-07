package gateway

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/testwait"
)

// Under a budget and TPM the response status is normally held until the
// first flush; with keepalive on, an SSE status goes out at once, so the
// comment reaches the client before the first event, on a native and a
// translated stream, and the reservation still settles from the usage.
func TestSSEKeepaliveBeforeFirstEventUnderQuotaWithPostgres(t *testing.T) {
	for _, ingress := range []string{"chat", "messages"} {
		// Each ingress is its own quota base: its own schema.
		db, url := isolatedPostgresStore(t)
		conn := reviewQuotaConnection(t, url)
		release := make(chan struct{})
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]json.RawMessage
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			http.NewResponseController(w).Flush()
			holdLimit := testwait.NewDeadline(t, r, "release")
			defer holdLimit.Stop()
			select {
			case <-release:
			case <-r.Context().Done():
				return
			case <-holdLimit.C:
			}
			io.WriteString(w, strings.ReplaceAll(openAIChatStream(includeUsageOf(body), "\n"), "upstream-model", "model-1"))
		}))
		u := &dialectUpstream{srv: upstream}
		s := quotaServer(t, u, ingress, "openai", db, url, quotaMatrixBase(t, u, true))
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Network.ClientKeepaliveInterval = "1s" })
		gateway := httptest.NewServer(s.Handler())
		method, path, body := quotaIngressRequest(ingress, true, false)
		req, _ := http.NewRequest(method, gateway.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(ingress, err)
		}
		reservation := resp.Header.Get("X-Gateway-Quota-Reservation")
		if resp.StatusCode != 200 || reservation == "" {
			t.Fatalf("%s: %d reservation %q", ingress, resp.StatusCode, reservation)
		}
		reader := bufio.NewReader(resp.Body)
		head := make([]byte, len(keepaliveComment))
		if _, err := io.ReadFull(reader, head); err != nil || string(head) != string(keepaliveComment) {
			t.Fatalf("%s: before the first event %q %v", ingress, head, err)
		}
		close(release)
		rest, err := io.ReadAll(reader)
		resp.Body.Close()
		if err != nil {
			t.Fatal(ingress, err)
		}
		stream := strings.ReplaceAll(string(rest), ": keepalive\n\n", "")
		if ingress == "chat" && !strings.HasSuffix(stream, "data: [DONE]\n\n") || ingress == "messages" && !strings.Contains(stream, "event: message_stop") {
			t.Fatalf("%s: stream %q", ingress, stream)
		}
		gateway.Close()
		upstream.Close()
		// 9 input tokens at 1 USD and 4 output tokens at 2 USD per million.
		if state, units := quotaState(t, conn, reservation); state != "settled" || units == nil || *units != 9*1_000_000+4*2_000_000 {
			t.Fatalf("%s: settlement %s %v", ingress, state, units)
		}
	}
}
