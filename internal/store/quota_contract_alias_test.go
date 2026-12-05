package store

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/durability"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

func TestQuotaContractAliasesAndExactArithmetic(t *testing.T) {
	if ErrQuotaProfile != quotarepo.ErrQuotaProfile || ErrQuotaFinanceProof != quotarepo.ErrQuotaFinanceProof || ErrDurableUsageUnavailable != durability.ErrUnavailable {
		t.Fatal("shared quota error identity changed")
	}
	if !errors.Is(&QuotaProfileLimit{Reason: "items"}, ErrQuotaProfile) || !errors.Is(pgx.ErrNoRows, quotarepo.ErrNotFound) {
		t.Fatal("quota typed/no-row error compatibility changed")
	}
	measured := QuotaMeasurement{InputTokens: 9, OutputTokens: 4, CacheReadTokens: 3, CacheWriteTokens: 2, CacheWrite1hTokens: 1}
	if got := measured.Tokens(); got.Input != 9 || got.Output != 4 || got.CacheRead != 3 || got.CacheWrite != 2 || got.CacheWrite1h != 1 {
		t.Fatal("measurement lost captured cache/token split")
	}
	if financeDecimal("18446744073709551615") != "18446744.073709551615" {
		t.Fatal("financial aggregate lost precision above int64")
	}
	if !quotaOver(math.MaxInt64, math.MaxInt64-1, 0) || quotaOver(math.MaxInt64, math.MaxInt64-1, 1) {
		t.Fatal("overrun tolerance overflowed exact integer comparison")
	}
	start, end := quotaWindow(time.Date(2024, 2, 29, 23, 59, 59, 0, time.UTC), "month")
	if !start.Equal(time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)) || !end.Equal(time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("financial month window lost UTC leap-day boundary")
	}
	p := config.QuotaPolicy{Subject: "end_user", SubjectID: "team", BudgetPeriod: "day"}
	for _, item := range []struct {
		id   string
		want bool
	}{{"team/alice", true}, {"team/bob", true}, {"team", false}, {"team/", false}, {"team_other/alice", false}, {"foreign/team/alice", false}} {
		if got := quotarepo.AlertApplies(p, quotarepo.Charge{Subject: "end_user", SubjectID: item.id, Dimension: "day"}); got != item.want {
			t.Fatalf("end-user threshold crossed subject boundary for %q", item.id)
		}
	}
}
