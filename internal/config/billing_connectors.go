package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Provider cost-report connectors. A connector reads an
// official, read-only organization cost report with an administrative
// credential the operator supplies by environment variable, and imports it
// into the financial ledger. The credential is never an inference key, is
// never stored and is never shown. Sources are a fixed list with fixed
// official origins; adding one (OpenAI organization costs today, coding
// tool usage feeds later) means adding a costSource, not configuring a URL.

const (
	BillingSourceAnthropicCostReport = "anthropic_cost_report"
	BillingSourceOpenAICosts         = "openai_costs"
	MaxBillingConnectors             = 16
	DefaultBillingFinalizationHours  = 48
	DefaultBillingMaxDays            = 31
	MaxBillingConnectorPages         = 32
	MaxBillingConnectorPageBytes     = 512 << 10
	MaxBillingConnectorRows          = 1000
)

// BillingConnectorSources lists the implemented sources.
var BillingConnectorSources = []string{BillingSourceAnthropicCostReport, BillingSourceOpenAICosts}

type BillingConnector struct {
	ID          string `yaml:"id" json:"id"`
	Source      string `yaml:"source" json:"source"`
	AdminKeyEnv string `yaml:"admin_key_env" json:"admin_key_env"`
	ProviderID  string `yaml:"provider_id" json:"provider_id"`
	// AccountID is the operator's label for the provider organization; it
	// keys de-duplication together with the source.
	AccountID string `yaml:"account_id" json:"account_id"`
	// FinalizationHours: days that ended less than this ago are imported as
	// provisional (coverage partial); the provider may still revise them.
	FinalizationHours int `yaml:"finalization_hours,omitempty" json:"finalization_hours"`
	// MaxDays bounds one synchronization.
	MaxDays int `yaml:"max_days,omitempty" json:"max_days"`
}

var billingConnectorID = lazyregexp.New(`^[a-z][a-z0-9_-]{1,31}$`)

func (b BillingConnector) EffectiveFinalizationHours() int {
	if b.FinalizationHours == 0 {
		return DefaultBillingFinalizationHours
	}
	return b.FinalizationHours
}

func (b BillingConnector) EffectiveMaxDays() int {
	if b.MaxDays == 0 {
		return DefaultBillingMaxDays
	}
	return b.MaxDays
}

// ImportSource is the billing import source a connector writes. It is not
// the manual paste source, so the two are told apart, and each refuses to
// overlap the other for the same account.
func (b BillingConnector) ImportSource() string {
	return BillingConnectorImportSource(b.Source)
}

func BillingConnectorImportSource(source string) string {
	switch source {
	case BillingSourceAnthropicCostReport:
		return "anthropic_cost_connector"
	case BillingSourceOpenAICosts:
		return "openai_cost_connector"
	}
	return ""
}

// BillingManualSibling maps a connector import source to the manual paste
// source of the same report, and back.
func BillingManualSibling(source string) string {
	switch source {
	case "anthropic_cost_connector":
		return "anthropic_costs"
	case "openai_cost_connector":
		return "openai_costs"
	case "anthropic_costs":
		return "anthropic_cost_connector"
	case "openai_costs":
		return "openai_cost_connector"
	}
	return ""
}

func BillingConnectorDocURL(source string) string {
	switch source {
	case BillingSourceAnthropicCostReport, "anthropic_cost_connector":
		return "https://platform.claude.com/docs/en/api/beta/organization/cost_report/retrieve"
	case BillingSourceOpenAICosts, "openai_cost_connector":
		return "https://developers.openai.com/api/reference/resources/admin/subresources/organization/subresources/usage/methods/costs"
	}
	return ""
}

