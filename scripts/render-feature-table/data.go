package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/scripts/internal/flagdocs"
)

type feature struct{ Tier, Note, Src string }
type extra struct{ Name, What, Tier, Src string }
type competitor struct {
	Name, Licence, File, Checked string
	Features                     map[string]feature
	Extras                       []extra
}
type manifest struct {
	Gateways    []competitor
	ComparedOn  string   `json:"compared_on"`
	ComparedIDs []string `json:"compared_ids"`
}
type proposalEntry struct{ Edition, Why string }
type preset struct{ ID, Name, Protocol string }
type vendor struct {
	Name, Vendor string
	Tier         *string
}
type provider struct {
	Name, Source string
	Providers    []vendor
}
type comparisonData struct {
	Manifest    manifest
	Competitors []competitor
	Classified  bool
	Presets     []preset
	Canon       map[string]string
	Providers   []provider
}

func readJSON(root *os.Root, file string, dst any) error {
	if !fs.ValidPath(file) {
		return fmt.Errorf("comparison file must be relative: %s", file)
	}
	raw, err := flagdocs.ReadText(root.FS(), file)
	if err != nil {
		return err
	}
	if err = json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	return nil
}
func tier(s string) string {
	if s == "Cloud" {
		return "Cloud (pago, hospedado)"
	}
	return s
}
func loadComparison(repo *os.Root, dir string) (comparisonData, error) {
	var d comparisonData
	if dir == "" {
		return d, nil
	}
	tree, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	defer tree.Close()
	if err := readJSON(tree, "_manifest.json", &d.Manifest); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return d, err
	}
	for _, item := range d.Manifest.Gateways {
		v := item
		if err := readJSON(tree, item.File, &v); err != nil {
			return d, err
		}
		d.Competitors = append(d.Competitors, v)
	}
	if err := readJSON(tree, "providers/_canonical.json", &d.Canon); errors.Is(err, fs.ErrNotExist) {
		return d, nil
	} else if err != nil {
		return d, err
	}
	d.Classified = true
	cmd := exec.Command("go", "run", "./cmd/edition", "-providers")
	cmd.Dir = repo.Name()
	raw, err := cmd.Output()
	if err != nil {
		return d, fmt.Errorf("go run ./cmd/edition -providers: %w", err)
	}
	if err = json.Unmarshal(raw, &d.Presets); err != nil {
		return d, err
	}
	src, err := flagdocs.ReadText(repo.FS(), "internal/config/provider_protocols.go")
	if err != nil {
		return d, err
	}
	_, body, ok := strings.Cut(string(src), "providerProtocols = [...]string{")
	if !ok {
		return d, errors.New("provider protocol declaration missing")
	}
	body, _, ok = strings.Cut(body, "}")
	if !ok {
		return d, errors.New("provider protocol declaration incomplete")
	}
	covered := map[string]bool{}
	for _, p := range d.Presets {
		covered[p.Protocol] = true
	}
	for _, m := range regexp.MustCompile(`"([a-z_]+)"`).FindAllStringSubmatch(body, -1) {
		p := m[1]
		if !covered[p] {
			d.Presets = append(d.Presets, preset{"protocol:" + p, p + " (native protocol, no preset)", p})
		}
	}
	for _, item := range d.Manifest.Gateways {
		p := provider{Name: item.Name}
		if err := readJSON(tree, "providers/"+item.File, &p); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return d, err
		}
		d.Providers = append(d.Providers, p)
	}
	return d, nil
}

func providerSheets(d comparisonData) []sheet {
	byVendor := map[string][]string{}
	vendors := map[string]bool{}
	protocols := 0
	const unknown = "(not classified yet)"
	for _, p := range d.Presets {
		v := d.Canon[p.ID]
		if v == "" {
			v = unknown
		}
		vendors[v] = true
		byVendor[v] = append(byVendor[v], p.Name)
		if strings.HasPrefix(p.ID, "protocol:") {
			protocols++
		}
	}
	head := row{"Provedor (vendor)", "m7gtw", "Presets do m7gtw", "Quantos gateways do bench têm"}
	var tiers []map[string]string
	widths := []int{30, 9, 60, 14}
	for _, p := range d.Providers {
		slots := map[string]string{}
		for _, entry := range p.Providers {
			k := entry.Vendor
			if k == "" {
				k = entry.Name
			}
			v := "OSS"
			if entry.Tier != nil {
				v = *entry.Tier
			}
			slots[k] = tier(v)
			vendors[k] = true
		}
		tiers = append(tiers, slots)
		head = append(head, p.Name)
		widths = append(widths, 13)
	}
	vendorsSorted := slices.Sorted(maps.Keys(vendors))
	slices.SortStableFunc(vendorsSorted, func(a, b string) int {
		if strings.HasPrefix(a, "(") != strings.HasPrefix(b, "(") {
			if strings.HasPrefix(a, "(") {
				return 1
			}
			return -1
		}
		return 0
	})
	rows := []row{head}
	for _, v := range vendorsSorted {
		n := 0
		var other row
		for _, slots := range tiers {
			other = append(other, slots[v])
			if slots[v] != "" {
				n++
			}
		}
		mine := ""
		if byVendor[v] != nil {
			mine = "Sim"
		}
		rows = append(rows, append(row{v, mine, strings.Join(byVendor[v], ", "), n}, other...))
	}
	delete(byVendor, unknown)
	unique := func(v string, skip int) bool {
		for i, m := range tiers {
			if i != skip {
				if _, ok := m[v]; ok {
					return false
				}
			}
		}
		return true
	}
	n := 0
	for v := range byVendor {
		if unique(v, -1) {
			n++
		}
	}
	summary := []row{{"Gateway", "Provedores", "Que o m7gtw também tem", "Que o m7gtw não tem", "Só ele tem (nenhum outro, nem o m7gtw)", "Fonte"}, {"m7gtw", len(byVendor), "", "", n, fmt.Sprintf("%d presets e %d protocolos nativos sem preset", len(d.Presets)-protocols, protocols)}}
	for i, p := range d.Providers {
		also, only := 0, 0
		for v := range tiers[i] {
			if _, has := byVendor[v]; has {
				also++
			} else if unique(v, i) {
				only++
			}
		}
		summary = append(summary, row{p.Name, len(tiers[i]), also, len(tiers[i]) - also, only, p.Source})
	}
	return []sheet{{"Provedores", rows, widths, []int{3}, true}, {"Provedores — resumo", summary, []int{20, 11, 14, 14, 18, 80}, []int{6}, false}}
}
