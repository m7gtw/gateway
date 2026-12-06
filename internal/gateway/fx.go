package gateway

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// Display currency (fx_display). A background job fetches the ECB
// daily reference rates (never the request path), stores them with their
// date and source, and keeps the latest day in memory. Amounts stay in USD
// everywhere money is decided; responses and the console add a converted
// display value labelled with the rate date, or say why they show USD.

const (
	ecbDailyURL = "https://www.ecb.europa.eu/stats/eurofxref/eurofxref-daily.xml"
	ecbSource   = "ecb"
)

type fxState struct {
	mu     sync.RWMutex
	latest *store.FXRates
	// sourceURL replaces the ECB URL in tests only.
	sourceURL string
}

func (s *Server) fxRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/fx", s.fxStatus)
	mux.HandleFunc("PUT /api/admin/fx/preference", s.putFXPreference)
	mux.HandleFunc("GET /api/admin/fx/budget-conversions", s.listFXBudgetConversions)
}

// ecbEnvelope is the ECB daily file: one dated cube of EUR-based rates.
type ecbEnvelope struct {
	Cube struct {
		Day []struct {
			Time  string `xml:"time,attr"`
			Rates []struct {
				Currency string `xml:"currency,attr"`
				Rate     string `xml:"rate,attr"`
			} `xml:"Cube"`
		} `xml:"Cube"`
	} `xml:"Cube"`
}

var ecbDate = lazyregexp.New(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
var ecbRate = lazyregexp.New(`^[0-9]{1,8}(\.[0-9]{1,8})?$`)

// parseECBDaily converts the EUR-based file into units per USD, exactly:
// per_usd(X) = rate(X) / rate(USD), and per_usd(EUR) = 1 / rate(USD),
// rounded half to even at 10 decimal places. A file without a USD rate,
// with a malformed date or rate, or with more than one day is refused.
func parseECBDaily(data []byte) (store.FXRates, error) {
	var env ecbEnvelope
	if err := xml.Unmarshal(data, &env); err != nil {
		return store.FXRates{}, fmt.Errorf("ecb file: %w", err)
	}
	if len(env.Cube.Day) != 1 || !ecbDate.MatchString(env.Cube.Day[0].Time) {
		return store.FXRates{}, errors.New("ecb file: expected one dated day")
	}
	day := env.Cube.Day[0]
	if _, err := time.Parse("2006-01-02", day.Time); err != nil {
		return store.FXRates{}, errors.New("ecb file: invalid date")
	}
	eur := map[string]*big.Rat{}
	for _, r := range day.Rates {
		if _, known := config.FXCurrencies[r.Currency]; !known || r.Currency == "EUR" {
			continue
		}
		if !ecbRate.MatchString(r.Rate) {
			return store.FXRates{}, fmt.Errorf("ecb file: invalid rate for %s", r.Currency)
		}
		v, ok := new(big.Rat).SetString(r.Rate)
		if !ok || v.Sign() <= 0 {
			return store.FXRates{}, fmt.Errorf("ecb file: invalid rate for %s", r.Currency)
		}
		eur[r.Currency] = v
	}
	usd, ok := eur["USD"]
	if !ok {
		return store.FXRates{}, errors.New("ecb file: no USD rate")
	}
	out := store.FXRates{Source: ecbSource, RateDate: day.Time, PerUSD: map[string]string{"USD": "1", "EUR": roundDecimal(new(big.Rat).Inv(usd), 10)}}
	for currency, v := range eur {
		if currency != "USD" {
			out.PerUSD[currency] = roundDecimal(new(big.Rat).Quo(v, usd), 10)
		}
	}
	return out, nil
}

// roundDecimal rounds half to even at places decimals, without trailing
// zeros.
func roundDecimal(v *big.Rat, places int) string {
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(places)), nil)
	scaled := new(big.Rat).Mul(v, new(big.Rat).SetInt(scale))
	q, rem := new(big.Int).QuoRem(scaled.Num(), scaled.Denom(), new(big.Int))
	twice := new(big.Int).Mul(new(big.Int).Abs(rem), big.NewInt(2))
	if c := twice.Cmp(scaled.Denom()); c > 0 || c == 0 && q.Bit(0) == 1 {
		if scaled.Sign() < 0 {
			q.Sub(q, big.NewInt(1))
		} else {
			q.Add(q, big.NewInt(1))
		}
	}
	text := new(big.Rat).SetFrac(q, scale).FloatString(places)
	if strings.Contains(text, ".") {
		text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	}
	if text == "-0" {
		text = "0"
	}
	return text
}

