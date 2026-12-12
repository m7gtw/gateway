package main

import (
	"archive/zip"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/m7gtw/gateway/scripts/internal/flagdocs"
)

func TestWorkbookSelectionAndParts(t *testing.T) {
	s := flagdocs.Sources{Shipped: map[string]bool{}, Blocks: map[string][]flagdocs.Block{}}
	for _, id := range basicFlags {
		f := flagdocs.Flag{ID: id, Description: "plain <xml> & text", Group: "API", Edition: "community"}
		s.Flags = append(s.Flags, f)
		s.Blocks[id] = []flagdocs.Block{{Page: "flags.md", Rows: map[string]string{}}}
	}
	s.Flags = append(s.Flags, flagdocs.Flag{ID: "extra_dep", Group: "Test", Edition: "enterprise"})
	s.Blocks["extra_dep"] = []flagdocs.Block{{Page: "flags.md"}}
	s.Flags[0].Requires = []string{"extra_dep"}
	d := comparisonData{Manifest: manifest{ComparedIDs: []string{"ui"}}, Competitors: []competitor{{Name: "Fixture", Extras: []extra{{Name: "Other", Tier: "Cloud"}}}}, Classified: true, Presets: []preset{{ID: "sample", Name: "Sample"}}, Canon: map[string]string{"sample": "vendor"}}
	proposal := map[string]proposalEntry{"ui": {"Community", "test"}, "extra_dep": {"Enterprise", "reason"}}
	sheets, total, err := compose(s, d, proposal)
	if err != nil || total.basic != 15 || total.new != 14 || total.extras != 1 {
		t.Fatal(total, err)
	}
	want := []string{"Tabelão", "Provedores", "Provedores — resumo", "Básicas one-shot", "Proposta Enterprise", "Resumo por gateway", "Evidências", "Legenda"}
	if len(sheets) != len(want) {
		t.Fatal(sheets)
	}
	for i := range want {
		if sheets[i].name != want[i] {
			t.Fatal(sheets[i].name)
		}
	}
	filename := filepath.Join(t.TempDir(), "results", "features.xlsx")
	if err := writeWorkbook(filename, sheets); err != nil {
		t.Fatal(err)
	}
	z, err := zip.OpenReader(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	if len(z.File) != 13 {
		t.Fatal(len(z.File))
	}
	for _, part := range z.File {
		r, err := part.Open()
		if err != nil {
			t.Fatal(err)
		}
		d := xml.NewDecoder(r)
		for {
			_, err = d.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(part.Name, err)
			}
		}
		if err = r.Close(); err != nil {
			t.Fatal(err)
		}
	}
	s.Flags[0].Requires = append(s.Flags[0].Requires, "unknown")
	if _, _, err := compose(s, d, proposal); err == nil {
		t.Fatal("unknown dependency accepted")
	}
}
func TestComparisonPaths(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("_manifest.json", []byte(`{"gateways":[{"name":"fixture","file":"../outside.json"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadComparison(root, dir); err == nil {
		t.Fatal("accepted an escaping manifest path")
	}
}
