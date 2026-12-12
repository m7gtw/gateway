// Command render-feature-table writes the feature and provider comparison workbook.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/scripts/internal/flagdocs"
)

func closure(start string, edge map[string][]string) map[string]bool {
	seen := map[string]bool{}
	queue := slices.Clone(edge[start])
	for len(queue) > 0 {
		id := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if seen[id] {
			continue
		}
		seen[id] = true
		queue = append(queue, edge[id]...)
	}
	return seen
}
func yes(v bool) string {
	if v {
		return "Sim"
	}
	return "Não"
}
func tiersRow(d comparisonData, id string, compared map[string]bool) row {
	v := "Não (flag nova)"
	if compared[id] {
		v = "Sim (" + d.Manifest.ComparedOn + ")"
	}
	r := row{v}
	for _, g := range d.Competitors {
		r = append(r, tier(g.Features[id].Tier))
	}
	return r
}

type totals struct{ basic, extras, new int }

func compose(s flagdocs.Sources, d comparisonData, proposal map[string]proposalEntry) ([]sheet, totals, error) {
	var t totals
	byID := map[string]flagdocs.Flag{}
	edges := map[string][]string{}
	rev := map[string][]string{}
	description := map[string]string{}
	clean := strings.NewReplacer("`", "", "*", "")
	for _, f := range s.Flags {
		byID[f.ID] = f
		edges[f.ID] = f.Requires
		for _, dep := range f.Requires {
			rev[dep] = append(rev[dep], f.ID)
		}
		b := s.Blocks[f.ID]
		if len(b) != 1 {
			return nil, t, fmt.Errorf("expected one documentation block for %s", f.ID)
		}
		what := b[0].Rows["What it does"]
		if what == "" {
			what = f.Description
		}
		description[f.ID] = clean.Replace(what)
	}
	for _, f := range s.Flags {
		for _, dep := range f.Requires {
			if _, ok := byID[dep]; !ok {
				return nil, t, fmt.Errorf("unknown dependency %s of %s", dep, f.ID)
			}
		}
	}
	basic := map[string]bool{}
	for _, id := range basicFlags {
		if _, ok := byID[id]; !ok {
			return nil, t, fmt.Errorf("basic set contains unknown flag %s", id)
		}
		basic[id] = true
		maps.Copy(basic, closure(id, edges))
	}
	t.basic = len(basic)
	compared := map[string]bool{}
	for _, id := range d.Manifest.ComparedIDs {
		compared[id] = true
	}
	t.new = len(byID)
	for id := range byID {
		if len(d.Competitors) > 0 && compared[id] {
			t.new--
		}
	}
	head := slices.Clone(headings)
	widths := []int{34, 14, 70, 26, 30, 30, 12, 12, 11, 12, 14, 26}
	wrap := []int{3}
	if len(proposal) > 0 {
		widths[10] = 40
		wrap = append(wrap, 11)
	}
	if len(d.Competitors) > 0 {
		head = append(head, "Comparada com os gateways")
		widths = append(widths, 14)
		for _, g := range d.Competitors {
			head = append(head, g.Name)
			widths = append(widths, 13)
		}
	}
	rows := []row{head}
	ordered := slices.Clone(s.Flags)
	slices.SortFunc(ordered, func(a, b flagdocs.Flag) int {
		if cmp := strings.Compare(a.Group, b.Group); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ID, b.ID)
	})
	for _, f := range ordered {
		fallback := yes(f.Fallback)
		if f.Integrity.NeedsDatabase {
			fallback += " (Sim com banco de dados)"
		}
		class := classes[f.Integrity.Class]
		if class == "" {
			class = "Sem classe"
		}
		edition := map[string]string{"community": "Community", "enterprise": "Enterprise"}[f.Edition]
		if p, ok := proposal[f.ID]; ok && edition != "" {
			edition += " · " + p.Why
		}
		var alternatives []string
		for _, group := range f.RequiresAny {
			alternatives = append(alternatives, strings.Join(group, " ou "))
		}
		direct := slices.Clone(rev[f.ID])
		slices.Sort(direct)
		r := row{f.ID, f.Group, description[f.ID], strings.Join(f.Requires, ", "), strings.Join(alternatives, "; "), strings.Join(slices.Sorted(maps.Keys(closure(f.ID, edges))), ", "), strings.Join(direct, ", "), strings.Join(slices.Sorted(maps.Keys(closure(f.ID, rev))), ", "), fallback, yes(s.Shipped[f.ID]), class, f.Integrity.Risk, f.Integrity.Evidence, yes(f.Runtime), yes(basic[f.ID]), edition, "docs/" + s.Blocks[f.ID][0].Page}
		if len(d.Competitors) > 0 {
			r = append(r, tiersRow(d, f.ID, compared)...)
		}
		rows = append(rows, r)
	}
	evidence := []row{{"Gateway", "Feature m7gtw", "Tier", "Nome no gateway", "Fonte"}}
	summary := []row{{"Gateway", "Licença do núcleo", "Features do m7gtw que tem", "OSS", "Enterprise", "Cloud (pago, hospedado)", "Extras (só ele)", "Verificado em"}}
	for i, g := range d.Competitors {
		counts := map[string]int{}
		for _, id := range slices.Sorted(maps.Keys(g.Features)) {
			f := g.Features[id]
			counts[f.Tier]++
			evidence = append(evidence, row{g.Name, id, tier(f.Tier), f.Note, f.Src})
		}
		for _, e := range g.Extras {
			r := make(row, len(head))
			r[0], r[1], r[2] = "["+g.Name+"] "+e.Name, "Só nos outros", e.What
			r[len(head)-len(d.Competitors)+i] = tier(e.Tier)
			rows = append(rows, r)
			t.extras++
			evidence = append(evidence, row{g.Name, "(extra) " + e.Name, tier(e.Tier), e.What, e.Src})
		}
		summary = append(summary, row{g.Name, g.Licence, len(g.Features), counts["OSS"], counts["Enterprise"], counts["Cloud"], len(g.Extras), g.Checked})
	}
	summary = append(summary, row{"m7gtw", "a decidir", len(s.Flags), "", "", "", "", fmt.Sprintf("%d flags do código; %d ainda não comparadas", len(s.Flags), t.new)})
	basics := []row{{"Feature", "Grupo", "O que faz", "Depende de", "Por quê"}}
	for _, id := range slices.Sorted(maps.Keys(basic)) {
		f := byID[id]
		why := "dependência"
		if slices.Contains(basicFlags, id) {
			why = "escolhida"
		}
		basics = append(basics, row{id, f.Group, description[id], strings.Join(f.Requires, ", "), why})
	}
	sheets := []sheet{{"Tabelão", rows, widths, wrap, true}}
	if d.Classified {
		sheets = append(sheets, providerSheets(d)...)
	}
	sheets = append(sheets, sheet{"Básicas one-shot", basics, []int{28, 14, 80, 30, 14}, []int{3}, true})
	if len(proposal) > 0 {
		pRows := []row{{"Feature (flag)", "Grupo", "Edição proposta", "Por quê", "O que faz"}}
		community, enterprise := 0, 0
		for _, id := range slices.Sorted(maps.Keys(proposal)) {
			f, ok := byID[id]
			if !ok {
				continue
			}
			p := proposal[id]
			switch p.Edition {
			case "Community":
				community++
			case "Enterprise":
				enterprise++
				pRows = append(pRows, row{id, f.Group, "Enterprise", p.Why, description[id]})
			}
		}
		pRows = append(pRows, row{}, row{fmt.Sprintf("Total: %d Community, %d Enterprise", community, enterprise), "", "", "Proposta do integrador, para o dono revisar flag por flag", ""})
		sheets = append(sheets, sheet{"Proposta Enterprise", pRows, []int{34, 14, 14, 60, 80}, []int{4, 5}, true})
	}
	if len(d.Competitors) > 0 {
		sheets = append(sheets, sheet{"Resumo por gateway", summary, []int{20, 40, 14, 8, 11, 14, 12, 70}, []int{2, 8}, false}, sheet{"Evidências", evidence, []int{18, 34, 14, 50, 60}, []int{4}, false})
	}
	return append(sheets, sheet{"Legenda", legend, []int{34, 110}, []int{2}, false}), t, nil
}

