package main

import (
	"bytes"
	"github.com/m7gtw/gateway/internal/config"
	"testing"
)

func TestEditionUtilityDoesNotReadEnvironment(t *testing.T) {
	var out, errout bytes.Buffer
	code := run([]string{"edition"}, func(string) string { t.Fatal("edition utility read environment"); return "" }, &out, &errout)
	if code != 0 || errout.Len() != 0 {
		t.Fatalf("code=%d stderr=%s", code, errout.String())
	}
	if _, err := config.ParseEditionManifest(out.Bytes()); err != nil {
		t.Fatal(err)
	}
	if run([]string{"edition", "extra"}, func(string) string { t.Fatal("unexpected environment read"); return "" }, &out, &errout) != 2 {
		t.Fatal("extra args accepted")
	}
}
