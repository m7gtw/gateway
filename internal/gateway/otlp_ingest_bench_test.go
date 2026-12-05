package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Load measurement of the OTLP ingest on both span engines
// (docs/performance/otlp-ingest.md). A probe, skipped unless asked for:
//
//	GATEWAY_TEST_OTLP_LOAD=2000 go test ./internal/gateway/ -run 'TestOTLPIngestLoad' -count=1 -v
//
// with GATEWAY_TEST_DATABASE_URL (and the GATEWAY_TEST_CLICKHOUSE_* for the
// analytics store engine). Each upload is one protobuf export of 100 spans
// (an agent root, 49 model calls with tokens, 50 tool calls) in a new trace,
// sent by 8 goroutines through the whole handler: authentication, the rate
// check, decoding, mapping, the per-trace read, the price estimate and the
// synchronous write. It prints one JSON line per engine.
func TestOTLPIngestLoadPostgres(t *testing.T)           { runOTLPIngestLoad(t, false) }
func TestOTLPIngestLoadPostgresClickHouse(t *testing.T) { runOTLPIngestLoad(t, true) }

const loadSpansPerUpload = 100

func loadUpload(n int64, start uint64) []byte {
	trace := fmt.Sprintf("%032x", 0xabc0000000+n)
	root := fmt.Sprintf("%016x", 0x1000000000+n*1000)
	spans := []testSpan{{trace: trace, span: root, name: "agent.run", start: start, end: start + 3e9, attrs: [][]byte{pbStrAttr("gen_ai.operation.name", "invoke_agent"), pbStrAttr("gen_ai.agent.name", "support"), pbStrAttr("gen_ai.conversation.id", "c-"+trace[:12])}}}
	for i := int64(1); i < loadSpansPerUpload; i++ {
		id := fmt.Sprintf("%016x", 0x1000000000+n*1000+i)
		at := start + uint64(i)*1e6
		if i%2 == 0 {
			spans = append(spans, testSpan{trace: trace, span: id, parent: root, name: "chat gpt-4o-mini", start: at, end: at + 5e5, attrs: [][]byte{pbStrAttr("gen_ai.operation.name", "chat"), pbStrAttr("gen_ai.request.model", "gpt-4o-mini"), pbIntAttr("gen_ai.usage.input_tokens", 120), pbIntAttr("gen_ai.usage.output_tokens", 30)}})
		} else {
			spans = append(spans, testSpan{trace: trace, span: id, parent: root, name: "execute_tool lookup", start: at, end: at + 2e5, attrs: [][]byte{pbStrAttr("gen_ai.operation.name", "execute_tool"), pbStrAttr("gen_ai.tool.name", "lookup_order"), pbStrAttr("gen_ai.tool.call.id", "call_"+id)}})
		}
	}
	return otlpProtobuf("shop", spans)
}

func runOTLPIngestLoad(t *testing.T, analyticsStore bool) {
	total, _ := strconv.Atoi(os.Getenv("GATEWAY_TEST_OTLP_LOAD"))
	if total <= 0 {
		t.Skip("set GATEWAY_TEST_OTLP_LOAD to the number of uploads for the load probe")
	}
	l := newLadderLab(t, analyticsStore)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Keys = append(c.Keys, otlpKey("ingest-load", l.acmeTeam, otlpIngestA, "traces:write"))
		c.Features[otlpIngestFlag] = true
		c.OTLPIngest.MaxConcurrentUploads = 16
	})
	start := uint64(time.Now().Add(-time.Minute).UnixNano())
	bodies := make([][]byte, total)
	for i := range bodies {
		bodies[i] = loadUpload(int64(i), start)
	}
	// One warm-up upload creates the day partition and the tables.
	if got := l.keyCall(otlpIngestA, "POST", "/v1/traces", "application/x-protobuf", loadUpload(int64(total+1), start)); got.Code != 200 {
		t.Fatal("warm-up", got.Code, got.Body.String())
	}
	var next, failed atomic.Int64
	latencies := make([]time.Duration, total)
	var wg sync.WaitGroup
	began := time.Now()
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := next.Add(1) - 1
				if i >= int64(total) {
					return
				}
				r := httptest.NewRequest("POST", "/v1/traces", bytes.NewReader(bodies[i]))
				r.Header.Set("Authorization", "Bearer "+otlpIngestA)
				r.Header.Set("Content-Type", "application/x-protobuf")
				w := httptest.NewRecorder()
				t0 := time.Now()
				l.s.Handler().ServeHTTP(w, r)
				latencies[i] = time.Since(t0)
				if w.Code != 200 || w.Body.Len() != 0 {
					failed.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(began)
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	pct := func(p float64) float64 { return float64(latencies[int(p*float64(total-1))].Microseconds()) / 1000 }
	engine := "database"
	if analyticsStore {
		engine = "analytics_store"
	}
	stored := -1
	if !analyticsStore {
		stored = l.count(`SELECT count(*) FROM gateway_spans WHERE kind='app' AND team_id=$1`, l.acmeTeam)
	}
	out, _ := json.Marshal(map[string]any{"engine": engine, "uploads": total, "spans_per_upload": loadSpansPerUpload, "concurrency": 8, "failed": failed.Load(), "seconds": elapsed.Seconds(),
		"uploads_per_second": float64(total) / elapsed.Seconds(), "spans_per_second": float64(total*loadSpansPerUpload) / elapsed.Seconds(), "p50_ms": pct(0.50), "p95_ms": pct(0.95), "p99_ms": pct(0.99), "max_ms": pct(1), "stored_app_spans": stored})
	fmt.Println("OTLP_LOAD " + string(out))
	if failed.Load() != 0 {
		t.Fatal("uploads failed", failed.Load())
	}
}
