package cloudauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeIMDS answers like the EC2 instance metadata service with IMDSv2: a
// session token from PUT, then the role name and its credentials only with
// that token.
func fakeIMDS(t *testing.T, role, document string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var unauthorized atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/latest/api/token":
			if r.Header.Get("X-Aws-Ec2-Metadata-Token-Ttl-Seconds") == "" {
				w.WriteHeader(400)
				return
			}
			w.Write([]byte("imds-session-token"))
		case r.Header.Get("X-Aws-Ec2-Metadata-Token") != "imds-session-token":
			unauthorized.Add(1)
			w.WriteHeader(401)
		case r.URL.Path == "/latest/meta-data/iam/security-credentials/":
			w.Write([]byte(role + "\n"))
		case r.URL.Path == "/latest/meta-data/iam/security-credentials/"+role:
			w.Write([]byte(document))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &unauthorized
}

// An EC2 instance role is a credential source of its own ("instance"),
// read through IMDSv2 without running any program. Found on the real VPC
// endpoint test: before, the gateway could only reach an instance role
// through the AWS CLI.
func TestAWSInstanceRole(t *testing.T) {
	doc := `{"Code":"Success","Type":"AWS-HMAC","AccessKeyId":"ASIAINSTANCE","SecretAccessKey":"secret","Token":"session","Expiration":"2026-10-30T18:00:00Z"}`
	srv, unauthorized := fakeIMDS(t, "gw-parity-test-box", doc)
	ran := false
	env := Env{Getenv: func(string) string { return "" }, AWSIMDS: srv.URL,
		Now:     func() time.Time { return time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC) },
		Command: func(context.Context, string, ...string) ([]byte, error) { ran = true; return nil, nil }}
	creds, err := NewAWS("instance", "us-east-1", "", env).Credentials(context.Background())
	if err != nil || creds.AccessKeyID != "ASIAINSTANCE" || creds.SessionToken != "session" || creds.Expires.IsZero() {
		t.Fatalf("%+v %v", creds, err)
	}
	if ran || unauthorized.Load() != 0 {
		t.Fatalf("ran a program (%v) or skipped the IMDSv2 token (%d)", ran, unauthorized.Load())
	}
	// A role name that is not a plain IAM name never reaches a URL.
	bad, _ := fakeIMDS(t, "../../user-data", doc)
	env.AWSIMDS = bad.URL
	if _, err := NewAWS("instance", "us-east-1", "", env).Credentials(context.Background()); err == nil {
		t.Fatal("a path in the role name was followed")
	}
	// No metadata service (not on EC2): a clear error, quickly.
	env.AWSIMDS = "http://127.0.0.1:1"
	if _, err := NewAWS("instance", "us-east-1", "", env).Credentials(context.Background()); err == nil || !strings.Contains(err.Error(), "instance metadata") {
		t.Fatalf("no IMDS: %v", err)
	}
	// A failed role document is refused.
	failed, _ := fakeIMDS(t, "r", `{"Code":"AssumeRoleUnauthorizedAccess","Message":"x"}`)
	env.AWSIMDS = failed.URL
	if _, err := NewAWS("instance", "us-east-1", "", env).Credentials(context.Background()); err == nil {
		t.Fatal("a failed credentials document was accepted")
	}
}
