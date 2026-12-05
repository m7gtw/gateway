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
)

// External usage connectors. They read usage that did not
// necessarily pass through this gateway: coding tools billed to an API
// organization and organization-wide model usage. The data arrives after
// the fact, so it is reporting only: it never admits, refuses or reserves a
// request. Sources are a fixed list with fixed official origins. Further
// sources (other coding assistants) are added as new parsers here.

const (
	UsageSourceClaudeCode       = "anthropic_claude_code"
	UsageSourceOpenAICompletion = "openai_usage_completions"
	MaxUsageConnectors          = 16
	MaxUsageConnectorDays       = 31
)

var UsageConnectorSources = []string{UsageSourceClaudeCode, UsageSourceOpenAICompletion}

type UsageConnector struct {
	ID          string `yaml:"id" json:"id"`
	Source      string `yaml:"source" json:"source"`
	AdminKeyEnv string `yaml:"admin_key_env" json:"admin_key_env"`
	AccountID   string `yaml:"account_id" json:"account_id"`
	// ProviderID, optional, names the configured provider whose gateway
	// traffic may overlap this usage; it only labels possible overlap.
	ProviderID string `yaml:"provider_id,omitempty" json:"provider_id,omitempty"`
	// FinalizationHours: days that ended less than this ago are provisional.
	FinalizationHours int `yaml:"finalization_hours,omitempty" json:"finalization_hours"`
}

func (u UsageConnector) EffectiveFinalizationHours() int {
	if u.FinalizationHours == 0 {
		return DefaultBillingFinalizationHours
	}
	return u.FinalizationHours
}

func ValidateUsageConnectors(list []UsageConnector, providers []Provider) error {
	if len(list) > MaxUsageConnectors {
		return fmt.Errorf("at most %d usage connectors", MaxUsageConnectors)
	}
	known := map[string]bool{}
	for _, p := range providers {
		known[p.ID] = true
	}
	ids, accounts, credentials := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, c := range list {
		if !billingConnectorID.MatchString(c.ID) || ids[c.ID] {
			return errors.New("usage connector ids must be unique ^[a-z][a-z0-9_-]{1,31}$")
		}
		ids[c.ID] = true
		if c.Source != UsageSourceClaudeCode && c.Source != UsageSourceOpenAICompletion {
			return fmt.Errorf("usage connector %q source must be one of %s", c.ID, strings.Join(UsageConnectorSources, ", "))
		}
		if !envName.MatchString(c.AdminKeyEnv) {
			return fmt.Errorf("usage connector %q admin_key_env must be an environment variable name, not a credential", c.ID)
		}
		if !billingExternalID.MatchString(c.AccountID) {
			return fmt.Errorf("usage connector %q account_id must be a bounded identifier", c.ID)
		}
		if c.ProviderID != "" && !known[c.ProviderID] {
			return fmt.Errorf("usage connector %q provider_id must name a configured provider", c.ID)
		}
		if accounts[c.Source+"\x00"+c.AccountID] || credentials[c.Source+"\x00"+c.AdminKeyEnv] {
			return fmt.Errorf("usage connector %q repeats a source with the account or credential of another connector", c.ID)
		}
		accounts[c.Source+"\x00"+c.AccountID], credentials[c.Source+"\x00"+c.AdminKeyEnv] = true, true
		if c.FinalizationHours != 0 && (c.FinalizationHours < 1 || c.FinalizationHours > 720) {
			return fmt.Errorf("usage connector %q finalization_hours must be 1-720", c.ID)
		}
	}
	return nil
}

// ExternalUsageRecord is one normalized usage row: one day, one actor or
// key, one tool surface and one model.
type ExternalUsageRecord struct {
	Key          string    `json:"key"`
	Day          time.Time `json:"day"`
	ActorKind    string    `json:"actor_kind"`
	Actor        string    `json:"actor"`
	Tool         string    `json:"tool"`
	Model        string    `json:"model"`
	Requests     int64     `json:"requests"`
	Sessions     int64     `json:"sessions"`
	InputTokens  int64     `json:"input_tokens"`
	OutputTokens int64     `json:"output_tokens"`
	CacheRead    int64     `json:"cache_read_tokens"`
	CacheWrite   int64     `json:"cache_write_tokens"`
	// EstimatedUnits is the provider's own estimate in 1e-12 USD, nil
	// when the source reports none (it is never an invoice).
	EstimatedUnits *int64 `json:"estimated_units,omitempty"`
}

// PseudonymizeActor keeps a user's email out of the store: the gateway
// records a stable digest scoped to the connector account.
func PseudonymizeActor(account, email string) string {
	h := sha256.Sum256([]byte("external-usage-actor\x00" + account + "\x00" + strings.ToLower(strings.TrimSpace(email))))
	return "user_" + hex.EncodeToString(h[:8])
}

