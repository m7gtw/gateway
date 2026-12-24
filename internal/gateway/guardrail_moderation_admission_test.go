package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
)

// moderationGuard is a gateway whose chat alias "public" is guarded by a
// moderation guardrail on the alias "mod", both served by one synthetic
// provider that counts its chat and moderation calls.
type moderationGuard struct {
	s                  *Server
	db                 *store.Store
	conn               *pgx.Conn
	chats, moderations atomic.Int32
}

const moderationGuardBody = `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"plan a picnic"}]}`

func newModerationGuard(t *testing.T, flags []string, configure func(c *config.Config)) *moderationGuard {
	t.Helper()
	ctx := context.Background()
	db, url := isolatedPostgresStore(t)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	g := &moderationGuard{s: fixture(t, "https://provider.example/v1"), db: db, conn: conn}
	s := g.s
	// An approved rate needs a canonical provider ID.
	s.base.Providers[0].ID = "upstream"
	s.base.PriceBook[0].ProviderID = "upstream"
	addTestTextPrices(s.base, "upstream", "omni-moderation-latest")
	s.base.Models[0].Targets[0].Provider = "upstream"
	s.base.Keys[0].Team = "platform"
	for _, flag := range append([]string{"guardrails", "durable_usage", "usage_analytics"}, flags...) {
		s.base.Features[flag] = true
	}
	s.base.Models = append(s.base.Models, config.Model{ID: "mod", Capabilities: []string{"moderations"}, Targets: []config.Target{{Provider: "upstream", Model: "omni-moderation-latest"}}})
	s.base.Guardrails = []config.Guardrail{{ID: "moderation", Name: "Moderation", Mode: "block", Provider: &config.GuardrailProvider{Type: "moderation", Model: "mod"}}}
	env := "TEST_GUARD_ADMISSION_DB_" + strings.ToUpper(corekit.RandomHex(4))
	s.base.Storage.DatabaseURLEnv = env
	t.Setenv(env, url)
	if configure != nil {
		configure(s.base)
	}
	if err := config.ValidateQuotaConfig(s.base.Quotas); err != nil {
		t.Fatal(err)
	}
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `{"id":"chatcmpl-synthetic","model":"upstream-model","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`
		if strings.HasSuffix(r.URL.Path, "/moderations") {
			g.moderations.Add(1)
			body = `{"id":"modr-synthetic","model":"omni-moderation-latest","results":[{"flagged":false,"categories":{"violence":false},"category_scores":{"violence":0.01}}]}`
		} else {
			g.chats.Add(1)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: r}, nil
	})
	return g
}

func (g *moderationGuard) chat(requestID string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(moderationGuardBody))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("X-Request-Id", requestID)
	w := httptest.NewRecorder()
	g.s.Handler().ServeHTTP(w, r)
	return w
}

// rpmUsed is what a rate policy counted, over every window.
func (g *moderationGuard) rpmUsed(t *testing.T, p config.RatePolicy) int {
	t.Helper()
	var used int
	if err := g.conn.QueryRow(context.Background(), `SELECT COALESCE(sum(used),0) FROM gateway_rpm_counters WHERE policy_id=$1`, quotarepo.RateCounterID(p)).Scan(&used); err != nil {
		t.Fatal(err)
	}
	return used
}

// fillQuota sets a quota counter to used in the current window and the
// next, so a request that crosses the boundary sees the same state. It first
// steps out of the last minute of the window, where the precheck's margin
// applies; for day windows that is a wait of at most a minute once a day.
func (g *moderationGuard) fillQuota(t *testing.T, subject, subjectID, dimension string, used int64) {
	t.Helper()
	ctx := context.Background()
	window := func() (time.Time, time.Time, time.Time) {
		var now time.Time
		if err := g.conn.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		start, end := quotarepo.Window(now, dimension)
		return now, start, end
	}
	now, start, end := window()
	if dimension != "tokens" && end.Sub(now) < time.Minute {
		time.Sleep(end.Sub(now) + time.Second)
		_, start, end = window()
	}
	for _, window := range []time.Time{start, end} {
		if _, err := g.conn.Exec(ctx, `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used) VALUES($1,$2,$3,$4,$5)`, subject, subjectID, dimension, window, used); err != nil {
			t.Fatal(err)
		}
	}
}

