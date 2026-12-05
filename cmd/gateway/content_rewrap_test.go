package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/store"
)

func TestContentRewrapArgumentsAreExact(t *testing.T) {
	for _, args := range [][]string{{"content-rewrap", "--check"}, {"content-rewrap", "--apply"}, {"content-rewrap", "--apply", "--unused-current-key"}} {
		var b bytes.Buffer
		if refuseArguments(args, &b) {
			t.Fatal("valid mode refused", args)
		}
	}
	for _, args := range [][]string{{"content-rewrap"}, {"content-rewrap", "--apply", "--offline"}, {"content-rewrap", "--check", "--apply"}, {"content-rewrap", "--apply=true"}, {"content-rewrap", "apply"}, {"content-rewrap", "--check", "--unused-current-key"}, {"content-rewrap", "--unused-current-key"}} {
		var out, err bytes.Buffer
		called := false
		code := run(args, func(string) string { called = true; return "" }, &out, &err)
		if code != 2 || called || !strings.Contains(err.String(), "content-rewrap (--check|--apply [--unused-current-key])") {
			t.Fatal("unsafe command reached configuration", args, code)
		}
	}
}

func TestContentRewrapFailureReasons(t *testing.T) {
	for _, test := range []struct {
		err    error
		cancel error
		reason string
	}{{store.ErrContentRewrapOutcome, context.Canceled, "commit_outcome_unknown"}, {store.ErrContentRewrapBusy, nil, "record_lock_timeout"}, {errors.New("private SQL"), context.Canceled, "cancelled_or_deadline"}, {errors.New("private SQL"), nil, "rewrap_failed"}} {
		if got := contentRewrapReason(test.err, test.cancel); got != test.reason {
			t.Fatal(got, test.reason)
		}
	}
}
