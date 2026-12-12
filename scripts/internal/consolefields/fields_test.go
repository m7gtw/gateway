package consolefields

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFieldUsesAndIdentifiers(t *testing.T) {
	var probes []struct {
		Label, Code, Kind string
		Want              bool
	}
	b, err := os.ReadFile("testdata/probes.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &probes); err != nil {
		t.Fatal(err)
	}
	if len(probes) < 50 {
		t.Fatal("missing TypeScript fixtures")
	}
	for _, p := range probes {
		t.Run(p.Label, func(t *testing.T) {
			usage := Analyze(p.Code)
			got := usage.Fields["pool_size"]
			if p.Kind == "identifier" {
				got = usage.Identifiers["cache_backend"]
			}
			if got != p.Want {
				t.Errorf("got %v, want %v in %s", got, p.Want, p.Code)
			}
		})
	}
}

func TestRealConsole(t *testing.T) {
	dir := "../../../web/src"
	files := 0
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || strings.Contains(d.Name(), ".test.") || !oneOf(filepath.Ext(path), ".ts", ".tsx") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		_ = Analyze(string(b))
		files++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 100 {
		t.Fatalf("read only %d console sources", files)
	}
}

func TestJSXUnicodeWhitespace(t *testing.T) {
	for _, sep := range []string{"\u00a0", "\u2028", "\ufeff"} {
		usage := Analyze("const p = <Box" + sep + "id=\"x\">cfg.ghost {cfg.real}</Box>;")
		if usage.Fields["ghost"] || !usage.Fields["real"] {
			t.Errorf("separator %q: %v", sep, usage.Fields)
		}
	}
}
