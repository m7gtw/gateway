package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// A partner model batch takes Chat Completions lines of one
// partner model and refuses everything else before any upload.
func TestVertexPartnerBatchRefusesBeforeUpload(t *testing.T) {
	stand := newBatchStandIn(t, "vertex_openai")
	googleADC(t)
	s := fixture(t, stand.srv.URL+vertexOpenAITestBase)
	p := &config.Provider{ID: "pbprov", Protocol: "openai", BaseURL: stand.srv.URL + vertexOpenAITestBase, Auth: &config.ProviderAuth{Type: "gcp_adc"}, Batch: &config.ProviderBatchStorage{InputURI: "gs://in/x", OutputURI: "gs://out/y", StorageURL: stand.srv.URL}}
	if _, ok := batchAdapterFor(p).(vertexPartnerBatches); !ok {
		t.Fatalf("adapter %T", batchAdapterFor(p))
	}
	line := func(n int, path, model string) store.StagedBatchItem {
		return store.StagedBatchItem{Line: n, WirePath: path, Wire: []byte(`{"model":"` + model + `","messages":[{"role":"user","content":"hi"}],"max_tokens":4}`)}
	}
	for name, c := range map[string]struct {
		lines []store.StagedBatchItem
		want  string
	}{
		"google model": {[]store.StagedBatchItem{line(1, "/chat/completions", "google/gemini-3.5-flash-lite")}, "<publisher>/<id>"},
		"bare model":   {[]store.StagedBatchItem{line(1, "/chat/completions", "gpt-oss-120b-maas")}, "<publisher>/<id>"},
		"two models":   {[]store.StagedBatchItem{line(1, "/chat/completions", "openai/gpt-oss-120b-maas"), line(2, "/chat/completions", "meta/llama-3.3-70b-instruct-maas")}, "one model per batch"},
		"not chat":     {[]store.StagedBatchItem{line(1, "/embeddings", "openai/gpt-oss-120b-maas")}, "chat completion requests only"},
		"unreadable":   {[]store.StagedBatchItem{{Line: 1, WirePath: "/chat/completions", Wire: []byte(`{`)}}, "chat completion requests only"},
	} {
		_, _, err := vertexPartnerBatches{}.submit(context.Background(), s, p, store.Batch{ID: "b1"}, c.lines)
		var refused *batchSubmitRefused
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, uploads, creates, _ := stand.counts(); uploads != 0 || creates != 0 {
		t.Fatalf("%d uploads, %d creates", uploads, creates)
	}

	// One model: one upload of OpenAI batch lines and a job of
	// publishers/openai/models/gpt-oss-120b-maas, the shape Google
	// documents.
	name, _, err := vertexPartnerBatches{}.submit(context.Background(), s, p, store.Batch{ID: "b2"}, []store.StagedBatchItem{line(1, "/chat/completions", "openai/gpt-oss-120b-maas"), line(2, "/chat/completions", "openai/gpt-oss-120b-maas")})
	if err != nil || !strings.Contains(name, "/locations/us-central1/batchPredictionJobs/") {
		t.Fatalf("submit %q %v", name, err)
	}
	stand.mu.Lock()
	input := string(stand.objects["gs://in/x/b2.jsonl"])
	stand.mu.Unlock()
	if !strings.Contains(input, `{"body":{"model":"openai/gpt-oss-120b-maas"`) || !strings.Contains(input, `"custom_id":"l2","method":"POST","url":"/v1/chat/completions"`) {
		t.Fatalf("input %s", input)
	}
}

// Result lines are read by custom_id, in the shape Vertex AI
// wrote on 2026-11-29, and a failed line keeps its provider error.
func TestVertexPartnerBatchResults(t *testing.T) {
	stand := newBatchStandIn(t, "vertex_openai")
	googleADC(t)
	s := fixture(t, stand.srv.URL+vertexOpenAITestBase)
	p := &config.Provider{ID: "pbprov", Protocol: "openai", BaseURL: stand.srv.URL + vertexOpenAITestBase, Auth: &config.ProviderAuth{Type: "gcp_adc"}, Batch: &config.ProviderBatchStorage{InputURI: "gs://in/x", OutputURI: "gs://out/y", StorageURL: stand.srv.URL}}
	answer := `{"choices":[{"finish_reason":"length","index":0,"message":{"content":null,"reasoning_content":"The user","role":"assistant"}}],"id":"a4","model":"openai/gpt-oss-120b-maas","object":"chat.completion","usage":{"completion_tokens":8,"extra_properties":{"google":{"traffic_type":"ON_DEMAND"}},"prompt_tokens":70,"total_tokens":78}}`
	stand.mu.Lock()
	stand.objects["gs://out/y/b3/prediction-model-2026-11-29T13:02:44.486798Z/000000000000.jsonl"] = []byte(
		`{"custom_id":"l1","error":"","response":` + answer + `,"id":"b5"}` + "\n" +
			`{"custom_id":"l2","error":{"code":400,"message":"max_tokens is too large"},"response":null,"id":"b6"}` + "\n" +
			`{"custom_id":"l3","error":"quota exceeded","id":"b7"}` + "\n")
	stand.mu.Unlock()
	got := map[int]*providerLineResult{}
	err := vertexPartnerBatches{}.results(context.Background(), s, p, store.Batch{ID: "b3", ProviderMeta: json.RawMessage(`{"output_directory":"gs://out/y/b3"}`)}, nil, func(line int, res *providerLineResult) error {
		got[line] = res
		return nil
	})
	if err != nil || len(got) != 3 {
		t.Fatalf("results %v %v", got, err)
	}
	if got[1].status != 200 || string(got[1].body) != answer {
		t.Fatalf("line 1 %d %s", got[1].status, got[1].body)
	}
	if got[2].status != 400 || !strings.Contains(string(got[2].body), "max_tokens is too large") {
		t.Fatalf("line 2 %d %s", got[2].status, got[2].body)
	}
	if got[3].status != 500 || !strings.Contains(string(got[3].body), "quota exceeded") {
		t.Fatalf("line 3 %d %s", got[3].status, got[3].body)
	}
}

// Vertex AI's OpenAI-compatible usage names its traffic type in
// extra_properties; standard pay-as-you-go prices, anything else does not.
func TestVertexOpenAIUsageTrafficType(t *testing.T) {
	usage := func(extra string) any {
		var v any
		d := json.NewDecoder(strings.NewReader(`{"completion_tokens":8,"prompt_tokens":70,"prompt_tokens_details":null,"total_tokens":78` + extra + `}`))
		d.UseNumber()
		_ = d.Decode(&v)
		return v
	}
	if tokens, ok := quotaOpenAIUsage(usage(`,"extra_properties":{"google":{"traffic_type":"ON_DEMAND"}}`), false, false); !ok || tokens.Input != 70 || tokens.Output != 8 || tokens.ServiceTier != "" {
		t.Fatalf("on demand %+v %v", tokens, ok)
	}
	for _, extra := range []string{
		`,"extra_properties":{"google":{"traffic_type":"ON_DEMAND_PRIORITY"}}`,
		`,"extra_properties":{"google":{"traffic_type":"PROVISIONED_THROUGHPUT"}}`,
		`,"extra_properties":{"google":{"traffic_type":"ON_DEMAND","billed_characters":3}}`,
		`,"extra_properties":{"google":{"traffic_type":"ON_DEMAND"},"other":1}`,
		`,"extra_properties":"ON_DEMAND"`,
	} {
		if _, ok := quotaOpenAIUsage(usage(extra), false, false); ok {
			t.Errorf("%s priced", extra)
		}
	}
}