// The moderation guardrail's own check is exempt from the caller's RPM, like
// the quota admission: with rpm: 1 on the key and on the team,
// the guarded request takes the minute's only request and its checks still
// run. Before, the check was refused for RPM: on_error: block answered 503,
// on_error: allow and a monitor let the request through without moderation.
func TestModerationGuardrailCheckIsExemptFromRPMWithPostgres(t *testing.T) {
	key := config.RatePolicy{ID: "guard-key-rpm", Subject: "key", SubjectID: "test", RPM: 1}
	team := config.RatePolicy{ID: "guard-team-rpm", Subject: "team", SubjectID: "platform", RPM: 1}
	for name, tc := range map[string]struct {
		mode, onError string
		output        bool
	}{
		"on_error block":         {"block", "", false},
		"on_error allow":         {"block", "allow", false},
		"monitor":                {"monitor", "", false},
		"input and output check": {"block", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			checks := 1
			g := newModerationGuard(t, []string{"rate_limits"}, func(c *config.Config) {
				c.RatePolicies = []config.RatePolicy{key, team}
				c.Guardrails[0].Mode = tc.mode
				c.Guardrails[0].Provider.OnError = tc.onError
				if tc.output {
					c.Guardrails[0].Stages = []string{"input", "output"}
					c.Guardrails[0].Refusal = "Withheld."
					checks = 2
				}
			})
			got := g.chat("rpm-" + strings.ReplaceAll(name, " ", "-"))
			if got.Code != 200 || strings.Contains(got.Body.String(), "Withheld.") || g.chats.Load() != 1 || g.moderations.Load() != int32(checks) {
				t.Fatalf("guarded chat under rpm 1: %d chats=%d moderations=%d (want %d) %s", got.Code, g.chats.Load(), g.moderations.Load(), checks, got.Body.String())
			}
			// Only the guarded request was counted, on each policy.
			for _, p := range []config.RatePolicy{key, team} {
				if used := g.rpmUsed(t, p); used != 1 {
					t.Fatalf("%s counted %d requests, want 1", p.ID, used)
				}
			}
		})
	}
}

// The guarded request keeps its own RPM: at the limit it is refused with
// 429 before any guardrail runs, so the moderation provider is not called.
func TestModerationGuardrailKeepsTheGuardedRequestsRPMWithPostgres(t *testing.T) {
	key := config.RatePolicy{ID: "guard-full-rpm", Subject: "key", SubjectID: "test", RPM: 1}
	g := newModerationGuard(t, []string{"rate_limits"}, func(c *config.Config) {
		c.RatePolicies = []config.RatePolicy{key}
	})
	// The minute's request is already spent, in this window and the next.
	if _, err := g.conn.Exec(context.Background(), `INSERT INTO gateway_rpm_counters(policy_id,window_start,used) SELECT $1, date_trunc('minute', clock_timestamp()) + make_interval(mins => n), 1 FROM generate_series(0,2) n`, quotarepo.RateCounterID(key)); err != nil {
		t.Fatal(err)
	}
	got := g.chat("rpm-full")
	if got.Code != 429 || !strings.Contains(got.Body.String(), "rate_limit_exceeded") || g.moderations.Load() != 0 || g.chats.Load() != 0 {
		t.Fatalf("guarded chat over its rpm: %d chats=%d moderations=%d %s", got.Code, g.chats.Load(), g.moderations.Load(), got.Body.String())
	}
}