func ValidateBillingConnectors(list []BillingConnector, providers []Provider) error {
	if len(list) > MaxBillingConnectors {
		return fmt.Errorf("at most %d billing connectors", MaxBillingConnectors)
	}
	known := map[string]bool{}
	for _, p := range providers {
		known[p.ID] = true
	}
	ids := map[string]bool{}
	accounts := map[string]bool{}
	providersUsed := map[string]bool{}
	credentials := map[string]bool{}
	for _, c := range list {
		if !billingConnectorID.MatchString(c.ID) || ids[c.ID] {
			return errors.New("billing connector ids must be unique ^[a-z][a-z0-9_-]{1,31}$")
		}
		ids[c.ID] = true
		if BillingConnectorImportSource(c.Source) == "" {
			return fmt.Errorf("billing connector %q source must be one of %s", c.ID, strings.Join(BillingConnectorSources, ", "))
		}
		if !envName.MatchString(c.AdminKeyEnv) {
			return fmt.Errorf("billing connector %q admin_key_env must be an environment variable name, not a credential", c.ID)
		}
		if !known[c.ProviderID] || !quotaID.MatchString(c.ProviderID) {
			return fmt.Errorf("billing connector %q provider_id must name a configured provider with a canonical id (^[a-z][a-z0-9_-]{1,63}$)", c.ID)
		}
		if !billingExternalID.MatchString(c.AccountID) {
			return fmt.Errorf("billing connector %q account_id must be a bounded identifier", c.ID)
		}
		if accounts[c.Source+"\x00"+c.AccountID] {
			return fmt.Errorf("billing connector %q repeats a source and account of another connector", c.ID)
		}
		accounts[c.Source+"\x00"+c.AccountID] = true
		// The daily reconciliation compares one provider's charges with its
		// gateway traffic; two reports feeding one provider would make a
		// partially covered day look complete.
		if providersUsed[c.ProviderID] {
			return fmt.Errorf("billing connector %q repeats provider_id %q; one connector per provider", c.ID, c.ProviderID)
		}
		providersUsed[c.ProviderID] = true
		// The same credential under two account labels would import the
		// same organization twice.
		if credentials[c.Source+"\x00"+c.AdminKeyEnv] {
			return fmt.Errorf("billing connector %q repeats a source and admin_key_env of another connector", c.ID)
		}
		credentials[c.Source+"\x00"+c.AdminKeyEnv] = true
		if c.FinalizationHours != 0 && (c.FinalizationHours < 1 || c.FinalizationHours > 720) {
			return fmt.Errorf("billing connector %q finalization_hours must be 1-720", c.ID)
		}
		if c.MaxDays != 0 && (c.MaxDays < 1 || c.MaxDays > 92) {
			return fmt.Errorf("billing connector %q max_days must be 1-92", c.ID)
		}
	}
	return nil
}

// ConnectorCostRow is one normalized report row. Key identifies the row
// without its amount (bucket, and every descriptive field the provider
// returned), so a later revision of the same row is a correction, not a
// new charge.
type ConnectorCostRow struct {
	Key         string    `json:"key"`
	BucketStart time.Time `json:"bucket_start"`
	BucketEnd   time.Time `json:"bucket_end"`
	Model       string    `json:"model"`
	Description string    `json:"description"`
	AmountUnits int64     `json:"amount_units"`
}

type connectorPage struct {
	Object   string            `json:"object"`
	Data     []json.RawMessage `json:"data"`
	HasMore  *bool             `json:"has_more"`
	NextPage *string           `json:"next_page"`
}

