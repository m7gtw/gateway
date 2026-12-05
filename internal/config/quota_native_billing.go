package config

// Native cost reports are aggregate exports. Their published schemas do not
// identify individual gateway inferences; normalization never manufactures IDs.
import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

type NativeQuotaBillingImport struct {
	ID          string            `json:"id"`
	Source      string            `json:"source"`
	AccountID   string            `json:"account_id"`
	ProviderID  string            `json:"provider_id"`
	Connection  string            `json:"connection"`
	PeriodStart time.Time         `json:"period_start"`
	PeriodEnd   time.Time         `json:"period_end"`
	Coverage    string            `json:"coverage"`
	Pages       []json.RawMessage `json:"pages"`
}

type nativeCostPage struct {
	Object   string            `json:"object"`
	Data     []json.RawMessage `json:"data"`
	HasMore  *bool             `json:"has_more"`
	NextPage *string           `json:"next_page"`
}

// NormalizeNativeQuotaBilling imports complete, bounded pages selected by an
// operator. It does not fetch a credential or certify invoice completeness.
func NormalizeNativeQuotaBilling(in NativeQuotaBillingImport) (QuotaBillingImport, error) {
	out := QuotaBillingImport{ID: in.ID, Source: in.Source, AccountID: in.AccountID, PeriodStart: in.PeriodStart, PeriodEnd: in.PeriodEnd, Currency: "USD", Coverage: in.Coverage}
	fail := func() (QuotaBillingImport, error) {
		return QuotaBillingImport{}, fmt.Errorf("invalid or incomplete native billing export")
	}
	if len(in.Pages) < 1 || len(in.Pages) > 32 || !quotaID.MatchString(in.ProviderID) || !quotaConnection.MatchString(in.Connection) {
		return fail()
	}
	remaining := 20000
	totalBytes := 0
	for _, page := range in.Pages {
		totalBytes += len(page)
		if totalBytes > 512<<10 || !utf8.Valid(page) {
			return fail()
		}
		decoder := json.NewDecoder(bytes.NewReader(page))
		decoder.UseNumber()
		if nativeBillingJSONValue(decoder, 0, &remaining) != nil {
			return fail()
		}
		if _, err := decoder.Token(); err != io.EOF {
			return fail()
		}
	}
	raw, e := json.Marshal(in.Pages)
	if e != nil || len(raw) > 512<<10 {
		return fail()
	}
	hash := sha256.Sum256(raw)
	out.SourceSHA256 = hex.EncodeToString(hash[:])
	switch in.Source {
	case "openai_costs":
		out.SourceURL = "https://developers.openai.com/api/reference/resources/admin/subresources/organization/subresources/usage/methods/costs"
	case "anthropic_costs":
		out.SourceURL = "https://platform.claude.com/docs/en/api/beta/organization/cost_report/retrieve"
	case "google_billing_export":
		out.SourceURL = "https://docs.cloud.google.com/billing/docs/how-to/export-data-bigquery-tables/detailed-usage"
	default:
		return fail()
	}
	seen := map[string]bool{}
	cursors := map[string]bool{}
	add := func(row json.RawMessage, start, end time.Time, model, kind, amount, description string) error {
		if start.IsZero() || !end.After(start) || start.Before(in.PeriodStart) || end.After(in.PeriodEnd) {
			return fmt.Errorf("row outside selected usage interval")
		}
		if model == "" {
			model = "[aggregate]"
		}
		var canonical any
		dec := json.NewDecoder(bytes.NewReader(row))
		dec.UseNumber()
		if dec.Decode(&canonical) != nil {
			return fmt.Errorf("invalid row")
		}
		b, _ := json.Marshal(canonical)
		h := sha256.Sum256(append([]byte(start.UTC().Format(time.RFC3339Nano)+"/"+end.UTC().Format(time.RFC3339Nano)+"/"+kind+"/"), b...))
		id := hex.EncodeToString(h[:])
		if seen[id] {
			return fmt.Errorf("duplicate cost row")
		}
		seen[id] = true
		out.Lines = append(out.Lines, QuotaBillingLine{ID: id, ProviderID: in.ProviderID, Connection: in.Connection, UpstreamModel: model, Kind: kind, AmountUSD: amount, Description: description})
		if len(out.Lines) > 1000 {
			return fmt.Errorf("too many billing lines")
		}
		return nil
	}
	for pi, p := range in.Pages {
		if in.Source == "google_billing_export" {
			var rows []json.RawMessage
			if json.Unmarshal(p, &rows) != nil || len(rows) == 0 {
				return fail()
			}
			for _, row := range rows {
				var r struct {
					Account  string      `json:"billing_account_id"`
					Cost     json.Number `json:"cost"`
					Currency string      `json:"currency"`
					Kind     string      `json:"cost_type"`
					Start    time.Time   `json:"usage_start_time"`
					End      time.Time   `json:"usage_end_time"`
					Credits  []struct {
						Amount json.Number `json:"amount"`
						ID     string      `json:"id"`
					} `json:"credits"`
					Invoice struct {
						Month string `json:"month"`
					} `json:"invoice"`
				}
				if json.Unmarshal(row, &r) != nil || r.Account != in.AccountID || r.Currency != "USD" || !nativeBillingMonth.MatchString(r.Invoice.Month) || r.Invoice.Month[:4] < "1970" {
					return fail()
				}
				amount, err := nativeBillingAmount(r.Cost.String(), 1)
				if err != nil {
					return fail()
				}
				kind := "charge"
				switch r.Kind {
				case "regular":
					if strings.HasPrefix(amount, "-") {
						kind = "adjustment"
					}
				case "tax":
					kind = "tax"
				case "adjustment", "rounding_error":
					kind = "adjustment"
				default:
					return fail()
				}
				if add(row, r.Start, r.End, "", kind, amount, "Google billing invoice month "+r.Invoice.Month) != nil {
					return fail()
				}
				for ci, c := range r.Credits {
					a, err := nativeBillingAmount(c.Amount.String(), 1)
					if err != nil || strings.HasPrefix(a, "-") == false && a != "0" {
						return fail()
					}
					creditRow, _ := json.Marshal(struct {
						Row   json.RawMessage `json:"row"`
						Index int             `json:"credit_index"`
					}{row, ci})
					if add(creditRow, r.Start, r.End, "", "credit", a, "Google billing credit") != nil {
						return fail()
					}
				}
			}
			continue
		}
		var page nativeCostPage
		if json.Unmarshal(p, &page) != nil || page.HasMore == nil {
			return fail()
		}
		if *page.HasMore != (pi < len(in.Pages)-1) {
			return fail()
		}
		if *page.HasMore {
			if page.NextPage == nil || *page.NextPage == "" || cursors[*page.NextPage] {
				return fail()
			}
			cursors[*page.NextPage] = true
		} else if page.NextPage != nil && *page.NextPage != "" {
			return fail()
		}
		if in.Source == "openai_costs" && page.Object != "page" {
			return fail()
		}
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
				return fail()
			}
			start, end := b.Starting, b.Ending
			if in.Source == "openai_costs" {
				if b.Object != "bucket" || b.Start == nil || b.End == nil {
					return fail()
				}
				start = time.Unix(*b.Start, 0).UTC()
				end = time.Unix(*b.End, 0).UTC()
			}
			for _, row := range b.Results {
				var model, amount, description string
				if in.Source == "openai_costs" {
					var r struct {
						Object string `json:"object"`
						Amount *struct {
							Value    json.Number `json:"value"`
							Currency string      `json:"currency"`
						} `json:"amount"`
						LineItem *string `json:"line_item"`
					}
					if json.Unmarshal(row, &r) != nil || r.Object != "organization.costs.result" || r.Amount == nil || r.Amount.Currency != "usd" {
						return fail()
					}
					amount, e = nativeBillingAmount(r.Amount.Value.String(), 1)
					if r.LineItem != nil {
						description = *r.LineItem
					}
				} else {
					var r struct {
						Amount      string  `json:"amount"`
						Currency    string  `json:"currency"`
						Model       *string `json:"model"`
						Description *string `json:"description"`
					}
					if json.Unmarshal(row, &r) != nil || r.Currency != "USD" {
						return fail()
					}
					amount, e = nativeBillingAmount(r.Amount, 100)
					if r.Model != nil {
						model = *r.Model
					}
					if r.Description != nil {
						description = *r.Description
					}
				}
				if e != nil {
					return fail()
				}
				kind := "charge"
				if strings.HasPrefix(amount, "-") {
					kind = "adjustment"
				}
				if add(row, start, end, model, kind, amount, description) != nil {
					return fail()
				}
			}
		}
	}
	if e = ValidateBillingImport(out); e != nil {
		return QuotaBillingImport{}, e
	}
	return out, nil
}