// The RPM exemption belongs to the guardrail's in-process moderation call
// alone. A client calling /v1/moderations with anything that could look like
// the marker, an in-process call for another feature, and an in-process call
// carrying the marker to another route are all counted.
func TestModerationGuardrailRPMExemptionCannotBeClaimedWithPostgres(t *testing.T) {
	policy := config.RatePolicy{ID: "forge-rpm", Subject: "key", SubjectID: "test", RPM: 1000}
	g := newModerationGuard(t, []string{"rate_limits"}, func(c *config.Config) {
		c.RatePolicies = []config.RatePolicy{policy}
		c.Guardrails = nil
		c.Models[0].Capabilities = []string{"chat", "moderations"}
	})
	counted := 0
	expect := func(t *testing.T, got *httptest.ResponseRecorder) {
		t.Helper()
		counted++
		if got.Code != 200 {
			t.Fatalf("call: %d %s", got.Code, got.Body.String())
		}
		if used := g.rpmUsed(t, policy); used != counted {
			t.Fatalf("rpm counted %d, want %d: the call claimed the exemption", used, counted)
		}
	}
	for name, header := range map[string][2]string{
		"derived guardrail request ID": {"X-Request-Id", "client.guardrail"},
		"guardrail header":             {"X-Gateway-Guardrail-Call", "true"},
		"internal header":              {"X-Gateway-Internal", "true"},
		"loopback forwarding":          {"X-Forwarded-For", "127.0.0.1"},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/v1/moderations", strings.NewReader(`{"model":"public","input":"synthetic","GuardrailCall":true,"guardrail_call":true,"internal":true}`))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Authorization", "Bearer "+testToken)
			r.Header.Set(header[0], header[1])
			r.RemoteAddr = "127.0.0.1:0"
			got := httptest.NewRecorder()
			g.s.Handler().ServeHTTP(got, r)
			expect(t, got)
		})
	}
	t.Run("in-process call that is not the guardrail", func(t *testing.T) {
		caller := g.s.base.Keys[0]
		expect(t, g.s.internalCall(context.Background(), http.MethodPost, "/v1/moderations", []byte(`{"model":"public","input":"synthetic"}`), &caller, "eval.e0"))
	})
	t.Run("the marker on another route", func(t *testing.T) {
		caller := g.s.base.Keys[0]
		caller.GuardrailCall = true
		expect(t, g.s.internalCall(context.Background(), http.MethodPost, "/v1/chat/completions", []byte(moderationGuardBody), &caller, "eval.e1"))
	})
}

// quotaRefusal is what a 429 quota_exceeded says, without the seconds left.
func quotaRefusal(t *testing.T, got *httptest.ResponseRecorder) (string, int) {
	t.Helper()
	retry, err := strconv.Atoi(got.Header().Get("Retry-After"))
	if err != nil || retry < 1 {
		t.Fatalf("Retry-After %q", got.Header().Get("Retry-After"))
	}
	return fmt.Sprintf("%d %s policy=%s dimension=%s", got.Code, got.Body.String(), got.Header().Get("X-Gateway-Quota-Policy"), got.Header().Get("X-Gateway-Quota-Dimension")), retry
}

// sameAnswer compares a guarded request with the same request on a gateway
// whose moderation guardrail is disabled, on the same counters: the status,
// the problem body and the quota headers match, and Retry-After within the
// seconds between the two calls.
func sameAnswer(t *testing.T, guarded, reference *httptest.ResponseRecorder) {
	t.Helper()
	if guarded.Code != reference.Code {
		t.Fatalf("guarded %d, without the guardrail %d: %s / %s", guarded.Code, reference.Code, guarded.Body.String(), reference.Body.String())
	}
	if guarded.Code != 429 {
		return
	}
	a, retryA := quotaRefusal(t, guarded)
	b, retryB := quotaRefusal(t, reference)
	if a != b || retryA-retryB > 5 || retryB-retryA > 5 {
		t.Fatalf("guarded refusal %q (retry %d), the admission's %q (retry %d)", a, retryA, b, retryB)
	}
}

