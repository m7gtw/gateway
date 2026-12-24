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