// Real OpenAI cost exports carry decimals with up to ~40 fractional digits
// (zero padded) and zero written as 0E-NNNN; both are exact. Length stays
// bounded (64) and exactness at 1e-12 USD is still required below.
var nativeBillingDecimal = lazyregexp.New(`^-?(0|[1-9][0-9]{0,12})(\.[0-9]{1,48})?([eE][+-]?[0-9]{1,4})?$`)
var nativeBillingMonth = lazyregexp.New(`^[0-9]{4}(0[1-9]|1[0-2])$`)

// The normalizer also serves non-HTTP callers. Do not rely on the admin
// transport to reject duplicate fields, malformed UTF-8 or unbounded nesting.
func nativeBillingJSONValue(d *json.Decoder, depth int, remaining *int) error {
	*remaining = *remaining - 1
	if depth > 12 || *remaining < 0 {
		return fmt.Errorf("native billing JSON bounds")
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	delimiter, container := token.(json.Delim)
	if !container {
		return nil
	}
	var close json.Delim
	switch delimiter {
	case '{':
		close = '}'
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			folded := strings.ToLower(name)
			if !ok || seen[folded] {
				return fmt.Errorf("ambiguous native billing JSON field")
			}
			seen[folded] = true
			if err := nativeBillingJSONValue(d, depth+1, remaining); err != nil {
				return err
			}
		}
	case '[':
		close = ']'
		for d.More() {
			if err := nativeBillingJSONValue(d, depth+1, remaining); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("invalid native billing JSON delimiter")
	}
	closing, err := d.Token()
	if err != nil || closing != close {
		return fmt.Errorf("invalid native billing JSON closing delimiter")
	}
	return nil
}

func nativeBillingAmount(s string, divisor int64) (string, error) {
	if len(s) == 0 || len(s) > 64 || !nativeBillingDecimal.MatchString(s) {
		return "", fmt.Errorf("missing decimal amount")
	}
	if exp := strings.IndexAny(s, "eE"); exp >= 0 && strings.Trim(strings.TrimPrefix(s[:exp], "-"), "0.") != "" {
		// A non-zero mantissa with a long exponent is never an exact cent
		// amount; refuse it before building a huge rational.
		if n, err := strconv.Atoi(strings.TrimPrefix(s[exp+1:], "+")); err != nil || n > 24 || n < -24 {
			return "", fmt.Errorf("decimal exponent out of range")
		}
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return "", fmt.Errorf("invalid decimal amount")
	}
	r.Quo(r, big.NewRat(divisor, 1))
	r.Mul(r, big.NewRat(1_000_000_000_000, 1))
	if !r.IsInt() || !r.Num().IsInt64() {
		return "", fmt.Errorf("amount exceeds exact USD precision")
	}
	n := r.Num().Int64()
	if n < -1_000_000_000_000_000_000 || n > 1_000_000_000_000_000_000 {
		return "", fmt.Errorf("amount exceeds USD limit")
	}
	out := SignedQuotaUSD(n)
	_, e := BillingUSDUnits(out)
	return out, e
}
