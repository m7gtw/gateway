package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestModelInfoShowsPricesWithoutProviders(t *testing.T) {
	s := fixture(t, "http://localhost:1/v1")
	c := s.config.Load()
	c.Features["model_info"] = true
	c.Features["manual_price_catalog"] = true
	c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "2", OutputPerMillion: "8", EffectiveFrom: "2026-01-01T00:00:00Z"}}
	c.Models = append(c.Models, config.Model{ID: "hidden", Targets: []config.Target{{Provider: "a", Model: "x"}}}, config.Model{ID: "off", Disabled: true, Targets: []config.Target{{Provider: "a", Model: "x"}}})
	c.Keys[0].AllowedModels = []string{"public", "off"}
	got := call(s, "GET", "/v1/model/info", testToken, "")
	var out struct {
		Data []struct {
			Name string         `json:"model_name"`
			Info map[string]any `json:"model_info"`
		} `json:"data"`
	}
	json.Unmarshal(got.Body.Bytes(), &out)
	if got.Code != 200 || len(out.Data) != 1 || out.Data[0].Name != "public" || out.Data[0].Info["input_cost_per_token"] != 2e-6 || out.Data[0].Info["output_cost_per_token"] != 8e-6 || out.Data[0].Info["mode"] != "chat" {
		t.Fatal(got.Code, got.Body.String())
	}
	for _, leak := range []string{"localhost", "upstream-model", `"a"`, "hidden"} {
		if strings.Contains(got.Body.String(), leak) {
			t.Fatal("model info exposes", leak, got.Body.String())
		}
	}
	c.Features["model_info"] = false
	if got := call(s, "GET", "/v1/model/info", testToken, ""); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
}

func TestPerTokenIsExact(t *testing.T) {
	if got, _ := perToken("0.4"); got != 4e-07 {
		t.Fatal(got)
	}
	if got, _ := perToken("1.6"); got != 1.6e-06 {
		t.Fatal(got)
	}
	if _, ok := perToken("-1"); ok {
		t.Fatal("negative rate accepted")
	}
}
