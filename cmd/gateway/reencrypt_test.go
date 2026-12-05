package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/store"
)

func TestReencryptArgumentsRequireExplicitOfflineApply(t *testing.T) {
	for _, args := range [][]string{{"reencrypt", "--check"}, {"reencrypt", "--apply", "--offline"}} {
		var b bytes.Buffer
		if refuseArguments(args, &b) {
			t.Fatal("valid mode refused", args)
		}
	}
	for _, args := range [][]string{{"reencrypt"}, {"reencrypt", "--apply"}, {"reencrypt", "--offline"}, {"reencrypt", "--check", "--offline"}, {"reencrypt", "--apply", "--offline", "extra"}, {"reencrypt", "--apply", "--offline=true"}} {
		var out, err bytes.Buffer
		called := false
		code := run(args, func(string) string { called = true; return "" }, &out, &err)
		if code != 2 || called || !strings.Contains(err.String(), "usage:") {
			t.Fatal("unsafe command reached configuration", args, code)
		}
	}
}
func TestReencryptUnknownOutcomeNeverClaimsRollback(t *testing.T) {
	for _, test := range []struct {
		err    error
		cancel error
		reason string
	}{{store.ErrReencryptOutcomeUnknown, context.Canceled, "commit_outcome_unknown"}, {store.ErrReencryptBusy, nil, "writers_not_quiesced"}, {store.ErrReencryptValue, nil, "ciphertext_invalid_or_oversized"}, {errors.New("private SQL and credential must not leak"), context.Canceled, "cancelled_or_deadline"}} {
		var out bytes.Buffer
		logReencryptFailureContext(slog.New(slog.NewJSONHandler(&out, nil)), context.Background(), test.err, test.cancel)
		var row map[string]any
		if json.Unmarshal(out.Bytes(), &row) != nil || row["reason"] != test.reason {
			t.Fatal("failure classification")
		}
		if _, ok := row["applied"]; ok || strings.Contains(out.String(), "private SQL") {
			t.Fatal("misleading outcome or raw error")
		}
	}
}
