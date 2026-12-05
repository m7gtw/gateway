package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Billing imports are an immutable normalized copy of operator-provided provider
// exports, never proof of an unsent inference or an authenticated provider feed.
type QuotaBillingImport struct {
	ID           string             `json:"id"`
	Source       string             `json:"source"`
	SourceURL    string             `json:"source_url"`
	SourceSHA256 string             `json:"source_sha256"`
	AccountID    string             `json:"account_id"`
	PeriodStart  time.Time          `json:"period_start"`
	PeriodEnd    time.Time          `json:"period_end"`
	Currency     string             `json:"currency"`
	Coverage     string             `json:"coverage"`
	Lines        []QuotaBillingLine `json:"lines"`
}
type QuotaBillingLine struct {
	ID                string `json:"id"`
	ProviderID        string `json:"provider_id"`
	Connection        string `json:"connection"`
	UpstreamModel     string `json:"upstream_model"`
	InferenceID       string `json:"inference_id,omitempty"`
	ProviderRequestID string `json:"provider_request_id,omitempty"`
	Kind              string `json:"kind"`
	AmountUSD         string `json:"amount_usd"`
	Description       string `json:"description,omitempty"`
}

var billingExternalID = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)
var billingUSD = lazyregexp.New(`^-?(0|[1-9][0-9]{0,6})(\.[0-9]{1,12})?$`)

func BillingUSDUnits(s string) (int64, error) {
	if !billingUSD.MatchString(s) || s == "-0" || strings.HasPrefix(s, "-0.") && strings.Trim(s[3:], "0") == "" {
		return 0, fmt.Errorf("amount must be canonical USD decimal with at most twelve fractional places")
	}
	neg := strings.HasPrefix(s, "-")
	r, ok := new(big.Rat).SetString(strings.TrimPrefix(s, "-"))
	if !ok {
		return 0, fmt.Errorf("invalid billing decimal")
	}
	r.Mul(r, big.NewRat(1_000_000_000_000, 1))
	if !r.IsInt() || !r.Num().IsInt64() || r.Num().Sign() < 0 || r.Num().Int64() > 1_000_000_000_000_000_000 {
		return 0, fmt.Errorf("billing amount exceeds 1000000 USD or precision")
	}
	n := r.Num().Int64()
	var e error
	if neg {
		n = -n
	}
	return n, e
}
func SignedQuotaUSD(n int64) string {
	if n < 0 {
		return "-" + QuotaUSD(-n)
	}
	return QuotaUSD(n)
}
func BillingImportFingerprint(v QuotaBillingImport) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func ValidateBillingImport(v QuotaBillingImport) error {
	if !quotaID.MatchString(v.ID) || !billingExternalID.MatchString(v.AccountID) || !quotaConnection.MatchString(v.SourceSHA256) {
		return fmt.Errorf("canonical import/account IDs and source SHA256 required")
	}
	switch v.Source {
	case "openai_costs", "anthropic_costs", "google_billing_export", "provider_export", "anthropic_cost_connector", "openai_cost_connector":
	default:
		return fmt.Errorf("unknown billing source")
	}
	u, e := url.Parse(v.SourceURL)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(v.SourceURL) > 512 {
		return fmt.Errorf("source URL must be public HTTPS reference without credentials, query or fragment")
	}
	if v.Currency != "USD" || (v.Coverage != "partial" && v.Coverage != "complete_export") {
		return fmt.Errorf("USD and explicit partial or complete_export coverage required")
	}
	if v.PeriodStart.IsZero() || !v.PeriodEnd.After(v.PeriodStart) || v.PeriodEnd.Sub(v.PeriodStart) > 366*24*time.Hour || v.PeriodStart.Location() != time.UTC || v.PeriodEnd.Location() != time.UTC {
		return fmt.Errorf("billing interval must be UTC, increasing and at most 366 days")
	}
	if len(v.Lines) < 1 || len(v.Lines) > 1000 {
		return fmt.Errorf("import must contain 1–1000 lines")
	}
	seen := map[string]bool{}
	for _, l := range v.Lines {
		if !billingExternalID.MatchString(l.ID) || seen[l.ID] || !quotaID.MatchString(l.ProviderID) || !quotaConnection.MatchString(l.Connection) || l.UpstreamModel == "" || len(l.UpstreamModel) > 256 || strings.ContainsAny(l.UpstreamModel, "\r\n\x00") {
			return fmt.Errorf("billing lines require unique external ID, exact provider connection and model")
		}
		seen[l.ID] = true
		if l.ProviderRequestID != "" && !billingExternalID.MatchString(l.ProviderRequestID) {
			return fmt.Errorf("invalid native provider request ID")
		}
		if l.InferenceID != "" && !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(l.InferenceID) {
			return fmt.Errorf("inference ID must be server internal 32-character ID")
		}
		if l.Kind != "charge" && l.Kind != "credit" && l.Kind != "tax" && l.Kind != "adjustment" {
			return fmt.Errorf("unknown billing line kind")
		}
		n, e := BillingUSDUnits(l.AmountUSD)
		if e != nil || l.Kind == "credit" && n > 0 || (l.Kind == "charge" || l.Kind == "tax") && n < 0 {
			return fmt.Errorf("invalid signed USD amount for line kind")
		}
		if len(l.Description) > 256 || strings.ContainsAny(l.Description, "\r\n\x00") {
			return fmt.Errorf("description must be bounded metadata without control characters")
		}
	}
	b, _ := json.Marshal(v)
	if len(b) > 512<<10 {
		return fmt.Errorf("import exceeds 512KiB")
	}
	return nil
}
