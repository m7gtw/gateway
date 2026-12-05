package clickhousestore

import (
	"context"
	"fmt"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// A missing grant is named as such, so an operator is not left with a bare
// server error retried every pass (the span copy's ALTER TTL).
func TestErrorClassNamesServerCodes(t *testing.T) {
	cases := map[string]error{
		"":                      nil,
		"access_denied":         fmt.Errorf("ensure: %w", &clickhouse.Exception{Code: 497, Message: "Not enough privileges"}),
		"authentication_failed": &clickhouse.Exception{Code: 516},
		"unknown_database":      &clickhouse.Exception{Code: 81},
		"unknown_table":         &clickhouse.Exception{Code: 60},
		"server_error":          &clickhouse.Exception{Code: 999},
		"timeout":               context.DeadlineExceeded,
	}
	for want, err := range cases {
		if got := ErrorClass(err); got != want {
			t.Errorf("%v: %q, want %q", err, got, want)
		}
	}
}
