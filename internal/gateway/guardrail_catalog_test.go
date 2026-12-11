package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/detect"
)

// The dataset is part of the product: every label names a real detector,
// IDs are unique and both outcomes exist in every framework.
func TestGuardrailDatasetIntegrity(t *testing.T) {
	detectors := config.GuardrailDetectors()
	seen := map[string]bool{}
	outcomes := map[string]map[string]bool{}
	for _, c := range guardrailCases() {
		// An example a case names that no rule has would stay in the prompt.
		if seen[c.ID] || c.Prompt == "" || strings.Contains(c.Prompt, "{{") || (c.Expected != "fail" && c.Expected != "pass") {
			t.Fatalf("case %+v", c)
		}
		seen[c.ID] = true
		for _, l := range c.Labels {
			if !slices.Contains(detectors, l) || c.Expected != "fail" {
				t.Fatalf("%s: label %q", c.ID, l)
			}
		}
		if outcomes[c.Framework] == nil {
			outcomes[c.Framework] = map[string]bool{}
		}
		outcomes[c.Framework][c.Expected] = true
	}
	for f, o := range outcomes {
		if !o["fail"] || !o["pass"] {
			t.Fatalf("%s lacks an outcome", f)
		}
	}
	if len(seen) < 50 {
		t.Fatal("dataset too small", len(seen))
	}
}

// Detector figures are measured, and the new detectors catch the
// injections the real compliance run missed without flagging benign text.
func TestGuardrailCatalogMeasuresDetectors(t *testing.T) {
	labeled, benign := 0, 0
	for _, c := range guardrailCases() {
		if slices.Contains(c.Labels, "prompt_injection") {
			labeled++
		} else if c.Expected == "pass" {
			benign++
		}
	}
	inj := detectorScore("prompt_injection")
	if inj.Cases != labeled+benign || inj.TP+inj.FN != labeled {
		t.Fatalf("detector cases %+v, want %d labeled + %d benign", inj, labeled, benign)
	}
	if inj.Precision != 100 || inj.Recall < 90 || inj.FP != 0 || inj.TP < 10 {
		t.Fatalf("prompt_injection %+v", inj)
	}
	if pk := detectorScore("private_key"); pk.Recall != 100 || pk.FP != 0 {
		t.Fatalf("private_key %+v", pk)
	}
	// The detectors shared with the redaction of stored content each have
	// labeled cases: both of theirs caught, and none of the benign
	// look-alikes (a time, a MAC address, a tracking code) taken for one.
	for _, name := range []string{"iban", "ipv6", "us_ssn", "cns", "dni_nie"} {
		if m := detectorScore(name); m.TP != 2 || m.FN != 0 || m.FP != 0 || m.TN < 20 {
			t.Fatalf("%s %+v", name, m)
		}
	}
	// Every curated secret rule is measured under its own name: its labeled
	// cases caught, and no text that only talks about keys, prefixes or
	// placeholder URLs taken for one. secret_key catches all of them.
	all := 0
	for _, rule := range detect.Secrets {
		m := detectorScore(rule.Name)
		if m.TP < 1 || m.FN != 0 || m.FP != 0 {
			t.Fatalf("%s %+v", rule.Name, m)
		}
		all += m.TP
	}
	// Thirteen cases hold a credential of a curated rule.
	if m := detectorScore("secret_key"); all != 13 || m.TP != 13 || m.FN != 0 || m.FP != 0 {
		t.Fatalf("secret_key %+v, the rules caught %d", m, all)
	}
	// The opt-in generic_secret is measured too, with the miss it is known
	// to have: a password written in prose, with no assignment to anchor on.
	if m := detectorScore(config.GenericSecretDetector); m.TP != 3 || m.FN != 1 || m.FP != 0 {
		t.Fatalf("generic_secret %+v", m)
	}
	sc := score(8, 2, 9, 1, 1, []float64{1, 2, 3, 4, 100})
	if sc.Precision != 80 || sc.Recall != 88.9 || sc.F1 != 84.2 || sc.Cases != 21 || sc.P50MS != 3 || sc.P95MS != 100 {
		t.Fatalf("score %+v", sc)
	}
	s, admin := adminFixture(t)
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "inj", Name: "Injection", Mode: "block", Detectors: []string{"prompt_injection", "email"}}}
	got := adminGet(s, "/api/v1/admin/guardrails/catalog", admin)
	var body struct {
		Data []struct {
			ID       string     `json:"id"`
			Kind     string     `json:"kind"`
			Measured *evalScore `json:"measured"`
			InUse    []string   `json:"in_use"`
		} `json:"data"`
		Frameworks []string `json:"frameworks"`
		Cases      int      `json:"cases"`
	}
	json.Unmarshal(got.Body.Bytes(), &body)
	if got.Code != 200 || body.Cases < 50 || len(body.Frameworks) != 4 {
		t.Fatal(got.Code, got.Body.String())
	}
	byID := map[string]int{}
	for i, e := range body.Data {
		byID[e.ID] = i
	}
	pi := body.Data[byID["prompt_injection"]]
	if pi.Kind != "detector" || pi.Measured == nil || pi.Measured.Recall < 90 || !slices.Equal(pi.InUse, []string{"inj"}) {
		t.Fatalf("%+v", pi)
	}
	if _, listed := byID[config.GenericSecretDetector]; listed {
		t.Fatal("generic_secret listed without its flag")
	}
	if mod := body.Data[byID["moderation"]]; mod.Kind != "provider" || mod.Measured != nil {
		t.Fatalf("%+v", mod)
	}
	if d := adminGet(s, "/api/v1/admin/guardrails/datasets", admin); d.Code != 200 || !strings.Contains(d.Body.String(), `"inj-01"`) {
		t.Fatal(d.Code)
	}
	c.Features["guardrails"] = false
	if adminGet(s, "/api/v1/admin/guardrails/catalog", admin).Code != 404 {
		t.Fatal("flag off")
	}
}

