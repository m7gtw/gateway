package gateway

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const independentCompareSource = `{"alpha/Exact":{"litellm_provider":"alpha","mode":"chat","max_input_tokens":8192,"max_output_tokens":0,"supports_function_calling":false,"input_cost_per_token":1e-18,"cache_read_input_token_cost":2e-18,"deprecation_date":"2099-01-01","successor_model":"Exact-v2","supported_modalities":["text","image"],"supported_output_modalities":["text"]},"beta/Exact":{"litellm_provider":"beta","mode":"chat","supports_function_calling":true,"input_dbu_cost_per_token":0,"cache_creation_input_token_cost":3e-18},"alpha/exact":{"litellm_provider":"alpha","mode":"chat","input_cost_per_token":2e-18},"alpha/Exact-latest":{"litellm_provider":"alpha","mode":"chat"},"alpha/Media":{"litellm_provider":"alpha","mode":"image_generation","output_cost_per_image":0.1},"alpha/NoMode":{"litellm_provider":"alpha"},"alpha/Completion":{"litellm_provider":"alpha","mode":"completion","input_cost_per_token":0},"alpha/Withheld":{"litellm_provider":"alpha","mode":"chat"}}`
const independentCompareCSV = `Model,Display name,eci,eci_ci_low,eci_ci_high,date,Organization,Country (of organization),Model accessibility,Accessibility group,model_versions
Exact,Exact display,14.000000000000000001,13.5,15,2026-01-01,Public lab,BR,,,
other-id,Exact-latest,12,11,13,2026-01-02,Public lab,BR,,,
Completion,Completion display,10,9,11,2026-01-03,Public lab,BR,,,
Media,Media display,8,7,9,2026-01-04,Public lab,BR,,,
NoMode,Unknown mode display,6,5,7,2026-01-05,Public lab,BR,,,
`

func independentCompareID(mode, label string) string {
	sum := sha256.Sum256([]byte(mode + "\x00" + label))
	return "m_" + hex.EncodeToString(sum[:])
}
func independentCompareArchive(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, e := z.Create("epoch_capabilities_index/eci_scores.csv")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.Write([]byte(independentCompareCSV)); e != nil {
		t.Fatal(e)
	}
	if e = z.Close(); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}

func TestRegistryCompareIndependentOrderedFactsExactECIAndOptInBoundary(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	c.Features["model_registry"] = true
	c.Features["model_registry_compare"] = true
	c.Features["model_registry_filters"] = false
	c.Features["model_registry_providers"] = false
	c.Features["external_model_catalog"] = false
	c.Features["model_rankings"] = false
	archive := independentCompareArchive(t)
	epochCalls := 0
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Fatal("private auth reached public source")
		}
		body := []byte(independentCompareSource)
		if r.URL.String() == epochRankingsURL {
			epochCalls++
			body = archive
		} else if r.URL.String() != registryCostMapURL {
			t.Fatal("unapproved comparison source")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body))}, nil
	})
	get := func(ids []string, extra string, want int) registryComparison {
		t.Helper()
		r := httptest.NewRequest("GET", "/v1/registry/compare?models="+strings.Join(ids, ",")+extra, nil)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(w.Code, w.Body.String())
		}
		var result registryComparison
		if want == 200 && json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatal("comparison JSON")
		}
		return result
	}
	exact := independentCompareID("chat", "Exact")
	media := independentCompareID("image_generation", "Media")
	unknown := independentCompareID("", "NoMode")
	off := get([]string{exact, media}, "", 200)
	if epochCalls != 0 || off.GeneralECISource != nil || off.GeneralECIRequested || off.Models[0].GeneralECI.Status != "not_requested" {
		t.Fatal("implicit ECI fetch or metadata")
	}
	get([]string{media, unknown}, "&include_general_eci=true", 200)
	if epochCalls != 0 {
		t.Fatal("nontext source implied ECI relevance")
	}
	ids := []string{independentCompareID("completion", "Completion"), exact, independentCompareID("chat", "exact"), independentCompareID("chat", "Exact-latest"), media, unknown}
	out := get(ids, "&include_general_eci=true", 200)
	statuses := []string{}
	for i, row := range out.Models {
		if row.Model.ID != ids[i] {
			t.Fatal("selection reordered")
		}
		statuses = append(statuses, row.GeneralECI.Status)
	}
	if !reflect.DeepEqual(statuses, []string{"matched", "matched", "unmatched", "unmatched", "not_applicable", "not_applicable"}) || epochCalls != 1 {
		t.Fatal("fuzzy/unsupported ECI association", statuses, epochCalls)
	}
	row := out.Models[1]
	zero, zeroKnown := row.Model.Offers[0].Limits["max_output_tokens"]
	noTools, toolsKnown := row.Model.Offers[0].Features["supports_function_calling"]
	if !zeroKnown || zero != 0 || !toolsKnown || noTools {
		t.Fatal("known zero/false became absent unknown facts")
	}
	if row.GeneralECI.Result.Score != "14.000000000000000001" || row.GeneralECI.Result.CILow != "13.5" || row.GeneralECI.Result.Model != "Exact" || row.GeneralECI.Result.Rank != 1 || out.GeneralECISource.Unit != "eci_points" || out.GeneralECISource.License != "CC BY 4.0" {
		t.Fatal("original ECI scale/interval/identity altered")
	}
	if len(row.Model.Offers) != 2 || len(row.Model.MatchingOfferIDs) != 2 || (*row.Model.Columns)["input_price"].Value != "0.000000000000000001" || (*row.Model.Columns)["cache_write_price"].Provider != "beta" {
		t.Fatal("full per-offer exact facts flattened")
	}
	if row.Model.Offers[0].Features["supports_function_calling"] || !row.Model.Offers[1].Features["supports_function_calling"] || row.Model.Offers[0].Limits["max_output_tokens"] != 0 || row.Model.Offers[0].DeprecationDate != "2099-01-01" || row.Model.Offers[0].SuccessorModel != "Exact-v2" {
		t.Fatal("false/zero/source lifecycle lost")
	}
	get([]string{exact, exact}, "", 400)
	get([]string{"Exact"}, "", 400)
	get([]string{exact, "m_" + strings.Repeat("f", 64)}, "", 404)
	get([]string{exact}, "&include_general_eci=1", 400)
	get([]string{exact}, "&models="+media, 400)
	c.Features["model_registry_compare"] = false
	get([]string{exact}, "", 404)
}

