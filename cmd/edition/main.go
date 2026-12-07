// Command edition creates matching public default profiles for distribution.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/m7gtw/gateway/internal/config"
	"go.yaml.in/yaml/v3"
)

var chartFiles = []string{"Chart.yaml", "values.yaml", "values-ha.yaml", "values.schema.json", "files/gateway.yaml", "files/collector.yaml", "templates/_helpers.tpl", "templates/gateway.yaml", "templates/collector.yaml", "templates/availability.yaml"}

func generate(root, out string) error {
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		return fmt.Errorf("edition output must not exist")
	}
	base, err := os.ReadFile(filepath.Join(root, "config/gateway.yaml")) // #nosec G304 -- operator-supplied path of a local CLI, not a request input
	if err != nil {
		return err
	}
	profile, err := config.BundledProfileYAML(base)
	if err != nil {
		return err
	}
	manifest, err := config.EditionManifestJSON()
	if err != nil {
		return err
	}
	parent := filepath.Dir(out)
	if err := os.MkdirAll(parent, 0755); err != nil { // #nosec G301 -- build output tree read by the build
		return err
	}
	stage, err := os.MkdirTemp(parent, ".edition-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	write := func(name string, b []byte) error {
		p := filepath.Join(stage, name)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil { // #nosec G301 -- build output tree read by the build
			return err
		}
		return os.WriteFile(p, b, 0644) // #nosec G306 G703 -- public build overlay under the operator-supplied path of a local CLI, not a request input
	}
	if err = write("config/gateway.yaml", profile); err != nil {
		return err
	}
	if err = write("config/edition-defaults.json", manifest); err != nil {
		return err
	}
	files := []string{"kustomization.yaml", "api/openapi.yaml", "deploy/docker/compose.yaml", "deploy/base/namespace.yaml", "deploy/base/gateway.yaml", "deploy/base/collector/kustomization.yaml", "deploy/base/collector/otel-collector.yaml", "deploy/base/collector/collector.yaml"}
	for _, name := range chartFiles {
		files = append(files, "deploy/helm/gateway/"+name)
	}
	for _, name := range files {
		b, e := os.ReadFile(filepath.Join(root, name)) // #nosec G304 -- operator-supplied path of a local CLI, not a request input
		if e != nil {
			return e
		}
		if name == "deploy/helm/gateway/files/gateway.yaml" {
			b = profile
		}
		if name == "deploy/docker/compose.yaml" {
			var compose map[string]any
			if e = yaml.Unmarshal(b, &compose); e != nil {
				return e
			}
			services, ok := compose["services"].(map[string]any)
			if !ok {
				return fmt.Errorf("invalid distribution Compose services")
			}
			gateway, ok := services["gateway"].(map[string]any)
			if !ok {
				return fmt.Errorf("invalid distribution Compose gateway")
			}
			// A staged public profile has no checkout build context. The
			// operator selects the prebuilt image made with this edition.
			delete(gateway, "build")
			if b, e = yaml.Marshal(compose); e != nil {
				return e
			}
		}
		if e = write(name, b); e != nil {
			return e
		}
	}
	return os.Rename(stage, out)
}
func execute(args []string) error {
	f := flag.NewFlagSet("edition", flag.ContinueOnError)
	out := f.String("out", "", "new default distribution directory")
	root := f.String("root", ".", "project root")
	catalog := f.Bool("catalog", false, "print all catalog flags and compiled fallback defaults")
	flags := f.Bool("flags", false, "print every catalog flag with its group, description, compiled default, run-time mutability and prerequisites (the docs' flag reference)")
	providers := f.Bool("providers", false, "print every provider preset (id, name, protocol, embeddings, models endpoint, local) as JSON, for the feature table")
	template := f.Bool("template", false, "print an empty sparse manifest")
	check := f.Bool("check", false, "validate embedded manifest and default profile")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}
	modes := 0
	for _, b := range []bool{*out != "", *catalog, *flags, *providers, *template, *check} {
		if b {
			modes++
		}
	}
	if modes != 1 {
		return fmt.Errorf("select exactly one output mode")
	}
	if *providers {
		return json.NewEncoder(os.Stdout).Encode(config.ProviderPresets())
	}
	if *template {
		fmt.Println("{\"version\":1,\"defaults\":{}}")
		return nil
	}
	if *catalog {
		if _, err := config.EditionManifestJSON(); err != nil {
			return err
		}
		type row struct {
			ID       string `json:"id"`
			Fallback bool   `json:"fallback"`
		}
		rows := []row{}
		for _, item := range config.FeatureCatalog {
			rows = append(rows, row{item.ID, (&config.Config{}).FeatureOn(item.ID)})
		}
		return json.NewEncoder(os.Stdout).Encode(rows)
	}
	if *flags {
		if _, err := config.EditionManifestJSON(); err != nil {
			return err
		}
		type row struct {
			ID          string   `json:"id"`
			Group       string   `json:"group"`
			Description string   `json:"description"`
			Fallback    bool     `json:"fallback"`
			Runtime     bool     `json:"runtime"`
			Requires    []string `json:"requires"`
			// RequiresAny: each group needs at least one of its flags on.
			RequiresAny [][]string `json:"requires_any"`
			// Integrity is the flag's data-integrity class.
			Integrity config.FeatureIntegrity `json:"integrity"`
			// Edition is community or enterprise.
			Edition string `json:"edition"`
		}
		rows := []row{}
		for _, item := range config.FeatureCatalog {
			requires := config.EditionDependencies(item.ID)
			if requires == nil {
				requires = []string{}
			}
			rows = append(rows, row{item.ID, item.Group, item.Description, (&config.Config{}).FeatureOn(item.ID), config.RuntimeMutableFeature(item.ID), requires, config.EditionAnyDependencies(item.ID), func() config.FeatureIntegrity { v, _ := config.FeatureIntegrityOf(item.ID); return v }(), config.FeatureEdition(item.ID)})
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rows)
	}
	if *check {
		b, err := os.ReadFile(filepath.Join(*root, "config/gateway.yaml"))
		if err != nil {
			return err
		}
		_, err = config.BundledProfileYAML(b)
		return err
	}
	return generate(*root, *out)
}
func main() {
	if err := execute(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "edition generation failed:", err)
		os.Exit(1)
	}
}
