package cloudauth

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

// ociFixture writes an OCI config and key into a fake file system.
func ociFixture(t *testing.T, config string, pkcs8 bool) (*rsa.PrivateKey, Env) {
	t.Helper()
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	if pkcs8 {
		der, _ := x509.MarshalPKCS8PrivateKey(key)
		block = &pem.Block{Type: "PRIVATE KEY", Bytes: der}
	}
	files := map[string][]byte{"/home/gw/.oci/config": []byte(config), "/home/gw/.oci/key.pem": pem.EncodeToMemory(block)}
	return key, Env{
		Getenv: func(k string) string { return map[string]string{"HOME": "/home/gw"}[k] },
		ReadFile: func(p string) ([]byte, error) {
			if b, ok := files[p]; ok {
				return b, nil
			}
			return nil, errors.New("no such file")
		},
		Now: func() time.Time { return time.Unix(1700000000, 0) },
	}
}

const ociConfig = `[DEFAULT]
user=ocid1.user.oc1..aaaa
fingerprint=aa:bb
tenancy=ocid1.tenancy.oc1..tttt
region=sa-saopaulo-1
key_file=~/.oci/key.pem

# another identity
[OTHER]
user=ocid1.user.oc1..other
fingerprint=cc:dd
tenancy=ocid1.tenancy.oc1..other
key_file=/home/gw/.oci/key.pem
`

// verifyOCI rebuilds the signing string from the request and checks it.
func verifyOCI(t *testing.T, req *http.Request, body []byte, pub *rsa.PublicKey) string {
	t.Helper()
	auth := req.Header.Get("Authorization")
	m := regexp.MustCompile(`^Signature version="1",keyId="([^"]+)",algorithm="rsa-sha256",headers="([^"]+)",signature="([^"]+)"$`).FindStringSubmatch(auth)
	if m == nil {
		t.Fatalf("authorization %q", auth)
	}
	lines := []string{}
	for _, h := range strings.Split(m[2], " ") {
		switch h {
		case "(request-target)":
			lines = append(lines, h+": "+strings.ToLower(req.Method)+" "+req.URL.RequestURI())
		case "host":
			lines = append(lines, "host: "+req.URL.Host)
		default:
			lines = append(lines, h+": "+req.Header.Get(h))
		}
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	sig, _ := base64.StdEncoding.DecodeString(m[3])
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatal("signature does not verify", err)
	}
	if body != nil {
		b := sha256.Sum256(body)
		if req.Header.Get("x-content-sha256") != base64.StdEncoding.EncodeToString(b[:]) {
			t.Fatal("body hash")
		}
	}
	return m[1] + " | " + m[2]
}

func TestOCISignsWithTheConfigProfile(t *testing.T) {
	for _, pkcs8 := range []bool{false, true} {
		key, env := ociFixture(t, ociConfig, pkcs8)
		s := NewOCI("", env)
		body := []byte(`{"x":1}`)
		req, _ := http.NewRequest("POST", "https://inference.generativeai.sa-saopaulo-1.oci.oraclecloud.com/20231130/actions/chat?a=b", bytes.NewReader(body))
		if err := s.Sign(req, body, time.Unix(1700000000, 0)); err != nil {
			t.Fatal(err)
		}
		got := verifyOCI(t, req, body, &key.PublicKey)
		if got != "ocid1.tenancy.oc1..tttt/ocid1.user.oc1..aaaa/aa:bb | date (request-target) host content-length content-type x-content-sha256" || req.Header.Get("Date") != "Tue, 14 Nov 2023 22:13:20 GMT" {
			t.Fatalf("pkcs8=%v %s %s", pkcs8, got, req.Header.Get("Date"))
		}
		if ten, _ := s.Tenancy(); ten != "ocid1.tenancy.oc1..tttt" {
			t.Fatal("tenancy", ten)
		}
	}
	key, env := ociFixture(t, ociConfig, false)
	other := NewOCI("OTHER", env)
	get, _ := http.NewRequest("GET", "https://inference.generativeai.sa-saopaulo-1.oci.oraclecloud.com/x", nil)
	if err := other.Sign(get, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := verifyOCI(t, get, nil, &key.PublicKey); got != "ocid1.tenancy.oc1..other/ocid1.user.oc1..other/cc:dd | date (request-target) host" {
		t.Fatal(got)
	}
}

func TestOCIConfigFailures(t *testing.T) {
	for name, cfg := range map[string]string{
		"missing profile": "[OTHERS]\nuser=u\n",
		"no fingerprint":  "[DEFAULT]\nuser=u\ntenancy=t\nkey_file=/home/gw/.oci/key.pem\n",
		"passphrase":      "[DEFAULT]\nuser=u\ntenancy=t\nfingerprint=f\nkey_file=/home/gw/.oci/key.pem\npass_phrase=secret\n",
		"missing key":     "[DEFAULT]\nuser=u\ntenancy=t\nfingerprint=f\nkey_file=/nope.pem\n",
	} {
		_, env := ociFixture(t, cfg, false)
		req, _ := http.NewRequest("GET", "https://x/", nil)
		if err := NewOCI("", env).Sign(req, nil, time.Now()); err == nil || req.Header.Get("Authorization") != "" {
			t.Errorf("%s signed: %v", name, err)
		}
	}
	// OCI_CONFIG_FILE wins over the home directory.
	_, env := ociFixture(t, ociConfig, false)
	env.Getenv = func(k string) string {
		return map[string]string{"HOME": "/home/gw", "OCI_CONFIG_FILE": "/elsewhere"}[k]
	}
	if _, err := NewOCI("", env).Tenancy(); err == nil || !strings.Contains(err.Error(), "read config") {
		t.Fatal("OCI_CONFIG_FILE ignored", err)
	}
}