// StartFXRates runs the background fetch on fx.refresh_interval.
func (s *Server) StartFXRates(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer corekit.RecoverWorker(s.log, "fxRates")
		for {
			next := s.config.Load().FX.RefreshEvery()
			if s.refreshFXRates(ctx) {
				// Queued and not fetched yet: reload again soon, so
				// a replica that did not run the job does not wait a full
				// interval for the new day.
				next = min(next, time.Minute)
			}
			timer := time.NewTimer(next)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
	return done
}

// refreshFXRates fetches today's file, stores it and reloads the latest
// stored day. A failed fetch keeps the stored day: its date then ages
// into stale, and nothing is guessed.
func (s *Server) refreshFXRates(parent context.Context) (pending bool) {
	if s.store == nil || !s.config.Load().FeatureOn("fx_display") {
		return false
	}
	// Each database step has the background bound; the fetch from the ECB
	// has its own.
	ctx, cancel := s.backgroundStoreContext(parent, 5*time.Second)
	defer cancel()
	// With durable queues one replica fetches per slot (fx_refresh);
	// this replica only reloads what is stored.
	if queued, done := s.enqueueFXRefresh(ctx, time.Now()); queued {
		s.reloadFXRates(ctx)
		return !done
	}
	// timeout-policy:outbound the ECB's daily reference rates file
	fetch, cancelFetch := context.WithTimeout(parent, 20*time.Second)
	rates, err := s.fetchECBDaily(fetch)
	cancelFetch()
	if err != nil {
		if parent.Err() == nil {
			s.log.WarnContext(parent, "fx_rates_fetch_failed", "source", ecbSource, "error", upstreamCause(err))
		}
	} else {
		write, cancelWrite := s.backgroundStoreContext(parent, 5*time.Second)
		if err := s.store.StoreFXRates(write, rates); err != nil {
			s.log.WarnContext(parent, "fx_rates_store_failed", "source", ecbSource, "error", err)
		}
		cancelWrite()
	}
	reload, cancelReload := s.backgroundStoreContext(parent, 5*time.Second)
	defer cancelReload()
	s.reloadFXRates(reload)
	return false
}

// reloadFXRates reads the latest stored day into this replica.
func (s *Server) reloadFXRates(ctx context.Context) {
	latest, ok, err := s.store.LatestFXRates(ctx, ecbSource)
	if err != nil {
		s.log.WarnContext(ctx, "fx_rates_read_failed", "source", ecbSource, "error", err)
		return
	}
	if ok {
		s.fx.mu.Lock()
		s.fx.latest = &latest
		s.fx.mu.Unlock()
	}
}

func (s *Server) fetchECBDaily(ctx context.Context) (store.FXRates, error) {
	url := ecbDailyURL
	if s.fx.sourceURL != "" {
		url = s.fx.sourceURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return store.FXRates{}, err
	}
	resp, err := s.catalogClient.Do(req)
	if err != nil {
		return store.FXRates{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return store.FXRates{}, fmt.Errorf("ecb status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return store.FXRates{}, err
	}
	return parseECBDaily(data)
}

// fxDisplay is the conversion a response is labelled with. Status is usd
// (the display currency is USD), ok, stale or missing; only ok converts.
type fxDisplay struct {
	Currency string `json:"currency"`
	Status   string `json:"status"`
	PerUSD   string `json:"per_usd,omitempty"`
	RateDate string `json:"rate_date,omitempty"`
	Source   string `json:"source,omitempty"`
	Notice   string `json:"notice,omitempty"`
	// Chosen is the currency the viewer asked for, and From where it came
	// (user, organization or gateway).
	Chosen string `json:"chosen"`
	From   string `json:"from"`
}

// fxDisplayFor resolves the session's display currency and its rate.
func (s *Server) fxDisplayFor(ctx context.Context, r *http.Request) *fxDisplay {
	c := s.current(r)
	if !c.FeatureOn("fx_display") || s.store == nil {
		return nil
	}
	session, _ := s.readSession(r)
	d := &fxDisplay{Chosen: c.FX.FXDefaultCurrency(), From: "gateway"}
	org := session.OrganizationID
	if org == "" && session.UserID != "" {
		org, _ = s.store.ConsoleUserOrganization(ctx, session.UserID)
	}
	if user, orgPref, err := s.store.FXPreferences(ctx, session.UserID, org); err == nil {
		if orgPref != "" {
			d.Chosen, d.From = orgPref, "organization"
		}
		if user != "" {
			d.Chosen, d.From = user, "user"
		}
	}
	s.fx.mu.RLock()
	latest := s.fx.latest
	s.fx.mu.RUnlock()
	return resolveFXDisplay(d, latest, c.FX.StaleAfterDuration(), time.Now())
}

func resolveFXDisplay(d *fxDisplay, latest *store.FXRates, staleAfter time.Duration, now time.Time) *fxDisplay {
	d.Currency = "USD"
	if d.Chosen == "USD" {
		d.Status = "usd"
		return d
	}
	if latest == nil {
		d.Status, d.Notice = "missing", "No exchange rate is available yet; amounts are shown in USD"
		return d
	}
	day, err := time.Parse("2006-01-02", latest.RateDate)
	perUSD, ok := latest.PerUSD[d.Chosen]
	if err != nil || !ok {
		d.Status, d.Notice = "missing", "No exchange rate for "+d.Chosen+"; amounts are shown in USD"
		return d
	}
	d.RateDate, d.Source = latest.RateDate, latest.Source
	// A reference rate is published for a day; it counts from the end of it.
	if now.Sub(day.Add(24*time.Hour)) > staleAfter {
		d.Status, d.Notice = "stale", "The latest exchange rate ("+latest.RateDate+") is too old; amounts are shown in USD"
		return d
	}
	d.Currency, d.Status, d.PerUSD = d.Chosen, "ok", perUSD
	return d
}

// convertUSD converts an exact USD decimal for display, rounded half to
// even to the currency's minor units; "" when it cannot.
func convertUSD(amount string, d *fxDisplay) string {
	if d == nil || d.Status != "ok" || amount == "" {
		return ""
	}
	usd, ok := new(big.Rat).SetString(amount)
	rate, ok2 := new(big.Rat).SetString(d.PerUSD)
	if !ok || !ok2 {
		return ""
	}
	places := config.FXCurrencies[d.Currency]
	text := roundDecimal(new(big.Rat).Mul(usd, rate), places)
	if places > 0 {
		if i := strings.IndexByte(text, '.'); i < 0 {
			text += "." + strings.Repeat("0", places)
		} else {
			text += strings.Repeat("0", places-(len(text)-i-1))
		}
	}
	return text
}

func (s *Server) fxReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).FeatureOn("fx_display") {
		problem(w, 404, "feature_disabled", "Display currency is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Display currency storage unavailable", errNoStorage)
		return false
	}
	return true
}

func (s *Server) fxStatus(w http.ResponseWriter, r *http.Request) {
	if !s.fxReady(w, r, false) {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	session, _ := s.readSession(r)
	org := session.OrganizationID
	if org == "" && session.UserID != "" {
		org, _ = s.store.ConsoleUserOrganization(ctx, session.UserID)
	}
	user, orgPref, err := s.store.FXPreferences(ctx, session.UserID, org)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Display currency unavailable", err)
		return
	}
	s.fx.mu.RLock()
	latest := s.fx.latest
	s.fx.mu.RUnlock()
	currencies := make([]string, 0, len(config.FXCurrencies))
	for code := range config.FXCurrencies {
		currencies = append(currencies, code)
	}
	sort.Strings(currencies)
	fxConfig := s.current(r).FX
	writeCatalogJSON(w, 200, map[string]any{
		// The three fx.* settings under their YAML names. The
		// durations are the effective ones, the bounded defaults filled in,
		// so the console shows what the refresh job and the stale check run
		// with, not the empty string of an unset key.
		"default_display_currency": fxConfig.FXDefaultCurrency(),
		"refresh_interval":         fxConfig.RefreshEvery().String(),
		"stale_after":              fxConfig.StaleAfterDuration().String(),
		// Units per USD that convert prices published in another currency,
		// defaults filled in.
		"price_rates":           fxConfig.EffectivePriceRates(),
		"user_currency":         user,
		"organization_currency": orgPref,
		"organization_id":       org,
		"display":               s.fxDisplayFor(ctx, r),
		"rates":                 latest,
		"currencies":            currencies,
		"ledger_currency":       "USD",
	})
}

func (s *Server) putFXPreference(w http.ResponseWriter, r *http.Request) {
	if !s.fxReady(w, r, true) {
		return
	}
	var input struct {
		Scope          string `json:"scope"`
		Currency       string `json:"currency"`
		OrganizationID string `json:"organization_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF {
		problem(w, 400, "invalid_request", "Invalid JSON")
		return
	}
	if _, ok := config.FXCurrencies[input.Currency]; input.Currency != "" && !ok {
		problem(w, 422, "invalid_currency", "currency is USD, EUR or an ECB reference currency, or empty to clear")
		return
	}
	session, _ := s.readSession(r)
	var kind, id string
	switch input.Scope {
	case "user":
		if session.UserID == "" || input.OrganizationID != "" {
			problem(w, 422, "invalid_scope", "A personal preference needs a named console user; shared sessions use the gateway default")
			return
		}
		kind, id = "user", session.UserID
	case "organization":
		// A global admin sets any organization; an organization admin only
		// its own.
		switch {
		case session.OrganizationID != "" && (input.OrganizationID == "" || input.OrganizationID == session.OrganizationID):
			id = session.OrganizationID
		case session.OrganizationID == "" && session.Role == "admin" && session.CustomRoleID == "" && input.OrganizationID != "":
			id = input.OrganizationID
		default:
			problem(w, 403, "organization_forbidden", "Only a global admin, or an organization admin for its own organization, sets an organization display currency")
			return
		}
		ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
		_, err := s.store.GetOrganization(ctx, id)
		cancel()
		if err != nil {
			problem(w, 404, "organization_not_found", "Organization not found")
			return
		}
		kind = "organization"
	default:
		problem(w, 422, "invalid_scope", "scope is user or organization")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.store.SetFXPreference(ctx, kind, id, input.Currency, requestIDOf(r)); err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Display currency could not be saved", err)
		return
	}
	writeCatalogJSON(w, 200, map[string]any{"scope": kind, "id": id, "currency": input.Currency, "display": s.fxDisplayFor(ctx, r)})
}

func (s *Server) listFXBudgetConversions(w http.ResponseWriter, r *http.Request) {
	if !s.fxReady(w, r, false) {
		return
	}
	policy := r.URL.Query().Get("policy_id")
	if policy == "" || len(policy) > 128 {
		problem(w, 400, "invalid_policy", "policy_id is required")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	items, err := s.store.FXBudgetConversions(ctx, policy, 50)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Budget conversions unavailable", err)
		return
	}
	writeCatalogJSON(w, 200, map[string]any{"data": items})
}

// budgetEntered is a budget typed in another currency: converted
// once, when set, at the latest fresh rate, and stored in USD.
type budgetEntered struct {
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
}

var enteredAmount = lazyregexp.New(`^(0|[1-9][0-9]{0,11})(\.[0-9]{1,6})?$`)

// takeBudgetEntered removes budget_entered from a quota policy request,
// converts it into the policy's budget_usd and returns the conversion to
// record after the policy is saved. Without the field the body is left as
// it was.
func (s *Server) takeBudgetEntered(w http.ResponseWriter, r *http.Request, raw []byte) ([]byte, *store.FXBudgetConversion, bool) {
	var root map[string]json.RawMessage
	if json.Unmarshal(raw, &root) != nil {
		return raw, nil, true
	}
	field, present := root["budget_entered"]
	if !present {
		return raw, nil, true
	}
	if !s.current(r).FeatureOn("fx_display") {
		problem(w, 422, "feature_disabled", "A budget in another currency requires fx_display")
		return nil, nil, false
	}
	var entered budgetEntered
	d := json.NewDecoder(strings.NewReader(string(field)))
	d.DisallowUnknownFields()
	if d.Decode(&entered) != nil || !enteredAmount.MatchString(entered.Amount) {
		problem(w, 400, "invalid_budget_entered", "budget_entered is {amount, currency} with a decimal amount of up to 6 decimals")
		return nil, nil, false
	}
	// The policy decoder folds case, so a folded spelling of a field could
	// shadow the converted value: only exact names are accepted here.
	for key := range root {
		if key != "policy" && key != "budget_entered" && (strings.EqualFold(key, "policy") || strings.EqualFold(key, "budget_entered")) {
			problem(w, 400, "invalid_budget_entered", "Use the exact field names")
			return nil, nil, false
		}
	}
	var policy map[string]json.RawMessage
	if json.Unmarshal(root["policy"], &policy) != nil {
		problem(w, 400, "invalid_quota_policy", "policy is required")
		return nil, nil, false
	}
	for key := range policy {
		if strings.EqualFold(key, "budget_usd") {
			problem(w, 400, "invalid_budget_entered", "Send budget_usd or budget_entered, not both")
			return nil, nil, false
		}
	}
	display := &fxDisplay{Chosen: entered.Currency}
	s.fx.mu.RLock()
	latest := s.fx.latest
	s.fx.mu.RUnlock()
	resolveFXDisplay(display, latest, s.current(r).FX.StaleAfterDuration(), time.Now())
	if entered.Currency == "USD" || display.Status != "ok" {
		reason := display.Notice
		if entered.Currency == "USD" {
			reason = "Send a USD budget as budget_usd"
		}
		problem(w, 409, "fx_rate_unavailable", reason+"; nothing was saved")
		return nil, nil, false
	}
	amount, _ := new(big.Rat).SetString(entered.Amount)
	rate, _ := new(big.Rat).SetString(display.PerUSD)
	// Half to even at the budget's 6 decimals; the stored USD value is the
	// budget from then on.
	usd := roundDecimal(new(big.Rat).Quo(amount, rate), 6)
	if usd == "0" {
		problem(w, 422, "invalid_budget_entered", "The converted budget rounds to zero")
		return nil, nil, false
	}
	policy["budget_usd"], _ = json.Marshal(usd)
	root["policy"], _ = json.Marshal(policy)
	delete(root, "budget_entered")
	out, _ := json.Marshal(root)
	return out, &store.FXBudgetConversion{BudgetUSD: usd, EnteredAmount: entered.Amount, EnteredCurrency: entered.Currency, PerUSD: display.PerUSD, RateDate: display.RateDate, Source: display.Source}, true
}

// quotaPolicySaved answers a saved quota policy, recording the currency
// conversion it was entered with, if any.
func (s *Server) quotaPolicySaved(w http.ResponseWriter, r *http.Request, version int64, policy config.QuotaPolicy, conversion *store.FXBudgetConversion) {
	out := map[string]any{"version": version, "policy": policy}
	if conversion != nil {
		conversion.PolicyID, conversion.QuotaVersion = policy.ID, version
		ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
		recorded, err := s.store.RecordFXBudgetConversion(ctx, *conversion, requestIDOf(r))
		cancel()
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "The budget was saved in USD but its conversion record failed; read it back before retrying", err)
			return
		}
		out["budget_entered"] = recorded
	}
	adminJSONResponse(w, out)
}
