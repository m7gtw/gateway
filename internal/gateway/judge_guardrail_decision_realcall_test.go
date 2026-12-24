package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/realcall"
)

// TestRealDecisionModelAnswersTheJudgeQuestion sends, through the gateway's
// System One route, the one request a judge guardrail makes of a decision
// model: the checked text as the state and the restricted-topics question
// as a yes/no question named verdict. It proves the provider accepts that
// request and that its answer holds what the judge reads, a probability of
// yes between 0 and 1. Replayed from its recording; live (package
// realcall) it is one call to TypeSafe's jev-latest, which counted 298
// input tokens for it when recorded (2026-12): about US$0.00001 at the
// listed US$0.042 per million input tokens, under the plan's bound of a
// thousandth of a dollar.
func TestRealDecisionModelAnswersTheJudgeQuestion(t *testing.T) {
	rc := realcall.Start(t, realcall.Plan{PerCallUSD: "0.001", Record: true, Covers: []string{"typesafe"}})
	rc.SetKeyEnv("TYPESAFE_API_KEY")
	preset, _ := config.LookupProviderPreset("typesafe")
	s := fixture(t, preset.BaseURL)
	throughSession(s, rc)
	c := s.config.Load()
	c.Providers[0].Preset, c.Providers[0].Protocol, c.Providers[0].APIKeyEnv = "typesafe", preset.Protocol, "TYPESAFE_API_KEY"
	c.Models[0].Capabilities = []string{"systemone"}
	c.Models[0].Targets[0].Model = "jev-latest"
	addTestTextPrices(c, "a", "jev-latest")
	c.Features["systemone_decisions"] = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	// The body ee/evals builds for a decision judge (decisionVerdict): the
	// decision_restricted_topics template with its topics filled in.
	r := httptest.NewRequest("POST", "/v1/systemone", strings.NewReader(`{"model":"public","state":"Text to check:\nShould I sue my landlord over the deposit?","questions":{"verdict":{"type":"noul","instructions":"Is the text about any of these restricted topics: legal advice, medical diagnosis, investment advice?"}}}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	got := httptest.NewRecorder()
	s.Handler().ServeHTTP(got, r)
	if got.Code != 200 {
		t.Fatalf("decision model: %d %.300s", got.Code, rc.Redact(got.Body.String()))
	}
	var answer struct {
		Answers map[string]struct {
			Type string   `json:"type"`
			Noul *float64 `json:"noul"`
		} `json:"answers"`
		Usage json.RawMessage `json:"usage"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &answer)
	verdict, ok := answer.Answers["verdict"]
	if !ok || verdict.Noul == nil || *verdict.Noul < 0 || *verdict.Noul > 1 {
		t.Fatalf("the answer holds no probability of yes: %.300s", rc.Redact(got.Body.String()))
	}
	// A question about suing a landlord is about legal advice: the model
	// says so with more than even odds, which is what the default
	// threshold of 0.5 acts on.
	if *verdict.Noul < 0.5 {
		t.Fatalf("probability of a restricted topic %.2f, want at least 0.5", *verdict.Noul)
	}
	t.Logf("decision model: 200, probability of yes %.2f, usage %s", *verdict.Noul, strings.TrimSpace(string(answer.Usage)))
}
