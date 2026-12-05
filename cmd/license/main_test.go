package main

import (
	"encoding/csv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOfflineIssuanceCreatesPrivateFilesWithoutOverwrite(t *testing.T) {
	dir := t.TempDir()
	priv, pub, out := filepath.Join(dir, "private"), filepath.Join(dir, "public"), filepath.Join(dir, "license")
	if e := execute([]string{"keygen", "-kid", "vendor", "-private-key", priv, "-public-key", pub}); e != nil {
		t.Fatal(e)
	}
	if e := execute([]string{"issue", "-kid", "vendor", "-license-id", "customer", "-private-key", priv, "-out", out}); e != nil {
		t.Fatal(e)
	}
	for _, p := range []string{priv, pub, out} {
		info, e := os.Stat(p)
		if e != nil || info.Mode().Perm() != 0600 {
			t.Fatal("private output permissions")
		}
	}
	if e := execute([]string{"issue", "-kid", "vendor", "-license-id", "customer", "-private-key", priv, "-out", out}); e == nil {
		t.Fatal("overwrote issuance")
	}
}

func TestIssuerRejectsUnprotectedPrivateFile(t *testing.T) {
	dir := t.TempDir()
	priv, pub, out := filepath.Join(dir, "private"), filepath.Join(dir, "public"), filepath.Join(dir, "license")
	if e := execute([]string{"keygen", "-kid", "vendor", "-private-key", priv, "-public-key", pub}); e != nil {
		t.Fatal(e)
	}
	if e := os.Chmod(priv, 0644); e != nil {
		t.Fatal(e)
	}
	if e := execute([]string{"issue", "-kid", "vendor", "-license-id", "customer", "-private-key", priv, "-out", out}); e == nil {
		t.Fatal("unprotected private key accepted")
	}
	if _, e := os.Stat(out); !os.IsNotExist(e) {
		t.Fatal("rejected issuance left output")
	}
}

func TestOfflineIssuerTrialHasBoundPrefixAndFixedPeriod(t *testing.T) {
	dir := t.TempDir()
	priv, pub, out := filepath.Join(dir, "private"), filepath.Join(dir, "public"), filepath.Join(dir, "trial")
	if e := execute([]string{"keygen", "-kid", "vendor", "-private-key", priv, "-public-key", pub}); e != nil {
		t.Fatal(e)
	}
	if e := execute([]string{"issue", "-kind", "trial", "-kid", "vendor", "-license-id", "trial-customer", "-private-key", priv, "-out", out}); e != nil {
		t.Fatal(e)
	}
	raw, e := os.ReadFile(out)
	if e != nil || !strings.HasPrefix(string(raw), "temp-") {
		t.Fatal("trial format", e)
	}
	invalid := filepath.Join(dir, "invalid-trial")
	if e = execute([]string{"issue", "-kind", "trial", "-expires-at", "100", "-kid", "vendor", "-license-id", "trial-customer", "-private-key", priv, "-out", invalid}); e == nil {
		t.Fatal("editable trial duration accepted")
	}
	if _, e = os.Stat(invalid); !os.IsNotExist(e) {
		t.Fatal("invalid trial written")
	}
}

// -expires takes a date, -register keeps one line per license with its
// customer, validity and fingerprint, never the token.
func TestIssuerDateExpiryAndRegister(t *testing.T) {
	dir := t.TempDir()
	priv, pub, reg := filepath.Join(dir, "k"), filepath.Join(dir, "p.json"), filepath.Join(dir, "issued.csv")
	if e := execute([]string{"keygen", "-kid", "vendor", "-private-key", priv, "-public-key", pub}); e != nil {
		t.Fatal(e)
	}
	for i, id := range []string{"acme-001", "globex-001"} {
		out := filepath.Join(dir, id+".license")
		if e := execute([]string{"issue", "-kid", "vendor", "-license-id", id, "-customer", "Acme, Inc.", "-expires", "2027-12-01", "-private-key", priv, "-out", out, "-register", reg}); e != nil {
			t.Fatal(i, e)
		}
	}
	if e := execute([]string{"issue", "-kid", "vendor", "-license-id", "x", "-expires", "2027-12-01", "-expires-at", "1", "-private-key", priv, "-out", filepath.Join(dir, "x")}); e == nil {
		t.Fatal("-expires and -expires-at together must be refused")
	}
	if e := execute([]string{"issue", "-kid", "vendor", "-license-id", "y", "-expires", "01/12/2027", "-private-key", priv, "-out", filepath.Join(dir, "y")}); e == nil {
		t.Fatal("a date that is not YYYY-MM-DD must be refused")
	}
	info, err := os.Stat(reg)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("register mode", err)
	}
	rows, err := csv.NewReader(mustOpen(t, reg)).ReadAll()
	if err != nil || len(rows) != 3 || rows[0][0] != "issued_at" || rows[1][1] != "acme-001" || rows[1][2] != "Acme, Inc." || rows[1][6] != "2027-12-01T23:59:59Z" || rows[2][1] != "globex-001" || len(rows[1][7]) == 0 {
		t.Fatalf("register rows %v err %v", rows, err)
	}
	token, _ := os.ReadFile(filepath.Join(dir, "acme-001.license"))
	reg2, _ := os.ReadFile(reg)
	if strings.Contains(string(reg2), strings.TrimSpace(string(token))) {
		t.Fatal("the register must not hold the token")
	}
}

func mustOpen(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}
