package gateway

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

const speechRequestBody = `{"model":"public","input":"Hello from the speech check.","voice":"alloy"}`

// The request's 28 characters at the per-character price below.
const speechFullCharge = "0.00042"

// speechFixture is a gateway with one speech alias on the stand-in, valued
// per character.
func speechFixture(t testing.TB, upstream string) *Server {
	t.Helper()
	s := fixture(t.(*testing.T), upstream)
	c := s.config.Load()
	c.Models[0].Capabilities = []string{"audio_speech"}
	c.Features["usage_valuation"], c.Features["manual_price_catalog"] = true, true
	c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model", Unit: "per_character", UnitPrice: "0.000015", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	return s
}

// speechClient posts a speech request over a real connection and returns
// the answer; the caller reads and closes its body.
func speechClient(t testing.TB, gateway, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", gateway+"/v1/audio/speech", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func fullCharge(t testing.TB, e map[string]any) {
	t.Helper()
	cost := e["cost"].(map[string]any)
	amount, _ := cost["amount"].(string)
	if cost["state"] != "known" || strings.TrimRight(amount, "0") != speechFullCharge {
		t.Fatalf("cost of the clip: %v", cost)
	}
}

// A clip the provider cut ended the client's body normally, so a
// truncated clip read as a whole one. The client's connection is aborted
// instead, and the request is an error on every surface through the cut
// answer path. The provider charged the request's characters when
// it accepted them: the cost is the full one.
func TestSpeechProviderCutAbortsTheClient(t *testing.T) {
	in := newSpeechStandIn(t, 20, time.Millisecond, 3)
	s := speechFixture(t, in.URL)
	drain := attachEvents(t, s)
	gw := httptest.NewServer(s.Handler())
	defer gw.Close()
	resp := speechClient(t, gw.URL, speechRequestBody)
	clip, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || err == nil || len(clip) > 3*4096 {
		t.Fatalf("cut clip: status %d, %d bytes, read error %v (a nil error is a clip that looks whole)", resp.StatusCode, len(clip), err)
	}
	e := oneEvent(t, drain())
	if e["status"] != float64(200) || e["error_code"] != "stream_interrupted" || e["result"] != "server_error" || e["truncated"] != true {
		t.Fatalf("event: %v", e)
	}
	fullCharge(t, e)
	var metrics strings.Builder
	s.metrics.Write(&metrics)
	if !strings.Contains(metrics.String(), `gateway_provider_errors_total{provider="a",model="public",class="stream_interrupted"} 1`) {
		t.Fatalf("provider errors:\n%s", linesWith(metrics.String(), "gateway_provider_errors_total"))
	}
}

// Cut clips open the circuit of the destination, as cut streams do.
func TestSpeechCutClipsOpenTheCircuit(t *testing.T) {
	in := newSpeechStandIn(t, 20, time.Millisecond, 2)
	s := speechFixture(t, in.URL)
	c := s.config.Load()
	threshold := 2
	c.Features["circuit_breaker"] = true
	c.Resiliency.CircuitBreaker = config.CircuitBreakerConfig{FailureThreshold: &threshold, OpenDuration: "1m"}
	for i := 0; i < threshold; i++ {
		if got := jsonCallAs(s, "/v1/audio/speech", testToken, speechRequestBody); got.Code != 200 {
			t.Fatalf("cut clip %d: %d %s", i, got.Code, got.Body.String())
		}
	}
	if got := jsonCallAs(s, "/v1/audio/speech", testToken, speechRequestBody); got.Code != 503 {
		t.Fatalf("after %d cut clips: %d %s", threshold, got.Code, got.Body.String())
	}
}

