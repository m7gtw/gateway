package cloudauth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// AWSCredentials are short-lived where the source allows it; SessionToken is
// empty only for long-term keys from the environment.
type AWSCredentials struct {
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	Expires         time.Time
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// uriEncode follows SigV4: unreserved characters stay, everything else is
// %XX upper-case; slashes stay in paths.
func uriEncode(s string, path bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' || (path && c == '/') {
			b.WriteByte(c)
		} else {
			b.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{c})))
		}
	}
	return b.String()
}

func canonicalQuery(u *url.URL) string {
	q := u.Query()
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := []string{}
	for _, k := range keys {
		values := append([]string{}, q[k]...)
		sort.Strings(values)
		for _, v := range values {
			parts = append(parts, uriEncode(k, false)+"="+uriEncode(v, false))
		}
	}
	return strings.Join(parts, "&")
}

// SignV4 signs req in place for region/service with body as the payload. It
// signs host, x-amz-date and, for temporary credentials, the session token;
// that is the set the AWS get-vanilla vector and Bedrock both accept.
func SignV4(req *http.Request, body []byte, creds AWSCredentials, region, service string, now time.Time) {
	signV4(req, body, creds, region, service, now, false)
}

// SignS3 signs an S3 request: S3 needs x-amz-content-sha256 in
// the signed headers and encodes the object path once, not twice.
func SignS3(req *http.Request, body []byte, creds AWSCredentials, region string, now time.Time) {
	signV4(req, body, creds, region, "s3", now, true)
}

func signV4(req *http.Request, body []byte, creds AWSCredentials, region, service string, now time.Time, s3 bool) {
	now = now.UTC()
	amzDate := now.Format("20060102T150405Z")
	day := now.Format("20060102")
	req.Header.Set("X-Amz-Date", amzDate)
	if creds.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", creds.SessionToken)
	}
	host := req.URL.Host
	signed := map[string]string{"host": host, "x-amz-date": amzDate}
	if creds.SessionToken != "" {
		signed["x-amz-security-token"] = creds.SessionToken
	}
	if s3 {
		req.Header.Set("X-Amz-Content-Sha256", sha256Hex(body))
		signed["x-amz-content-sha256"] = sha256Hex(body)
	}
	names := make([]string, 0, len(signed))
	for k := range signed {
		names = append(names, k)
	}
	sort.Strings(names)
	var headers strings.Builder
	for _, k := range names {
		headers.WriteString(k + ":" + strings.TrimSpace(signed[k]) + "\n")
	}
	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	// Bedrock model IDs carry ':' and are already escaped once by url.URL;
	// SigV4 for non-S3 services encodes each path segment a second time.
	canonicalPath := canonicalURI(path, s3)
	signedHeaders := strings.Join(names, ";")
	canonical := strings.Join([]string{req.Method, canonicalPath, canonicalQuery(req.URL), headers.String(), signedHeaders, sha256Hex(body)}, "\n")
	scope := day + "/" + region + "/" + service + "/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	key := hmacSHA256([]byte("AWS4"+creds.SecretAccessKey), day)
	key = hmacSHA256(key, region)
	key = hmacSHA256(key, service)
	key = hmacSHA256(key, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(key, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+creds.AccessKeyID+"/"+scope+", SignedHeaders="+signedHeaders+", Signature="+signature)
}

// canonicalURI encodes each path segment again for every service but S3,
// whose object keys are signed as sent.
func canonicalURI(path string, s3 bool) string {
	if s3 {
		return path
	}
	segments := strings.Split(path, "/")
	for i, s := range segments {
		segments[i] = uriEncode(s, false)
	}
	return strings.Join(segments, "/")
}
