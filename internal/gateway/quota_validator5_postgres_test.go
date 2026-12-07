package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testwait"
)

// validatorOverrunServer is a gateway on an OpenAI-shaped provider that
// bills completion output tokens for any request (more than max_tokens 8
// allows), under a key budget priced so every call overruns in money.
func validatorOverrunServer(t *testing.T, completion int, settings *config.QuotaSettings, hold chan struct{}, arrived chan struct{}) (*Server, *store.Store, string) {
	t.Helper()
	u := &dialectUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if arrived != nil {
			arrived <- struct{}{}
		}
		if hold != nil {
			testwait.Hold(t, r, hold, "hold")
		}
		w.Header().Set("Content-Type", "application/json")
		c := strconv.Itoa(completion)
		io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"model-1","choices":[{"index":0,"message":{"role":"assistant","content":"Hello"},"finish_reason":"length"}],"usage":{"prompt_tokens":10,"completion_tokens":`+c+`,"total_tokens":`+strconv.Itoa(10+completion)+`}}`)
	}))
	t.Cleanup(u.srv.Close)
	db, url := isolatedPostgresStore(t)
	base := quotaMatrixBase(t, u, false)
	for i := range base.Rates {
		base.Rates[i].InputUSDPerMillion, base.Rates[i].OutputUSDPerMillion = "0.01", "1000"
	}
	base.Policies[0].BudgetUSD = "1000"
	base.Settings = settings
	s := quotaServer(t, u, "chat", "openai", db, url, base)
	return s, db, url
}

// V-401: with overrun_alert_dedupe_seconds set, the overruns of one model
// in a window fold into one alert event whose count grows. But a channel
// delivers each event once (gateway_alert_deliveries is keyed by channel and
// event): once the first overrun's event is delivered, every later overrun
// of the window only updates a row that is never sent again. Operators see
// "count 1" and nothing more for the rest of the window, which may be a
// day; the documentation says none is lost. The fold also spans every team
// and key using the alias, and the detail keeps only the last reservation.
func TestValidatorFoldedOverrunsReachTheChannelPostgres(t *testing.T) {
	receiver := &alertReceiver{}
	hook := httptest.NewServer(receiver)
	defer hook.Close()
	t.Setenv("TEST_FOLD_HOOK", hook.URL+"/events")
	s, _, _ := validatorOverrunServer(t, 100, &config.QuotaSettings{OverrunAlertDedupeSeconds: 3600}, nil, nil)
	s.base.Features["alert_channels"] = true
	s.base.Alerting = config.AlertingConfig{AllowLoopbackHTTP: true, Channels: []config.AlertChannel{{ID: "ops", Name: "Ops", Kind: "webhook", URLEnv: "TEST_FOLD_HOOK", Events: []string{"quota_reservation_overrun"}}}}
	validatorReload(t, s)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s.runAlertDispatch(ctx) // pins the channel cursor
	time.Sleep(5 * time.Millisecond)
	body := `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"Hi"}]}`
	if got := sendIngress(s, "POST", "/v1/chat/completions", body); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	s.runAlertDispatch(ctx)
	first := receiver.count()
	for range 3 {
		if got := sendIngress(s, "POST", "/v1/chat/completions", body); got.Code != 200 {
			t.Fatal(got.Code)
		}
	}
	s.runAlertDispatch(ctx)
	if first != 1 {
		t.Fatalf("first overrun delivered %d times", first)
	}
	if receiver.count() == first {
		t.Fatalf("3 more overruns in the window reached the channel 0 times (deliveries %d)", receiver.count())
	}
}

// Held: the tolerance a reservation was taken under governs its alert,
// whatever the settings are when it settles; the ledger shows the overrun
// whatever the tolerance.
func TestValidatorToleranceIsCapturedAtReservationPostgres(t *testing.T) {
	hold, arrived := make(chan struct{}), make(chan struct{}, 1)
	// 50 output tokens at 1,000 per million: about 6x the reservation, a
	// 521% overrun, below a 1,000% tolerance.
	s, db, url := validatorOverrunServer(t, 50, nil, hold, arrived)
	conn := reviewQuotaConnection(t, url)
	body := `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"Hi"}]}`
	done := make(chan int)
	go func() { done <- sendIngress(s, "POST", "/v1/chat/completions", body).Code }()
	<-arrived
	catalog, err := db.QuotaCatalog(context.Background(), s.base.Quotas)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReplaceQuotaSettings(context.Background(), s.base.Quotas, config.QuotaSettings{OverrunAlertTolerancePercent: 1000}, catalog.Version, catalog.BaseFingerprint, "raise-tolerance"); err != nil {
		t.Fatal(err)
	}
	close(hold)
	if code := <-done; code != 200 {
		t.Fatal(code)
	}
	var alerts int
	_ = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_alert_events WHERE event='quota_reservation_overrun'`).Scan(&alerts)
	if alerts != 1 {
		t.Fatalf("overrun under the reservation's 0%% tolerance raised %d alerts", alerts)
	}
	// A reservation taken under the 1,000% tolerance raises none, but the
	// ledger still shows its overrun.
	validatorReload(t, s)
	if got := sendIngress(s, "POST", "/v1/chat/completions", body); got.Code != 200 {
		t.Fatal(got.Code)
	}
	_ = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_alert_events WHERE event='quota_reservation_overrun'`).Scan(&alerts)
	if alerts != 1 {
		t.Fatalf("an overrun within the captured tolerance alerted (%d)", alerts)
	}
	rows, err := db.QuotaLedger(context.Background(), 5, 0)
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	for _, row := range rows {
		if row.OverrunUSD == "" {
			t.Fatalf("ledger hid an overrun: %+v", row)
		}
	}
}

// Held: migration v92 on a database with reservations from before it. The
// old reservation has no overrun_alert setting and still settles, alerting
// on every overrun.
func TestValidatorQuotaSettingsMigrationOnExistingDataPostgres(t *testing.T) {
	s, db, url := validatorOverrunServer(t, 100, nil, nil, nil)
	conn := reviewQuotaConnection(t, url)
	body := `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"Hi"}]}`
	a, reason := quotaProfile(s.base, &s.base.Models[0], "chat", []byte(body))
	if reason != "" {
		t.Fatal(reason)
	}
	a.ID, a.KeyID, a.Model, a.EnforceTPM, a.EnforceBudget = corekit.RandomHex(16), "test", "m", true, true
	reservation, err := db.ReserveQuota(context.Background(), s.base.Quotas, a)
	if err != nil {
		t.Fatal(err)
	}
	// Back to the schema before v92, with the reservation in it.
	for _, q := range []string{
		`ALTER TABLE gateway_quota_reservations DROP COLUMN overrun_alert`,
		`ALTER TABLE gateway_quota_state DROP COLUMN settings_override`,
		`DELETE FROM gateway_schema_migrations WHERE version=92`,
	} {
		if _, err := conn.Exec(context.Background(), q); err != nil {
			t.Fatal(q, err)
		}
	}
	upgraded, err := openTestStore(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	var migrated bool
	if err := conn.QueryRow(context.Background(), `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=92)`).Scan(&migrated); err != nil || !migrated {
		t.Fatalf("v92 not reapplied: %v", err)
	}
	tokens := config.QuotaTokens{Input: 10, Output: 100}
	if err := upgraded.SettleQuotaTokens(context.Background(), reservation.ID, &tokens, true, false); err != nil {
		t.Fatal(err)
	}
	var state string
	var alerts int
	_ = conn.QueryRow(context.Background(), `SELECT state FROM gateway_quota_reservations WHERE id=$1`, reservation.ID).Scan(&state)
	_ = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_alert_events WHERE event='quota_reservation_overrun'`).Scan(&alerts)
	if state != "settled" || alerts != 1 {
		t.Fatalf("old reservation %s, %d alerts", state, alerts)
	}
	catalog, err := upgraded.QuotaCatalog(context.Background(), s.base.Quotas)
	if err != nil || catalog.SettingsSource != "yaml" || catalog.Settings.MaxItems != config.DefaultQuotaMaxItems {
		t.Fatalf("settings after migration %+v %v", catalog.Settings, err)
	}
}

