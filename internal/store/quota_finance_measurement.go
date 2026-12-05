package store

import (
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

// A checksum proves content consistency, not approval of its semantics. Reads,
// imports and recovery revalidate against the rate captured by the reservation;
// a later price/allowlist change cannot authorize an old response model.
func financeMeasurementValid(m QuotaMeasurement, rate *config.QuotaRate) bool {
	return quotarepo.FinanceMeasurementValid(m, rate)
}
