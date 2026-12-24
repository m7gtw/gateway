package gateway

import (
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/realcall"
)

// TestRealBedrockTranslation drives the four client routes against the real
// Bedrock Converse API, through the official host and through the same host
// declared as a custom endpoint. It runs live only (package realcall), with
// an AWS CLI session on the host (aws login) and the model access of the
// account; it spends a few hundred tokens of the cheapest models.
func TestRealBedrockTranslation(t *testing.T) {
	rc := realcall.Start(t, realcall.Plan{PerCallUSD: "0.001"})
	rc.LiveOnly()
	region := os.Getenv("GATEWAY_TEST_REAL_BEDROCK_REGION")
	if region == "" {
		region = "us-east-1"
	}
	models := strings.Split(os.Getenv("GATEWAY_TEST_REAL_BEDROCK_MODELS"), ",")
	if os.Getenv("GATEWAY_TEST_REAL_BEDROCK_MODELS") == "" {
		models = []string{"amazon.nova-micro-v1:0", "openai.gpt-oss-20b-1:0"}
	}
	for _, custom := range []bool{false, true} {
		for _, model := range models {
			for _, ingress := range []string{"chat", "messages", "responses", "generate_content"} {
				p := config.Provider{ID: "up", Protocol: "bedrock", BaseURL: "https://bedrock-runtime." + region + ".amazonaws.com", CustomEndpoint: custom,
					Auth: &config.ProviderAuth{Type: "aws_sigv4", Region: region, Credential: "process"}}
				c := &config.Config{Version: 1, Features: map[string]bool{}, Keys: gatewaytest.BootstrapKeys(config.Key{ID: "test", Principal: "app", Kind: "service_account", SHA256: sha256Hex(testToken), AllowedModels: []string{"m"}, Scopes: []string{"route:*"}}),
					Providers: []config.Provider{p}, Models: []config.Model{{ID: "m", Capabilities: []string{ingress}, Targets: []config.Target{{Provider: "up", Model: model}}}}}
				c.Features[config.InferenceCapabilityFlags[ingress]] = true
				if err := c.Validate(); err != nil {
					t.Fatal(err)
				}
				s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
				throughSession(s, rc)
				for _, stream := range []bool{false, true} {
					name := ingress + "/" + model
					if stream {
						name += "/sse"
					}
					if custom {
						name += "/custom-endpoint"
					}
					t.Run(name, func(t *testing.T) {
						method, path, body := ingressRequest(ingress, "Reply with the single word Hello.", stream, false)
						// Small answers keep the cost negligible.
						body = strings.Replace(body, `"max_tokens":64`, `"max_tokens":200`, 1)
						got := sendIngress(s, method, path, body)
						if got.Code != 200 {
							t.Fatalf("%d %s", got.Code, got.Body.String())
						}
						a := readIngress(t, ingress, stream, got.Body.String())
						if !a.complete || a.errorSeen != "" || a.input == 0 || a.output == 0 || !strings.Contains(strings.ToLower(a.text), "hello") {
							t.Fatalf("%+v\n%s", a, got.Body.String())
						}
						t.Logf("%s: %q in=%d out=%d stop=%s", name, a.text, a.input, a.output, a.stop)
					})
				}
			}
		}
	}
}
