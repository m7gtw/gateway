package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

type durabilitySettingTx struct {
	pgx.Tx
	setting string
}
type durabilitySettingRow string

func (r durabilitySettingRow) Scan(out ...any) error { *out[0].(*string) = string(r); return nil }
func (t durabilitySettingTx) QueryRow(context.Context, string, ...any) pgx.Row {
	return durabilitySettingRow(t.setting)
}

func TestDurableCommitRejectsDisabledFsyncBeforeAnyWrite(t *testing.T) {
	// Exec is deliberately not implemented: any write on this unsafe setting
	// would panic instead of making this inverse check accidentally pass.
	if err := durableCommitPolicy(context.Background(), durabilitySettingTx{setting: "off"}); !errors.Is(err, ErrDurableUsageUnavailable) {
		t.Fatalf("unsafe durability accepted: %v", err)
	}
}
