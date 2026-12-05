package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// The recovery bounds are refused before any database work, and a single
// charge whose settlement names another reservation than its event is
// refused before any write.
func TestSingleChargeRefusesBadBoundsAndLinks(t *testing.T) {
	s := &Store{}
	for _, c := range []struct {
		limit int
		grace time.Duration
	}{{0, time.Minute}, {501, time.Minute}, {1, time.Second}} {
		if _, err := s.ResumeDurableCharges(context.Background(), c.limit, c.grace); !errors.Is(err, ErrConflict) {
			t.Fatalf("%+v accepted: %v", c, err)
		}
	}
	id := "0123456789abcdef0123456789abcdef"
	e := UsageEvent{KeyID: "k", Operation: "chat", Model: "m", Status: 200, QuotaReservationID: id}
	for _, c := range []ChargeSettlement{{}, {ReservationID: "fedcba9876543210fedcba9876543210"}} {
		if err := s.FinalizeDurableCharge(context.Background(), id, e, nil, false, c); !errors.Is(err, ErrConflict) {
			t.Fatalf("settlement %q for event %q accepted: %v", c.ReservationID, e.QuotaReservationID, err)
		}
	}
	e.QuotaReservationID = "not-hex"
	if err := s.FinalizeDurableCharge(context.Background(), id, e, nil, false, ChargeSettlement{ReservationID: "not-hex"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("malformed reservation accepted: %v", err)
	}
}
