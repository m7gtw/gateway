package cloudauth

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// The get-vanilla and post-vanilla vectors from the AWS SigV4 test suite;
// the key is AWS's published example, not a credential.
func TestSignV4MatchesAWSVectors(t *testing.T) {
	creds := AWSCredentials{AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"}
	at := time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC)
	for method, want := range map[string]string{
		"GET":  "5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31",
		"POST": "5da7c1a2acd57cee7505fc6676e4e544621c30862966e37dddb68e92efbe5d6b",
	} {
		req, _ := http.NewRequest(method, "https://example.amazonaws.com/", nil)
		SignV4(req, nil, creds, "us-east-1", "service", at)
		got := req.Header.Get("Authorization")
		if !strings.HasSuffix(got, "Signature="+want) || !strings.Contains(got, "Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date,") {
			t.Fatalf("%s vector: %s", method, got)
		}
	}
}

func TestSignV4SessionTokenAndEncodedPath(t *testing.T) {
	req, _ := http.NewRequest("POST", "https://bedrock-runtime.us-east-1.amazonaws.com/model/anthropic.claude-3-haiku-20240307-v1:0/invoke", nil)
	SignV4(req, []byte("{}"), AWSCredentials{AccessKeyID: "A", SecretAccessKey: "S", SessionToken: "T"}, "us-east-1", "bedrock", time.Unix(0, 0))
	if req.Header.Get("X-Amz-Security-Token") != "T" || !strings.Contains(req.Header.Get("Authorization"), "SignedHeaders=host;x-amz-date;x-amz-security-token,") {
		t.Fatal(req.Header)
	}
}

// S3 signs the object key as sent; other services encode it once more.
func TestCanonicalURIForS3AndOtherServices(t *testing.T) {
	if got := canonicalURI("/logs/my%20file:1.jsonl", true); got != "/logs/my%20file:1.jsonl" {
		t.Fatal("s3", got)
	}
	if got := canonicalURI("/model/my%20id:1/invoke", false); got != "/model/my%2520id%3A1/invoke" {
		t.Fatal("bedrock", got)
	}
}