// Before a moderation guardrail calls its provider, a guarded request that
// the quota admission is certain to refuse is refused with that admission's
// own refusal: 429 for an exhausted budget or token-per-day counter on the
// key or the team, the final 422 quota_request_exceeds_limit for a token
// ceiling below anything the request could reserve. No moderation or chat
// call is made, for an enforcing or a monitor
// guardrail. A budget with room behaves as before: the check runs and the
// request is served and settled.
func TestModerationGuardrailQuotaPrecheckRefusesBeforeTheCheckWithPostgres(t *testing.T) {
	budgetUnits, err := config.QuotaDecimalUnits("1")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		flags                         []string
		policy                        config.QuotaPolicy
		dimension                     string
		used                          int64
		monitor, refused              bool
		subject, subjectID, requestID string
	}{
		"exhausted key budget":                      {[]string{"budget_limits"}, config.QuotaPolicy{ID: "pre_budget", Subject: "key", SubjectID: "test", BudgetUSD: "1", BudgetPeriod: "day"}, "day", budgetUnits, false, true, "key", "test", "pre-budget"},
		"key budget over its limit":                 {[]string{"budget_limits"}, config.QuotaPolicy{ID: "pre_over", Subject: "key", SubjectID: "test", BudgetUSD: "1", BudgetPeriod: "day"}, "day", budgetUnits + 1, false, true, "key", "test", "pre-over"},
		"exhausted team tokens per day":             {[]string{"tpm_limits", "tpd_limits"}, config.QuotaPolicy{ID: "pre_tpd", Subject: "team", SubjectID: "platform", TPD: 50000}, "tokens_day", 50000, false, true, "team", "platform", "pre-tpd"},
		"exhausted budget, monitor guardrail":       {[]string{"budget_limits"}, config.QuotaPolicy{ID: "pre_monitor", Subject: "key", SubjectID: "test", BudgetUSD: "1", BudgetPeriod: "day"}, "day", budgetUnits, true, true, "key", "test", "pre-monitor"},
		"token ceiling below the request's minimum": {[]string{"tpm_limits"}, config.QuotaPolicy{ID: "pre_tpm", Subject: "key", SubjectID: "test", TPM: 100}, "", 0, false, true, "", "", "pre-tpm"},
		"budget with room":                          {[]string{"budget_limits"}, config.QuotaPolicy{ID: "pre_room", Subject: "key", SubjectID: "test", BudgetUSD: "1", BudgetPeriod: "day"}, "day", budgetUnits / 2, false, false, "key", "test", "pre-room"},
	} {
		t.Run(name, func(t *testing.T) {
			setup := func(disabled bool) *moderationGuard {
				g := newModerationGuard(t, tc.flags, func(c *config.Config) {
					c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{tc.policy}}
					if tc.policy.BudgetUSD != "" {
						c.Quotas.Rates = []config.QuotaRate{{ProviderID: "upstream", Model: "upstream-model", Connection: config.QuotaConnection(c.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "pre-v1"}}
					}
					if tc.monitor {
						c.Guardrails[0].Mode = "monitor"
					}
					c.Guardrails[0].Disabled = disabled
				})
				if tc.dimension != "" {
					g.fillQuota(t, tc.subject, tc.subjectID, tc.dimension, tc.used)
				}
				return g
			}
			guarded, reference := setup(false), setup(true)
			got := guarded.chat(tc.requestID)
			want := reference.chat(tc.requestID)
			sameAnswer(t, got, want)
			if tc.refused {
				status, code := 429, `"quota_exceeded"`
				if tc.policy.TPM != 0 {
					status, code = 422, `"quota_request_exceeds_limit"`
				}
				if got.Code != status || !strings.Contains(got.Body.String(), code) || got.Header().Get("X-Gateway-Quota-Policy") != tc.policy.ID || guarded.moderations.Load() != 0 || guarded.chats.Load() != 0 {
					t.Fatalf("certain refusal: %d moderations=%d chats=%d %v %s", got.Code, guarded.moderations.Load(), guarded.chats.Load(), got.Header(), got.Body.String())
				}
				return
			}
			if got.Code != 200 || guarded.moderations.Load() != 1 || guarded.chats.Load() != 1 || got.Header().Get("X-Gateway-Quota-Reservation") == "" {
				t.Fatalf("budget with room: %d moderations=%d chats=%d %s", got.Code, guarded.moderations.Load(), guarded.chats.Load(), got.Body.String())
			}
			var state string
			if err := guarded.conn.QueryRow(context.Background(), `SELECT state FROM gateway_quota_reservations WHERE request_id=$1`, tc.requestID).Scan(&state); err != nil || state != "settled" {
				t.Fatalf("guarded reservation %q %v", state, err)
			}
		})
	}
}

