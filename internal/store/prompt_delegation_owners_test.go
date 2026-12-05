package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

type promptDelegationOwnerTx struct {
	pgx.Tx
	t       *testing.T
	err     error
	queried bool
}

func (tx *promptDelegationOwnerTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.t.Helper()
	if !strings.Contains(sql, "deleted_at IS NULL FOR SHARE") || len(args) != 1 || args[0] != "team-one" {
		tx.t.Fatal("owner lookup lost live team predicate or exact identity")
	}
	tx.queried = true
	return promptDelegationOwnerRow{err: tx.err}
}

type promptDelegationOwnerRow struct{ err error }

func (r promptDelegationOwnerRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*(dest[0].(*string)) = "team-one"
	return nil
}
func TestPromptDelegationOwnerReferenceErrorClassification(t *testing.T) {
	storage := errors.New("synthetic storage failure")
	for _, tc := range []struct {
		name         string
		lookup, want error
	}{
		{"existing", nil, nil},
		{"missing", pgx.ErrNoRows, ErrPromptDelegationInvalid},
		{"deleted", pgx.ErrNoRows, ErrPromptDelegationInvalid},
		{"wrapped_missing", errors.Join(errors.New("synthetic wrapper"), pgx.ErrNoRows), ErrPromptDelegationInvalid},
		{"storage", storage, storage},
		{"cancelled", context.Canceled, context.Canceled},
		{"deadline", context.DeadlineExceeded, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &promptDelegationOwnerTx{t: t, err: tc.lookup}
			got := validatePromptDelegationOwners(context.Background(), tx, config.PromptDelegations{{Team: "team-one", Actions: []string{"prompts:write"}}})
			if !tx.queried || got != tc.want {
				t.Fatalf("owner validation returned %v; want %v", got, tc.want)
			}
		})
	}
}
