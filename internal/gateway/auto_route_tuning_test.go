package gateway

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// A record is read in the copy the reader may be handed, never in another:
// the received request for a reader of the whole record, the sent view for
// a reader of the sent view, and nothing when the record keeps neither for
// that reader.
func TestTuningPromptFollowsTheReadersContentAccess(t *testing.T) {
	key := testContentKey(t, strings.Repeat("7b", 32))
	body := func(text string) *contentSide {
		return contentSideOf("application/json", "body", []byte(`{"model":"smart","messages":[{"role":"user","content":"`+text+`"}]}`), false)
	}
	record := func(doc contentPlain) store.ContentCapture {
		rec := store.ContentCapture{ID: "cap", RequestID: "req", TeamID: "team", Operation: "chat", KeyRef: key.Ref}
		plain, _ := json.Marshal(doc)
		var err error
		if rec.WrappedKey, rec.Ciphertext, err = sealContent(key, rec, plain); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	read := func(rec store.ContentCapture, access contentAccess) string {
		var p tuningPrompt
		if !readTuningPrompt([]config.ContentKey{key}, rec, access, 2000, 2000, &p) {
			return ""
		}
		return p.history.lastUserText
	}
	whole := contentAccess{Structure: true, Sent: true, Reasoning: true, Media: true, Received: true}
	sentOnly := contentAccess{Structure: true, Sent: true}
	masked := body("my card is [masked]")
	masked.Dialect = "chat"
	both := record(contentPlain{Version: 1, Request: body("my card is 4111"), Sent: masked})
	if read(both, whole) != "my card is 4111" || read(both, sentOnly) != "my card is [masked]" || read(both, contentAccess{Structure: true}) != "" || read(both, contentAccess{Received: true}) != "" {
		t.Fatal("a reader was handed a copy its permissions do not cover")
	}
	receivedOnly := record(contentPlain{Version: 1, Request: body("only received")})
	if read(receivedOnly, whole) != "only received" || read(receivedOnly, sentOnly) != "" {
		t.Fatal("a sent-view reader read a record that keeps only the received copy")
	}
	same := record(contentPlain{Version: 1, Request: body("unchanged"), Sent: &contentSide{Dialect: "chat", SameAsReceived: true}})
	if read(same, sentOnly) != "unchanged" {
		t.Fatal("a sent view the guardrails left unchanged was not read")
	}
	cut := body("cut short")
	cut.Truncated = true
	if read(record(contentPlain{Version: 1, Request: cut}), whole) != "" || read(record(contentPlain{Version: 1, Response: body("answer")}), whole) != "" {
		t.Fatal("a truncated or missing request was replayed")
	}
	// The draft's own input bound applies to the draft's reading.
	var p tuningPrompt
	if !readTuningPrompt([]config.ContentKey{key}, receivedOnly, whole, 2000, 4, &p) || p.history.lastUserText != "only received" || p.draft.lastUserText != "only" {
		t.Fatalf("draft bound: %q %q", p.history.lastUserText, p.draft.lastUserText)
	}
}

func TestTuningVectorsAreBoundedPerReaderAndExpire(t *testing.T) {
	cache := tuningVectors{limit: 8}
	now := time.Now()
	key := func(text string) [32]byte { return tuningVectorKey("reader", []byte("embed"), text) }
	cache.put(key("first"), make([]float64, 4), now)
	cache.put(key("second"), make([]float64, 4), now)
	if cache.get(key("first"), now) == nil || cache.get(key("second"), now) == nil {
		t.Fatal("a vector within the bound was dropped")
	}
	// Written again, the first is the newest: past the bound the second
	// goes, and the total never exceeds the bound.
	cache.put(key("first"), make([]float64, 4), now)
	cache.put(key("third"), make([]float64, 4), now)
	if cache.get(key("first"), now) == nil || cache.get(key("second"), now) != nil || cache.get(key("third"), now) == nil || cache.floats != 8 || len(cache.items) != 2 || len(cache.order) != 2 {
		t.Fatal("eviction is not least recently written", cache.floats, len(cache.items), len(cache.order))
	}
	if cache.get(key("third"), now.Add(tuningVectorTTL+time.Second)) != nil || cache.get(key("third"), now.Add(tuningVectorTTL-time.Second)) == nil {
		t.Fatal("a vector does not expire at its TTL")
	}
	// Expired entries leave at the next write, whatever the bound.
	later := now.Add(tuningVectorTTL + time.Minute)
	cache.put(key("fourth"), make([]float64, 1), later)
	if len(cache.items) != 1 || cache.floats != 1 {
		t.Fatal("expired vectors were kept", len(cache.items), cache.floats)
	}
	// Another reader, or another embedding alias, never finds it: what a
	// replay finds must not say what someone else's sample held.
	if cache.get(tuningVectorKey("other", []byte("embed"), "fourth"), later) != nil || cache.get(tuningVectorKey("reader", []byte("other"), "fourth"), later) != nil || cache.get(key("fourth"), later) == nil {
		t.Fatal("vectors are shared across readers or embedding aliases")
	}
}

// unit is a 2D unit vector at the given cosine from (1, 0).
func unit(cosine float64) []float64 { return []float64{cosine, math.Sqrt(1 - cosine*cosine)} }

func TestSemanticSuggestionsProposeNearMissesOnly(t *testing.T) {
	a := &config.AutoRoute{Default: "general", Routes: []config.AutoRouteRoute{{Name: "code", Target: "coder", Threshold: 0.8, Utterances: []string{"write a function"}}}}
	examples := [][][]float64{{unit(1)}}
	prompts := []tuningPrompt{
		{history: agentHistory{lastUserText: "fix my loop"}, choice: "default"},
		{history: agentHistory{lastUserText: "fix my loop again"}, choice: "default"},
		{history: agentHistory{lastUserText: "fix this loop"}, choice: "default"},
		{history: agentHistory{lastUserText: "write a sort function"}, choice: "code"},
		{history: agentHistory{lastUserText: "what is the weather"}, choice: "default"},
		{history: agentHistory{lastUserText: "a lone near miss"}, choice: "default"},
	}
	// Three prompts just under the bar that say the same thing, one match,
	// one far off, and one near miss pointing elsewhere (alone in its group).
	vectors := [][]float64{unit(0.75), unit(0.75), unit(0.74), unit(0.9), unit(0.2), {0.72, -math.Sqrt(1 - 0.72*0.72)}}
	summary, suggestions := semanticSuggestions(a, examples, prompts, vectors, 0.1, 3)
	if summary["matched"] != 1 || summary["default"] != 5 || summary["near_miss"] != 4 || summary["agrees_with_log"] != 6 {
		t.Fatalf("summary: %+v", summary)
	}
	if len(suggestions) != 1 || suggestions[0] != (tuningSuggestion{Kind: "utterance", Reason: "weak_match", Route: "code", Text: "fix my loop", Requests: 3, Score: 0.75, Threshold: 0.8}) {
		t.Fatalf("suggestions: %+v", suggestions)
	}
	// With one request enough, the lone near miss is proposed too; an
	// example the route already has is not.
	a.Routes[0].Utterances = append(a.Routes[0].Utterances, "fix my loop")
	if _, again := semanticSuggestions(a, examples, prompts, vectors, 0.1, 1); len(again) != 1 || again[0].Text != "a lone near miss" {
		t.Fatalf("support 1: %+v", again)
	}
	// A narrower margin leaves the 0.72 and 0.74 prompts out.
	if narrow, _ := semanticSuggestions(a, examples, prompts, vectors, 0.055, 1); narrow["near_miss"] != 2 {
		t.Fatalf("margin 0.05: %+v", narrow)
	}
}

func TestComplexitySuggestionsComeFromRecordedClassifierAnswers(t *testing.T) {
	a := &config.AutoRoute{Strategy: "complexity", Default: "small", Tiers: map[string]string{"simple": "small", "complex": "big"}}
	prompt := func(text, reason, choice string) tuningPrompt {
		return tuningPrompt{history: agentHistory{parsed: true, lastUserText: text}, reason: reason, choice: choice}
	}
	prompts := []tuningPrompt{
		prompt("what about zorblat today", "classifier", "complex"),
		prompt("zorblat status please", "classifier", "complex"),
		prompt("is zorblat down", "classifier", "complex"),
		prompt("status of lunch please", "classifier", "simple"),
		prompt("what about lunch today", "complexity", "simple"),
		prompt("hello there", "complexity", "simple"),
	}
	summary, suggestions, backing := complexitySuggestions(a, prompts, 3)
	if summary["classifier_decided"] != 4 || summary["different_tier"] != 3 {
		t.Fatalf("summary: %+v", summary)
	}
	// The requests behind the keyword, for the audit of their records.
	if !slices.Equal(backing, []int{0, 1, 2}) {
		t.Fatalf("backing: %v", backing)
	}
	// "today", "about", "status" and "please" also come with simple
	// requests: only the word that always means complex is proposed.
	if len(suggestions) != 1 || suggestions[0] != (tuningSuggestion{Kind: "keyword_rule", Reason: "different_tier", Tier: "complex", Keyword: "zorblat", Requests: 3, Precision: 1}) {
		t.Fatalf("suggestions: %+v", suggestions)
	}
	if _, none, behind := complexitySuggestions(a, prompts, 4); len(none) != 0 || len(behind) != 0 {
		t.Fatalf("support 4: %+v %v", none, behind)
	}
	// A word a rule already reads is not proposed again.
	a.KeywordRules = []config.ComplexityKeywordRule{{Keywords: []string{"zorblat"}, Tier: "complex"}}
	if _, known, _ := complexitySuggestions(a, prompts, 3); len(known) != 0 {
		t.Fatalf("known keyword: %+v", known)
	}
}

func TestReplayComplexityCallsNoClassifier(t *testing.T) {
	a := &config.AutoRoute{Strategy: "complexity", Default: "small", Tiers: map[string]string{"simple": "small", "complex": "big"}}
	h := agentHistory{parsed: true, lastUserText: "what about zorblat today"}
	if got := replayComplexity(a, h, ""); got != (replayOutcome{"simple", "small", "score"}) {
		t.Fatalf("local score: %+v", got)
	}
	ruled := *a
	ruled.KeywordRules = []config.ComplexityKeywordRule{{Keywords: []string{"zorblat"}, Tier: "complex"}}
	if got := replayComplexity(&ruled, h, "simple"); got != (replayOutcome{"complex", "big", "keyword_rule"}) {
		t.Fatalf("a keyword rule decides before the classifier's answer: %+v", got)
	}
	judged := *a
	judged.Classifier = &config.ComplexityClassifier{Mode: "model", Model: "judge"}
	if got := replayComplexity(&judged, h, "complex"); got != (replayOutcome{"complex", "big", "recorded_classifier"}) {
		t.Fatalf("the recorded answer is kept: %+v", got)
	}
	if got := replayComplexity(&judged, h, ""); got != (replayOutcome{"simple", "small", "classifier_not_called"}) {
		t.Fatalf("no recorded answer: %+v", got)
	}
	// A stalled tool loop moves the scored tier one up. The tier the log
	// recorded already went through that: it is not escalated twice.
	stalled := *a
	stalled.Tiers = map[string]string{"simple": "small", "medium": "mid", "complex": "big", "reasoning": "deep"}
	stalled.StallEscalation = &config.StallEscalation{}
	stalled.Classifier = &config.ComplexityClassifier{Mode: "model", Model: "judge"}
	loop := agentHistory{parsed: true, lastUserText: h.lastUserText, calls: []string{"read\x00{}", "read\x00{}", "read\x00{}"}}
	if got := replayComplexity(&stalled, loop, "complex"); got != (replayOutcome{"complex", "big", "recorded_classifier"}) {
		t.Fatalf("the recorded tier was escalated again: %+v", got)
	}
	if got := replayComplexity(&stalled, loop, ""); got != (replayOutcome{"medium", "mid", "classifier_not_called"}) {
		t.Fatalf("a stalled loop moves the scored tier one up: %+v", got)
	}
	// And such a request backs no keyword: its recorded tier is the
	// escalated one, not what the classifier said of the prompt.
	prompts := []tuningPrompt{}
	for range 3 {
		prompts = append(prompts, tuningPrompt{history: loop, reason: "classifier", choice: "complex"})
	}
	if summary, suggestions, _ := complexitySuggestions(&stalled, prompts, 3); summary["stalled"] != 3 || summary["different_tier"] != 0 || len(suggestions) != 0 {
		t.Fatalf("stalled requests backed a suggestion: %+v %+v", summary, suggestions)
	}
}
