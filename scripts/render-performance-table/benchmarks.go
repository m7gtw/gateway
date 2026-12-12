package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var benchmarks = map[string]struct {
	dir   string
	write func(io.Writer, []byte) error
}{
	"trace-explorer":     {"docs/performance", explorer},
	"query-language":     {"docs/performance", explorer},
	"topics":             {"docs/performance", explorer},
	"prompt-traffic":     {"docs/performance", promptTraffic},
	"sessions-and-users": {"docs/performance", sessions},
	"otlp-ingest":        {"docs/performance", ingest},
	"span-store-engines": {"docs/benchmarks", spanEngines},
}

// Check required fields separately: decoding an omitted timing straight into
// a float would silently report zero milliseconds on a public benchmark.
func decode[T any](raw json.RawMessage, fields string) (T, error) {
	var value T
	if err := require(raw, fields); err != nil {
		return value, err
	}
	err := json.Unmarshal(raw, &value)
	return value, err
}
func records[T any](raw []json.RawMessage, fields string) ([]T, error) {
	if len(raw) == 0 {
		return nil, errors.New("no measurements")
	}
	items := make([]T, 0, len(raw))
	for i, row := range raw {
		v, err := decode[T](row, fields)
		if err != nil {
			return nil, fmt.Errorf("measurement %d: %w", i+1, err)
		}
		items = append(items, v)
	}
	return items, nil
}
func number(v float64, decimals int) string {
	text := strconv.FormatFloat(v, 'f', decimals, 64)
	whole, fraction, dot := strings.Cut(text, ".")
	if !dot {
		if whole == "-0" {
			return "0"
		}
		return grouped(whole)
	}
	return grouped(whole) + "." + fraction
}
func ms(v float64) string {
	if v < 100 {
		return number(v, 1)
	}
	return number(v, 0)
}
func title(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return ""
	}
	return string(unicode.ToUpper(r)) + s[n:]
}