func usageKey(source string, parts ...string) string {
	h := sha256.New()
	h.Write([]byte(source))
	for _, p := range parts {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func boundedLabel(v string) bool {
	return len(v) <= 256 && utf8.ValidString(v) && !strings.ContainsAny(v, "\r\n\x00")
}

func nonNegative(values ...int64) bool {
	for _, v := range values {
		if v < 0 || v > 1_000_000_000_000 {
			return false
		}
	}
	return true
}

// ParseUsagePage reads one page of a usage source. day is the requested UTC
// day for the Claude Code report (one day per call); OpenAI pages carry
// their own daily buckets inside [from, to).
func ParseUsagePage(source, account string, raw []byte, from, to time.Time) ([]ExternalUsageRecord, string, bool, error) {
	fail := func(why string) ([]ExternalUsageRecord, string, bool, error) {
		return nil, "", false, fmt.Errorf("invalid %s page: %s", source, why)
	}
	if len(raw) > MaxBillingConnectorPageBytes || !utf8.Valid(raw) {
		return fail("size or encoding")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	remaining := 60000
	if nativeBillingJSONValue(decoder, 0, &remaining) != nil {
		return fail("structure")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fail("trailing data")
	}
	var page connectorPage
	if json.Unmarshal(raw, &page) != nil || page.HasMore == nil {
		return fail("missing has_more")
	}
	next := ""
	if page.NextPage != nil {
		next = *page.NextPage
	}
	if *page.HasMore && (next == "" || len(next) > 512) {
		return fail("cursor")
	}
	var out []ExternalUsageRecord
	switch source {
	case UsageSourceClaudeCode:
		for _, item := range page.Data {
			var r struct {
				Date  string `json:"date"`
				Actor struct {
					Type   string `json:"type"`
					Email  string `json:"email_address"`
					APIKey string `json:"api_key_name"`
				} `json:"actor"`
				CustomerType string `json:"customer_type"`
				TerminalType string `json:"terminal_type"`
				CoreMetrics  struct {
					Sessions int64 `json:"num_sessions"`
				} `json:"core_metrics"`
				Models []struct {
					Model  string `json:"model"`
					Tokens struct {
						Input         int64 `json:"input"`
						Output        int64 `json:"output"`
						CacheRead     int64 `json:"cache_read"`
						CacheCreation int64 `json:"cache_creation"`
					} `json:"tokens"`
					Cost *struct {
						Currency string      `json:"currency"`
						Amount   json.Number `json:"amount"`
					} `json:"estimated_cost"`
				} `json:"model_breakdown"`
			}
			d := json.NewDecoder(bytes.NewReader(item))
			d.UseNumber()
			if d.Decode(&r) != nil {
				return fail("record")
			}
			day, err := time.Parse(time.RFC3339, r.Date)
			if err != nil {
				day, err = time.Parse("2006-01-02", r.Date)
			}
			day = day.UTC()
			if err != nil || day.Before(from) || !day.Before(to) {
				return fail("record outside the requested day")
			}
			kind, actor := r.Actor.Type, ""
			switch kind {
			case "user_actor":
				actor = PseudonymizeActor(account, r.Actor.Email)
			case "api_actor":
				actor = r.Actor.APIKey
			default:
				return fail("actor")
			}
			tool := "claude_code"
			if r.TerminalType != "" {
				tool += "/" + r.TerminalType
			}
			if r.CustomerType != "" && r.CustomerType != "api" {
				// Subscription usage, when the report carries it, stays
				// visibly apart from API-billed usage.
				tool += "/" + r.CustomerType
			}
			if !boundedLabel(actor) || !boundedLabel(tool) || !nonNegative(r.CoreMetrics.Sessions) {
				return fail("labels")
			}
			if len(r.Models) == 0 && r.CoreMetrics.Sessions > 0 {
				// Sessions without a model breakdown are kept, not dropped.
				rec := ExternalUsageRecord{Day: day.Truncate(24 * time.Hour), ActorKind: kind, Actor: actor, Tool: tool, Model: "[none]", Sessions: r.CoreMetrics.Sessions}
				rec.Key = usageKey(source, rec.Day.Format(time.RFC3339), kind, actor, tool, r.CustomerType, rec.Model)
				out = append(out, rec)
			}
			for i, m := range r.Models {
				if m.Model == "" || !boundedLabel(m.Model) || !nonNegative(m.Tokens.Input, m.Tokens.Output, m.Tokens.CacheRead, m.Tokens.CacheCreation) {
					return fail("model breakdown")
				}
				rec := ExternalUsageRecord{Day: day.Truncate(24 * time.Hour), ActorKind: kind, Actor: actor, Tool: tool, Model: m.Model, InputTokens: m.Tokens.Input, OutputTokens: m.Tokens.Output, CacheRead: m.Tokens.CacheRead, CacheWrite: m.Tokens.CacheCreation}
				if i == 0 {
					// Sessions belong to the record, not to each model.
					rec.Sessions = r.CoreMetrics.Sessions
				}
				if m.Cost != nil {
					if m.Cost.Currency != "USD" {
						return fail("currency")
					}
					// The report states estimated cost in cents.
					amount, err := nativeBillingAmount(m.Cost.Amount.String(), 100)
					if err != nil {
						return fail("estimated cost")
					}
					units, err := BillingUSDUnits(amount)
					if err != nil {
						return fail("estimated cost bounds")
					}
					rec.EstimatedUnits = &units
				}
				rec.Key = usageKey(source, rec.Day.Format(time.RFC3339), kind, actor, tool, r.CustomerType, m.Model)
				out = append(out, rec)
			}
		}
	case UsageSourceOpenAICompletion:
		if page.Object != "page" {
			return fail("object")
		}
		for _, bucket := range page.Data {
			var b struct {
				Object  string            `json:"object"`
				Start   *int64            `json:"start_time"`
				End     *int64            `json:"end_time"`
				Results []json.RawMessage `json:"results"`
			}
			if json.Unmarshal(bucket, &b) != nil || b.Object != "bucket" || b.Start == nil || b.End == nil {
				return fail("bucket")
			}
			start, end := time.Unix(*b.Start, 0).UTC(), time.Unix(*b.End, 0).UTC()
			if start.Before(from) || end.After(to) || !end.After(start) {
				return fail("bucket outside the requested period")
			}
			for _, result := range b.Results {
				var r struct {
					Object      string  `json:"object"`
					Model       *string `json:"model"`
					APIKey      *string `json:"api_key_id"`
					Project     *string `json:"project_id"`
					Source      *string `json:"api_source"`
					Batch       *bool   `json:"batch"`
					Tier        *string `json:"service_tier"`
					Requests    int64   `json:"num_model_requests"`
					Input       int64   `json:"input_tokens"`
					Output      int64   `json:"output_tokens"`
					Cached      int64   `json:"input_cached_tokens"`
					CacheWrites int64   `json:"input_cache_write_tokens"`
				}
				if json.Unmarshal(result, &r) != nil || r.Object != "organization.usage.completions.result" || !nonNegative(r.Requests, r.Input, r.Output, r.Cached, r.CacheWrites) || r.Cached > r.Input {
					return fail("result")
				}
				str := func(p *string) string {
					if p == nil {
						return ""
					}
					return *p
				}
				model := str(r.Model)
				if model == "" {
					model = "[aggregate]"
				}
				actor, kind := str(r.APIKey), "api_key"
				if actor == "" {
					actor, kind = "[organization]", "organization"
				}
				tool := "openai_api"
				if s := str(r.Source); s != "" {
					tool += "/" + s
				}
				batch := r.Batch != nil && *r.Batch
				if batch {
					tool += "/batch"
				}
				if !boundedLabel(model) || !boundedLabel(actor) || !boundedLabel(tool) || !boundedLabel(str(r.Project)) {
					return fail("labels")
				}
				rec := ExternalUsageRecord{Day: start.Truncate(24 * time.Hour), ActorKind: kind, Actor: actor, Tool: tool, Model: model, Requests: r.Requests, InputTokens: r.Input, OutputTokens: r.Output, CacheRead: r.Cached, CacheWrite: r.CacheWrites}
				rec.Key = usageKey(source, start.Format(time.RFC3339), end.Format(time.RFC3339), kind, actor, tool, str(r.Project), str(r.Tier), model)
				out = append(out, rec)
			}
		}
	default:
		return fail("source")
	}
	return out, next, *page.HasMore, nil
}

// UsageRecordsDistinct refuses a fetch whose record identity repeats. The
// Claude Code report names API actors by key name, which need not be
// unique, so for that source equal identities within one fetch are summed
// (each day is one call sequence with its cursors checked).
func UsageRecordsDistinct(source string, rows []ExternalUsageRecord) ([]ExternalUsageRecord, error) {
	index := map[string]int{}
	out := []ExternalUsageRecord{}
	for _, r := range rows {
		i, seen := index[r.Key]
		if !seen {
			index[r.Key] = len(out)
			out = append(out, r)
			continue
		}
		if source != UsageSourceClaudeCode {
			return nil, errors.New("the usage report repeats a record")
		}
		o := &out[i]
		o.Requests += r.Requests
		o.Sessions += r.Sessions
		o.InputTokens += r.InputTokens
		o.OutputTokens += r.OutputTokens
		o.CacheRead += r.CacheRead
		o.CacheWrite += r.CacheWrite
		switch {
		case o.EstimatedUnits != nil && r.EstimatedUnits != nil:
			sum := *o.EstimatedUnits + *r.EstimatedUnits
			o.EstimatedUnits = &sum
		case r.EstimatedUnits != nil:
			o.EstimatedUnits = r.EstimatedUnits
		}
		if !nonNegative(o.Requests, o.Sessions, o.InputTokens, o.OutputTokens, o.CacheRead, o.CacheWrite) {
			return nil, errors.New("the usage report exceeds its bounds")
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}
