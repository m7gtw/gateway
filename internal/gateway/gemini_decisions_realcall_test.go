package gateway

import (
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/realcall"
)

// The real-call plan: one tiny decision per question type
// (noul, choice, score) of gemini-decision-1 through the gateway at POST
// /v1beta/decisions, each answer checked for its typed answer, probabilities
// and confidence, and valued from its usage at the documented US$0.10 per
// million input tokens (output free). Replayed from its recording; live
// (package realcall) the three calls go to the Gemini API.
//
// Estimate: each request is under 100 input tokens (a one-sentence input
// and one question), so at most US$0.00001 a call and US$0.00003 for the
// three. The plan stops if an answer costs more than US$0.001.
const decisionsCapUSD = "0.001"

func TestGeminiDecisionsRealCallPlan(t *testing.T) {
	rc := realcall.Start(t, realcall.Plan{PerCallUSD: decisionsCapUSD, Record: true, Covers: []string{"gemini"}})
	s := fixture(t, "https://generativelanguage.googleapis.com")
	t.Setenv("DECISIONS_GEMINI_KEY", rc.Key("GEMINI_API_KEY"))
	editLiveConfig(s, func(c *config.Config) {
		gemini, _ := config.LookupProviderPreset("gemini")
		c.Providers[0].ID, c.Providers[0].Preset, c.Providers[0].Protocol, c.Providers[0].BaseURL = "gemini", "gemini", gemini.Protocol, gemini.BaseURL
		c.Providers[0].APIKeyEnv = "DECISIONS_GEMINI_KEY"
		c.Models[0].Capabilities = []string{"gemini_decisions"}
		c.Models[0].Targets = []config.Target{{Provider: "gemini", Model: "gemini-decision-1"}}
		for _, f := range []string{"gemini_decisions", "usage_valuation", "manual_price_catalog"} {
			c.Features[f] = true
		}
		c.PriceBook = []config.ManualPrice{{ProviderID: "gemini", ModelID: "gemini-decision-1", InputPerMillion: "0.1", OutputPerMillion: "0", EffectiveFrom: "2026-11-11T00:00:00Z", SourceURL: "https://aistudio.google.com/docs/pricing"}}
		c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true}
	})
	throughSession(s, rc)
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	limit, _ := new(big.Rat).SetString(decisionsCapUSD)
	spent := new(big.Rat)
	type line struct {
		Question, RequestID, CostUSD string
		Status                       int
		Answer, Usage                json.RawMessage
	}
	var receipt struct {
		Task, Model, Date, TotalUSD string
		Calls                       []line
	}
	receipt.Task, receipt.Model, receipt.Date = "gemini_decisions_realcall", "gemini-decision-1", time.Now().Format(time.RFC3339)
	defer func() {
		if rc.Live() {
			receipt.TotalUSD = spent.FloatString(8)
			writeReceipt(t, "gemini-decisions-receipt.json", receipt)
		}
	}()
	input := `"The blue mug I ordered on Monday arrived cracked on Wednesday."`
	for _, question := range []struct{ id, body string }{
		{"damaged", `{"type":"noul","instructions":"Did the item arrive damaged?"}`},
		{"tone", `{"type":"choice","instructions":"What is the customer's tone?","criteria":{"calm":"neutral or polite","angry":"upset or hostile"}}`},
		{"urgency", `{"type":"score","instructions":"How urgent is a reply?","criteria":["low","medium","high"]}`},
	} {
		body := `{"model":"public","input":` + input + `,"questions":{"` + question.id + `":` + question.body + `}}`
		req, _ := http.NewRequest("POST", gateway.URL+"/v1beta/decisions", strings.NewReader(body))
		req.Header.Set("x-goog-api-key", testToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(rc.Redact(err.Error()))
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		entry := line{Question: question.id, Status: resp.StatusCode, RequestID: resp.Header.Get("X-Request-Id")}
		if resp.StatusCode != 200 {
			receipt.Calls = append(receipt.Calls, entry)
			t.Fatalf("%s: HTTP %d %.400s", question.id, resp.StatusCode, rc.Redact(string(raw)))
		}
		var answer struct {
			Answers map[string]struct {
				Type       string          `json:"type"`
				Confidence *float64        `json:"confidence"`
				Noul       *float64        `json:"noul"`
				Choice     string          `json:"choice"`
				Score      *float64        `json:"score"`
				Probs      json.RawMessage `json:"probabilities"`
			} `json:"answers"`
			Usage json.RawMessage `json:"usage"`
		}
		if json.Unmarshal(raw, &answer) != nil {
			t.Fatalf("%s: answer is not JSON", question.id)
		}
		a, ok := answer.Answers[question.id]
		if !ok || a.Confidence == nil || *a.Confidence < 0 || *a.Confidence > 1 {
			t.Fatalf("%s: no typed answer with a 0-1 confidence: %.300s", question.id, raw)
		}
		switch a.Type {
		case "noul":
			ok = a.Noul != nil && *a.Noul >= 0 && *a.Noul <= 1
		case "choice":
			ok = a.Choice != "" && len(a.Probs) > 2
		case "score":
			ok = a.Score != nil && len(a.Probs) > 2
		default:
			ok = false
		}
		if !ok {
			t.Fatalf("%s: answer of type %q is incomplete: %.300s", question.id, a.Type, raw)
		}
		entry.Answer, _ = json.Marshal(a)
		entry.Usage = answer.Usage
		cost := resp.Header.Get(costHeader)
		if cost == "" {
			cost = resp.Trailer.Get(costHeader)
		}
		value, valid := new(big.Rat).SetString(cost)
		if !valid || value.Cmp(limit) > 0 {
			receipt.Calls = append(receipt.Calls, entry)
			t.Fatalf("%s: cost %q unvalued or above the plan cap", question.id, cost)
		}
		spent.Add(spent, value)
		entry.CostUSD = cost
		receipt.Calls = append(receipt.Calls, entry)
		t.Logf("%s: request %s cost %s USD usage %s", question.id, entry.RequestID, cost, answer.Usage)
	}
	t.Logf("total %s USD", spent.FloatString(8))
}
