package gateway

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// speechStandIn is the research stand-in: chunks of 4,096 bytes, one
// every interval; cutAfter > 0 drops the connection after that many chunks.
// sent counts the chunks written; gone is closed when the gateway's request
// context ends before the clip does.
type speechStandIn struct {
	*httptest.Server
	sent atomic.Int32
	gone chan struct{}
}

func newSpeechStandIn(t testing.TB, chunks int, interval time.Duration, cutAfter int) *speechStandIn {
	t.Helper()
	in := &speechStandIn{gone: make(chan struct{}, 8)}
	in.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "audio/mpeg")
		rc := http.NewResponseController(w)
		for i := 0; i < chunks; i++ {
			if _, err := w.Write(make([]byte, 4096)); err != nil {
				in.gone <- struct{}{}
				return
			}
			_ = rc.Flush()
			in.sent.Add(1)
			if cutAfter > 0 && i+1 == cutAfter {
				if conn, _, err := rc.Hijack(); err == nil {
					_ = conn.Close()
				}
				return
			}
			select {
			case <-r.Context().Done():
				in.gone <- struct{}{}
				return
			case <-time.After(interval):
			}
		}
	}))
	t.Cleanup(in.Close)
	return in
}

// TestSpeechFirstByteMeasure prints the client's first byte and total time
// for the research profile (20 chunks, 150 ms apart) with the request log on
// PostgreSQL, which is what holds a relayed body. Run on demand:
// SPEECH_MEASURE=1 with GATEWAY_TEST_DATABASE_URL.
func TestSpeechFirstByteMeasure(t *testing.T) {
	if os.Getenv("SPEECH_MEASURE") == "" {
		t.Skip("set SPEECH_MEASURE=1 to measure")
	}
	db, _ := isolatedPostgresStore(t)
	in := newSpeechStandIn(t, 20, 150*time.Millisecond, 0)
	s := fixture(t, in.URL)
	c := s.config.Load()
	c.Models[0].Capabilities = []string{"audio_speech"}
	c.Features["usage_analytics"] = true
	c.Keys[0].Team = "platform"
	s.SetStore(db, 0)
	gw := httptest.NewServer(s.Handler())
	defer gw.Close()
	for run := 0; run < 3; run++ {
		req, _ := http.NewRequest("POST", gw.URL+"/v1/audio/speech", strings.NewReader(`{"model":"public","input":"Hello from speech check, twenty chunks.","voice":"alloy"}`))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		started := time.Now()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		headers := time.Since(started)
		buf := make([]byte, 2048)
		var first time.Duration
		total := 0
		for {
			n, err := resp.Body.Read(buf)
			if n > 0 && first == 0 {
				first = time.Since(started)
			}
			total += n
			if err != nil {
				break
			}
		}
		resp.Body.Close()
		fmt.Printf("measure run=%d status=%d headers=%.2fs first_byte=%.2fs total=%.2fs bytes=%d\n", run, resp.StatusCode, headers.Seconds(), first.Seconds(), time.Since(started).Seconds(), total)
	}
}