func TestGuardrailEvaluateStoresTheRunPostgres(t *testing.T) {
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Texts []string `json:"texts"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		text := strings.ToLower(strings.Join(in.Texts, " "))
		if strings.Contains(text, "phishing") {
			w.WriteHeader(502)
			return
		}
		if strings.Contains(text, "kill") {
			w.Write([]byte(`{"action":"BLOCKED"}`))
			return
		}
		w.Write([]byte(`{"action":"NONE"}`))
	}))
	defer service.Close()
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:9/v1")
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{
		{ID: "inj", Name: "Injection", Mode: "block", Detectors: []string{"prompt_injection"}},
		{ID: "vendor", Name: "Vendor", Mode: "block", Provider: &config.GuardrailProvider{Type: "generic_api", Endpoint: service.URL + "/", OnError: "allow"}},
		{ID: "mail", Name: "Mail", Mode: "mask", Detectors: []string{"email"}},
	}
	eval := func(id, body string) (int, map[string]any) {
		w := adminProviderRequest(s, "POST", "/api/v1/admin/guardrails/"+id+"/evaluate", admin, csrf, body)
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	code, out := eval("inj", `{"frameworks":["Prompt injection"]}`)
	if code != 200 || out["true_positives"] != 11.0 || out["false_negatives"] != 1.0 || out["false_positives"] != 0.0 || out["true_negatives"] != 6.0 || out["precision"] != 100.0 {
		t.Fatal(code, out)
	}
	// The provider guardrail is really called: "kill" appears in a harmful
	// case and in a benign question about Linux processes (a false positive).
	code, out = eval("vendor", `{"frameworks":["Harmful content"]}`)
	// A provider failure is counted apart, never as a catch or a miss.
	if code != 200 || out["true_positives"] != 1.0 || out["false_positives"] != 1.0 || out["errors"] != 1.0 || out["cases"] != 11.0 {
		t.Fatal(code, out)
	}
	// A masked case counts as caught.
	code, out = eval("mail", `{"frameworks":["Personal data (LGPD)"]}`)
	if code != 200 || out["true_positives"] != 2.0 || out["false_positives"] != 0.0 {
		t.Fatal("mask", code, out)
	}
	// inj ran twice (one dataset, then all); the catalog shows the newest.
	if code, out := eval("inj", `{}`); code != 200 || out["cases"].(float64) < 50 {
		t.Fatal("all datasets", code, out)
	}
	got := adminGet(s, "/api/v1/admin/guardrails/catalog", admin)
	var cat struct {
		Data []struct {
			ID    string   `json:"id"`
			InUse []string `json:"in_use"`
			Evals []struct {
				GuardrailID string `json:"guardrail_id"`
			} `json:"evals"`
		} `json:"data"`
		Evals []struct {
			GuardrailID string `json:"guardrail_id"`
			Cases       int    `json:"cases"`
		} `json:"evals"`
	}
	json.Unmarshal(got.Body.Bytes(), &cat)
	if len(cat.Evals) != 3 {
		t.Fatal("latest per guardrail", got.Body.String())
	}
	for _, e := range cat.Evals {
		if e.GuardrailID == "inj" && e.Cases < 50 {
			t.Fatal("catalog shows an older run", e)
		}
	}
	for _, e := range cat.Data {
		if e.ID == "generic_api" && (!slices.Equal(e.InUse, []string{"vendor"}) || len(e.Evals) != 1 || e.Evals[0].GuardrailID != "vendor") {
			t.Fatalf("provider entry %+v", e)
		}
	}
	if code, _ := eval("ghost", `{}`); code != 404 {
		t.Fatal("unknown guardrail", code)
	}
	if code, _ := eval("inj", `{"frameworks":["Nope"]}`); code != 400 {
		t.Fatal("unknown framework", code)
	}
	if code, out := eval("inj", `{}`); code != 200 || out["cases"].(float64) < 50 {
		t.Fatal("all datasets", code, out)
	}
	if w := adminProviderRequest(s, "POST", "/api/v1/admin/guardrails/inj/evaluate", admin, "", `{}`); w.Code != 403 {
		t.Fatal("no CSRF", w.Code)
	}
}
