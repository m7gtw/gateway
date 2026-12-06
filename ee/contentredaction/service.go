package contentredaction

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
)

// maxServiceRunes bounds what one record sends to the detection service;
// a larger record keeps the essential level and says it is incomplete.
const maxServiceRunes = 512 << 10

// leafSeparator keeps two texts from reading as one sentence.
const leafSeparator = "\n\n"

var serviceClient = &http.Client{
	// No redirects: the URL is the operator's, and a redirect could send
	// personal data elsewhere.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	// timeout-policy:outbound idle connections to the operator's redaction service, not a database step
	Transport: &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 8, IdleConnTimeout: time.Minute},
}

type analyzeRequest struct {
	Text     string `json:"text"`
	Language string `json:"language"`
}

type analyzeResult struct {
	EntityType string  `json:"entity_type"`
	Start      int     `json:"start"`
	End        int     `json:"end"`
	Score      float64 `json:"score"`
}

// callService sends every leaf of the record in one call and adds the
// service's findings to each leaf. Offsets come back in characters (Unicode
// code points), as Presidio counts them, and are turned into bytes here.
func (r *run) callService(ctx context.Context, svc config.ContentRedactionService) error {
	if svc.URL == "" {
		return errors.New("no detection service is configured")
	}
	starts := make([]int, len(r.leaves)) // rune offset of each leaf
	var b strings.Builder
	runes := 0
	for i, l := range r.leaves {
		if i > 0 {
			b.WriteString(leafSeparator)
			runes += len(leafSeparator)
		}
		starts[i] = runes
		b.WriteString(l)
		runes += utf8.RuneCountInString(l)
	}
	if runes > maxServiceRunes {
		return fmt.Errorf("the record has %d characters, more than the %d sent to the service", runes, maxServiceRunes)
	}
	body, err := json.Marshal(analyzeRequest{Text: b.String(), Language: svc.Language})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(svc.TimeoutMS)*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, svc.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := serviceClient.Do(req)
	if err != nil {
		return errors.New("the service did not answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the service answered %d", resp.StatusCode)
	}
	var results []analyzeResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&results); err != nil {
		return errors.New("the service answer is not a list of findings")
	}
	for _, res := range results {
		entity := serviceEntity(res.EntityType)
		if entity == "" || res.Score < svc.Threshold || !r.wanted(entity) || res.End <= res.Start {
			continue
		}
		// The leaf that holds the finding; a finding across two leaves is
		// cut to the first.
		i := len(starts) - 1
		for i > 0 && starts[i] > res.Start {
			i--
		}
		leaf := r.leaves[i]
		from, to := res.Start-starts[i], res.End-starts[i]
		n := utf8.RuneCountInString(leaf)
		if from < 0 || from >= n {
			continue
		}
		if to > n {
			to = n
		}
		bs, be := byteOffset(leaf, from), byteOffset(leaf, to)
		if value := strings.TrimSpace(leaf[bs:be]); value == "" || isMarker(value) {
			continue
		}
		r.findings[i] = append(r.findings[i], finding{start: bs, end: be, entity: entity, rank: rankService})
	}
	return nil
}

// byteOffset turns a rune offset into a byte offset.
func byteOffset(s string, runes int) int {
	if runes <= 0 {
		return 0
	}
	n := 0
	for i := range s {
		if n == runes {
			return i
		}
		n++
	}
	return len(s)
}

func isMarker(s string) bool {
	return strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") && !strings.ContainsAny(s[1:len(s)-1], " []")
}

// serviceEntity maps the service's entity names to ours; unknown ones are
// dropped.
func serviceEntity(t string) string {
	t = strings.ToUpper(strings.TrimSpace(t))
	switch t {
	case "PERSON", "PER", "NAME", "PERSON_NAME", "FULL_NAME":
		return "PERSON"
	case "LOCATION", "LOC", "ADDRESS", "STREET_ADDRESS", "LOCATION_ADDRESS":
		return "LOCATION"
	case "EMAIL", "EMAIL_ADDRESS":
		return "EMAIL_ADDRESS"
	case "PHONE", "PHONE_NUMBER":
		return "PHONE_NUMBER"
	case "CREDIT_CARD", "CARD_NUMBER", "CREDIT_CARD_NUMBER":
		return "CREDIT_CARD"
	case "IBAN", "IBAN_CODE":
		return "IBAN_CODE"
	case "IP", "IP_ADDRESS":
		return "IP_ADDRESS"
	case "BR_CPF", "CPF":
		return "BR_CPF"
	case "BR_CNPJ", "CNPJ":
		return "BR_CNPJ"
	}
	switch {
	case strings.Contains(t, "PASSPORT"):
		return "PASSPORT"
	case strings.Contains(t, "ID"), strings.Contains(t, "SSN"), strings.Contains(t, "NIF"), strings.Contains(t, "TAX"),
		strings.Contains(t, "LICEN"), strings.Contains(t, "MEDICAL"), strings.Contains(t, "HEALTH"), strings.Contains(t, "NATIONAL"):
		return "ID_NUMBER"
	}
	return ""
}
