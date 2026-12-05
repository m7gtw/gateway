package gateway

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func independentHistoryModels(t *testing.T, raw string) []registryModel {
	t.Helper()
	v, e := parseRegistryCostMap([]byte(raw))
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func TestIndependentHistoryCanonicalFactsAndUTCDate(t *testing.T) {
	before := independentHistoryModels(t, `{"p/Model":{"litellm_provider":"p","mode":"chat","input_cost_per_token":1e-6,"supported_modalities":["image","text"]}}`)
	same := independentHistoryModels(t, `{"p/Model":{"litellm_provider":"p","mode":"chat","input_cost_per_token":0.000001,"supported_modalities":["text","image"]}}`)
	at := time.Date(2026, 1, 2, 0, 30, 0, 0, time.UTC)
	commit := historyCommit{SHA: strings.Repeat("a", 40), Parent: strings.Repeat("b", 40), At: at}
	if e := diffRegistryHistory(before, same, commit); len(e) != 0 {
		t.Fatal("representation/order invented a change", e)
	}
	after := independentHistoryModels(t, `{"p/Model":{"litellm_provider":"q","mode":"chat","input_cost_per_token":0.000002,"deprecation_date":"2026-01-02","supported_modalities":["text","image"]}}`)
	events := diffRegistryHistory(before, after, commit)
	if len(events) != 1 || events[0].OfferID != "p/Model" || events[0].Before == nil || events[0].After == nil || slices.Contains(events[0].Kinds, "listing_added") || !slices.Contains(events[0].Kinds, "provider_changed") || !slices.Contains(events[0].Kinds, "price_changed") || !slices.Contains(events[0].Kinds, "lifecycle_changed") {
		t.Fatal("same original listing reidentified", events)
	}
	removed := diffRegistryHistory(after, nil, commit)
	if len(removed) != 1 || removed[0].After != nil || !slices.Contains(removed[0].Kinds, "listing_removed") || slices.Contains(removed[0].Kinds, "lifecycle_changed") {
		t.Fatal("removal invented declared retirement", removed)
	}
	snap := registryResearchSnapshot{Models: after, Sources: []registrySource{{Source: "cost_map", FetchedAt: at.In(time.FixedZone("earlier-local-day", -5*3600))}}}
	life := projectRegistryLifecycle(snap, registryHistoryQuery{State: "all", Limit: 50})
	if life.Total != 1 || life.Rows[0].Status != "effective_date_passed" || !life.AsOf.Equal(at) {
		t.Fatal("source UTC clock confused with model or local clock", life)
	}
}

func TestIndependentHistoryStaleNeverCrossesWindowOrCaller(t *testing.T) {
	s := registryGateway(t)
	at := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	models := independentHistoryModels(t, `{"p/Model":{"litellm_provider":"p","mode":"chat","max_input_tokens":10}}`)
	ev := diffRegistryHistory(nil, models, historyCommit{SHA: strings.Repeat("a", 40), Parent: strings.Repeat("b", 40), At: at})
	s.historyCache = &registryHistorySnapshot{Source: registryHistorySource{DataSHA256: strings.Repeat("d", 64), FetchedAt: at}, Window: registryHistoryWindow{Page: 1}, Events: ev}
	op, cancel := context.WithCancel(context.Background())
	cancel()
	stale, e := s.cachedRegistryHistory(context.Background(), op, 1, time.Second, time.Hour)
	if e != nil || !stale.Source.Stale || stale.Window.Page != 1 {
		t.Fatal("same-page retained source lost", e)
	}
	stale.Events[0].After.Limits["max_input_tokens"] = 99
	if s.historyCache.Events[0].After.Limits["max_input_tokens"] != 10 {
		t.Fatal("cached source alias")
	}
	if wrong, e := s.cachedRegistryHistory(context.Background(), op, 2, time.Second, time.Hour); e == nil || wrong.Window.Page == 1 {
		t.Fatal("page1 published as page2", e)
	}
	if _, e := s.cachedRegistryHistory(op, op, 1, time.Second, time.Hour); !errors.Is(e, context.Canceled) {
		t.Fatal("caller cancellation returned stale data", e)
	}
}

func TestIndependentHistoryRSSOpaqueStableEscapedAndHostIndependent(t *testing.T) {
	s := registryGateway(t)
	c := s.config.Load()
	for _, f := range []string{"model_registry_history", "model_registry_rss"} {
		c.Features[f] = true
	}
	at := time.Now().UTC()
	offer := `p/Model </title><script>alert(1)</script>&"`
	event := registryHistoryEvent{ID: "e_" + strings.Repeat("a", 64), Commit: strings.Repeat("b", 40), Parent: strings.Repeat("c", 40), SourceURL: "https://github.com/BerriAI/litellm/commit/" + strings.Repeat("b", 40), SourceTimestamp: at, OfferID: offer, ModelID: offer, Provider: "p", Kinds: []string{"listing_added"}, Before: nil, After: &registryOffer{ID: offer, Provider: "p", ModelID: offer}}
	s.historyCache = &registryHistorySnapshot{Source: registryHistorySource{FetchedAt: at}, Window: registryHistoryWindow{Page: 1}, Events: []registryHistoryEvent{event}}
	call := func(host string) []byte {
		r := httptest.NewRequest("GET", "http://"+host+"/v1/registry/history.rss", nil)
		r.Header.Set("Cookie", "private-cookie-canary")
		r.Header.Set("X-Forwarded-Host", "private-host-canary.invalid")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	first, second := call("first.invalid"), call("second.invalid")
	if !bytes.Equal(first, second) || bytes.Contains(first, []byte("<script>")) || bytes.Contains(first, []byte("private-host-canary")) || bytes.Contains(first, []byte("private-cookie-canary")) {
		t.Fatal("host/HTML/private data entered feed")
	}
	var decoded struct {
		Channel struct {
			Link  string `xml:"link"`
			Items []struct {
				Title       string `xml:"title"`
				Link        string `xml:"link"`
				Description string `xml:"description"`
				GUID        struct {
					Value string `xml:",chardata"`
					Perma string `xml:"isPermaLink,attr"`
				} `xml:"guid"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if e := xml.Unmarshal(first, &decoded); e != nil || len(decoded.Channel.Items) != 1 {
		t.Fatal("invalid RSS", e)
	}
	item := decoded.Channel.Items[0]
	if item.GUID.Value != event.ID || item.GUID.Perma != "false" || item.Title != offer+" — listing_added" || item.Link != event.SourceURL || !strings.HasPrefix(decoded.Channel.Link, "https://github.com/") || strings.ContainsAny(item.Description, "<>&") || strings.Contains(item.Description, offer) {
		t.Fatal("opaque source identity or HTML-safe fixed description lost", item)
	}
}
