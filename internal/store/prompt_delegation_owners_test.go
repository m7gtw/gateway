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
	found   int
	queried bool
}

// QueryRow is the one owner lookup: every named team at once, live teams
// only, locked against deletion.
func (tx *promptDelegationOwnerTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.t.Helper()
	teams, _ := args[0].([]string)
	if !strings.Contains(sql, "deleted_at IS NULL") || !strings.Contains(sql, "FOR SHARE") || len(args) != 1 || len(teams) != 1 || teams[0] != "team-one" {
		tx.t.Fatal("owner lookup lost live team predicate or exact identity")
	}
	tx.queried = true
	return promptDelegationOwnerRow{err: tx.err, found: tx.found}
}

type promptDelegationOwnerRow struct {
	err   error
	found int
}

func (r promptDelegationOwnerRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*(dest[0].(*int)) = r.found
	return nil
}

func TestPromptDelegationOwnerReferenceErrorClassification(t *testing.T) {
	storage := errors.New("synthetic storage failure")
	for _, tc := range []struct {
		name         string
		found        int
		lookup, want error
	}{
		{"existing", 1, nil, nil},
		{"missing", 0, nil, ErrPromptDelegationInvalid},
		{"deleted", 0, nil, ErrPromptDelegationInvalid},
		{"wrapped_missing", 0, errors.Join(errors.New("synthetic wrapper"), pgx.ErrNoRows), ErrPromptDelegationInvalid},
		{"storage", 1, storage, storage},
		{"cancelled", 1, context.Canceled, context.Canceled},
		{"deadline", 1, context.DeadlineExceeded, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &promptDelegationOwnerTx{t: t, err: tc.lookup, found: tc.found}
			got := validatePromptDelegationOwners(context.Background(), tx, config.PromptDelegations{{Team: "team-one", Actions: []string{"prompts:write"}}})
			if !tx.queried || got != tc.want {
				t.Fatalf("owner validation returned %v; want %v", got, tc.want)
			}
		})
	}
}