// A whole clip is a plain success, and its bytes are the provider's.
func TestSpeechWholeClipIsRelayedUnchanged(t *testing.T) {
	in := newSpeechStandIn(t, 5, time.Millisecond, 0)
	s := speechFixture(t, in.URL)
	drain := attachEvents(t, s)
	gw := httptest.NewServer(s.Handler())
	defer gw.Close()
	resp := speechClient(t, gw.URL, speechRequestBody)
	clip, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || err != nil || len(clip) != 5*4096 || resp.Header.Get("Content-Type") != "audio/mpeg" {
		t.Fatalf("clip: %d, %d bytes, %v, %q", resp.StatusCode, len(clip), err, resp.Header.Get("Content-Type"))
	}
	e := oneEvent(t, drain())
	if e["error_code"] != nil || e["result"] != "success" || e["truncated"] != false {
		t.Fatalf("event: %v", e)
	}
	fullCharge(t, e)
}

// A client that hung up left the provider call running to the end of
// the clip. The provider call is cancelled, the outcome is logged and the
// request is recorded as closed by the client; the provider had already
// charged the request.
func TestSpeechClientHangUpCancelsTheProviderCall(t *testing.T) {
	speechHangUp(t, func(*Server) {})
}

// The same with the request log on PostgreSQL, where the held body kept
// the gateway from writing, and so from noticing, until 64 KiB had arrived.
func TestSpeechClientHangUpCancelsTheProviderCallPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	speechHangUp(t, func(s *Server) {
		c := s.config.Load()
		c.Features["usage_analytics"] = true
		c.Keys[0].Team = "platform"
		s.SetStore(db, 0)
	})
}

// In buffer mode the gateway writes nothing while the clip arrives: the
// hang-up is seen on the request's context, and the provider call ends.
func TestSpeechBufferHangUpCancelsTheProviderCall(t *testing.T) {
	in := newSpeechStandIn(t, 2000, 5*time.Millisecond, 0)
	s := speechFixture(t, in.URL)
	c := s.config.Load()
	c.Features["speech_buffer"] = true
	c.Models[0].Speech = &config.SpeechPolicy{Delivery: config.SpeechDeliveryBuffer}
	drain := attachEvents(t, s)
	finished := make(chan struct{}, 1)
	s.finishedUsageHook = func(*usageState) { finished <- struct{}{} }
	gw := httptest.NewServer(s.Handler())
	defer gw.Close()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", gw.URL+"/v1/audio/speech", strings.NewReader(speechRequestBody))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	for in.sent.Load() < 3 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	select {
	case <-in.gone:
	case <-time.After(5 * time.Second):
		t.Fatalf("the provider call was not cancelled: %d chunks sent", in.sent.Load())
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the request did not finish")
	}
	e := oneEvent(t, drain())
	if e["status"] != float64(499) {
		t.Fatalf("event: %v", e)
	}
}

