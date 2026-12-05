// Command license is an offline vendor issuance tool, never a runtime trust source.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/m7gtw/gateway/internal/license"
	"io"
	"os"
	"time"
)

func writeNew(path string, raw []byte) error {
	if path == "" {
		return fmt.Errorf("explicit output file required")
	}
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600) // #nosec G304 G703 -- operator-supplied path of a local CLI, not a request input
	if e != nil {
		return fmt.Errorf("cannot create private issuance output")
	}
	defer f.Close()
	_, e = f.Write(raw)
	return e
}
func execute(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("expected keygen or issue")
	}
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	private := f.String("private-key", "", "private key FILE, never key text")
	public := f.String("public-key", "", "new public key catalog FILE")
	out := f.String("out", "", "new license output FILE")
	kid := f.String("kid", "", "trusted key ID")
	id := f.String("license-id", "", "license ID")
	kind := f.String("kind", "enterprise", "enterprise or trial; trial lasts14days after first activation")
	nb := f.Int64("not-before", 0, "UTC Unix seconds")
	expires := f.Int64("expires-at", 0, "UTC Unix seconds;0perpetual")
	expiresDate := f.String("expires", "", "expiry date YYYY-MM-DD, valid through the end of that day UTC; instead of -expires-at")
	customer := f.String("customer", "", "customer name, recorded in -register only, never in the license")
	register := f.String("register", "", "CSV FILE that gets one line per issued license (created 0600 if missing)")
	if e := f.Parse(args[1:]); e != nil {
		return e
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}
	switch args[0] {
	case "keygen":
		if *public == "" || *private == "" || *public == *private {
			return fmt.Errorf("distinct explicit key output files required")
		}
		c := license.Claims{Version: 1, KeyID: *kid, LicenseID: "validation", Kind: "enterprise"}
		if c.Validate() != nil {
			return license.ErrInvalid
		}
		pub, key, e := ed25519.GenerateKey(rand.Reader)
		if e != nil {
			return e
		}
		raw, _ := json.Marshal(map[string]any{"version": 1, "keys": map[string]string{*kid: base64.RawURLEncoding.EncodeToString(pub)}})
		if e = writeNew(*public, append(raw, '\n')); e != nil {
			return e
		}
		return writeNew(*private, []byte(base64.RawURLEncoding.EncodeToString(key)+"\n"))
	case "issue":
		if *expiresDate != "" {
			if *expires != 0 {
				return fmt.Errorf("set -expires or -expires-at, not both")
			}
			day, e := time.Parse("2006-01-02", *expiresDate)
			if e != nil {
				return fmt.Errorf("-expires must be a date YYYY-MM-DD")
			}
			*expires = day.UTC().Add(24*time.Hour - time.Second).Unix()
		}
		f, e := os.Open(*private) // #nosec G703 -- operator-supplied path of a local CLI, not a request input
		if e != nil {
			return fmt.Errorf("cannot open private key file")
		}
		defer f.Close()
		info, e := f.Stat()
		if e != nil || !info.Mode().IsRegular() || info.Size() > 1024 || info.Mode().Perm() != 0600 {
			return fmt.Errorf("private key requires a regular protected0600file")
		}
		raw, e := io.ReadAll(io.LimitReader(f, 1025))
		if e != nil || len(raw) > 1024 {
			return fmt.Errorf("cannot read bounded private key file")
		}
		key, e := base64.RawURLEncoding.Strict().DecodeString(string(bytesTrim(raw)))
		if e != nil {
			return license.ErrInvalid
		}
		token, e := license.Sign(license.Claims{Version: 1, KeyID: *kid, LicenseID: *id, Kind: *kind, NotBefore: *nb, ExpiresAt: *expires}, ed25519.PrivateKey(key))
		if e != nil {
			return e
		}
		if e = writeNew(*out, []byte(token+"\n")); e != nil {
			return e
		}
		if *register == "" {
			return nil
		}
		return appendRegister(*register, []string{time.Now().UTC().Format(time.RFC3339), *id, *customer, *kind, *kid, unixDate(*nb), unixDate(*expires), license.Fingerprint(token), *out})
	default:
		return fmt.Errorf("expected keygen or issue")
	}
}

// appendRegister adds one issued license to the vendor's register: when,
// which ID, for whom, kind, signing key, validity and the token's
// fingerprint, never the token itself.
func appendRegister(path string, row []string) error {
	_, statErr := os.Stat(path)                                          // #nosec G703 -- operator-supplied path of a local CLI, not a request input
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600) // #nosec G304 G703 -- operator-supplied path of a local CLI, not a request input
	if e != nil {
		return fmt.Errorf("cannot open the license register")
	}
	defer f.Close()
	w := csv.NewWriter(f)
	if os.IsNotExist(statErr) {
		if e = w.Write([]string{"issued_at", "license_id", "customer", "kind", "kid", "not_before", "expires_at", "fingerprint", "file"}); e != nil {
			return e
		}
	}
	if e = w.Write(row); e != nil {
		return e
	}
	w.Flush()
	return w.Error()
}

// unixDate prints a claim time as an RFC 3339 UTC time, or "never" for 0.
func unixDate(s int64) string {
	if s == 0 {
		return "never"
	}
	return time.Unix(s, 0).UTC().Format(time.RFC3339)
}

func bytesTrim(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}
func main() {
	if e := execute(os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, "license issuance failed:", e)
		os.Exit(1)
	}
}