// Held: settings validation, source and revert, and limits enforced before
// the provider; a raised limit never lets past what the parsers refuse.
func TestValidatorQuotaSettingsLimitsPostgres(t *testing.T) {
	s, db, _ := validatorOverrunServer(t, 1, nil, nil, nil)
	ctx := context.Background()
	for name, bad := range map[string]config.QuotaSettings{
		"negative input":     {MaxInputTokens: -1},
		"input over bound":   {MaxInputTokens: config.QuotaMaxInputTokensBound + 1},
		"items over bound":   {MaxItems: config.QuotaMaxItemsBound + 1},
		"tools over bound":   {MaxTools: config.QuotaMaxListBound + 1},
		"parts over bound":   {MaxContentParts: config.QuotaMaxListBound + 1},
		"tolerance too high": {OverrunAlertTolerancePercent: 1001},
		"dedupe over a day":  {OverrunAlertDedupeSeconds: 86401},
	} {
		catalog, _ := db.QuotaCatalog(ctx, s.base.Quotas)
		if _, err := db.ReplaceQuotaSettings(ctx, s.base.Quotas, bad, catalog.Version, catalog.BaseFingerprint, "bad"); err == nil {
			t.Errorf("%s stored", name)
		}
	}
	set := func(settings config.QuotaSettings) {
		catalog, err := db.QuotaCatalog(ctx, s.base.Quotas)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ReplaceQuotaSettings(ctx, s.base.Quotas, settings, catalog.Version, catalog.BaseFingerprint, "set"); err != nil {
			t.Fatal(err)
		}
		validatorReload(t, s)
	}
	two := `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"a"},{"role":"user","content":"b"}]}`
	set(config.QuotaSettings{MaxItems: 1})
	if got := sendIngress(s, "POST", "/v1/chat/completions", two); got.Code != 422 {
		t.Fatalf("two messages over max_items 1: %d", got.Code)
	}
	set(config.QuotaSettings{MaxInputTokens: 6000})
	big := `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"` + strings.Repeat("x", 4000) + `"}]}`
	if got := sendIngress(s, "POST", "/v1/chat/completions", big); got.Code != 422 {
		t.Fatalf("input over max_input_tokens: %d", got.Code)
	}
	// Raised to its bound, the item limit still meets the parsers' own.
	set(config.QuotaSettings{MaxItems: config.QuotaMaxItemsBound, MaxInputTokens: config.QuotaMaxInputTokensBound})
	if got := sendIngress(s, "POST", "/v1/chat/completions", two); got.Code != 200 {
		t.Fatalf("two messages under raised limits: %d", got.Code)
	}
	catalog, _ := db.QuotaCatalog(ctx, s.base.Quotas)
	if catalog.SettingsSource != "console" {
		t.Fatalf("source %q", catalog.SettingsSource)
	}
	if _, err := db.RevertQuotaSettings(ctx, s.base.Quotas, catalog.Version, catalog.BaseFingerprint, "revert"); err != nil {
		t.Fatal(err)
	}
	catalog, _ = db.QuotaCatalog(ctx, s.base.Quotas)
	if catalog.SettingsSource != "yaml" || catalog.Settings.MaxInputTokens != config.DefaultQuotaMaxInputTokens {
		t.Fatalf("after revert %q %+v", catalog.SettingsSource, catalog.Settings)
	}
	// A stale version is refused.
	if _, err := db.ReplaceQuotaSettings(ctx, s.base.Quotas, config.QuotaSettings{MaxItems: 5}, catalog.Version-1, catalog.BaseFingerprint, "stale"); err == nil {
		t.Fatal("stale version stored")
	}
}