// The precheck refuses only what the admission refuses. Around the
// boundary, with R tokens left of a per-day ceiling, the guarded request
// (whose reservation is F tokens, at least the precheck's lower bound L) is
// answered exactly as the same request without the guardrail: served from
// R = F, refused below. The moderation check is skipped only below L, where
// the admission refuses whatever the guardrails do to the text; between L
// and F the check runs and the admission refuses after it.
func TestModerationGuardrailQuotaPrecheckNeverRefusesWhatAdmissionAdmitsWithPostgres(t *testing.T) {
	const limit = 1_000_000
	policy := config.QuotaPolicy{ID: "edge_tpd", Subject: "key", SubjectID: "test", TPD: limit}
	setup := func(disabled bool) *moderationGuard {
		return newModerationGuard(t, []string{"tpm_limits", "tpd_limits"}, func(c *config.Config) {
			c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{policy}}
			c.Guardrails[0].Disabled = disabled
		})
	}
	// F: what the admission reserves for this request.
	probe := setup(false)
	if got := probe.chat("edge-probe"); got.Code != 200 {
		t.Fatalf("probe: %d %s", got.Code, got.Body.String())
	}
	var reserved int64
	if err := probe.conn.QueryRow(context.Background(), `SELECT reserved_tokens FROM gateway_quota_reservations WHERE request_id='edge-probe'`).Scan(&reserved); err != nil {
		t.Fatal(err)
	}
	lower := int64(quotaInputAllowance + 8)
	if reserved <= lower+1 {
		t.Fatalf("reservation %d is not above the lower bound %d: the table cannot tell them apart", reserved, lower)
	}
	for _, left := range []int64{reserved + 1, reserved, reserved - 1, lower + 1, lower, lower - 1, 1, 0, -1} {
		t.Run(fmt.Sprintf("%d left", left), func(t *testing.T) {
			guarded, reference := setup(false), setup(true)
			for _, g := range []*moderationGuard{guarded, reference} {
				g.fillQuota(t, "key", "test", "tokens_day", limit-left)
			}
			got, want := guarded.chat("edge"), reference.chat("edge")
			sameAnswer(t, got, want)
			if admitted := left >= reserved; admitted != (want.Code == 200) {
				t.Fatalf("with %d left of a %d reservation the admission answered %d", left, reserved, want.Code)
			}
			checked := int32(1)
			if left < lower {
				checked = 0
			}
			if guarded.moderations.Load() != checked {
				t.Fatalf("with %d left (lower bound %d) the check ran %d times, want %d", left, lower, guarded.moderations.Load(), checked)
			}
		})
	}
}

