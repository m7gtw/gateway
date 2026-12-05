package gateway

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/license"
)

// A build with a vendor key starts without a licence: the Enterprise flag the
// YAML turned on runs off, with a warning naming it, and the Community flags
// stay on. A source build leaves it on.
func TestServerSuspendsUnlicensedEnterpriseFeatures(t *testing.T) {
	cfg := func() *config.Config {
		return &config.Config{Version: 1, Features: map[string]bool{"chat_completions": true, "adaptive_routing": true, "alert_rules": true}}
	}
	var logs bytes.Buffer
	s := New(cfg(), slog.New(slog.NewJSONHandler(&logs, nil)))
	if !s.config.Load().Features["adaptive_routing"] {
		t.Fatal("a source build must not enforce editions")
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	raw, _ := json.Marshal(map[string]any{"version": 1, "keys": map[string]string{"vendor": base64.RawURLEncoding.EncodeToString(pub)}})
	defer license.UseTrustForTest(raw)()
	logs.Reset()
	c := cfg()
	s = New(c, slog.New(slog.NewJSONHandler(&logs, nil)))
	running := s.config.Load()
	if running.Features["adaptive_routing"] || !running.Features["chat_completions"] || !running.Features["alert_rules"] {
		t.Fatalf("running features %v", running.Features)
	}
	if !strings.Contains(logs.String(), `"msg":"enterprise_features_suspended"`) || !strings.Contains(logs.String(), "adaptive_routing") {
		t.Fatalf("no suspension warning: %s", logs.String())
	}
}
