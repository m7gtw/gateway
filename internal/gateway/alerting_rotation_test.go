package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// signatures returns the v1 values of the last delivery after checking each
// against the body and timestamp it was sent with.
func lastSignatures(t *testing.T, receiver *alertReceiver) (string, []string) {
	t.Helper()
	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	if len(receiver.requests) == 0 {
		t.Fatal("no delivery")
	}
	header := receiver.requests[len(receiver.requests)-1].Header.Get("X-Gateway-Signature")
	parts := strings.Split(header, ",")
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "t=") {
		t.Fatal("signature header", header)
	}
	values := []string{}
	for _, p := range parts[1:] {
		if !strings.HasPrefix(p, "v1=") {
			t.Fatal("signature entry", header)
		}
		values = append(values, strings.TrimPrefix(p, "v1="))
	}
	return strings.TrimPrefix(parts[0], "t=") + "." + string(receiver.bodies[len(receiver.bodies)-1]), values
}

func signedWith(signed, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signed))
	return hex.EncodeToString(mac.Sum(nil))
}

func TestAlertSigningSecretRotationPostgres(t *testing.T) {
	receiver := &alertReceiver{}
	hook := httptest.NewServer(receiver)
	defer hook.Close()
	s, _, admin := ownershipFixture(t, "http://localhost:12345/v1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_ALERT_KEY", strings.Repeat("cd", 32))
	t.Setenv("TEST_ROT_URL", hook.URL+"/yaml")
	t.Setenv("TEST_ROT_SECRET", "yaml-current-0123456789")
	t.Setenv("TEST_ROT_OLD", "yaml-previous-0123456789")
	yaml := config.AlertChannel{ID: "ops", Name: "Ops", Kind: "webhook", URLEnv: "TEST_ROT_URL", SigningSecretEnv: "TEST_ROT_SECRET", PreviousSigningSecretEnv: "TEST_ROT_OLD", Events: []string{"quota_budget_threshold"}}
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
		c.Storage.ProviderEncryptionKeyEnv = "TEST_ALERT_KEY"
		c.Alerting = config.AlertingConfig{AllowLoopbackHTTP: true, Channels: []config.AlertChannel{yaml}, SigningOverlap: "2h"}
		c.Features["alert_channels"], c.Features["alert_channel_management"] = true, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	put := func(body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "PUT", "/api/v1/admin/alert-channels/hook", admin, csrf, `{"version":`+jsonInt(s.version.Load())+`,"channel":{"id":"hook","name":"Hook","kind":"webhook","events":["quota_budget_threshold"],"disabled":false}`+body+`}`)
	}
	send := func(id string) {
		t.Helper()
		if got := adminProviderRequest(s, "POST", "/api/v1/admin/alert-channels/"+id+"/test", admin, csrf, ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"delivered":true`) {
			t.Fatal("test send", got.Code, got.Body.String())
		}
	}
	expect := func(id string, secrets ...string) {
		t.Helper()
		send(id)
		signed, got := lastSignatures(t, receiver)
		if len(got) != len(secrets) {
			t.Fatalf("%d signatures, want %d", len(got), len(secrets))
		}
		for i, secret := range secrets {
			if got[i] != signedWith(signed, secret) {
				t.Fatalf("signature %d does not match its secret", i)
			}
		}
	}
	setFlag := func(on bool) {
		for _, c := range []*config.Config{s.base, s.config.Load()} {
			c.Features["alert_signing_rotation"] = on
		}
	}
	const first, second, third = "whsec_first_0123456789", "whsec_second_0123456789", "whsec_third_0123456789"

	// A channel without a stored secret has nothing to rotate.
	if got := put(`,"url":"` + hook.URL + `/hook"`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	setFlag(true)
	if got := put(`,"signing_secret":"` + first + `","rotate_signing_secret":true`); got.Code != 409 || !strings.Contains(got.Body.String(), "no_signing_secret") {
		t.Fatal("rotate without a stored secret", got.Code, got.Body.String())
	}
	if got := put(`,"signing_secret":"` + first + `"`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	// Flag off: rotation is refused and nothing changes.
	setFlag(false)
	if got := put(`,"signing_secret":"` + second + `","rotate_signing_secret":true`); got.Code != 403 || !strings.Contains(got.Body.String(), "feature_disabled") {
		t.Fatal("flag off", got.Code, got.Body.String())
	}
	expect("hook", first)
	setFlag(true)
	for name, body := range map[string]string{
		"no new secret":   `,"rotate_signing_secret":true`,
		"rotate and end":  `,"signing_secret":"` + second + `","rotate_signing_secret":true,"end_signing_overlap":true`,
		"rotate and drop": `,"clear_signing_secret":true,"rotate_signing_secret":true`,
	} {
		if got := put(body); got.Code != 400 {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	rotated := put(`,"signing_secret":"` + second + `","rotate_signing_secret":true`)
	if rotated.Code != 200 || !strings.Contains(rotated.Body.String(), `"previous_signing_secret_configured":true`) || !strings.Contains(rotated.Body.String(), `"previous_signing_secret_until":"`) || strings.Contains(rotated.Body.String(), first) || strings.Contains(rotated.Body.String(), second) {
		t.Fatal("rotation", rotated.Code, rotated.Body.String())
	}
	expect("hook", second, first)

	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var overlap time.Duration
	if err = conn.QueryRow(ctx, `SELECT EXTRACT(EPOCH FROM previous_secret_expires_at-updated_at)::bigint*1000000000 FROM gateway_alert_channel_overrides WHERE id='hook'`).Scan(&overlap); err != nil || overlap < 2*time.Hour-time.Minute || overlap > 2*time.Hour+time.Minute {
		t.Fatal("overlap from alerting.signing_overlap", overlap, err)
	}
	var audited int
	if err = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE action='alert_channel.rotate_signing_secret' AND target_id='hook'`).Scan(&audited); err != nil || audited != 1 {
		t.Fatal("rotation audit", audited, err)
	}

	// Turning the flag off stops the second signature at once.
	setFlag(false)
	expect("hook", second)
	setFlag(true)
	expect("hook", second, first)

	// The overlap ends on the database clock.
	if _, err = conn.Exec(ctx, `UPDATE gateway_alert_channel_overrides SET previous_secret_expires_at=clock_timestamp()-interval '1 second' WHERE id='hook'`); err != nil {
		t.Fatal(err)
	}
	expect("hook", second)
	if list := adminGet(s, "/api/v1/admin/alert-channels", admin); !strings.Contains(list.Body.String(), `"previous_signing_secret_configured":false`) {
		t.Fatal("expired overlap still shown", list.Body.String())
	}
	// The dispatcher removes the retired ciphertext from storage.
	s.runAlertDispatch(ctx)
	var stored int
	if err = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_alert_channel_overrides WHERE id='hook' AND (previous_secret_ciphertext IS NOT NULL OR previous_secret_expires_at IS NOT NULL)`).Scan(&stored); err != nil || stored != 0 {
		t.Fatal("expired previous secret kept in storage", stored, err)
	}

	// A second rotation retires the older secret; ending the overlap keeps
	// the current secret.
	if got := put(`,"signing_secret":"` + third + `","rotate_signing_secret":true`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	expect("hook", third, second)
	if got := put(`,"end_signing_overlap":true`); got.Code != 200 || !strings.Contains(got.Body.String(), `"previous_signing_secret_configured":false`) || !strings.Contains(got.Body.String(), `"signing_secret_configured":true`) {
		t.Fatal("end overlap", got.Code, got.Body.String())
	}
	expect("hook", third)
	if err = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE action='alert_channel.end_signing_overlap' AND target_id='hook'`).Scan(&audited); err != nil || audited != 1 {
		t.Fatal("overlap end audit", audited, err)
	}

	// Replacing the secret without a rotation drops any overlap; so does
	// clearing it.
	if got := put(`,"signing_secret":"` + first + `","rotate_signing_secret":true`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := put(`,"signing_secret":"` + second + `"`); got.Code != 200 || !strings.Contains(got.Body.String(), `"previous_signing_secret_configured":false`) {
		t.Fatal("plain replacement kept the overlap", got.Code, got.Body.String())
	}
	expect("hook", second)
	if got := put(`,"signing_secret":"` + third + `","rotate_signing_secret":true`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := put(`,"clear_signing_secret":true`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	var leftover int
	if err = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_alert_channel_overrides WHERE id='hook' AND (secret_ciphertext IS NOT NULL OR previous_secret_ciphertext IS NOT NULL OR previous_secret_expires_at IS NOT NULL)`).Scan(&leftover); err != nil || leftover != 0 {
		t.Fatal("cleared secret left ciphertext", leftover, err)
	}
	send("hook")
	receiver.mu.Lock()
	unsigned := receiver.requests[len(receiver.requests)-1].Header.Get("X-Gateway-Signature")
	receiver.mu.Unlock()
	if unsigned != "" {
		t.Fatal("cleared secret still signs", unsigned)
	}

	// A YAML channel overlaps while its previous variable is set.
	expect("ops", "yaml-current-0123456789", "yaml-previous-0123456789")
	setFlag(false)
	expect("ops", "yaml-current-0123456789")
	setFlag(true)
	list := adminGet(s, "/api/v1/admin/alert-channels", admin)
	if !strings.Contains(list.Body.String(), `"previous_signing_secret_env":"TEST_ROT_OLD"`) || strings.Contains(list.Body.String(), "yaml-previous") {
		t.Fatal("yaml view", list.Body.String())
	}
}