func speechHangUp(t *testing.T, prepare func(*Server)) {
	in := newSpeechStandIn(t, 2000, 5*time.Millisecond, 0)
	var logs bytes.Buffer
	var mu sync.Mutex
	s := speechFixture(t, in.URL)
	prepare(s)
	s.log = slog.New(slog.NewJSONHandler(gatewaytest.LockedWriter{Mu: &mu, W: &logs}, nil))
	drain := attachEvents(t, s)
	finished := make(chan struct{}, 1)
	s.finishedUsageHook = func(*usageState) { finished <- struct{}{} }
	gw := httptest.NewServer(s.Handler())
	defer gw.Close()
	resp := speechClient(t, gw.URL, speechRequestBody)
	if _, err := io.ReadFull(resp.Body, make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	select {
	case <-in.gone:
	case <-time.After(5 * time.Second):
		t.Fatalf("the provider call was not cancelled: %d chunks sent", in.sent.Load())
	}
	if sent := in.sent.Load(); sent >= 2000 {
		t.Fatalf("the provider sent the whole clip: %d chunks", sent)
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the request did not finish")
	}
	e := oneEvent(t, drain())
	if e["error_code"] != "client_closed_stream" || e["truncated"] != true {
		t.Fatalf("event: %v", e)
	}
	fullCharge(t, e)
	mu.Lock()
	logged := logs.String()
	mu.Unlock()
	if !strings.Contains(logged, `"msg":"stream_copy_failed"`) || !strings.Contains(logged, `"side":"client"`) {
		t.Fatalf("the hang-up was not logged:\n%s", logged)
	}
}

// speech.delivery buffer (speech_buffer): only whole clips reach the
// client, with their length; a cut clip is a 502 and no audio byte; a clip
// over the alias's limit is refused. With the flag off the setting is not
// read and the clip is streamed.
func TestSpeechBufferDeliversOnlyWholeClips(t *testing.T) {
	whole := newSpeechStandIn(t, 4, time.Millisecond, 0)
	s := speechFixture(t, whole.URL)
	c := s.config.Load()
	c.Models[0].Speech = &config.SpeechPolicy{Delivery: config.SpeechDeliveryBuffer}
	// The configuration is changed between requests: each one is waited
	// for to its last deferred write first.
	finished := make(chan struct{}, 8)
	s.finishedUsageHook = func(*usageState) { finished <- struct{}{} }
	settle := func() {
		t.Helper()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Fatal("the request did not finish")
		}
	}
	gw := httptest.NewServer(s.Handler())
	defer gw.Close()

	// Flag off: streamed, so no length is known when the headers leave.
	resp := speechClient(t, gw.URL, speechRequestBody)
	clip, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	settle()
	if resp.StatusCode != 200 || resp.ContentLength != -1 || len(clip) != 4*4096 {
		t.Fatalf("flag off: %d, length %d, %d bytes", resp.StatusCode, resp.ContentLength, len(clip))
	}

	c.Features["speech_buffer"] = true
	resp = speechClient(t, gw.URL, speechRequestBody)
	clip, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.ContentLength != 4*4096 || len(clip) != 4*4096 || err != nil {
		t.Fatalf("whole clip: %d, length %d, %d bytes, %v", resp.StatusCode, resp.ContentLength, len(clip), err)
	}
	settle()

	// Over the limit: refused, nothing delivered.
	c.Models[0].Speech.BufferMaxMiB = 1
	big := newSpeechStandIn(t, 300, 0, 0)
	c.Providers[0].BaseURL = big.URL
	drain := attachEvents(t, s)
	resp = speechClient(t, gw.URL, speechRequestBody)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 502 || !strings.Contains(string(body), "speech_buffer_exceeded") {
		t.Fatalf("over the limit: %d %s", resp.StatusCode, body)
	}
	settle()
	if e := oneEvent(t, drain()); e["error_code"] != "speech_buffer_exceeded" {
		t.Fatalf("over the limit event: %v", e)
	}

	// A cut clip: an error answer and not one audio byte.
	cut := newSpeechStandIn(t, 20, time.Millisecond, 3)
	c.Providers[0].BaseURL = cut.URL
	drain = attachEvents(t, s)
	resp = speechClient(t, gw.URL, speechRequestBody)
	body, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 502 || err != nil || !strings.Contains(string(body), `"stream_interrupted"`) || strings.Contains(resp.Header.Get("Content-Type"), "audio") {
		t.Fatalf("cut clip: %d %q %s %v", resp.StatusCode, resp.Header.Get("Content-Type"), body, err)
	}
	settle()
	e := oneEvent(t, drain())
	// The provider may bill the submitted characters even when delivery fails.
	cost := e["cost"].(map[string]any)
	amount, _ := cost["amount"].(string)
	if e["status"] != float64(502) || e["error_code"] != "stream_interrupted" || e["result"] != "server_error" ||
		cost["state"] != "estimated" || strings.TrimRight(amount, "0") != speechFullCharge {
		t.Fatalf("cut clip event: %v", e)
	}
	var metrics strings.Builder
	s.metrics.Write(&metrics)
	if !strings.Contains(metrics.String(), `class="stream_interrupted"} 1`) {
		t.Fatalf("provider errors:\n%s", linesWith(metrics.String(), "gateway_provider_errors_total"))
	}
}