// The precheck counts only what cannot free before the reservation runs. A
// minute window may end first, so a full minute counter never refuses by
// its content; a day counter does, unless it ends within the margin. Open
// reservations may settle lower or be released, so they do not count until
// they settle. An amount over the limit by itself refuses in every window.
// Nothing is reserved or changed.
func TestQuotaPrecheckCountsOnlyWhatCannotFreeWithPostgres(t *testing.T) {
	ctx := context.Background()
	refused := func(t *testing.T, err error, dimension string) {
		t.Helper()
		exceeded, ok := err.(*store.QuotaExceeded)
		if !ok || exceeded.PolicyID != "free_check" || exceeded.Dimension != dimension {
			t.Fatalf("want a %s refusal, got %v", dimension, err)
		}
	}
	setup := func(t *testing.T, policy config.QuotaPolicy) (*moderationGuard, config.QuotaConfig, func(input int64) store.QuotaAdmission) {
		g := newModerationGuard(t, []string{"tpm_limits", "tpd_limits"}, func(c *config.Config) {
			c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{policy}}
		})
		p := g.s.base.Providers[0]
		return g, g.s.config.Load().Quotas, func(input int64) store.QuotaAdmission {
			return store.QuotaAdmission{ID: corekit.RandomHex(16), RequestID: "free-" + corekit.RandomHex(4), KeyID: "test", TeamID: "platform", Model: "public", ProviderID: p.ID, UpstreamModel: "upstream-model", Connection: config.QuotaConnection(p), InputTokens: input, OutputTokens: 8, EnforceTPM: true, EnforceTPD: true}
		}
	}
	t.Run("windows", func(t *testing.T) {
		g, quotas, admission := setup(t, config.QuotaPolicy{ID: "free_check", Subject: "key", SubjectID: "test", TPM: 10000, TPD: 20000})
		g.fillQuota(t, "key", "test", "tokens", 10000)
		if err := g.db.PrecheckQuota(ctx, quotas, admission(4096), 0); err != nil {
			t.Fatalf("a full minute counter was reported: %v", err)
		}
		refused(t, g.db.PrecheckQuota(ctx, quotas, admission(20000), 2*time.Minute), "tokens")
		g.fillQuota(t, "key", "test", "tokens_day", 20000)
		refused(t, g.db.PrecheckQuota(ctx, quotas, admission(4096), 0), "tokens_day")
		if err := g.db.PrecheckQuota(ctx, quotas, admission(4096), 48*time.Hour); err != nil {
			t.Fatalf("a full day counter that ends within the margin was reported: %v", err)
		}
		var reservations int
		var used int64
		if err := g.conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_quota_reservations), (SELECT COALESCE(sum(used),0) FROM gateway_quota_counters)`).Scan(&reservations, &used); err != nil || reservations != 0 || used != 2*10000+2*20000 {
			t.Fatalf("precheck changed state: reservations=%d used=%d %v", reservations, used, err)
		}
	})
	t.Run("open reservations", func(t *testing.T) {
		g, quotas, admission := setup(t, config.QuotaPolicy{ID: "free_check", Subject: "key", SubjectID: "test", TPD: 10000})
		// Another request in flight holds 9008 of the 10000 tokens.
		open, err := g.db.ReserveQuota(ctx, quotas, admission(9000))
		if err != nil || open == nil {
			t.Fatalf("reserve: %v %v", open, err)
		}
		if err := g.db.PrecheckQuota(ctx, quotas, admission(4096), 0); err != nil {
			t.Fatalf("an open reservation was counted as spent: %v", err)
		}
		if _, err := g.db.ReserveQuota(ctx, quotas, admission(4096)); err == nil {
			t.Fatal("the admission itself should refuse while the reservation is open")
		}
		// Settled at what it reserved, the tokens are spent for good.
		if err := g.db.SettleQuotaTokens(ctx, open.ID, &config.QuotaTokens{Input: 9000, Output: 8}, true, false); err != nil {
			t.Fatal(err)
		}
		refused(t, g.db.PrecheckQuota(ctx, quotas, admission(4096), 0), "tokens_day")
	})
	t.Run("counter below its open reservations", func(t *testing.T) {
		// A billing reconciliation lowers a money counter below what its
		// unknown reservation still lists. Nothing settled is known then;
		// the month window a daily budget also charges has no limit, and
		// must not overflow into a refusal.
		g := newModerationGuard(t, []string{"budget_limits"}, func(c *config.Config) {
			c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "free_check", Subject: "key", SubjectID: "test", BudgetUSD: "1", BudgetPeriod: "day"}}}
			c.Quotas.Rates = []config.QuotaRate{{ProviderID: "upstream", Model: "upstream-model", Connection: config.QuotaConnection(c.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "free-v1"}}
		})
		p := g.s.base.Providers[0]
		quotas := g.s.config.Load().Quotas
		admission := func(input int64) store.QuotaAdmission {
			return store.QuotaAdmission{ID: corekit.RandomHex(16), RequestID: "free-" + corekit.RandomHex(4), KeyID: "test", TeamID: "platform", Model: "public", ProviderID: p.ID, UpstreamModel: "upstream-model", Connection: config.QuotaConnection(p), InputTokens: input, OutputTokens: 8, EnforceBudget: true}
		}
		if open, err := g.db.ReserveQuota(ctx, quotas, admission(9000)); err != nil || open == nil {
			t.Fatalf("reserve: %v %v", open, err)
		}
		if _, err := g.conn.Exec(ctx, `UPDATE gateway_quota_counters SET used=0`); err != nil {
			t.Fatal(err)
		}
		if err := g.db.PrecheckQuota(ctx, quotas, admission(4096), 0); err != nil {
			t.Fatalf("a counter below its open reservations was reported: %v", err)
		}
		if _, err := g.db.ReserveQuota(ctx, quotas, admission(4096)); err != nil {
			t.Fatalf("the admission admits it: %v", err)
		}
	})
}

// exhaustedBudget is a guarded gateway whose key's daily budget is spent.
func exhaustedBudget(t *testing.T, disabled bool, configure func(*config.Config), flags ...string) *moderationGuard {
	t.Helper()
	limit, err := config.QuotaDecimalUnits("1")
	if err != nil {
		t.Fatal(err)
	}
	g := newModerationGuard(t, append([]string{"budget_limits"}, flags...), func(c *config.Config) {
		c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "spent", Subject: "key", SubjectID: "test", BudgetUSD: "1", BudgetPeriod: "day"}}}
		c.Quotas.Rates = []config.QuotaRate{{ProviderID: "upstream", Model: "upstream-model", Connection: config.QuotaConnection(c.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "spent-v1"}}
		c.Guardrails[0].Disabled = disabled
		configure(c)
	})
	g.fillQuota(t, "key", "test", "day", limit)
	return g
}

func (g *moderationGuard) post(path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	g.s.Handler().ServeHTTP(w, r)
	return w
}

// The precheck runs on the operations path too: a native Responses request
// under a spent budget answers the admission's 429 before the check.
func TestModerationGuardrailQuotaPrecheckOnNativeResponsesWithPostgres(t *testing.T) {
	const body = `{"model":"public","max_output_tokens":8,"input":"plan a picnic","store":false}`
	responses := func(c *config.Config) { c.Models[0].Capabilities = []string{"responses"} }
	guarded, reference := exhaustedBudget(t, false, responses, "openai_responses"), exhaustedBudget(t, true, responses, "openai_responses")
	got, want := guarded.post("/v1/responses", body), reference.post("/v1/responses", body)
	sameAnswer(t, got, want)
	if got.Code != 429 || got.Header().Get("X-Gateway-Quota-Policy") != "spent" || guarded.moderations.Load() != 0 || guarded.chats.Load() != 0 {
		t.Fatalf("native responses under a spent budget: %d moderations=%d calls=%d %s", got.Code, guarded.moderations.Load(), guarded.chats.Load(), got.Body.String())
	}
}

// What guardrails never change keeps its own refusal: a request over the
// item limit of the quota settings is refused 422 by the admission, spent
// budget or not, so the precheck does not turn it into a 429 (the bound
// keeps the request's shape; a mask never adds or removes items).
func TestModerationGuardrailQuotaPrecheckKeepsProfileRefusalsWithPostgres(t *testing.T) {
	const body = `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"plan a picnic"},{"role":"assistant","content":"where?"},{"role":"user","content":"a park"}]}`
	twoItems := func(c *config.Config) { c.Quotas.Settings = &config.QuotaSettings{MaxItems: 2} }
	guarded, reference := exhaustedBudget(t, false, twoItems), exhaustedBudget(t, true, twoItems)
	got, want := guarded.post("/v1/chat/completions", body), reference.post("/v1/chat/completions", body)
	if got.Code != 422 || want.Code != 422 || got.Body.String() != want.Body.String() || !strings.Contains(got.Body.String(), "item_limit") {
		t.Fatalf("over the item limit under a spent budget: guarded %d %s, without the guardrail %d %s", got.Code, got.Body.String(), want.Code, want.Body.String())
	}
}

// A request over the whole limit of a ceiling that is not the caller's own
// takes the path of a full window, step for step: on a token ceiling the
// moderation check runs, then the admission refuses both with the same 429.
// Before, the precheck refused the request over the whole limit without the
// check, which told the two apart by timing and by the moderation call. (The
// two answers' bodies are compared in
// TestQuotaRefusalOverAnotherSubjectsWholeLimitRevealsNothing.)
func TestModerationGuardrailOverAnotherSubjectsWholeLimitTakesTheFullWindowPathWithPostgres(t *testing.T) {
	for name, tc := range map[string]struct{ tpm, used int64 }{"over the whole limit": {100, 0}, "a full window": {100000, 100000}} {
		t.Run(name, func(t *testing.T) {
			g := newModerationGuard(t, []string{"tpm_limits"}, func(c *config.Config) {
				c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "model_tpm", Subject: "model", SubjectID: "public", TPM: tc.tpm}}}
			})
			if tc.used > 0 {
				g.fillQuota(t, "model", "public", "tokens", tc.used)
			}
			got := g.chat("model-tpm")
			if got.Code != 429 || !strings.Contains(got.Body.String(), `"quota_exceeded"`) || got.Header().Get("X-Gateway-Quota-Policy") != "model_tpm" || g.moderations.Load() != 1 || g.chats.Load() != 0 {
				t.Fatalf("%d moderations=%d chats=%d %v %s", got.Code, g.moderations.Load(), g.chats.Load(), got.Header(), got.Body.String())
			}
		})
	}
}