func TestAlertSigningRotationConfig(t *testing.T) {
	ch := config.AlertChannel{ID: "a", Name: "A", Kind: "webhook", URLEnv: "U", Events: []string{"quota_budget_threshold"}}
	for name, tc := range map[string]struct {
		mutate func(*config.AlertChannel)
		ok     bool
	}{
		"previous without current": {func(c *config.AlertChannel) { c.PreviousSigningSecretEnv = "OLD" }, false},
		"previous equals current":  {func(c *config.AlertChannel) { c.SigningSecretEnv, c.PreviousSigningSecretEnv = "S", "S" }, false},
		"previous invalid name":    {func(c *config.AlertChannel) { c.SigningSecretEnv, c.PreviousSigningSecretEnv = "S", "bad name" }, false},
		"previous on slack": {func(c *config.AlertChannel) {
			c.Kind, c.SigningSecretEnv, c.PreviousSigningSecretEnv = "slack", "S", "OLD"
		}, false},
		"valid": {func(c *config.AlertChannel) { c.SigningSecretEnv, c.PreviousSigningSecretEnv = "S", "OLD" }, true},
	} {
		c := ch
		tc.mutate(&c)
		if err := c.ValidateShape(); (err == nil) != tc.ok {
			t.Fatal(name, err)
		}
	}
	a := config.AlertingConfig{}
	if a.AppliedSigningOverlap() != config.DefaultSigningOverlap {
		t.Fatal("default overlap", a.AppliedSigningOverlap())
	}
	base := fixture(t, "http://localhost:12345/v1").config.Load()
	for raw, ok := range map[string]bool{"": true, "5m": true, "720h": true, "4m": false, "721h": false, "soon": false} {
		c, _ := cloneConfig(base)
		c.Alerting.SigningOverlap = raw
		err := c.Validate()
		if (err == nil) != ok {
			t.Fatal("overlap", raw, err)
		}
	}
	c, _ := cloneConfig(base)
	c.Features["alert_signing_rotation"] = true
	c.Features["alert_channels"] = false
	if err := c.Validate(); err == nil {
		t.Fatal("flag without alert_channels accepted")
	}
}
