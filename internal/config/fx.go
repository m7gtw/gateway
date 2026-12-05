package config

import (
	"fmt"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// FXConfig (fx_display) tunes the display currency layer. The ledger,
// budgets and enforcement stay in USD; amounts are converted only for
// display, with daily ECB reference rates a background job fetches. Read
// on every cycle and request.
type FXConfig struct {
	// DefaultDisplayCurrency is the gateway default (USD unless set); a
	// user or organization preference overrides it.
	DefaultDisplayCurrency string `yaml:"default_display_currency,omitempty" json:"default_display_currency,omitempty"`
	// RefreshInterval is how often each replica fetches the ECB daily
	// rates (1h..24h; default 6h).
	RefreshInterval string `yaml:"refresh_interval,omitempty" json:"refresh_interval,omitempty"`
	// StaleAfter is how old the latest rate date may be before amounts are
	// shown in USD with a notice (24h..336h; default 96h, which spans a
	// weekend plus a holiday).
	StaleAfter string `yaml:"stale_after,omitempty" json:"stale_after,omitempty"`
	// PriceRates converts a price a provider publishes in another
	// currency to the USD the ledger keeps: units of that currency per US
	// dollar. Maritaca AI publishes in BRL; without an entry the default
	// FXDefaultPriceRates applies. The rate in force when a request is sent
	// is frozen with its rate, so a later change never revalues it.
	PriceRates map[string]string `yaml:"price_rates,omitempty" json:"price_rates,omitempty"`
}

// FXDefaultPriceRates are the conversion rates used when fx.price_rates
// does not set one: BRL from the ECB reference rates of 2026-11-27 (BRL
// 6.0246 and USD 1.0957 per euro). Set your own: the gateway never
// fetches it, so the rate stays the one you approved.
var FXDefaultPriceRates = map[string]string{"BRL": "5.4984"}

var fxPriceRate = lazyregexp.New(`^(0|[1-9][0-9]{0,5})(\.[0-9]{1,6})?$`)

// EffectivePriceRates are the conversion rates in force: the defaults,
// replaced by fx.price_rates where it sets one.
func (f FXConfig) EffectivePriceRates() map[string]string {
	out := map[string]string{}
	for k, v := range FXDefaultPriceRates {
		out[k] = v
	}
	for k, v := range f.PriceRates {
		out[k] = v
	}
	return out
}

// FXPriceRate is the configured or default units of currency per USD, and
// whether the gateway has one.
func (f FXConfig) FXPriceRate(currency string) (string, bool) {
	if rate, ok := f.PriceRates[currency]; ok {
		return rate, true
	}
	rate, ok := FXDefaultPriceRates[currency]
	return rate, ok
}

// FXCurrencies are the currencies the ECB publishes reference rates for,
// plus EUR and USD, with their ISO 4217 minor units.
var FXCurrencies = map[string]int{
	"USD": 2, "EUR": 2, "JPY": 0, "BGN": 2, "CZK": 2, "DKK": 2, "GBP": 2, "HUF": 2, "PLN": 2, "RON": 2,
	"SEK": 2, "CHF": 2, "ISK": 0, "NOK": 2, "TRY": 2, "AUD": 2, "BRL": 2, "CAD": 2, "CNY": 2, "HKD": 2,
	"IDR": 2, "ILS": 2, "INR": 2, "KRW": 0, "MXN": 2, "MYR": 2, "NZD": 2, "PHP": 2, "SGD": 2, "THB": 2, "ZAR": 2,
}

// FXDefaultCurrency is the effective gateway default.
func (f FXConfig) FXDefaultCurrency() string {
	if f.DefaultDisplayCurrency == "" {
		return "USD"
	}
	return f.DefaultDisplayCurrency
}

func (f FXConfig) RefreshEvery() time.Duration {
	d, _ := boundedDuration(f.RefreshInterval, 6*time.Hour, time.Hour, 24*time.Hour)
	return d
}

func (f FXConfig) StaleAfterDuration() time.Duration {
	d, _ := boundedDuration(f.StaleAfter, 96*time.Hour, 24*time.Hour, 336*time.Hour)
	return d
}

// ValidateFX checks the bounds, even with the flag off.
func (c *Config) ValidateFX() error {
	if _, ok := FXCurrencies[c.FX.FXDefaultCurrency()]; !ok {
		return fmt.Errorf("fx.default_display_currency must be USD, EUR or an ECB reference currency")
	}
	if _, ok := boundedDuration(c.FX.RefreshInterval, 6*time.Hour, time.Hour, 24*time.Hour); !ok {
		return fmt.Errorf("fx.refresh_interval must be a duration from 1h to 24h")
	}
	if _, ok := boundedDuration(c.FX.StaleAfter, 96*time.Hour, 24*time.Hour, 336*time.Hour); !ok {
		return fmt.Errorf("fx.stale_after must be a duration from 24h to 336h")
	}
	for currency, rate := range c.FX.PriceRates {
		if _, ok := FXCurrencies[currency]; !ok || currency == "USD" {
			return fmt.Errorf("fx.price_rates: %q must be EUR or an ECB reference currency other than USD", currency)
		}
		if !fxPriceRate.MatchString(rate) || strings.Trim(rate, "0.") == "" {
			return fmt.Errorf("fx.price_rates.%s must be a positive decimal string, up to 6 integer digits and 6 decimal places (units of %s per USD)", currency, currency)
		}
	}
	return nil
}
