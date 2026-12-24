package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// rewriteHost sends every request to the test server, so a connection keeps
// the official host its price is read for.
type rewriteHost struct{ target *url.URL }

func (r rewriteHost) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	out.URL.Scheme, out.URL.Host = r.target.Scheme, r.target.Host
	return http.DefaultTransport.RoundTrip(out)
}

// An accepted Runway job is valued for the seconds it renders. An ambiguous
// submission is estimated from the requested duration and stays indeterminate.
func TestMediaVideoJobValuedOnAcceptancePostgres(t *testing.T) {
	status := http.StatusOK
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"id":"` + videoAuthorProviderID + `"}`))
	}))
	defer upstream.Close()
	s, db, _ := videoAuthorFixture(t, upstream.URL)
	// The provider moves to the catalog's host, which changes the quota
	// rate's connection: the quota base the fixture committed no longer
	// matches, so the changed base is adopted, as an operator would after
	// editing it. The edit goes to the base and to the snapshot the fixture
	// published.
	editLiveConfig(s, func(c *config.Config) {
		c.Providers[0].BaseURL = "https://api.dev.runwayml.com/v1"
		c.Quotas.Rates[0].Connection = config.QuotaConnection(c.Providers[0])
		for _, f := range []string{"usage_valuation", "automatic_price_catalog", "external_model_catalog", "price_source_cost_map"} {
			c.Features[f] = true
		}
	})
	cat, err := db.QuotaCatalog(context.Background(), s.base.Quotas)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.AdoptQuotaBase(context.Background(), s.base.Quotas, cat.Version, cat.BaseFingerprint, "media-video-adopt"); err != nil {
		t.Fatal(err)
	}
	if err = s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	target, _ := url.Parse(upstream.URL)
	s.client = &http.Client{Transport: rewriteHost{target}}
	s.catalogMu.Lock()
	s.catalogCache["cost_map"] = mediaCatalog()
	s.catalogMu.Unlock()

	if w := videoAuthorCall(s, "POST", "/v1/videos/generations", videoAuthorBody, "media_video_valued_accepted"); w.Code != http.StatusAccepted {
		t.Fatalf("create %d %s", w.Code, w.Body)
	}
	status = http.StatusTooManyRequests
	if w := videoAuthorCall(s, "POST", "/v1/videos/generations", videoAuthorBody, "media_video_valued_ambiguous"); w.Code != http.StatusBadGateway {
		t.Fatalf("ambiguous create %d %s", w.Code, w.Body)
	}
	var rows []store.ValuationRow
	filter := store.Filter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		report, e := db.UsageValuations(context.Background(), filter, 0, 10)
		if e != nil {
			t.Fatal(e)
		}
		if rows = report.Items; len(rows) == 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	byStatus := map[int]store.ValuationRow{}
	for _, row := range rows {
		byStatus[row.Status] = row
	}
	accepted, ok := byStatus[http.StatusAccepted]
	// videoAuthorBody asks for 5 seconds of gen4.5 at US$ 0.12 per second.
	if !ok || accepted.State != "known" || accepted.Reason != "media_unit_estimate" || accepted.AmountUSD == nil || *accepted.AmountUSD != "0.600000000000000000000000" {
		t.Fatalf("accepted job valuation %+v", rows)
	}
	ambiguous, ok := byStatus[http.StatusBadGateway]
	if !ok || ambiguous.State != "estimated" || ambiguous.Reason != "media_units_estimate" ||
		ambiguous.AmountUSD == nil || *ambiguous.AmountUSD != "0.600000000000000000000000" ||
		!slices.Contains(ambiguous.Basis, "Inferred per_video_second quantity: 5") {
		t.Fatalf("ambiguous job valuation %+v", rows)
	}
	receipts, err := db.DurableUsage(context.Background(), store.DurableUsageFilter{
		Filter: filter, InternalEventID: ambiguous.EventID, Limit: 1,
	})
	if err != nil || len(receipts.Items) != 1 || receipts.Items[0].State != "indeterminate" || receipts.Items[0].FinalizedAt == nil {
		t.Fatalf("ambiguous submission lost its durable observation: %+v %v", receipts, err)
	}
}