func run(root *os.Root, args []string, out, diag io.Writer) int {
	fsFlags := flag.NewFlagSet("render-feature-table", flag.ContinueOnError)
	fsFlags.SetOutput(diag)
	flagFile := fsFlags.String("flags-json", "", "use a catalog produced by cmd/edition -flags")
	compare := fsFlags.String("compare", "", "gateway comparison folder")
	proposalFile := fsFlags.String("proposal", "", "edition proposal JSON")
	dest := fsFlags.String("out", "", "output workbook")
	if err := fsFlags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *dest == "" || fsFlags.NArg() > 0 {
		fmt.Fprintln(diag, "--out is required and positional arguments are not accepted")
		return 2
	}
	fail := func(err error) int { fmt.Fprintln(diag, err); return 1 }
	s, err := flagdocs.Load(root, *flagFile)
	if err != nil {
		return fail(err)
	}
	d, err := loadComparison(root, *compare)
	if err != nil {
		return fail(err)
	}
	var proposal struct{ Flags map[string]proposalEntry }
	if *proposalFile != "" {
		raw, err := flagdocs.ReadInput(*proposalFile)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fail(err)
		}
		if err == nil {
			if err = json.Unmarshal(raw, &proposal); err != nil {
				return fail(err)
			}
		}
	}
	sheets, t, err := compose(s, d, proposal.Flags)
	if err != nil {
		return fail(err)
	}
	if err := writeWorkbook(*dest, sheets); err != nil {
		return fail(err)
	}
	path := *dest
	if filepath.IsAbs(path) {
		if rel, err := filepath.Rel(root.Name(), path); err == nil && filepath.IsLocal(rel) {
			path = rel
		}
	}
	fmt.Fprintf(out, "wrote %s: %d flags, %d basic, %d gateways, %d extras, %d not compared yet\n", path, len(s.Flags), t.basic, len(d.Competitors), t.extras, t.new)
	return 0
}
func main() {
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for {
		if info, e := os.Stat(filepath.Join(dir, "scripts", "render-feature-table", "main.go")); e == nil && info.Mode().IsRegular() {
			break
		}
		up := filepath.Dir(dir)
		if up == dir {
			fmt.Fprintln(os.Stderr, "cannot locate gateway checkout")
			os.Exit(1)
		}
		dir = up
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := run(root, os.Args[1:], os.Stdout, os.Stderr)
	if err := root.Close(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(code)
}
