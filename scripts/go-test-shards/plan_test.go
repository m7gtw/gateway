package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const other = "github.com/m7gtw/gateway/internal/config"

func TestDiscovery(t *testing.T) {
	packages := gateway + "\n" + other + "\n"
	names := []string{"TestÉcriture", "ExampleGateway", "FuzzDecode"}
	for i := range 130 {
		names = append(names, fmt.Sprintf("TestCase%d", i))
	}
	output := strings.Join(names, "\n") + "\nok\t" + gateway + "\t0.031s\n"
	var calls [][]string
	inv, err := discover(func(args ...string) ([]byte, error) {
		calls = append(calls, args)
		if args[0] == "list" {
			return []byte(packages), nil
		}
		return []byte(output), nil
	}, []string{"-race", "-count=1"}, nil)
	want := [][]string{{"list", "-race", "./..."}, {"test", "-race", "-count=1", "-list", runnable, gateway}}
	if err != nil || !reflect.DeepEqual(calls, want) || !slices.Equal(inv.Packages, []string{other}) {
		t.Fatal(err, calls, inv.Packages)
	}
	slices.Sort(names)
	if !slices.Equal(slices.Concat(inv.Groups...), names) || len(inv.Groups) != 3 || len(inv.Groups[0]) != 64 {
		t.Fatal(inv.Groups)
	}
	for _, bad := range []string{"", other, gateway + "\n" + gateway, gateway + "\n-args", gateway + "\nunsafe path", gateway + "\na/../x", gateway + "\na/./x", gateway + "\na//x", gateway + "\na/"} {
		_, err := discover(func(args ...string) ([]byte, error) {
			if args[0] != "list" {
				t.Fatal(args)
			}
			return []byte(bad), nil
		}, nil, nil)
		if err == nil {
			t.Fatalf("accepted packages %q", bad)
		}
	}
	for _, bad := range []string{"", "ok " + gateway + " 1s", "TestX\nTestX", "TestX/bad", "TestX\nBenchmarkX", "-run", "TestX\nunexpected text", "TestA\nok wrong 2s\nFAIL"} {
		_, err := discover(func(args ...string) ([]byte, error) {
			if args[0] == "list" {
				return []byte(packages), nil
			}
			return []byte(bad + "\nok " + gateway + " (cached)"), nil
		}, nil, nil)
		if err == nil {
			t.Fatalf("accepted names %q", bad)
		}
	}
	for _, which := range []string{"list", "test"} {
		_, err := discover(func(args ...string) ([]byte, error) {
			if args[0] == which {
				return nil, errors.New("failed")
			}
			return []byte(packages), nil
		}, nil, nil)
		if err == nil {
			t.Fatal(which)
		}
	}
	if _, err := discover(func(args ...string) ([]byte, error) {
		if args[0] != "list" {
			t.Fatal(args)
		}
		return []byte(packages), nil
	}, nil, map[string]bool{other: true}); err != nil {
		t.Fatal(err)
	}
	for _, only := range []map[string]bool{{}, {"elsewhere": true}} {
		if _, err := discover(func(args ...string) ([]byte, error) {
			if args[0] != "list" {
				t.Fatal(args)
			}
			return []byte(packages), nil
		}, nil, only); err == nil {
			t.Fatal(only)
		}
	}
}

func TestSelections(t *testing.T) {
	if _, err := selection([]byte(`{"GO_UNIT":["a/b"]}`)); err == nil {
		t.Fatal("accepted incorrectly cased selection key")
	}
	if selected, err := selection([]byte(`{"go_unit":"all","GO_UNIT":["a/b"]}`)); err != nil || selected != nil {
		t.Fatal(selected, err)
	}
	for _, doc := range []string{`{}`, `null`, `{"go_unit":1}`, `{"go_unit":null}`, `{"go_unit":[false]}`, `{"go_unit":["../name"]}`} {
		if _, err := selection([]byte(doc)); err == nil {
			t.Fatal(doc)
		}
	}
	for _, doc := range []string{`{"go_unit":"all"}`, `{"go_unit":["a/b","a/b"]}`} {
		if _, err := selection([]byte(doc)); err != nil {
			t.Fatal(err)
		}
	}
}
func TestExactPartition(t *testing.T) {
	inv := inventory{Gateway: gateway, Packages: []string{"a", "b"}}
	w := weights{Packages: map[string]float64{"a": 30, "b": 5}, Groups: map[string]float64{}}
	for i := range 7 {
		inv.Groups = append(inv.Groups, []string{fmt.Sprintf("TestA%d", i)})
		w.Groups[strconv.Itoa(i+1)] = 10
	}
	w.Groups["2"] = 100
	for _, times := range []weights{{}, w} {
		for n := 1; n <= 9; n++ {
			seen := map[string]int{}
			for k := 1; k <= n; k++ {
				part, err := assign(inv, shard{k, n}, times)
				if err != nil {
					t.Fatal(err)
				}
				for _, p := range part.Packages {
					seen[p]++
				}
				for i, g := range part.Groups {
					num := (*part.Numbers)[i]
					if *part.Total != 7 || !slices.Equal(g, inv.Groups[num-1]) {
						t.Fatal(part)
					}
					seen[g[0]]++
				}
				if k == 1 && n == 3 && times.Groups != nil && (!slices.Equal(*part.Numbers, []int{2}) || len(part.Packages) != 0) {
					t.Fatal("longest group should have its own shard", part)
				}
			}
			if len(seen) != 9 {
				t.Fatal(seen)
			}
			for _, v := range seen {
				if v != 1 {
					t.Fatal(seen)
				}
			}
		}
	}
	if _, err := assign(inv, shard{10, 10}, w); err == nil {
		t.Fatal("accepted empty shard")
	}
	for _, s := range []string{"", "0/1", "01/2", "1/0", "4/3", "65/65", "1/65", "2", "2/4 ", "+1/2"} {
		if _, err := parseShard(s); err == nil {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"1/1", "2/4", "64/64"} {
		if _, err := parseShard(s); err != nil {
			t.Fatal(s, err)
		}
	}
}
func TestWeightTables(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "times.json")
	if _, err := readWeights(file); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{`null`, `[]`, `{}`, `{"packages":null,"gateway_groups":{}}`, `{"packages":{"p":null},"gateway_groups":{}}`, `{"packages":{"p":true},"gateway_groups":{}}`, `{"packages":{"p":-1},"gateway_groups":{}}`, `{"packages":{"p":"2"},"gateway_groups":{}}`} {
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readWeights(file); err == nil {
			t.Fatal(data)
		}
	}
	raw, _ := json.Marshal(map[string]any{"packages": map[string]float64{"a": 1.25}, "gateway_groups": map[string]int{"2": 0}, "source": "metadata"})
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	w, err := readWeights(file)
	if err != nil || w.Packages["a"] != 1.25 {
		t.Fatal(err, w)
	}
}
