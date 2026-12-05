package sso

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func TestNamedOIDCSessionIssuedAtMatchesExistingSQLWindow(t *testing.T) {
	now := time.Unix(1700000000, 123456789)
	for _, tc := range []struct {
		offset int64
		want   error
	}{{-330, nil}, {-331, errNamedOIDCIATOld}, {-315, nil}, {-301, nil}, {30, nil}, {31, errNamedOIDCIATFuture}} {
		issued := now.Unix() + tc.offset
		got, e := namedOIDCSessionIssuedAt(json.Number(strconv.FormatInt(issued, 10)), now)
		if !errors.Is(e, tc.want) || tc.want == nil && got != issued {
			t.Fatalf("offset %d got %d/%v", tc.offset, got, e)
		}
	}
	for _, bad := range []any{nil, "1700000000", true, json.Number("0"), json.Number("-1"), json.Number("1.5"), json.Number("999999999999999999999999")} {
		if _, e := namedOIDCSessionIssuedAt(bad, now); !errors.Is(e, errNamedOIDCIATInvalid) {
			t.Fatal("invalid numeric date admitted")
		}
	}
}
func TestNamedMicrosoftSignedBackdatedIATAndExistingProofs(t *testing.T) {
	now := time.Unix(1700000000, 0)
	key, e := rsa.GenerateKey(rand.Reader, 2048)
	if e != nil {
		t.Fatal(e)
	}
	f := &gatewaytest.FakeOIDC{Key: key}
	tenant := "12345678-1234-1234-1234-123456789abc"
	issuer := "https://login.microsoftonline.com/" + tenant + "/v2.0"
	o := &config.OIDC{IssuerURL: issuer, ClientID: "gateway", SubjectUsers: map[string]string{"signed-subject": gatewaytest.OIDCTestUser}}
	runtime := &oidcRuntime{named: true, verifier: oidc.NewVerifier(issuer, &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&key.PublicKey}}, &oidc.Config{ClientID: "gateway", SupportedSigningAlgs: []string{"RS256"}, Now: func() time.Time { return now }})}
	for _, kind := range []string{"backdated301", "backdated315", "nonce", "tenant", "audience", "issuer", "expired", "signature"} {
		claims := map[string]any{"iss": issuer, "sub": "signed-subject", "aud": "gateway", "tid": tenant, "nonce": "fresh-state-nonce", "exp": now.Add(time.Hour).Unix(), "iat": now.Unix() - 315}
		switch kind {
		case "backdated301":
			claims["iat"] = now.Unix() - 301
		case "nonce":
			claims["nonce"] = "foreign"
		case "tenant":
			claims["tid"] = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
		case "audience":
			claims["aud"] = "foreign"
		case "issuer":
			claims["iss"] = "https://issuer.example"
		case "expired":
			claims["exp"] = now.Unix() - 1
		}
		raw := f.Sign(t, claims)
		if kind == "signature" {
			other, e := rsa.GenerateKey(rand.Reader, 2048)
			if e != nil {
				t.Fatal(e)
			}
			raw = (&gatewaytest.FakeOIDC{Key: other}).Sign(t, claims)
		}
		uid, e := verifyOIDCSubject(context.Background(), runtime, o, raw, "fresh-state-nonce", nil, nil)
		positive := strings.HasPrefix(kind, "backdated")
		if !positive {
			if e == nil {
				t.Fatal("invalid signed proof admitted", kind)
			}
			continue
		}
		if e != nil || uid != gatewaytest.OIDCTestUser {
			t.Fatal("backdated token with fresh nonce rejected", e)
		}
		// Only after cryptographic verification: reproduce the recording guard on
		// the same signed JSON numeric date, without a wall-clock/network fixture.
		decoded, e := oidcLogoutPreflight(raw)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = namedOIDCSessionIssuedAt(decoded["iat"], now); e != nil {
			t.Fatal("valid MS token failed SQL-aligned precheck", e)
		}
	}
}
func TestNamedOIDCCallbackFailureStagesPrivacyAndContext(t *testing.T) {
	var output bytes.Buffer
	s := &testServer{log: telemetry.WithContextLogger(slog.New(slog.NewJSONHandler(&output, nil)))}
	span := telemetry.SpanContext{TraceID: "1123456789abcdef0123456789abcdef", SpanID: "1123456789abcdef", Flags: "01", RequestID: "named.failure.callback"}
	r := httptest.NewRequest("GET", "http://localhost/api/v1/admin/auth/oidc/microsoft/callback?state=private_state_canary&code=private_code_canary", nil).WithContext(telemetry.ContextWithSpan(t.Context(), span))
	for _, tc := range []struct {
		err   error
		cause string
	}{{errNamedOIDCIATOld, "record_iat_too_old"}, {errNamedOIDCIATFuture, "record_iat_future"}, {errNamedOIDCIATInvalid, "record_iat_invalid"}, {store.ErrOIDCProviderAuthority, "authority_unavailable"}, {store.ErrConflict, "configuration_conflict"}, {store.ErrIdentityNotFound, "identity_unavailable"}, {context.Canceled, "cancelled"}, {context.DeadlineExceeded, "deadline"}, {store.ErrOIDCSessionRevoked, "session_revoked"}, {errors.New("private_error_canary"), "rejected"}} {
		output.Reset()
		ssoOf(s).logNamedOIDCFailure(r, "microsoft", "session_record", fmt.Errorf("private_error_canary: %w", tc.err))
		var record map[string]any
		if e := json.Unmarshal(output.Bytes(), &record); e != nil {
			t.Fatal(e)
		}
		for key, want := range map[string]string{"msg": "oidc_login_failed", "stage": "session_record", "cause": tc.cause, "provider_id": "microsoft", "request_id": span.RequestID, "trace_id": span.TraceID, "span_id": span.SpanID} {
			if record[key] != want {
				t.Fatalf("finite diagnostic %s got %v", key, record[key])
			}
		}
		if strings.Contains(output.String(), "canary") || strings.Contains(output.String(), "callback?") {
			t.Fatal("diagnostic leaked request or raw cause")
		}
	}
	output.Reset()
	ssoOf(s).logNamedOIDCFailure(r, "private_provider_canary/", "private_stage_canary", errors.New("private_error_canary"))
	if strings.Contains(output.String(), "canary") || !strings.Contains(output.String(), `"stage":"unknown"`) {
		t.Fatal("diagnostic accepted unbounded fields")
	}
	// The actual callback's first failure also records its finite stage while
	// preserving its established generic 401, without storage/services.
	output.Reset()
	s.config.Store(&config.Config{Features: map[string]bool{"ui": true}})
	s.SSOHost = gatewaytest.Host(gatewaytest.Build(t, gateway.New, s.config.Load(), s.log)).(eehooks.SSOHost)
	r.SetPathValue("id", "microsoft")
	w := httptest.NewRecorder()
	ssoOf(s).namedOIDCCallback(w, r)
	if w.Code != 401 || !strings.Contains(w.Body.String(), "oidc_login_failed") || !strings.Contains(output.String(), `"stage":"control"`) || bytes.Count(output.Bytes(), []byte("oidc_login_failed")) != 1 {
		t.Fatal("actual callback failure did not retain finite single diagnostic")
	}
}
