package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http/httptest"
	"testing"
	"time"
)

func TestKeyLifecycleTraceLineageAndStaticExpiry(t *testing.T) {
	event := store.KeyLifecycleEvent{KeyID: "test-key", Version: 1, RequestID: "issued-request", TraceID: "12345678901234567890123456789012", SpanID: "1234567890123456"}
	span := keyLifecycleSpan(event)
	if span.TraceID != event.TraceID || span.ParentID != event.SpanID || span.RequestID != event.RequestID || span.SpanID == event.SpanID {
		t.Fatal("async lineage lost")
	}
	event.SpanID = ""
	span = keyLifecycleSpan(event)
	if span.ParentID != "" || span.TraceID == event.TraceID {
		t.Fatal("legacy missing parent fabricated")
	}
	hash := sha256.Sum256([]byte("bootstrap-synthetic"))
	expired := time.Unix(1, 0)
	c := &config.Config{Features: map[string]bool{}, Keys: []config.Key{{ID: "bootstrap", SHA256: hex.EncodeToString(hash[:]), ExpiresAt: &expired}}}
	s := &Server{}
	s.config.Store(c)
	r := httptest.NewRequest("GET", "/v1/models", nil)
	if k, e := s.keyByDigestMode(r, hash[:], false); e != nil || k != nil {
		t.Fatal("expired bootstrap admitted", e)
	}
	c.Keys[0].ExpiresAt = nil
	if k, e := s.keyByDigestMode(r.WithContext(context.Background()), hash[:], false); e != nil || k == nil {
		t.Fatal("bootstrap Never rejected", e)
	}
}