// With the request log on PostgreSQL the answer's body is held until 64 KiB
// or its first flush, which kept the first byte of a clip back until most
// of it had arrived. The stand-in sends one chunk and then waits for the
// client to have it: the old relay never delivers it.
func TestSpeechFirstByteArrivesBeforeTheClipEndsPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	got := make(chan struct{})
	var once atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write(make([]byte, 4096))
		_ = http.NewResponseController(w).Flush()
		select {
		case <-got:
		case <-time.After(10 * time.Second):
			once.Store(true)
		}
		_, _ = w.Write(make([]byte, 4096))
	}))
	defer upstream.Close()
	s := speechFixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["usage_analytics"] = true
	c.Keys[0].Team = "platform"
	s.SetStore(db, 0)
	gw := httptest.NewServer(s.Handler())
	defer gw.Close()
	resp := speechClient(t, gw.URL, speechRequestBody)
	defer resp.Body.Close()
	if _, err := io.ReadFull(resp.Body, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	close(got)
	rest, err := io.ReadAll(resp.Body)
	if err != nil || len(rest) != 2*4096-1 || once.Load() {
		t.Fatalf("rest of the clip: %d bytes, %v; first byte held: %t", len(rest), err, once.Load())
	}
}

// With durable usage the cost of a cut answer is unknown, because nothing
// proves what the provider did. A clip priced by its request's characters
// is the exception: the provider charged them when the clip started, so the
// receipt is settled in full for a cut clip and for a client that hung up.
func TestSpeechCutClipIsChargedInFullPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	in := newSpeechStandIn(t, 20, time.Millisecond, 3)
	s := speechFixture(t, in.URL)
	c := s.config.Load()
	for _, flag := range []string{"usage_analytics", "durable_usage"} {
		c.Features[flag] = true
	}
	c.Keys[0].Team = "platform"
	c.Storage.DatabaseURLEnv = "TEST_SPEECH_DB"
	t.Setenv("TEST_SPEECH_DB", url)
	s.setBase(c)
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(context.Background(), c.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	drain := attachEvents(t, s)
	gw := httptest.NewServer(s.Handler())
	defer gw.Close()
	resp := speechClient(t, gw.URL, speechRequestBody)
	_, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cut clip read error: %v", err)
	}
	e := oneEvent(t, drain())
	if e["error_code"] != "stream_interrupted" {
		t.Fatalf("event: %v", e)
	}
	fullCharge(t, e)
}

// A clip that fails before its first byte has put nothing on the wire: the
// client gets an error status instead of a 200 that is then aborted, and
// the cut is still the destination's.
func TestSpeechCutBeforeTheFirstByteIsAnErrorAnswer(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("Content-Length", "4096")
		w.WriteHeader(200)
		_ = http.NewResponseController(w).Flush()
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	defer upstream.Close()
	s := speechFixture(t, upstream.URL)
	drain := attachEvents(t, s)
	got := jsonCallAs(s, "/v1/audio/speech", testToken, speechRequestBody)
	e := oneEvent(t, drain())
	if got.Code != 502 || !strings.Contains(got.Body.String(), `"stream_interrupted"`) || e["status"] != float64(502) || e["error_code"] != "stream_interrupted" {
		t.Fatalf("cut before the first byte: %d %s %v", got.Code, got.Body.String(), e)
	}
	var metrics strings.Builder
	s.metrics.Write(&metrics)
	if !strings.Contains(metrics.String(), `class="stream_interrupted"} 1`) {
		t.Fatalf("provider errors:\n%s", linesWith(metrics.String(), "gateway_provider_errors_total"))
	}
}

// A buffered wav clip carries its real sizes; anything else is untouched.
func TestFinishWavHeader(t *testing.T) {
	clip := append(wavStreamHeader(), make([]byte, 100)...)
	finishWavHeader(clip)
	if riff, data := binary.LittleEndian.Uint32(clip[4:]), binary.LittleEndian.Uint32(clip[40:]); riff != 136 || data != 100 {
		t.Fatalf("sizes %d %d", riff, data)
	}
	other := []byte("ID3 not a streamed wav header, long enough to be compared with one")
	before := string(other)
	finishWavHeader(other)
	if string(other) != before {
		t.Fatal("a clip that is not a streamed wav was changed")
	}
}