// ParseConnectorPage reads one page, returning its rows and next cursor.
// Buckets must lie inside [from, to). Amounts are exact: Anthropic reports
// decimal cents, OpenAI decimal dollars; a value that is not exact at
// 1e-12 USD is refused, never rounded.
func ParseConnectorPage(source string, raw []byte, from, to time.Time) ([]ConnectorCostRow, string, bool, error) {
	fail := func(why string) ([]ConnectorCostRow, string, bool, error) {
		return nil, "", false, fmt.Errorf("invalid %s page: %s", source, why)
	}
	if len(raw) > MaxBillingConnectorPageBytes || !utf8.Valid(raw) {
		return fail("size or encoding")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	remaining := 40000
	if nativeBillingJSONValue(decoder, 0, &remaining) != nil {
		return fail("structure")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fail("trailing data")
	}
	var page connectorPage
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(&page) != nil || page.HasMore == nil {
		return fail("missing has_more")
	}
	next := ""
	if page.NextPage != nil {
		next = *page.NextPage
	}
	if *page.HasMore && (next == "" || len(next) > 512) || !*page.HasMore && next != "" && source == BillingSourceOpenAICosts {
		return fail("cursor")
	}
	if source == BillingSourceOpenAICosts && page.Object != "page" {
		return fail("object")
	}
	var rows []ConnectorCostRow
	for _, bucket := range page.Data {
		var b struct {
			Object   string            `json:"object"`
			Start    *int64            `json:"start_time"`
			End      *int64            `json:"end_time"`
			Starting time.Time         `json:"starting_at"`
			Ending   time.Time         `json:"ending_at"`
			Results  []json.RawMessage `json:"results"`
		}
		if json.Unmarshal(bucket, &b) != nil {
			return fail("bucket")
		}
		start, end := b.Starting.UTC(), b.Ending.UTC()
		if source == BillingSourceOpenAICosts {
			if b.Object != "bucket" || b.Start == nil || b.End == nil {
				return fail("bucket times")
			}
			start, end = time.Unix(*b.Start, 0).UTC(), time.Unix(*b.End, 0).UTC()
		}
		if start.IsZero() || !end.After(start) || start.Before(from) || end.After(to) {
			return fail("bucket outside the requested period")
		}
		for _, result := range b.Results {
			var fields map[string]json.RawMessage
			dr := json.NewDecoder(bytes.NewReader(result))
			dr.UseNumber()
			if dr.Decode(&fields) != nil {
				return fail("row")
			}
			var amount, model, description string
			switch source {
			case BillingSourceAnthropicCostReport:
				var r struct {
					Amount      string  `json:"amount"`
					Currency    string  `json:"currency"`
					Model       *string `json:"model"`
					Description *string `json:"description"`
				}
				if json.Unmarshal(result, &r) != nil || r.Currency != "USD" {
					return fail("currency")
				}
				a, err := nativeBillingAmount(r.Amount, 100)
				if err != nil {
					return fail("amount")
				}
				amount = a
				if r.Model != nil {
					model = *r.Model
				}
				if r.Description != nil {
					description = *r.Description
				}
				delete(fields, "amount")
			default:
				var r struct {
					Object string `json:"object"`
					Amount *struct {
						Value    json.Number `json:"value"`
						Currency string      `json:"currency"`
					} `json:"amount"`
					LineItem *string `json:"line_item"`
				}
				dn := json.NewDecoder(bytes.NewReader(result))
				dn.UseNumber()
				if dn.Decode(&r) != nil || r.Object != "organization.costs.result" || r.Amount == nil || r.Amount.Currency != "usd" {
					return fail("currency")
				}
				a, err := nativeBillingAmount(r.Amount.Value.String(), 1)
				if err != nil {
					return fail("amount")
				}
				amount = a
				if r.LineItem != nil {
					description = *r.LineItem
				}
				// The quantity is a measurement of the same row and may be
				// revised with its amount, so it is not part of the identity.
				delete(fields, "amount")
				delete(fields, "quantity")
			}
			units, err := BillingUSDUnits(amount)
			if err != nil {
				return fail("amount bounds")
			}
			keys := make([]string, 0, len(fields))
			for k := range fields {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			h := sha256.New()
			fmt.Fprintf(h, "%s\x00%s\x00%s", source, start.Format(time.RFC3339), end.Format(time.RFC3339))
			for _, k := range keys {
				var canonical any
				dc := json.NewDecoder(bytes.NewReader(fields[k]))
				dc.UseNumber()
				if dc.Decode(&canonical) != nil {
					return fail("field")
				}
				b, _ := json.Marshal(canonical)
				fmt.Fprintf(h, "\x00%s=%s", k, b)
			}
			if model == "" {
				model = "[aggregate]"
			}
			if len(model) > 256 || strings.ContainsAny(model, "\r\n\x00") || len(description) > 256 || strings.ContainsAny(description, "\r\n\x00") {
				return fail("descriptive field bounds")
			}
			rows = append(rows, ConnectorCostRow{Key: hex.EncodeToString(h.Sum(nil)), BucketStart: start, BucketEnd: end, Model: model, Description: description, AmountUnits: units})
		}
	}
	return rows, next, *page.HasMore, nil
}

// ConnectorRowsDistinct refuses a fetch in which a row identity repeats.
// Both reports page by bucket, so a repeat can only be the provider
// re-sending a bucket; summing it would count a charge twice.
func ConnectorRowsDistinct(rows []ConnectorCostRow) ([]ConnectorCostRow, error) {
	seen := map[string]bool{}
	out := append([]ConnectorCostRow(nil), rows...)
	for _, r := range out {
		if seen[r.Key] {
			return nil, errors.New("the report repeats a row")
		}
		seen[r.Key] = true
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}
