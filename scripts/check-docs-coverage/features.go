package main

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/scripts/internal/featurecatalog"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/scripts/internal/parameters"
)

var featureGate = gate{name: "feature flags", surfaces: []string{"docs", "console"}, collect: collectFlags, advice: "document each flag in a published guide page and keep its console control, or add it to the exceptions in scripts/check-docs-coverage/features.go with the statement of why"}
var featureFloors = map[string]int{"docs": 300, "console": 300}
var bootExceptions = []exception{{"console", []string{
	"admin_viewer", "budget_limits", "console_users", "content_key_rotation", "enterprise_license", "enterprise_trial", "external_authorization", "feature_management", "federated_jit", "gitops_source_of_truth", "granular_rbac", "jwt_inference", "mcp_execution", "membership_roles", "oidc_backchannel_logout", "oidc_epoch_guard", "oidc_group_policy", "oidc_login", "organizations", "otlp_logs", "otlp_metrics", "otlp_traces", "provider_key_rotation", "secret_files", "secret_manager", "session_key_rotation", "source_ip_controls", "stream_admission", "team_admin_console", "team_policy_enforcement", "team_policy_management", "team_scoped_console", "tpd_limits", "tpm_limits", "ui",
}, "read once at startup (config.RuntimeMutableFeature excludes it): the resources it gates are built at boot, so the console's Settings & sources list shows its state and source with a Rollout notice and no toggle; the operator changes it in the YAML and rolls the gateway out (docs/configuration-parity.md: boot flags require a rollout)"}}

const projection = "internal/gateway/admin.go"
const consoleList = "web/src/pages.tsx"

var projectRow = regexp.MustCompile(`(?s)for _, f := range config\.FeatureCatalog \{.*?"id": f\.ID,.*?"runtime_mutable": config\.RuntimeMutableFeature\(f\.ID\)`)
var consoleRows = regexp.MustCompile(`(?s)features\.map\(\(feature\) =>.*?feature\.runtime_mutable &&.*?changeFeature\(feature\.id, !feature\.enabled\)`)

func consoleContract(tree fs.FS) (string, error) {
	var problems []string
	raw, err := fs.ReadFile(tree, projection)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	found := false
	if err == nil {
		set := token.NewFileSet()
		f, err := parser.ParseFile(set, projection, raw, parser.SkipObjectResolution)
		if err != nil {
			return "", err
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "featureCatalogView" || fn.Body == nil || fn.Recv == nil || len(fn.Recv.List) != 1 {
				continue
			}
			ptr, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			name, ok := ptr.X.(*ast.Ident)
			if !ok || name.Name != "Server" {
				continue
			}
			var normalized bytes.Buffer
			if err := format.Node(&normalized, set, fn.Body); err != nil {
				return "", err
			}
			found = projectRow.Match(normalized.Bytes())
		}
	}
	if !found {
		problems = append(problems, projection+": featureCatalogView no longer lists every FeatureCatalog flag with runtime_mutable")
	}
	raw, err = fs.ReadFile(tree, consoleList)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if !utf8.Valid(raw) {
		return "", fmt.Errorf("invalid UTF-8 in %s", consoleList)
	}
	if !bytes.Contains(raw, []byte("config?.feature_catalog || []")) || !consoleRows.Match(raw) || !bytes.Contains(raw, []byte("`/features/${encodeURIComponent(id)}`")) {
		problems = append(problems, consoleList+": the Settings & sources list no longer renders feature_catalog rows with a runtime_mutable toggle")
	}
	return strings.Join(problems, "; "), nil
}

func collectFlags(tree fs.FS) (*report, error) {
	flags, boot, err := featurecatalog.Read(tree, 100)
	if err != nil {
		return nil, err
	}
	guide, err := parameters.LoadGuide(tree)
	if err != nil {
		return nil, err
	}
	broken, err := consoleContract(tree)
	if err != nil {
		return nil, err
	}
	r := &report{gaps: map[key]detail{}, counts: map[string]int{"docs": len(flags), "console": len(flags)}}
	for id, group := range flags {
		if !guide.Names(id) && !guide.Names("features."+id) {
			r.gaps[key{"docs", id}] = detail{group: group}
		}
		if broken != "" {
			r.gaps[key{"console", id}] = detail{group, broken}
		} else if boot[id] {
			r.gaps[key{"console", id}] = detail{group, "read once at startup (RuntimeMutableFeature): shown without a toggle"}
		}
	}
	return r, nil
}
