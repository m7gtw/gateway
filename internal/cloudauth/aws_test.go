package cloudauth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// The AWS CLI source answers for "process", "cli" and "auto" without other
// identities; "cli" used to be refused as an unknown source, so log
// destinations and secret managers configured with it never authenticated.
func TestAWSCLISource(t *testing.T) {
	var calls [][]string
	env := Env{
		Getenv: func(string) string { return "" },
		Now:    func() time.Time { return time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC) },
		Command: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			return []byte(`{"Version":1,"AccessKeyId":"AKIATEST","SecretAccessKey":"secret","SessionToken":"token","Expiration":"2026-10-27T13:00:00Z"}`), nil
		},
	}
	for _, mode := range []string{"cli", "process", "auto", ""} {
		calls = nil
		creds, err := NewAWS(mode, "us-east-1", "lab", env).Credentials(context.Background())
		if err != nil || creds.AccessKeyID != "AKIATEST" || creds.SessionToken != "token" || creds.Expires.IsZero() {
			t.Fatalf("%q: %+v %v", mode, creds, err)
		}
		if len(calls) != 1 || strings.Join(calls[0], " ") != "aws configure export-credentials --format process --profile lab" {
			t.Fatalf("%q: command %v", mode, calls)
		}
	}
	env.Command = func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("expired") }
	if _, err := NewAWS("cli", "us-east-1", "", env).Credentials(context.Background()); err == nil || !strings.Contains(err.Error(), "aws login") {
		t.Fatalf("expired session: %v", err)
	}
	if _, err := NewAWS("nonsense", "us-east-1", "", env).Credentials(context.Background()); err == nil {
		t.Fatal("unknown source accepted")
	}
	// A profile that looks like an option never reaches the CLI.
	ran := false
	env.Command = func(context.Context, string, ...string) ([]byte, error) { ran = true; return nil, nil }
	for _, profile := range []string{"--debug", "-p", "a b", "x;y"} {
		if _, err := NewAWS("cli", "us-east-1", profile, env).Credentials(context.Background()); err == nil || ran {
			t.Fatalf("profile %q: err %v, ran %v", profile, err, ran)
		}
	}
}