func TestRegistryCompareIndependentBudgetExpiryStaleAndCallerCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := adminFixture(t)
		cached := modelRankingsSnapshot{Source: "epoch_eci", DataSHA256: strings.Repeat("a", 64), FetchedAt: time.Now().Add(-time.Hour), Models: []modelRanking{{Model: "Exact", Score: "14", Rank: 1}}}
		s.rankingsCache = &cached
		expired, stop := context.WithCancel(context.Background())
		stop()
		result, err := s.lookupModelRankings(context.Background(), expired, time.Second, time.Minute)
		if err != nil || !result.Stale || result.DataSHA256 != cached.DataSHA256 || result.Models[0].Model != "Exact" {
			t.Fatal("expired internal budget dropped original stale publication", err)
		}
		sem := make(chan struct{}, 1)
		sem <- struct{}{}
		s.catalogFetchMu.Store("rankings:epoch_eci", sem)
		operation, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		result, err = s.lookupModelRankings(context.Background(), operation, time.Second, time.Minute)
		if err != nil || !result.Stale {
			t.Fatal("admission expiry dropped stale source", err)
		}
		s.catalogFetchMu.Delete("rankings:epoch_eci")
		caller, leave := context.WithCancel(context.Background())
		leave()
		cached.FetchedAt = time.Now()
		_, err = s.lookupModelRankings(caller, context.Background(), time.Second, time.Minute)
		if !errors.Is(err, context.Canceled) {
			t.Fatal("warm cache overrode original caller cancellation", err)
		}
		deadline, finish := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer finish()
		_, err = s.lookupModelRankings(deadline, context.Background(), time.Second, time.Minute)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("original deadline became source fallback", err)
		}
	})
}

func TestRegistryCompareIndependentOneBudgetDoesNotRestartAtECI(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := adminFixture(t)
		c := s.config.Load()
		c.Features["model_registry"] = true
		c.Features["model_registry_compare"] = true
		c.ModelRegistry.FetchTimeout = "1s"
		c.ModelRankings.FetchTimeout = "2s"
		models, err := parseRegistryCostMap([]byte(independentCompareSource))
		if err != nil {
			t.Fatal(err)
		}
		s.registryCache = map[string]registrySourceSnapshot{"cost_map": {Source: registrySource{Source: "cost_map", DataSHA256: strings.Repeat("b", 64), FetchedAt: time.Now().Add(-time.Hour)}, Models: models}}
		s.rankingsCache = &modelRankingsSnapshot{Source: "epoch_eci", Unit: "eci_points", DataSHA256: strings.Repeat("c", 64), FetchedAt: time.Now().Add(-time.Hour), Models: []modelRanking{{Model: "Exact", Score: "14", Rank: 1}}}
		primaryCalls, epochCalls := 0, 0
		s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() == epochRankingsURL {
				epochCalls++
				t.Fatal("Epoch received a fresh budget after whole operation expired")
			}
			primaryCalls++
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		r := httptest.NewRequest("GET", "/v1/registry/compare?models="+independentCompareID("chat", "Exact")+"&include_general_eci=true", nil)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		var out registryComparison
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || primaryCalls != 1 || epochCalls != 0 {
			t.Fatal("shared-budget response", w.Code, primaryCalls, epochCalls)
		}
		if r.Context().Err() != nil || !out.Sources[0].Stale || out.GeneralECISource == nil || !out.GeneralECISource.Stale || out.Models[0].GeneralECI.Status != "matched" || out.Models[0].GeneralECI.Result.Model != "Exact" {
			t.Fatal("live caller lost coherent stale original sources")
		}
	})
}
