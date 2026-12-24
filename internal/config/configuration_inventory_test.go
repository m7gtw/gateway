package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// This is a schema-drift gate, not a claim that identities, grants and private
// content are global scalar settings or generic runtime editors.
type configurationContractField struct {
	Path      string `json:"path"`
	Type      string `json:"go_type"`
	Owner     string `json:"owner_type"`
	Source    string `json:"source"`
	Shape     string `json:"shape"`
	Group     string `json:"group"`
	Treatment string `json:"treatment"`
	Terminal  bool   `json:"terminal"`
}

func extractConfigurationContract(dir, prefix string) ([]configurationContractField, error) {
	fs := token.NewFileSet()
	types := map[string]ast.Expr{}
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, errors.New("inventory source enumeration failed")
	}
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fs, p, nil, 0)
		if err != nil {
			return nil, errors.New("inventory source parsing failed")
		}
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range g.Specs {
				v, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				if _, found := types[v.Name.Name]; found {
					return nil, errors.New("inventory duplicate source type")
				}
				types[v.Name.Name] = v.Type
			}
		}
	}
	rows := []configurationContractField{}
	var walk func(ast.Expr, string, string, map[string]bool) error
	walk = func(e ast.Expr, path, owner string, seen map[string]bool) error {
		switch v := e.(type) {
		case *ast.StarExpr:
			return walk(v.X, path, owner, seen)
		case *ast.ArrayType:
			return walk(v.Elt, path+"[]", owner, seen)
		case *ast.MapType:
			return walk(v.Value, path+"{}", owner, seen)
		case *ast.Ident:
			if d, found := types[v.Name]; found {
				if seen[v.Name] {
					return errors.New("inventory recursive source type")
				}
				next := map[string]bool{}
				for k, b := range seen {
					next[k] = b
				}
				next[v.Name] = true
				return walk(d, path, v.Name, next)
			}
		case *ast.StructType:
			for _, f := range v.Fields.List {
				if f.Tag == nil || len(f.Names) > 0 && !ast.IsExported(f.Names[0].Name) {
					continue
				}
				tag, err := strconv.Unquote(f.Tag.Value)
				if err != nil {
					return errors.New("inventory invalid source tag")
				}
				yaml := reflect.StructTag(tag).Get("yaml")
				key := strings.Split(yaml, ",")[0]
				if key == "" && slices.Contains(strings.Split(yaml, ","), "inline") {
					if err := walk(f.Type, path, owner, seen); err != nil {
						return err
					}
					continue
				}
				if key == "-" || key == "" {
					continue
				}
				p := key
				if path != "" {
					p = path + "." + key
				}
				shape := "scalar"
				base := f.Type
				for {
					ptr, ok := base.(*ast.StarExpr)
					if !ok {
						break
					}
					base = ptr.X
				}
				switch k := base.(type) {
				case *ast.MapType:
					shape = "map"
				case *ast.ArrayType:
					shape = "list"
				case *ast.StructType:
					shape = "object"
				case *ast.Ident:
					if d, ok := types[k.Name]; ok {
						switch d.(type) {
						case *ast.StructType:
							shape = "object"
						case *ast.ArrayType:
							shape = "list"
						}
					}
				}
				var text bytes.Buffer
				if format.Node(&text, fs, f.Type) != nil {
					return errors.New("inventory source type formatting failed")
				}
				rows = append(rows, configurationContractField{Path: p, Type: text.String(), Owner: owner, Source: filepath.ToSlash(filepath.Join(prefix, filepath.Base(fs.Position(f.Pos()).Filename))), Shape: shape})
				if err := walk(f.Type, p, owner, seen); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if _, ok := types["Config"]; !ok {
		return nil, errors.New("inventory root type missing")
	}
	if err := walk(ast.NewIdent("Config"), "", "Config", map[string]bool{}); err != nil {
		return nil, err
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Path < rows[j].Path })
	for i := range rows {
		rows[i].Terminal = true
		for j := range rows {
			if i != j && (strings.HasPrefix(rows[j].Path, rows[i].Path+".") || strings.HasPrefix(rows[j].Path, rows[i].Path+"[]") || strings.HasPrefix(rows[j].Path, rows[i].Path+"{}")) {
				rows[i].Terminal = false
				break
			}
		}
	}
	return rows, nil
}
func compareConfigurationContract(want, got []configurationContractField) error {
	if len(want) != len(got) {
		return errors.New("configuration inventory count changed")
	}
	expected := map[string]configurationContractField{}
	for _, r := range want {
		if r.Path == "" {
			return errors.New("configuration inventory empty path")
		}
		if _, ok := expected[r.Path]; ok {
			return errors.New("configuration inventory duplicate path")
		}
		expected[r.Path] = r
	}
	seen := map[string]bool{}
	for _, r := range got {
		w, ok := expected[r.Path]
		if !ok || seen[r.Path] || r.Type != w.Type || r.Owner != w.Owner || r.Source != w.Source || r.Shape != w.Shape || r.Terminal != w.Terminal {
			return errors.New("configuration inventory topology changed")
		}
		seen[r.Path] = true
	}
	return nil
}
func TestConfigurationInventoryFrozenReachableYAMLContract(t *testing.T) {
	raw, err := os.ReadFile("testdata/configuration-registry-inventory.json")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != "440cb5f7289adb4315662041a9a1b7df22c4bb3d6441390ff141eae93990424e" {
		t.Fatal("immutable historical inventory changed")
	}
	var baseline struct {
		Fields []configurationContractField `json:"fields"`
	}
	if json.Unmarshal(raw, &baseline) != nil || len(baseline.Fields) == 0 {
		t.Fatal("historical inventory identity")
	}
	current, err := extractConfigurationContract(".", "internal/config")
	if err != nil {
		t.Fatal(err)
	}
	// Organization bindings, publication metadata, SAML trust and the
	// Published documentation address, JIT provisioning and the OTLP
	// encoding, secret paths, the auto_migrate switch, the token_login and token_bearer switches the output refusal, the alias_of, the request_events destination, the write_mode, the service-tier prices and the content capture policies and key references are finite registered deltas. Preserve
	// the immutable historical baseline and reject every unregistered delta.
	delta := []configurationContractField{
		{Path: "projects", Type: "[]Project", Owner: "Config", Source: "internal/config/config.go", Shape: "list"},
		{Path: "projects[].id", Type: "string", Owner: "Project", Source: "internal/config/ownership.go", Shape: "scalar", Terminal: true},
		{Path: "projects[].name", Type: "string", Owner: "Project", Source: "internal/config/ownership.go", Shape: "scalar", Terminal: true},
		{Path: "projects[].team_id", Type: "string", Owner: "Project", Source: "internal/config/ownership.go", Shape: "scalar", Terminal: true},
		{Path: "projects[].disabled", Type: "bool", Owner: "Project", Source: "internal/config/ownership.go", Shape: "scalar", Terminal: true},
		{Path: "keys[].project_id", Type: "string", Owner: "Key", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "keys[].reason", Type: "string", Owner: "Key", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "keys[].tags", Type: "map[string]string", Owner: "Key", Source: "internal/config/config.go", Shape: "map", Terminal: true},
		// Separate typed MFA policy; historical OIDC/SAML and parameter catalogs remain unchanged.
		{Path: "admin.federated_mfa", Type: "FederatedMFAPolicies", Owner: "Admin", Source: "internal/config/config.go", Shape: "list", Terminal: false},
		{Path: "admin.federated_mfa[].provider_id", Type: "string", Owner: "FederatedMFAPolicy", Source: "internal/config/federated_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.federated_mfa[].oidc", Type: "*OIDCMFAProof", Owner: "FederatedMFAPolicy", Source: "internal/config/federated_mfa.go", Shape: "object", Terminal: false},
		{Path: "admin.federated_mfa[].oidc.context_claim", Type: "string", Owner: "OIDCMFAProof", Source: "internal/config/federated_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.federated_mfa[].oidc.allowed_acr", Type: "[]string", Owner: "OIDCMFAProof", Source: "internal/config/federated_mfa.go", Shape: "list", Terminal: true},
		{Path: "admin.federated_mfa[].oidc.required_amr", Type: "[]string", Owner: "OIDCMFAProof", Source: "internal/config/federated_mfa.go", Shape: "list", Terminal: true},
		{Path: "admin.federated_mfa[].oidc.max_auth_age_seconds", Type: "*int64", Owner: "OIDCMFAProof", Source: "internal/config/federated_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.federated_mfa[].saml", Type: "*SAMLMFAProof", Owner: "FederatedMFAPolicy", Source: "internal/config/federated_mfa.go", Shape: "object", Terminal: false},
		{Path: "admin.federated_mfa[].saml.allowed_authn_contexts", Type: "[]string", Owner: "SAMLMFAProof", Source: "internal/config/federated_mfa.go", Shape: "list", Terminal: true},
		{Path: "admin.federated_mfa[].saml.max_auth_age_seconds", Type: "*int64", Owner: "SAMLMFAProof", Source: "internal/config/federated_mfa.go", Shape: "scalar", Terminal: true},
		// Native console MFA policy and boot passkey trust.
		{Path: "admin.local_mfa", Type: "*LocalMFAConfig", Owner: "Admin", Source: "internal/config/config.go", Shape: "object", Terminal: false},
		{Path: "admin.local_mfa.attempt_window", Type: "string", Owner: "LocalMFAPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.challenge_ttl", Type: "string", Owner: "LocalMFAPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.enrollment_ticket_ttl", Type: "string", Owner: "LocalMFAPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.fresh_proof_ttl", Type: "string", Owner: "LocalMFAPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.lockout_duration", Type: "string", Owner: "LocalMFAPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.max_attempts", Type: "int", Owner: "LocalMFAPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.max_passkeys", Type: "int", Owner: "LocalMFAPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.max_pending_per_principal", Type: "int", Owner: "LocalMFAPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.max_pending_total", Type: "int", Owner: "LocalMFAPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.protect_bootstrap", Type: "bool", Owner: "LocalMFAPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.protect_shared_viewer", Type: "bool", Owner: "LocalMFAPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.recovery_code_count", Type: "int", Owner: "LocalMFAPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.required_roles", Type: "[]string", Owner: "LocalMFAPolicy", Source: "internal/config/local_mfa.go", Shape: "list", Terminal: true},
		{Path: "admin.local_mfa.totp", Type: "LocalMFATOTPPolicy", Owner: "LocalMFAPolicy", Source: "internal/config/local_mfa.go", Shape: "object", Terminal: false},
		{Path: "admin.local_mfa.totp.algorithm", Type: "string", Owner: "LocalMFATOTPPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.totp.digits", Type: "int", Owner: "LocalMFATOTPPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.totp.issuer", Type: "string", Owner: "LocalMFATOTPPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.totp.period_seconds", Type: "int", Owner: "LocalMFATOTPPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.totp.skew_steps", Type: "*int", Owner: "LocalMFATOTPPolicy", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.webauthn", Type: "LocalMFAWebAuthn", Owner: "LocalMFAConfig", Source: "internal/config/local_mfa.go", Shape: "object", Terminal: false},
		{Path: "admin.local_mfa.webauthn.display_name", Type: "string", Owner: "LocalMFAWebAuthn", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.local_mfa.webauthn.origins", Type: "[]string", Owner: "LocalMFAWebAuthn", Source: "internal/config/local_mfa.go", Shape: "list", Terminal: true},
		{Path: "admin.local_mfa.webauthn.rp_id", Type: "string", Owner: "LocalMFAWebAuthn", Source: "internal/config/local_mfa.go", Shape: "scalar", Terminal: true},
		{Path: "admin.oidc_providers", Type: "NamedOIDCProviders", Owner: "Admin", Source: "internal/config/config.go", Shape: "list", Terminal: false},
		{Path: "admin.oidc_providers[].id", Type: "string", Owner: "NamedOIDCProvider", Source: "internal/config/oidc_providers.go", Shape: "scalar", Terminal: true},
		{Path: "admin.oidc_providers[].disabled", Type: "bool", Owner: "NamedOIDCProvider", Source: "internal/config/oidc_providers.go", Shape: "scalar", Terminal: true},
		{Path: "admin.oidc_providers[].group_policy", Type: "*OIDCGroupPolicy", Owner: "OIDC", Source: "internal/config/oidc.go", Shape: "object", Terminal: false},
		{Path: "admin.oidc_providers[].session_epoch", Type: "string", Owner: "OIDC", Source: "internal/config/oidc.go", Shape: "scalar", Terminal: true},
		{Path: "admin.oidc_providers[].label", Type: "string", Owner: "OIDC", Source: "internal/config/oidc.go", Shape: "scalar", Terminal: true},
		{Path: "admin.oidc_providers[].issuer_url", Type: "string", Owner: "OIDC", Source: "internal/config/oidc.go", Shape: "scalar", Terminal: true},
		{Path: "admin.oidc_providers[].client_id", Type: "string", Owner: "OIDC", Source: "internal/config/oidc.go", Shape: "scalar", Terminal: true},
		{Path: "admin.oidc_providers[].client_secret_env", Type: "string", Owner: "OIDC", Source: "internal/config/oidc.go", Shape: "scalar", Terminal: true},
		{Path: "admin.oidc_providers[].redirect_url", Type: "string", Owner: "OIDC", Source: "internal/config/oidc.go", Shape: "scalar", Terminal: true},
		{Path: "admin.oidc_providers[].allowed_endpoint_origins", Type: "[]string", Owner: "OIDC", Source: "internal/config/oidc.go", Shape: "list", Terminal: true},
		{Path: "admin.oidc_providers[].allow_loopback_http", Type: "bool", Owner: "OIDC", Source: "internal/config/oidc.go", Shape: "scalar", Terminal: true},
		{Path: "admin.oidc_providers[].subject_users", Type: "map[string]string", Owner: "OIDC", Source: "internal/config/oidc.go", Shape: "map", Terminal: true},
		{Path: "admin.oidc_providers[].post_logout_redirect_url", Type: "string", Owner: "OIDC", Source: "internal/config/oidc.go", Shape: "scalar", Terminal: true},
		{Path: "admin.oidc_providers[].group_policy.claim", Type: "string", Owner: "OIDCGroupPolicy", Source: "internal/config/oidc_groups.go", Shape: "scalar", Terminal: true},
		{Path: "admin.oidc_providers[].group_policy.match", Type: "string", Owner: "OIDCGroupPolicy", Source: "internal/config/oidc_groups.go", Shape: "scalar", Terminal: true},
		{Path: "admin.oidc_providers[].group_policy.required_groups", Type: "[]string", Owner: "OIDCGroupPolicy", Source: "internal/config/oidc_groups.go", Shape: "list", Terminal: true},
		// The scope request of an OIDC sign-in.
		{Path: "admin.oidc.scopes", Type: "[]string", Owner: "OIDC", Source: "internal/config/oidc.go", Shape: "list", Terminal: true},
		{Path: "admin.oidc_providers[].scopes", Type: "[]string", Owner: "OIDC", Source: "internal/config/oidc.go", Shape: "list", Terminal: true},
		{Path: "prompt_delegations", Type: "PromptDelegations", Owner: "Config", Source: "internal/config/config.go", Shape: "list"},
		{Path: "prompt_delegations[].team", Type: "string", Owner: "PromptDelegation", Source: "internal/config/prompt_delegations.go", Shape: "scalar", Terminal: true},
		{Path: "prompt_delegations[].actions", Type: "[]string", Owner: "PromptDelegation", Source: "internal/config/prompt_delegations.go", Shape: "list", Terminal: true},
		{Path: "custom_roles", Type: "CustomRolesConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "custom_roles.roles", Type: "[]CustomRole", Owner: "CustomRolesConfig", Source: "internal/config/custom_roles.go", Shape: "list"},
		{Path: "custom_roles.roles[].id", Type: "string", Owner: "CustomRole", Source: "internal/config/custom_roles.go", Shape: "scalar", Terminal: true},
		{Path: "custom_roles.roles[].name", Type: "string", Owner: "CustomRole", Source: "internal/config/custom_roles.go", Shape: "scalar", Terminal: true},
		{Path: "custom_roles.roles[].base_role", Type: "string", Owner: "CustomRole", Source: "internal/config/custom_roles.go", Shape: "scalar", Terminal: true},
		{Path: "custom_roles.roles[].permissions", Type: "[]string", Owner: "CustomRole", Source: "internal/config/custom_roles.go", Shape: "list", Terminal: true},
		{Path: "custom_roles.roles[].disabled", Type: "bool", Owner: "CustomRole", Source: "internal/config/custom_roles.go", Shape: "scalar", Terminal: true},
		{Path: "custom_roles.bindings", Type: "[]CustomRoleBinding", Owner: "CustomRolesConfig", Source: "internal/config/custom_roles.go", Shape: "list"},
		{Path: "custom_roles.bindings[].user_id", Type: "string", Owner: "CustomRoleBinding", Source: "internal/config/custom_roles.go", Shape: "scalar", Terminal: true},
		{Path: "custom_roles.bindings[].role_id", Type: "string", Owner: "CustomRoleBinding", Source: "internal/config/custom_roles.go", Shape: "scalar", Terminal: true},

		{Path: "keys[].expires_at", Type: "*time.Time", Owner: "Key", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "security.key_policy", Type: "*KeyPolicy", Owner: "SecurityConfig", Source: "internal/config/managed_key_cache.go", Shape: "object"},
		{Path: "security.key_policy.max_expiring_lifetime", Type: "string", Owner: "KeyPolicy", Source: "internal/config/key_policy.go", Shape: "scalar", Terminal: true},
		{Path: "security.key_policy.require_owner", Type: "bool", Owner: "KeyPolicy", Source: "internal/config/key_policy.go", Shape: "scalar", Terminal: true},
		{Path: "security.key_policy.required_tags", Type: "[]string", Owner: "KeyPolicy", Source: "internal/config/key_policy.go", Shape: "list", Terminal: true},
		{Path: "security.key_lifecycle", Type: "*KeyLifecycle", Owner: "SecurityConfig", Source: "internal/config/managed_key_cache.go", Shape: "object"},
		{Path: "security.key_lifecycle.interval", Type: "string", Owner: "KeyLifecycle", Source: "internal/config/key_policy.go", Shape: "scalar", Terminal: true},
		{Path: "security.key_lifecycle.state_timeout", Type: "string", Owner: "KeyLifecycle", Source: "internal/config/key_policy.go", Shape: "scalar", Terminal: true},
		{Path: "security.key_lifecycle.batch_size", Type: "*int", Owner: "KeyLifecycle", Source: "internal/config/key_policy.go", Shape: "scalar", Terminal: true},
		{Path: "security.key_lifecycle.warning_before", Type: "[]string", Owner: "KeyLifecycle", Source: "internal/config/key_policy.go", Shape: "list", Terminal: true},
		// Accepted fields retain their exact source topology.
		{Path: "models[].passthrough", Type: "*PassthroughPolicy", Owner: "Model", Source: "internal/config/config.go", Shape: "object"},
		{Path: "models[].passthrough.allowed_query_params", Type: "[]string", Owner: "PassthroughPolicy", Source: "internal/config/passthrough.go", Shape: "list", Terminal: true},
		{Path: "models[].passthrough.client_keepalive", Type: "bool", Owner: "PassthroughPolicy", Source: "internal/config/passthrough.go", Shape: "scalar", Terminal: true},
		{Path: "models[].passthrough.include_subpath", Type: "bool", Owner: "PassthroughPolicy", Source: "internal/config/passthrough.go", Shape: "scalar", Terminal: true},
		{Path: "models[].passthrough.method", Type: "string", Owner: "PassthroughPolicy", Source: "internal/config/passthrough.go", Shape: "scalar", Terminal: true},
		{Path: "models[].passthrough.upstream_path", Type: "string", Owner: "PassthroughPolicy", Source: "internal/config/passthrough.go", Shape: "scalar", Terminal: true},
		{Path: "models[].passthrough.usage_profile", Type: "string", Owner: "PassthroughPolicy", Source: "internal/config/passthrough.go", Shape: "scalar", Terminal: true},
		{Path: "models[].system_prompt", Type: "*SystemPromptPolicy", Owner: "Model", Source: "internal/config/config.go", Shape: "object"},
		{Path: "models[].system_prompt.owner_team", Type: "string", Owner: "SystemPromptPolicy", Source: "internal/config/system_prompt.go", Shape: "scalar", Terminal: true},
		{Path: "models[].system_prompt.playground_mcp_servers", Type: "[]string", Owner: "SystemPromptPolicy", Source: "internal/config/system_prompt.go", Shape: "list", Terminal: true},
		{Path: "models[].system_prompt.position", Type: "string", Owner: "SystemPromptPolicy", Source: "internal/config/system_prompt.go", Shape: "scalar", Terminal: true},
		{Path: "models[].system_prompt.prompt_id", Type: "string", Owner: "SystemPromptPolicy", Source: "internal/config/system_prompt.go", Shape: "scalar", Terminal: true},
		{Path: "models[].system_prompt.revision", Type: "int", Owner: "SystemPromptPolicy", Source: "internal/config/system_prompt.go", Shape: "scalar", Terminal: true},
		{Path: "models[].targets[].when", Type: "*TargetWhen", Owner: "Target", Source: "internal/config/config.go", Shape: "object"},
		{Path: "models[].targets[].when.key_ids", Type: "[]string", Owner: "TargetWhen", Source: "internal/config/target_when.go", Shape: "list", Terminal: true},
		{Path: "models[].targets[].when.tags", Type: "map[string][]string", Owner: "TargetWhen", Source: "internal/config/target_when.go", Shape: "map", Terminal: true},
		{Path: "models[].targets[].when.team_ids", Type: "[]string", Owner: "TargetWhen", Source: "internal/config/target_when.go", Shape: "list", Terminal: true},
		{Path: "providers[].network", Type: "*ProviderNetwork", Owner: "Provider", Source: "internal/config/config.go", Shape: "object"},
		{Path: "providers[].network.ca_file_env", Type: "string", Owner: "ProviderNetwork", Source: "internal/config/provider_network.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].network.client_cert_file_env", Type: "string", Owner: "ProviderNetwork", Source: "internal/config/provider_network.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].network.client_key_file_env", Type: "string", Owner: "ProviderNetwork", Source: "internal/config/provider_network.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].network.no_proxy", Type: "[]string", Owner: "ProviderNetwork", Source: "internal/config/provider_network.go", Shape: "list", Terminal: true},
		{Path: "providers[].network.proxy_url_env", Type: "string", Owner: "ProviderNetwork", Source: "internal/config/provider_network.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.policies[].temporary_budget_increase", Type: "*QuotaTemporaryBudgetIncrease", Owner: "QuotaPolicy", Source: "internal/config/quota.go", Shape: "object"},
		{Path: "quotas.policies[].temporary_budget_increase.amount_usd", Type: "string", Owner: "QuotaTemporaryBudgetIncrease", Source: "internal/config/quota_temporary.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.policies[].temporary_budget_increase.expires_at", Type: "string", Owner: "QuotaTemporaryBudgetIncrease", Source: "internal/config/quota_temporary.go", Shape: "scalar", Terminal: true},
		// Named outbound proxy pools.
		{Path: "providers[].network.proxy_pool", Type: "string", Owner: "ProviderNetwork", Source: "internal/config/provider_network.go", Shape: "scalar", Terminal: true},
		{Path: "proxy_pools", Type: "[]ProxyPool", Owner: "Config", Source: "internal/config/config.go", Shape: "list"},
		{Path: "proxy_pools[].id", Type: "string", Owner: "ProxyPool", Source: "internal/config/proxy_pools.go", Shape: "scalar", Terminal: true},
		{Path: "proxy_pools[].members", Type: "[]ProxyPoolMember", Owner: "ProxyPool", Source: "internal/config/proxy_pools.go", Shape: "list"},
		{Path: "proxy_pools[].members[].id", Type: "string", Owner: "ProxyPoolMember", Source: "internal/config/proxy_pools.go", Shape: "scalar", Terminal: true},
		{Path: "proxy_pools[].members[].proxy_url_env", Type: "string", Owner: "ProxyPoolMember", Source: "internal/config/proxy_pools.go", Shape: "scalar", Terminal: true},
		{Path: "proxy_pools[].strategy", Type: "string", Owner: "ProxyPool", Source: "internal/config/proxy_pools.go", Shape: "scalar", Terminal: true},
		{Path: "proxy_pools[].max_in_flight", Type: "int", Owner: "ProxyPool", Source: "internal/config/proxy_pools.go", Shape: "scalar", Terminal: true},
		{Path: "proxy_pools[].max_connections_per_member", Type: "int", Owner: "ProxyPool", Source: "internal/config/proxy_pools.go", Shape: "scalar", Terminal: true},
		{Path: "proxy_pools[].failure_threshold", Type: "int", Owner: "ProxyPool", Source: "internal/config/proxy_pools.go", Shape: "scalar", Terminal: true},
		{Path: "proxy_pools[].cooldown_seconds", Type: "int", Owner: "ProxyPool", Source: "internal/config/proxy_pools.go", Shape: "scalar", Terminal: true},
		{Path: "proxy_pools[].providers", Type: "[]string", Owner: "ProxyPool", Source: "internal/config/proxy_pools.go", Shape: "list", Terminal: true},
		// Prompt compression.
		{Path: "models[].prompt_compression", Type: "*PromptCompressionPolicy", Owner: "Model", Source: "internal/config/config.go", Shape: "object"},
		{Path: "models[].prompt_compression.mode", Type: "string", Owner: "PromptCompressionPolicy", Source: "internal/config/prompt_compression.go", Shape: "scalar", Terminal: true},
		{Path: "models[].prompt_compression.min_chars", Type: "int", Owner: "PromptCompressionPolicy", Source: "internal/config/prompt_compression.go", Shape: "scalar", Terminal: true},
		// Adaptive routing.
		{Path: "models[].adaptive_routing", Type: "*AdaptiveRoutingPolicy", Owner: "Model", Source: "internal/config/config.go", Shape: "object"},
		{Path: "models[].adaptive_routing.history", Type: "int", Owner: "AdaptiveRoutingPolicy", Source: "internal/config/adaptive_routing.go", Shape: "scalar", Terminal: true},
		{Path: "models[].adaptive_routing.failure_threshold", Type: "int", Owner: "AdaptiveRoutingPolicy", Source: "internal/config/adaptive_routing.go", Shape: "scalar", Terminal: true},
		{Path: "models[].adaptive_routing.cooldown", Type: "string", Owner: "AdaptiveRoutingPolicy", Source: "internal/config/adaptive_routing.go", Shape: "scalar", Terminal: true},
		// Per-child quota templates.
		{Path: "quotas.policies[].child", Type: "*QuotaChildTemplate", Owner: "QuotaPolicy", Source: "internal/config/quota.go", Shape: "object"},
		{Path: "quotas.policies[].child.selector", Type: "string", Owner: "QuotaChildTemplate", Source: "internal/config/quota_hierarchy.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.policies[].child.tpm", Type: "int64", Owner: "QuotaChildTemplate", Source: "internal/config/quota_hierarchy.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.policies[].child.tpd", Type: "int64", Owner: "QuotaChildTemplate", Source: "internal/config/quota_hierarchy.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.policies[].child.budget_usd", Type: "string", Owner: "QuotaChildTemplate", Source: "internal/config/quota_hierarchy.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.policies[].child.budget_period", Type: "string", Owner: "QuotaChildTemplate", Source: "internal/config/quota_hierarchy.go", Shape: "scalar", Terminal: true},
		// Typed active health/shared resilience policy fields.
		{Path: "models[].targets[].health_check", Type: "*TargetHealthCheck", Owner: "Target", Source: "internal/config/config.go", Shape: "object"},
		{Path: "models[].targets[].health_check.method", Type: "string", Owner: "TargetHealthCheck", Source: "internal/config/active_resilience.go", Shape: "scalar", Terminal: true},
		{Path: "models[].targets[].health_check.path", Type: "string", Owner: "TargetHealthCheck", Source: "internal/config/active_resilience.go", Shape: "scalar", Terminal: true},
		{Path: "models[].targets[].health_check.success_statuses", Type: "[]int", Owner: "TargetHealthCheck", Source: "internal/config/active_resilience.go", Shape: "list", Terminal: true},
		{Path: "resiliency.state_retention", Type: "string", Owner: "ResiliencyConfig", Source: "internal/config/resilience.go", Shape: "scalar", Terminal: true},
		{Path: "resiliency.state_timeout", Type: "string", Owner: "ResiliencyConfig", Source: "internal/config/resilience.go", Shape: "scalar", Terminal: true},
		{Path: "resiliency.health_checks", Type: "*HealthChecksConfig", Owner: "ResiliencyConfig", Source: "internal/config/resilience.go", Shape: "object"},
		{Path: "resiliency.health_checks.interval", Type: "string", Owner: "HealthChecksConfig", Source: "internal/config/active_resilience.go", Shape: "scalar", Terminal: true},
		{Path: "resiliency.health_checks.timeout", Type: "string", Owner: "HealthChecksConfig", Source: "internal/config/active_resilience.go", Shape: "scalar", Terminal: true},
		{Path: "resiliency.health_checks.stale_after", Type: "string", Owner: "HealthChecksConfig", Source: "internal/config/active_resilience.go", Shape: "scalar", Terminal: true},
		{Path: "resiliency.health_checks.max_concurrent", Type: "*int", Owner: "HealthChecksConfig", Source: "internal/config/active_resilience.go", Shape: "scalar", Terminal: true},
		{Path: "resiliency.health_checks.failure_threshold", Type: "*int", Owner: "HealthChecksConfig", Source: "internal/config/active_resilience.go", Shape: "scalar", Terminal: true},
		{Path: "resiliency.health_checks.success_threshold", Type: "*int", Owner: "HealthChecksConfig", Source: "internal/config/active_resilience.go", Shape: "scalar", Terminal: true},
		{Path: "resiliency.health_checks.unknown_policy", Type: "string", Owner: "HealthChecksConfig", Source: "internal/config/active_resilience.go", Shape: "scalar", Terminal: true},
		{Path: "resiliency.shared_circuit", Type: "*SharedCircuitConfig", Owner: "ResiliencyConfig", Source: "internal/config/resilience.go", Shape: "object"},
		{Path: "resiliency.shared_circuit.half_open_lease", Type: "string", Owner: "SharedCircuitConfig", Source: "internal/config/active_resilience.go", Shape: "scalar", Terminal: true},
		// Closed, bounded schema mapping; its JSON keywords are validated by the profile.
		{Path: "prompts[].input_schema", Type: "PromptInputSchema", Owner: "PromptDefinition", Source: "internal/config/prompts.go", Shape: "scalar", Terminal: true},
		{Path: "docs_site.url", Type: "string", Owner: "DocsSite", Source: "internal/config/docs_site.go", Shape: "scalar", Terminal: true},
		{Path: "telemetry.otlp.protocol", Type: "string", Owner: "OTLPEndpoints", Source: "internal/config/telemetry.go", Shape: "scalar", Terminal: true},
		// OTLP metrics export.
		{Path: "telemetry.otlp.metrics_endpoint", Type: "string", Owner: "OTLPEndpoints", Source: "internal/config/telemetry.go", Shape: "scalar", Terminal: true},
		{Path: "telemetry.otlp.metrics_interval", Type: "string", Owner: "OTLPEndpoints", Source: "internal/config/telemetry.go", Shape: "scalar", Terminal: true},
		{Path: "telemetry.otlp.metrics_timeout", Type: "string", Owner: "OTLPEndpoints", Source: "internal/config/telemetry.go", Shape: "scalar", Terminal: true},
		{Path: "admin.jit", Type: "*JITProvisioning", Owner: "Admin", Source: "internal/config/config.go", Shape: "object"},
		{Path: "admin.jit.require_approval", Type: "*bool", Owner: "JITProvisioning", Source: "internal/config/jit.go", Shape: "scalar", Terminal: true},
		{Path: "admin.jit.allowed_email_domains", Type: "[]string", Owner: "JITProvisioning", Source: "internal/config/jit.go", Shape: "list", Terminal: true},
		{Path: "admin.jit.allowed_groups", Type: "[]string", Owner: "JITProvisioning", Source: "internal/config/jit.go", Shape: "list", Terminal: true},
		{Path: "admin.jit.oidc_groups_claim", Type: "string", Owner: "JITProvisioning", Source: "internal/config/jit.go", Shape: "scalar", Terminal: true},
		{Path: "admin.jit.saml_email_attribute", Type: "string", Owner: "JITProvisioning", Source: "internal/config/jit.go", Shape: "scalar", Terminal: true},
		{Path: "admin.jit.saml_groups_attribute", Type: "string", Owner: "JITProvisioning", Source: "internal/config/jit.go", Shape: "scalar", Terminal: true},
		{Path: "admin.jit.saml_email_verified_attribute", Type: "string", Owner: "JITProvisioning", Source: "internal/config/jit.go", Shape: "scalar", Terminal: true},
		{Path: "admin.jit.max_pending", Type: "int", Owner: "JITProvisioning", Source: "internal/config/jit.go", Shape: "scalar", Terminal: true},
		{Path: "model_registry", Type: "ModelRegistryConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "model_registry.fetch_timeout", Type: "string", Owner: "ModelRegistryConfig", Source: "internal/config/model_registry.go", Shape: "scalar", Terminal: true},
		{Path: "model_registry.cache_ttl", Type: "string", Owner: "ModelRegistryConfig", Source: "internal/config/model_registry.go", Shape: "scalar", Terminal: true},
		{Path: "model_registry.sources", Type: "*ModelRegistrySources", Owner: "ModelRegistryConfig", Source: "internal/config/model_registry.go", Shape: "object"},
		{Path: "model_registry.sources.cost_map", Type: "bool", Owner: "ModelRegistrySources", Source: "internal/config/model_registry.go", Shape: "scalar", Terminal: true},
		{Path: "model_registry.sources.modelsdev", Type: "bool", Owner: "ModelRegistrySources", Source: "internal/config/model_registry.go", Shape: "scalar", Terminal: true},
		{Path: "model_rankings", Type: "ModelRankingsConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "model_rankings.fetch_timeout", Type: "string", Owner: "ModelRankingsConfig", Source: "internal/config/model_rankings.go", Shape: "scalar", Terminal: true},
		{Path: "model_rankings.cache_ttl", Type: "string", Owner: "ModelRankingsConfig", Source: "internal/config/model_rankings.go", Shape: "scalar", Terminal: true},
		{Path: "models[].hub", Type: "*ModelHubPublication", Owner: "Model", Source: "internal/config/config.go", Shape: "object"},
		{Path: "models[].hub.published", Type: "bool", Owner: "ModelHubPublication", Source: "internal/config/model_hub.go", Shape: "scalar", Terminal: true},
		{Path: "models[].hub.title", Type: "string", Owner: "ModelHubPublication", Source: "internal/config/model_hub.go", Shape: "scalar", Terminal: true},
		{Path: "models[].hub.description", Type: "string", Owner: "ModelHubPublication", Source: "internal/config/model_hub.go", Shape: "scalar", Terminal: true},
		{Path: "models[].hub.tags", Type: "[]string", Owner: "ModelHubPublication", Source: "internal/config/model_hub.go", Shape: "list", Terminal: true},
		{Path: "plan_entitlements.organization_bindings", Type: "[]OrganizationPlanBinding", Owner: "PlanEntitlementsConfig", Source: "internal/config/entitlements.go", Shape: "list"},
		{Path: "plan_entitlements.organization_bindings[].organization_id", Type: "string", Owner: "OrganizationPlanBinding", Source: "internal/config/entitlements.go", Shape: "scalar", Terminal: true},
		{Path: "plan_entitlements.organization_bindings[].plan_id", Type: "string", Owner: "OrganizationPlanBinding", Source: "internal/config/entitlements.go", Shape: "scalar", Terminal: true},
		{Path: "plan_entitlements.organization_bindings[].disabled", Type: "bool", Owner: "OrganizationPlanBinding", Source: "internal/config/entitlements.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml", Type: "*SAMLSettings", Owner: "Admin", Source: "internal/config/config.go", Shape: "object"},
		{Path: "admin.saml.acs_url", Type: "string", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml.assertion_max_age", Type: "string", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml.clock_skew", Type: "string", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml.entity_id", Type: "string", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml.idp_entity_id", Type: "string", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml.idp_signing_certificates_pem", Type: "[]string", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "list", Terminal: true},
		{Path: "admin.saml.idp_sso_url", Type: "string", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml.label", Type: "string", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml.max_concurrent_callbacks", Type: "int", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml.max_response_bytes", Type: "int64", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml.max_xml_tokens", Type: "int64", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml.request_ttl", Type: "string", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml.session_epoch", Type: "string", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml.subject_users", Type: "map[string]string", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "map", Terminal: true},
		{Path: "secret_manager.paths", Type: "map[string]string", Owner: "SecretManagerConfig", Source: "internal/config/secret_manager.go", Shape: "map", Terminal: true},
		// Request parameter policy.
		{Path: "models[].unsupported_parameters", Type: "string", Owner: "Model", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "models[].targets[].request_defaults", Type: "map[string]any", Owner: "Target", Source: "internal/config/config.go", Shape: "map", Terminal: true},
		{Path: "models[].targets[].request_overrides", Type: "map[string]any", Owner: "Target", Source: "internal/config/config.go", Shape: "map", Terminal: true},
		{Path: "models[].targets[].max_output_tokens", Type: "int", Owner: "Target", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "models[].targets[].drop_parameters", Type: "[]string", Owner: "Target", Source: "internal/config/config.go", Shape: "list", Terminal: true},
		{Path: "storage.database.auto_migrate", Type: "*bool", Owner: "DatabaseConfig", Source: "internal/config/storage.go", Shape: "scalar", Terminal: true},
		// The database engine; the historical storage.postgres paths were
		// renamed in place to storage.database (no compatibility alias).
		{Path: "storage.database.engine", Type: "DatabaseEngine", Owner: "DatabaseConfig", Source: "internal/config/storage.go", Shape: "scalar", Terminal: true},
		// Stream usage injection.
		{Path: "models[].stream_usage", Type: "string", Owner: "Model", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		// Shared-token console login switch.
		{Path: "admin.token_login", Type: "*bool", Owner: "Admin", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "admin.token_bearer", Type: "*bool", Owner: "Admin", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		// Model aliases.
		{Path: "models[].alias_of", Type: "string", Owner: "Model", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		// Refusal that replaces an answer blocked at output.
		{Path: "guardrails[].refusal", Type: "string", Owner: "Guardrail", Source: "internal/config/guardrails.go", Shape: "scalar", Terminal: true},
		// Per-request audit events.
		{Path: "logging.request_events", Type: "string", Owner: "Logging", Source: "internal/config/network.go", Shape: "scalar", Terminal: true},
		// Asynchronous log writes.
		{Path: "logging.write_mode", Type: "string", Owner: "Logging", Source: "internal/config/network.go", Shape: "scalar", Terminal: true},
		// Service-tier prices in the manual price book and approved quota rates.
		{Path: "price_book[].service_tiers", Type: "map[string]ManualTierPrice", Owner: "ManualPrice", Source: "internal/config/config.go", Shape: "map"},
		{Path: "price_book[].service_tiers{}.cache_read_per_million", Type: "string", Owner: "ManualTierPrice", Source: "internal/config/service_tier.go", Shape: "scalar", Terminal: true},
		{Path: "price_book[].service_tiers{}.cache_write_per_million", Type: "string", Owner: "ManualTierPrice", Source: "internal/config/service_tier.go", Shape: "scalar", Terminal: true},
		{Path: "price_book[].service_tiers{}.input_per_million", Type: "string", Owner: "ManualTierPrice", Source: "internal/config/service_tier.go", Shape: "scalar", Terminal: true},
		{Path: "price_book[].service_tiers{}.output_per_million", Type: "string", Owner: "ManualTierPrice", Source: "internal/config/service_tier.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.rates[].service_tiers", Type: "map[string]QuotaTierRate", Owner: "QuotaRate", Source: "internal/config/quota.go", Shape: "map"},
		{Path: "quotas.rates[].service_tiers{}.cache_read_usd_per_million", Type: "string", Owner: "QuotaTierRate", Source: "internal/config/service_tier.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.rates[].service_tiers{}.cache_write_1h_usd_per_million", Type: "string", Owner: "QuotaTierRate", Source: "internal/config/service_tier.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.rates[].service_tiers{}.cache_write_usd_per_million", Type: "string", Owner: "QuotaTierRate", Source: "internal/config/service_tier.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.rates[].service_tiers{}.input_usd_per_million", Type: "string", Owner: "QuotaTierRate", Source: "internal/config/service_tier.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.rates[].service_tiers{}.output_usd_per_million", Type: "string", Owner: "QuotaTierRate", Source: "internal/config/service_tier.go", Shape: "scalar", Terminal: true},
		// Explicit provider credential pools, secret references remain private.
		{Path: "providers[].credentials", Type: "[]ProviderCredential", Owner: "Provider", Source: "internal/config/config.go", Shape: "list"},
		{Path: "providers[].credentials[].id", Type: "string", Owner: "ProviderCredential", Source: "internal/config/provider_credentials.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].credentials[].api_key_env", Type: "string", Owner: "ProviderCredential", Source: "internal/config/provider_credentials.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].credentials[].weight", Type: "*int", Owner: "ProviderCredential", Source: "internal/config/provider_credentials.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].credentials[].cooldown", Type: "string", Owner: "ProviderCredential", Source: "internal/config/provider_credentials.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].credentials[].disabled", Type: "bool", Owner: "ProviderCredential", Source: "internal/config/provider_credentials.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].primary_credential_id", Type: "string", Owner: "Provider", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].credential_cooldown_statuses", Type: "*[]int", Owner: "Provider", Source: "internal/config/config.go", Shape: "list", Terminal: true},
		{Path: "providers[].credential_selection_max_body_bytes", Type: "int", Owner: "Provider", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		// Declared source restrictions and trusted forwarding bounds.
		{Path: "keys[].allowed_source_cidrs", Type: "[]string", Owner: "Key", Source: "internal/config/config.go", Shape: "list", Terminal: true},
		{Path: "admin.allowed_source_cidrs", Type: "[]string", Owner: "Admin", Source: "internal/config/config.go", Shape: "list", Terminal: true},
		{Path: "server.trusted_proxies", Type: "[]string", Owner: "ServerConfig", Source: "internal/config/server.go", Shape: "list", Terminal: true},
		{Path: "server.forwarded_for_max_hops", Type: "int", Owner: "ServerConfig", Source: "internal/config/server.go", Shape: "scalar", Terminal: true},
		{Path: "server.forwarded_for_max_bytes", Type: "int", Owner: "ServerConfig", Source: "internal/config/server.go", Shape: "scalar", Terminal: true},
		// Bounded provider/session boot trust and offline command controls.
		{Path: "admin.session_previous_key_env", Type: "string", Owner: "Admin", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "admin.session_previous_key_valid_until", Type: "string", Owner: "Admin", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "storage.provider_encryption_previous_key_env", Type: "string", Owner: "Storage", Source: "internal/config/storage.go", Shape: "scalar", Terminal: true},
		{Path: "storage.reencrypt", Type: "ReencryptConfig", Owner: "Storage", Source: "internal/config/storage.go", Shape: "object"},
		{Path: "storage.reencrypt.page_size", Type: "int", Owner: "ReencryptConfig", Source: "internal/config/provider_keyring.go", Shape: "scalar", Terminal: true},
		{Path: "storage.reencrypt.timeout", Type: "string", Owner: "ReencryptConfig", Source: "internal/config/provider_keyring.go", Shape: "scalar", Terminal: true},
		{Path: "storage.reencrypt.max_ciphertext_mib", Type: "int", Owner: "ReencryptConfig", Source: "internal/config/provider_keyring.go", Shape: "scalar", Terminal: true},
		// Content capture policies and the content key references.
		{Path: "content_capture", Type: "ContentCaptureConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		// Contractual audit retention.
		{Path: "audit_retention", Type: "AuditRetentionConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "audit_retention.revision", Type: "int64", Owner: "AuditRetentionConfig", Source: "internal/config/audit_retention.go", Shape: "scalar", Terminal: true},
		{Path: "audit_retention.retain_days", Type: "int", Owner: "AuditRetentionConfig", Source: "internal/config/audit_retention.go", Shape: "scalar", Terminal: true},
		{Path: "audit_retention.minimum_days", Type: "int", Owner: "AuditRetentionConfig", Source: "internal/config/audit_retention.go", Shape: "scalar", Terminal: true},
		{Path: "audit_retention.maximum_days", Type: "int", Owner: "AuditRetentionConfig", Source: "internal/config/audit_retention.go", Shape: "scalar", Terminal: true},
		{Path: "audit_retention.batch_size", Type: "int", Owner: "AuditRetentionConfig", Source: "internal/config/audit_retention.go", Shape: "scalar", Terminal: true},
		{Path: "audit_retention.interval", Type: "string", Owner: "AuditRetentionConfig", Source: "internal/config/audit_retention.go", Shape: "scalar", Terminal: true},
		// Client source metadata.
		{Path: "client_source_metadata", Type: "ClientSourceMetadata", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "client_source_metadata.retention_days", Type: "int", Owner: "ClientSourceMetadata", Source: "internal/config/client_source.go", Shape: "scalar", Terminal: true},
		{Path: "client_source_metadata.read", Type: "string", Owner: "ClientSourceMetadata", Source: "internal/config/client_source.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.policies", Type: "[]ContentCapturePolicy", Owner: "ContentCaptureConfig", Source: "internal/config/content_capture.go", Shape: "list"},
		{Path: "content_capture.policies[].team", Type: "string", Owner: "ContentCapturePolicy", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.policies[].capture", Type: "string", Owner: "ContentCapturePolicy", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.policies[].sample_rate", Type: "*float64", Owner: "ContentCapturePolicy", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.policies[].retention_days", Type: "int", Owner: "ContentCapturePolicy", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.policies[].max_bytes", Type: "int", Owner: "ContentCapturePolicy", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.policies[].keys", Type: "[]string", Owner: "ContentCapturePolicy", Source: "internal/config/content_capture.go", Shape: "list", Terminal: true},
		{Path: "content_capture.policies[].models", Type: "[]string", Owner: "ContentCapturePolicy", Source: "internal/config/content_capture.go", Shape: "list", Terminal: true},
		{Path: "content_capture.policies[].disabled", Type: "bool", Owner: "ContentCapturePolicy", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		// One content-capture policy: the request views, the
		// purposes and the operations of a team policy.
		{Path: "content_capture.policies[].request_view", Type: "string", Owner: "ContentCapturePolicy", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.policies[].purposes", Type: "[]string", Owner: "ContentCapturePolicy", Source: "internal/config/content_capture.go", Shape: "list", Terminal: true},
		{Path: "content_capture.policies[].operations", Type: "[]string", Owner: "ContentCapturePolicy", Source: "internal/config/content_capture.go", Shape: "list", Terminal: true},
		{Path: "content_capture.policies[].evaluation", Type: "ContentEvaluationLimits", Owner: "ContentCapturePolicy", Source: "internal/config/content_capture.go", Shape: "object"},
		{Path: "content_capture.policies[].evaluation.sample_rate", Type: "*float64", Owner: "ContentEvaluationLimits", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.policies[].evaluation.retention_days", Type: "int", Owner: "ContentEvaluationLimits", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.policies[].evaluation.models", Type: "[]string", Owner: "ContentEvaluationLimits", Source: "internal/config/content_capture.go", Shape: "list", Terminal: true},
		{Path: "content_capture.policies[].evaluation.operations", Type: "[]string", Owner: "ContentEvaluationLimits", Source: "internal/config/content_capture.go", Shape: "list", Terminal: true},
		// Extension: the bounds of a team's captured media.
		{Path: "content_capture.policies[].media", Type: "ContentMediaLimits", Owner: "ContentCapturePolicy", Source: "internal/config/content_capture.go", Shape: "object"},
		{Path: "content_capture.policies[].media.disabled", Type: "bool", Owner: "ContentMediaLimits", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.policies[].media.max_items", Type: "int", Owner: "ContentMediaLimits", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.policies[].media.max_item_bytes", Type: "int", Owner: "ContentMediaLimits", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.policies[].media.max_team_bytes", Type: "int64", Owner: "ContentMediaLimits", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "storage.content_encryption_key_env", Type: "string", Owner: "Storage", Source: "internal/config/storage.go", Shape: "scalar", Terminal: true},
		{Path: "storage.content_encryption_previous_key_env", Type: "string", Owner: "Storage", Source: "internal/config/storage.go", Shape: "scalar", Terminal: true},
		// Prompt cache points on Claude targets.
		{Path: "models[].targets[].prompt_cache", Type: "*PromptCache", Owner: "Target", Source: "internal/config/config.go", Shape: "object"},
		{Path: "models[].targets[].prompt_cache.mode", Type: "string", Owner: "PromptCache", Source: "internal/config/prompt_cache.go", Shape: "scalar", Terminal: true},
		{Path: "models[].targets[].prompt_cache.ttl", Type: "string", Owner: "PromptCache", Source: "internal/config/prompt_cache.go", Shape: "scalar", Terminal: true},
		{Path: "models[].targets[].prompt_cache.points", Type: "[]string", Owner: "PromptCache", Source: "internal/config/prompt_cache.go", Shape: "list", Terminal: true},
		{Path: "models[].targets[].prompt_cache.min_prefix_tokens", Type: "int", Owner: "PromptCache", Source: "internal/config/prompt_cache.go", Shape: "scalar", Terminal: true},
		// Client header forwarding allowlist per provider.
		{Path: "providers[].forward_client_headers", Type: "[]string", Owner: "Provider", Source: "internal/config/config.go", Shape: "list", Terminal: true},
		// Console login lockout.
		{Path: "admin.login_lockout", Type: "*LoginLockout", Owner: "Admin", Source: "internal/config/config.go", Shape: "object"},
		{Path: "admin.login_lockout.max_failures", Type: "*int", Owner: "LoginLockout", Source: "internal/config/login_lockout.go", Shape: "scalar", Terminal: true},
		{Path: "admin.login_lockout.window", Type: "string", Owner: "LoginLockout", Source: "internal/config/login_lockout.go", Shape: "scalar", Terminal: true},
		{Path: "admin.login_lockout.lockout", Type: "string", Owner: "LoginLockout", Source: "internal/config/login_lockout.go", Shape: "scalar", Terminal: true},
		// Monitor-mode guardrails.
		{Path: "guardrails[].monitor_action", Type: "string", Owner: "Guardrail", Source: "internal/config/guardrails.go", Shape: "scalar", Terminal: true},
		{Path: "guardrails[].sample_percent", Type: "*int", Owner: "Guardrail", Source: "internal/config/guardrails.go", Shape: "scalar", Terminal: true},
		// Streaming output guardrails.
		{Path: "guardrails[].stream", Type: "string", Owner: "Guardrail", Source: "internal/config/guardrails.go", Shape: "scalar", Terminal: true},
		// Whether a local guardrail reads the assistant's tool calls in the
		// request history.
		{Path: "guardrails[].tool_calls", Type: "string", Owner: "Guardrail", Source: "internal/config/guardrails.go", Shape: "scalar", Terminal: true},
		// Whether a mask writes placeholders the answer is restored from.
		{Path: "guardrails[].reversible", Type: "bool", Owner: "Guardrail", Source: "internal/config/guardrails.go", Shape: "scalar", Terminal: true},
		{Path: "guardrail_streaming", Type: "GuardrailStreaming", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "guardrail_streaming.window_bytes", Type: "int", Owner: "GuardrailStreaming", Source: "internal/config/guardrails.go", Shape: "scalar", Terminal: true},
		{Path: "guardrail_streaming.holdback_bytes", Type: "*int", Owner: "GuardrailStreaming", Source: "internal/config/guardrails.go", Shape: "scalar", Terminal: true},
		{Path: "guardrail_streaming.boundary", Type: "string", Owner: "GuardrailStreaming", Source: "internal/config/guardrails.go", Shape: "scalar", Terminal: true},
		{Path: "guardrail_streaming.max_held_bytes", Type: "int", Owner: "GuardrailStreaming", Source: "internal/config/guardrails.go", Shape: "scalar", Terminal: true},
		// Request body limits.
		{Path: "network.max_request_body_mib", Type: "int", Owner: "Network", Source: "internal/config/network.go", Shape: "scalar", Terminal: true},
		{Path: "models[].max_request_body_mib", Type: "int", Owner: "Model", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		// SSE keepalive comments to the client.
		{Path: "network.client_keepalive_interval", Type: "string", Owner: "Network", Source: "internal/config/network.go", Shape: "scalar", Terminal: true},
		// Opt-in response headers.
		{Path: "server.response_headers", Type: "ResponseHeaders", Owner: "ServerConfig", Source: "internal/config/server.go", Shape: "object"},
		{Path: "server.response_headers.provider_rate_limits", Type: "bool", Owner: "ResponseHeaders", Source: "internal/config/response_headers.go", Shape: "scalar", Terminal: true},
		{Path: "server.response_headers.attempts", Type: "bool", Owner: "ResponseHeaders", Source: "internal/config/response_headers.go", Shape: "scalar", Terminal: true},
		{Path: "server.response_headers.served_target", Type: "bool", Owner: "ResponseHeaders", Source: "internal/config/response_headers.go", Shape: "scalar", Terminal: true},
		{Path: "server.response_headers.cost", Type: "bool", Owner: "ResponseHeaders", Source: "internal/config/response_headers.go", Shape: "scalar", Terminal: true},
		// CORS for the inference API.
		{Path: "server.cors", Type: "CORS", Owner: "ServerConfig", Source: "internal/config/server.go", Shape: "object"},
		{Path: "server.cors.allowed_origins", Type: "[]string", Owner: "CORS", Source: "internal/config/cors.go", Shape: "list", Terminal: true},
		{Path: "server.cors.allowed_headers", Type: "[]string", Owner: "CORS", Source: "internal/config/cors.go", Shape: "list", Terminal: true},
		{Path: "server.cors.max_age", Type: "string", Owner: "CORS", Source: "internal/config/cors.go", Shape: "scalar", Terminal: true},
		{Path: "server.cors.allow_credentials", Type: "bool", Owner: "CORS", Source: "internal/config/cors.go", Shape: "scalar", Terminal: true},
		// Typed fixed-window model and key-model request policies.
		{Path: "rate_policies[].model_id", Type: "string", Owner: "RatePolicy", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "rate_policies[].requests_per_window", Type: "int", Owner: "RatePolicy", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "rate_policies[].window", Type: "string", Owner: "RatePolicy", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		// Concurrency cap per key and per team.
		{Path: "rate_policies[].max_concurrent", Type: "int", Owner: "RatePolicy", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		// Attribution requirements on keys and teams.
		{Path: "keys[].require", Type: "AttributionRequirement", Owner: "Key", Source: "internal/config/config.go", Shape: "object"},
		{Path: "keys[].require.end_user", Type: "bool", Owner: "AttributionRequirement", Source: "internal/config/attribution.go", Shape: "scalar", Terminal: true},
		{Path: "keys[].require.tags", Type: "[]string", Owner: "AttributionRequirement", Source: "internal/config/attribution.go", Shape: "list", Terminal: true},
		{Path: "team_requirements", Type: "[]TeamRequirement", Owner: "Config", Source: "internal/config/config.go", Shape: "list"},
		{Path: "team_requirements[].team", Type: "string", Owner: "TeamRequirement", Source: "internal/config/attribution.go", Shape: "scalar", Terminal: true},
		{Path: "team_requirements[].require", Type: "AttributionRequirement", Owner: "TeamRequirement", Source: "internal/config/attribution.go", Shape: "object"},
		{Path: "team_requirements[].require.end_user", Type: "bool", Owner: "AttributionRequirement", Source: "internal/config/attribution.go", Shape: "scalar", Terminal: true},
		{Path: "team_requirements[].require.tags", Type: "[]string", Owner: "AttributionRequirement", Source: "internal/config/attribution.go", Shape: "list", Terminal: true},
		// Pre-dispatch context window check.
		{Path: "models[].targets[].max_input_tokens", Type: "int", Owner: "Target", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "models[].targets[].max_input_tokens_margin_percent", Type: "*int", Owner: "Target", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		// Optional managed credential cache policy.
		{Path: "security", Type: "SecurityConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "security.managed_key_cache", Type: "*ManagedKeyCachePolicy", Owner: "SecurityConfig", Source: "internal/config/managed_key_cache.go", Shape: "object"},
		{Path: "security.managed_key_cache.ttl", Type: "string", Owner: "ManagedKeyCachePolicy", Source: "internal/config/managed_key_cache.go", Shape: "scalar", Terminal: true},
		{Path: "security.managed_key_cache.stale_on_database_error", Type: "string", Owner: "ManagedKeyCachePolicy", Source: "internal/config/managed_key_cache.go", Shape: "scalar", Terminal: true},
		{Path: "security.managed_key_cache.max_entries", Type: "int", Owner: "ManagedKeyCachePolicy", Source: "internal/config/managed_key_cache.go", Shape: "scalar", Terminal: true},
		{Path: "security.managed_key_cache.max_bytes_mib", Type: "int", Owner: "ManagedKeyCachePolicy", Source: "internal/config/managed_key_cache.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.channels[].digest", Type: "*AlertDigestPolicy", Owner: "AlertChannel", Source: "internal/config/alerting.go", Shape: "object"},
		{Path: "alerting.channels[].digest.enabled", Type: "bool", Owner: "AlertDigestPolicy", Source: "internal/config/alert_digests.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.channels[].digest.interval", Type: "string", Owner: "AlertDigestPolicy", Source: "internal/config/alert_digests.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.channels[].digest.max_alerts", Type: "int", Owner: "AlertDigestPolicy", Source: "internal/config/alert_digests.go", Shape: "scalar", Terminal: true},
		// Operational alert thresholds.
		{Path: "alerting.operational", Type: "OperationalAlerts", Owner: "AlertingConfig", Source: "internal/config/alerting.go", Shape: "object"},
		{Path: "alerting.operational.interval", Type: "string", Owner: "OperationalAlerts", Source: "internal/config/alerting.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.operational.cooldown", Type: "string", Owner: "OperationalAlerts", Source: "internal/config/alerting.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.operational.provider_error_ratio", Type: "float64", Owner: "OperationalAlerts", Source: "internal/config/alerting.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.operational.provider_min_attempts", Type: "int", Owner: "OperationalAlerts", Source: "internal/config/alerting.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.operational.provider_slow_p95", Type: "string", Owner: "OperationalAlerts", Source: "internal/config/alerting.go", Shape: "scalar", Terminal: true},
		// Codex CLI catalog override per alias.
		{Path: "models[].codex", Type: "*CodexModelSettings", Owner: "Model", Source: "internal/config/config.go", Shape: "object"},
		{Path: "models[].codex.base_instructions", Type: "string", Owner: "CodexModelSettings", Source: "internal/config/codex_model.go", Shape: "scalar", Terminal: true},
		// Moving model alias.
		{Path: "models[].follows", Type: "*ModelFollows", Owner: "Model", Source: "internal/config/config.go", Shape: "object"},
		{Path: "models[].follows.family", Type: "string", Owner: "ModelFollows", Source: "internal/config/model_follows.go", Shape: "scalar", Terminal: true},
		{Path: "models[].follows.provider", Type: "string", Owner: "ModelFollows", Source: "internal/config/model_follows.go", Shape: "scalar", Terminal: true},
		// Skill publisher signatures and boot trusted keys.
		{Path: "skills[].signature", Type: "*SkillSignature", Owner: "SkillDefinition", Source: "internal/config/skills.go", Shape: "object"},
		{Path: "skills[].signature.key_id", Type: "string", Owner: "SkillSignature", Source: "internal/config/skill_signing.go", Shape: "scalar", Terminal: true},
		{Path: "skills[].signature.value", Type: "string", Owner: "SkillSignature", Source: "internal/config/skill_signing.go", Shape: "scalar", Terminal: true},
		{Path: "skill_signing", Type: "SkillSigningConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "skill_signing.trusted_keys", Type: "[]SkillTrustedKey", Owner: "SkillSigningConfig", Source: "internal/config/skill_signing.go", Shape: "list"},
		{Path: "skill_signing.trusted_keys[].id", Type: "string", Owner: "SkillTrustedKey", Source: "internal/config/skill_signing.go", Shape: "scalar", Terminal: true},
		{Path: "skill_signing.trusted_keys[].public_key", Type: "string", Owner: "SkillTrustedKey", Source: "internal/config/skill_signing.go", Shape: "scalar", Terminal: true},
		// Public origin of the installable skills feed.
		{Path: "skill_marketplace", Type: "SkillMarketplaceConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "skill_marketplace.public_base_url", Type: "string", Owner: "SkillMarketplaceConfig", Source: "internal/config/skill_marketplace.go", Shape: "scalar", Terminal: true},
		// Typed public discovery cache controls.
		{Path: "public_hub.cache", Type: "*HubCachePolicy", Owner: "PublicHubListings", Source: "internal/config/public_hub.go", Shape: "object"},
		{Path: "public_hub.cache.ttl", Type: "string", Owner: "HubCachePolicy", Source: "internal/config/public_hub.go", Shape: "scalar", Terminal: true},
		{Path: "public_hub.cache.error_ttl", Type: "string", Owner: "HubCachePolicy", Source: "internal/config/public_hub.go", Shape: "scalar", Terminal: true},
		{Path: "public_hub.cache.read_timeout", Type: "string", Owner: "HubCachePolicy", Source: "internal/config/public_hub.go", Shape: "scalar", Terminal: true},
		// Public hub listings for MCP servers, agents and skills.
		{Path: "public_hub", Type: "PublicHubListings", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "public_hub.agents", Type: "[]HubListing", Owner: "PublicHubListings", Source: "internal/config/public_hub.go", Shape: "list"},
		{Path: "public_hub.agents[].description", Type: "string", Owner: "HubListing", Source: "internal/config/public_hub.go", Shape: "scalar", Terminal: true},
		{Path: "public_hub.agents[].id", Type: "string", Owner: "HubListing", Source: "internal/config/public_hub.go", Shape: "scalar", Terminal: true},
		{Path: "public_hub.agents[].published", Type: "bool", Owner: "HubListing", Source: "internal/config/public_hub.go", Shape: "scalar", Terminal: true},
		{Path: "public_hub.agents[].tags", Type: "[]string", Owner: "HubListing", Source: "internal/config/public_hub.go", Shape: "list", Terminal: true},
		{Path: "public_hub.agents[].title", Type: "string", Owner: "HubListing", Source: "internal/config/public_hub.go", Shape: "scalar", Terminal: true},
		{Path: "public_hub.mcp_servers", Type: "[]HubListing", Owner: "PublicHubListings", Source: "internal/config/public_hub.go", Shape: "list"},
		{Path: "public_hub.mcp_servers[].description", Type: "string", Owner: "HubListing", Source: "internal/config/public_hub.go", Shape: "scalar", Terminal: true},
		{Path: "public_hub.mcp_servers[].id", Type: "string", Owner: "HubListing", Source: "internal/config/public_hub.go", Shape: "scalar", Terminal: true},
		{Path: "public_hub.mcp_servers[].published", Type: "bool", Owner: "HubListing", Source: "internal/config/public_hub.go", Shape: "scalar", Terminal: true},
		{Path: "public_hub.mcp_servers[].tags", Type: "[]string", Owner: "HubListing", Source: "internal/config/public_hub.go", Shape: "list", Terminal: true},
		{Path: "public_hub.mcp_servers[].title", Type: "string", Owner: "HubListing", Source: "internal/config/public_hub.go", Shape: "scalar", Terminal: true},
		{Path: "public_hub.skills", Type: "[]HubListing", Owner: "PublicHubListings", Source: "internal/config/public_hub.go", Shape: "list"},
		{Path: "public_hub.skills[].description", Type: "string", Owner: "HubListing", Source: "internal/config/public_hub.go", Shape: "scalar", Terminal: true},
		{Path: "public_hub.skills[].id", Type: "string", Owner: "HubListing", Source: "internal/config/public_hub.go", Shape: "scalar", Terminal: true},
		{Path: "public_hub.skills[].published", Type: "bool", Owner: "HubListing", Source: "internal/config/public_hub.go", Shape: "scalar", Terminal: true},
		{Path: "public_hub.skills[].tags", Type: "[]string", Owner: "HubListing", Source: "internal/config/public_hub.go", Shape: "list", Terminal: true},
		{Path: "public_hub.skills[].title", Type: "string", Owner: "HubListing", Source: "internal/config/public_hub.go", Shape: "scalar", Terminal: true},
		// Authorized MCP tool search bounds and boot tool descriptions.
		{Path: "mcp_execution.tool_search", Type: "MCPToolSearchConfig", Owner: "MCPExecutionConfig", Source: "internal/config/mcp_execution.go", Shape: "object"},
		{Path: "mcp_execution.tool_search.mode", Type: "string", Owner: "MCPToolSearchConfig", Source: "internal/config/mcp_tool_search.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.tool_search.embedding_model", Type: "string", Owner: "MCPToolSearchConfig", Source: "internal/config/mcp_tool_search.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.tool_search.max_results", Type: "int", Owner: "MCPToolSearchConfig", Source: "internal/config/mcp_tool_search.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.tool_search.max_query_chars", Type: "int", Owner: "MCPToolSearchConfig", Source: "internal/config/mcp_tool_search.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.tool_search.max_embedding_inputs", Type: "int", Owner: "MCPToolSearchConfig", Source: "internal/config/mcp_tool_search.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.tool_search.cache_entries", Type: "*int", Owner: "MCPToolSearchConfig", Source: "internal/config/mcp_tool_search.go", Shape: "scalar", Terminal: true},
		// Bounds of OpenAPI-generated API tools.
		{Path: "mcp_execution.openapi", Type: "MCPOpenAPIConfig", Owner: "MCPExecutionConfig", Source: "internal/config/mcp_execution.go", Shape: "object"},
		{Path: "mcp_execution.openapi.max_spec_bytes", Type: "int", Owner: "MCPOpenAPIConfig", Source: "internal/config/mcp_openapi.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.openapi.max_operations", Type: "int", Owner: "MCPOpenAPIConfig", Source: "internal/config/mcp_openapi.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.openapi.max_response_bytes", Type: "int", Owner: "MCPOpenAPIConfig", Source: "internal/config/mcp_openapi.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.openapi.request_timeout_seconds", Type: "int", Owner: "MCPOpenAPIConfig", Source: "internal/config/mcp_openapi.go", Shape: "scalar", Terminal: true},
		// MCP execution trail.
		{Path: "mcp_execution.audit", Type: "MCPAuditConfig", Owner: "MCPExecutionConfig", Source: "internal/config/mcp_execution.go", Shape: "object"},
		{Path: "mcp_execution.audit.retention_days", Type: "int", Owner: "MCPAuditConfig", Source: "internal/config/mcp_audit.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.audit.require_record", Type: "*bool", Owner: "MCPAuditConfig", Source: "internal/config/mcp_audit.go", Shape: "scalar", Terminal: true},
		// MCP ingress.
		{Path: "mcp_execution.ingress", Type: "MCPIngressConfig", Owner: "MCPExecutionConfig", Source: "internal/config/mcp_execution.go", Shape: "object"},
		{Path: "mcp_execution.ingress.session_ttl_seconds", Type: "int", Owner: "MCPIngressConfig", Source: "internal/config/mcp_ingress.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.ingress.max_sessions_per_key", Type: "int", Owner: "MCPIngressConfig", Source: "internal/config/mcp_ingress.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.ingress.session_retention_days", Type: "int", Owner: "MCPIngressConfig", Source: "internal/config/mcp_ingress.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.ingress.public_url", Type: "string", Owner: "MCPIngressConfig", Source: "internal/config/mcp_ingress.go", Shape: "scalar", Terminal: true},
		// MCP composition.
		{Path: "mcp_execution.composition", Type: "MCPCompositionConfig", Owner: "MCPExecutionConfig", Source: "internal/config/mcp_execution.go", Shape: "object"},
		{Path: "mcp_execution.composition.servers", Type: "[]string", Owner: "MCPCompositionConfig", Source: "internal/config/mcp_composition.go", Shape: "list", Terminal: true},
		{Path: "mcp_execution.composition.discovery_timeout_seconds", Type: "int", Owner: "MCPCompositionConfig", Source: "internal/config/mcp_composition.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.composition.page_size", Type: "int", Owner: "MCPCompositionConfig", Source: "internal/config/mcp_composition.go", Shape: "scalar", Terminal: true},
		// MCP Apps content policy.
		{Path: "mcp_execution.apps", Type: "MCPAppsConfig", Owner: "MCPExecutionConfig", Source: "internal/config/mcp_execution.go", Shape: "object"},
		{Path: "mcp_execution.apps.max_resource_bytes", Type: "int", Owner: "MCPAppsConfig", Source: "internal/config/mcp_apps.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.apps.allowed_domains", Type: "[]string", Owner: "MCPAppsConfig", Source: "internal/config/mcp_apps.go", Shape: "list", Terminal: true},
		{Path: "mcp_execution.apps.permissions", Type: "string", Owner: "MCPAppsConfig", Source: "internal/config/mcp_apps.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.apps.composed_app_only_tools", Type: "string", Owner: "MCPAppsConfig", Source: "internal/config/mcp_apps.go", Shape: "scalar", Terminal: true},
		// Consented credential reuse.
		{Path: "mcp_execution.servers[].oauth.audience", Type: "string", Owner: "MCPOAuthClient", Source: "internal/config/mcp_execution.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].oauth.reuse_from", Type: "string", Owner: "MCPOAuthClient", Source: "internal/config/mcp_execution.go", Shape: "scalar", Terminal: true},
		// RFC 8693 token exchange.
		{Path: "mcp_execution.servers[].client_credentials", Type: "*MCPClientCredentials", Owner: "MCPExecutionServer", Source: "internal/config/mcp_execution.go", Shape: "object"},
		{Path: "mcp_execution.servers[].client_credentials.token_endpoint", Type: "string", Owner: "MCPClientCredentials", Source: "internal/config/mcp_machine_auth.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].client_credentials.client_id", Type: "string", Owner: "MCPClientCredentials", Source: "internal/config/mcp_machine_auth.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].client_credentials.client_secret_env", Type: "string", Owner: "MCPClientCredentials", Source: "internal/config/mcp_machine_auth.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].client_credentials.client_auth", Type: "string", Owner: "MCPClientCredentials", Source: "internal/config/mcp_machine_auth.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].client_credentials.scopes", Type: "[]string", Owner: "MCPClientCredentials", Source: "internal/config/mcp_machine_auth.go", Shape: "list", Terminal: true},
		{Path: "mcp_execution.servers[].client_credentials.resource", Type: "string", Owner: "MCPClientCredentials", Source: "internal/config/mcp_machine_auth.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].client_credentials.audience", Type: "string", Owner: "MCPClientCredentials", Source: "internal/config/mcp_machine_auth.go", Shape: "scalar", Terminal: true},
		// OAuth client identity: the metadata document and registration.
		{Path: "mcp_execution.client_identity", Type: "MCPClientIdentity", Owner: "MCPExecutionConfig", Source: "internal/config/mcp_execution.go", Shape: "object"},
		{Path: "mcp_execution.client_identity.name", Type: "string", Owner: "MCPClientIdentity", Source: "internal/config/mcp_client_identity.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.client_identity.uri", Type: "string", Owner: "MCPClientIdentity", Source: "internal/config/mcp_client_identity.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.client_identity.logo_uri", Type: "string", Owner: "MCPClientIdentity", Source: "internal/config/mcp_client_identity.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.client_identity.metadata_document", Type: "*bool", Owner: "MCPClientIdentity", Source: "internal/config/mcp_client_identity.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].oauth.metadata_document", Type: "*bool", Owner: "MCPOAuthClient", Source: "internal/config/mcp_execution.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].aws_sigv4", Type: "*MCPAWSSigV4", Owner: "MCPExecutionServer", Source: "internal/config/mcp_execution.go", Shape: "object"},
		{Path: "mcp_execution.servers[].aws_sigv4.region", Type: "string", Owner: "MCPAWSSigV4", Source: "internal/config/mcp_machine_auth.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].aws_sigv4.service", Type: "string", Owner: "MCPAWSSigV4", Source: "internal/config/mcp_machine_auth.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].aws_sigv4.credential", Type: "string", Owner: "MCPAWSSigV4", Source: "internal/config/mcp_machine_auth.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].aws_sigv4.profile", Type: "string", Owner: "MCPAWSSigV4", Source: "internal/config/mcp_machine_auth.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].token_exchange", Type: "*MCPTokenExchange", Owner: "MCPExecutionServer", Source: "internal/config/mcp_execution.go", Shape: "object"},
		{Path: "mcp_execution.servers[].token_exchange.token_endpoint", Type: "string", Owner: "MCPTokenExchange", Source: "internal/config/mcp_token_exchange.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].token_exchange.issuer", Type: "string", Owner: "MCPTokenExchange", Source: "internal/config/mcp_token_exchange.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].token_exchange.jwks_url", Type: "string", Owner: "MCPTokenExchange", Source: "internal/config/mcp_token_exchange.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].token_exchange.subject_audience", Type: "string", Owner: "MCPTokenExchange", Source: "internal/config/mcp_token_exchange.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].token_exchange.client_id", Type: "string", Owner: "MCPTokenExchange", Source: "internal/config/mcp_token_exchange.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].token_exchange.client_secret_env", Type: "string", Owner: "MCPTokenExchange", Source: "internal/config/mcp_token_exchange.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].token_exchange.audience", Type: "string", Owner: "MCPTokenExchange", Source: "internal/config/mcp_token_exchange.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].token_exchange.scopes", Type: "[]string", Owner: "MCPTokenExchange", Source: "internal/config/mcp_token_exchange.go", Shape: "list", Terminal: true},
		{Path: "mcp_execution.servers[].token_exchange.allowed_key_ids", Type: "[]string", Owner: "MCPTokenExchange", Source: "internal/config/mcp_token_exchange.go", Shape: "list", Terminal: true},
		{Path: "mcp_execution.servers[].tools[].description", Type: "string", Owner: "MCPToolGrant", Source: "internal/config/mcp_execution.go", Shape: "scalar", Terminal: true},
		// The external authorization service.
		{Path: "external_authorization", Type: "ExternalAuthorization", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "external_authorization.endpoint", Type: "string", Owner: "ExternalAuthorization", Source: "internal/config/external_authorization.go", Shape: "scalar", Terminal: true},
		{Path: "external_authorization.timeout", Type: "string", Owner: "ExternalAuthorization", Source: "internal/config/external_authorization.go", Shape: "scalar", Terminal: true},
		{Path: "external_authorization.bearer_token_env", Type: "string", Owner: "ExternalAuthorization", Source: "internal/config/external_authorization.go", Shape: "scalar", Terminal: true},
		// Argument conditions on MCP tool grants.
		{Path: "mcp_execution.servers[].tools[].arguments", Type: "[]MCPArgumentCondition", Owner: "MCPToolGrant", Source: "internal/config/mcp_execution.go", Shape: "list"},
		{Path: "mcp_execution.servers[].tools[].arguments[].name", Type: "string", Owner: "MCPArgumentCondition", Source: "internal/config/mcp_argument_conditions.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.servers[].tools[].arguments[].allowed_values", Type: "[]string", Owner: "MCPArgumentCondition", Source: "internal/config/mcp_argument_conditions.go", Shape: "list", Terminal: true},
		{Path: "mcp_execution.servers[].tools[].arguments[].max", Type: "*float64", Owner: "MCPArgumentCondition", Source: "internal/config/mcp_argument_conditions.go", Shape: "scalar", Terminal: true},
		// Governed attribution groups.
		{Path: "attribution_groups", Type: "AttributionGroupPolicy", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "attribution_groups.groups", Type: "[]AttributionGroup", Owner: "AttributionGroupPolicy", Source: "internal/config/attribution_groups.go", Shape: "list"},
		{Path: "attribution_groups.groups[].id", Type: "string", Owner: "AttributionGroup", Source: "internal/config/attribution_groups.go", Shape: "scalar", Terminal: true},
		{Path: "attribution_groups.groups[].kind", Type: "string", Owner: "AttributionGroup", Source: "internal/config/attribution_groups.go", Shape: "scalar", Terminal: true},
		{Path: "attribution_groups.groups[].name", Type: "string", Owner: "AttributionGroup", Source: "internal/config/attribution_groups.go", Shape: "scalar", Terminal: true},
		{Path: "attribution_groups.groups[].team_id", Type: "string", Owner: "AttributionGroup", Source: "internal/config/attribution_groups.go", Shape: "scalar", Terminal: true},
		{Path: "attribution_groups.rules", Type: "[]AttributionRule", Owner: "AttributionGroupPolicy", Source: "internal/config/attribution_groups.go", Shape: "list"},
		{Path: "attribution_groups.rules[].group", Type: "string", Owner: "AttributionRule", Source: "internal/config/attribution_groups.go", Shape: "scalar", Terminal: true},
		{Path: "attribution_groups.rules[].id", Type: "string", Owner: "AttributionRule", Source: "internal/config/attribution_groups.go", Shape: "scalar", Terminal: true},
		{Path: "attribution_groups.rules[].key_ids", Type: "[]string", Owner: "AttributionRule", Source: "internal/config/attribution_groups.go", Shape: "list", Terminal: true},
		{Path: "attribution_groups.rules[].models", Type: "[]string", Owner: "AttributionRule", Source: "internal/config/attribution_groups.go", Shape: "list", Terminal: true},
		{Path: "attribution_groups.rules[].precedence", Type: "int", Owner: "AttributionRule", Source: "internal/config/attribution_groups.go", Shape: "scalar", Terminal: true},
		{Path: "attribution_groups.teams", Type: "[]AttributionTeam", Owner: "AttributionGroupPolicy", Source: "internal/config/attribution_groups.go", Shape: "list"},
		{Path: "attribution_groups.teams[].default_group", Type: "string", Owner: "AttributionTeam", Source: "internal/config/attribution_groups.go", Shape: "scalar", Terminal: true},
		{Path: "attribution_groups.teams[].team_id", Type: "string", Owner: "AttributionTeam", Source: "internal/config/attribution_groups.go", Shape: "scalar", Terminal: true},
		{Path: "attribution_groups.teams[].unmatched", Type: "string", Owner: "AttributionTeam", Source: "internal/config/attribution_groups.go", Shape: "scalar", Terminal: true},
		// Customer portal trust list.
		{Path: "customer_portal", Type: "CustomerPortalConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "customer_portal.trusted_keys", Type: "[]CustomerTrustedKey", Owner: "CustomerPortalConfig", Source: "internal/config/customer_portal.go", Shape: "list"},
		{Path: "customer_portal.trusted_keys[].key_id", Type: "string", Owner: "CustomerTrustedKey", Source: "internal/config/customer_portal.go", Shape: "scalar", Terminal: true},
		{Path: "customer_portal.trusted_keys[].require_identity", Type: "bool", Owner: "CustomerTrustedKey", Source: "internal/config/customer_portal.go", Shape: "scalar", Terminal: true},
		// Override approval requests.
		{Path: "customer_portal.require_override_approval", Type: "bool", Owner: "CustomerPortalConfig", Source: "internal/config/customer_portal.go", Shape: "scalar", Terminal: true},
		{Path: "customer_portal.override_request_ttl_hours", Type: "int", Owner: "CustomerPortalConfig", Source: "internal/config/customer_portal.go", Shape: "scalar", Terminal: true},
		// Auto-registration of unknown members.
		{Path: "customer_portal.auto_register_members", Type: "bool", Owner: "CustomerPortalConfig", Source: "internal/config/customer_portal.go", Shape: "scalar", Terminal: true},
		// Self-service customer view tokens.
		{Path: "customer_portal.view_token_max_minutes", Type: "int", Owner: "CustomerPortalConfig", Source: "internal/config/customer_portal.go", Shape: "scalar", Terminal: true},
		// Organization auto-registration.
		{Path: "customer_portal.auto_register_organizations", Type: "bool", Owner: "CustomerPortalConfig", Source: "internal/config/customer_portal.go", Shape: "scalar", Terminal: true},
		{Path: "customer_portal.max_auto_organizations", Type: "int", Owner: "CustomerPortalConfig", Source: "internal/config/customer_portal.go", Shape: "scalar", Terminal: true},
		{Path: "customer_portal.auto_organization_profile", Type: "CustomerAutoProfile", Owner: "CustomerPortalConfig", Source: "internal/config/customer_portal.go", Shape: "object"},
		{Path: "customer_portal.auto_organization_profile.id", Type: "string", Owner: "CustomerAutoProfile", Source: "internal/config/customer_portal.go", Shape: "scalar", Terminal: true},
		{Path: "customer_portal.auto_organization_profile.budget_usd", Type: "string", Owner: "CustomerAutoProfile", Source: "internal/config/customer_portal.go", Shape: "scalar", Terminal: true},
		{Path: "customer_portal.auto_organization_profile.budget_period", Type: "string", Owner: "CustomerAutoProfile", Source: "internal/config/customer_portal.go", Shape: "scalar", Terminal: true},
		{Path: "customer_portal.auto_organization_profile.organization_budget_usd", Type: "string", Owner: "CustomerAutoProfile", Source: "internal/config/customer_portal.go", Shape: "scalar", Terminal: true},
		{Path: "customer_portal.auto_organization_profile.organization_budget_period", Type: "string", Owner: "CustomerAutoProfile", Source: "internal/config/customer_portal.go", Shape: "scalar", Terminal: true},
		// External usage connectors.
		{Path: "usage_connectors", Type: "[]UsageConnector", Owner: "Config", Source: "internal/config/config.go", Shape: "list"},
		{Path: "usage_connectors[].account_id", Type: "string", Owner: "UsageConnector", Source: "internal/config/usage_connectors.go", Shape: "scalar", Terminal: true},
		{Path: "usage_connectors[].admin_key_env", Type: "string", Owner: "UsageConnector", Source: "internal/config/usage_connectors.go", Shape: "scalar", Terminal: true},
		{Path: "usage_connectors[].finalization_hours", Type: "int", Owner: "UsageConnector", Source: "internal/config/usage_connectors.go", Shape: "scalar", Terminal: true},
		{Path: "usage_connectors[].id", Type: "string", Owner: "UsageConnector", Source: "internal/config/usage_connectors.go", Shape: "scalar", Terminal: true},
		{Path: "usage_connectors[].provider_id", Type: "string", Owner: "UsageConnector", Source: "internal/config/usage_connectors.go", Shape: "scalar", Terminal: true},
		{Path: "usage_connectors[].source", Type: "string", Owner: "UsageConnector", Source: "internal/config/usage_connectors.go", Shape: "scalar", Terminal: true},
		// Provider cost connectors.
		{Path: "billing_connectors", Type: "[]BillingConnector", Owner: "Config", Source: "internal/config/config.go", Shape: "list"},
		{Path: "billing_connectors[].account_id", Type: "string", Owner: "BillingConnector", Source: "internal/config/billing_connectors.go", Shape: "scalar", Terminal: true},
		{Path: "billing_connectors[].admin_key_env", Type: "string", Owner: "BillingConnector", Source: "internal/config/billing_connectors.go", Shape: "scalar", Terminal: true},
		{Path: "billing_connectors[].finalization_hours", Type: "int", Owner: "BillingConnector", Source: "internal/config/billing_connectors.go", Shape: "scalar", Terminal: true},
		{Path: "billing_connectors[].id", Type: "string", Owner: "BillingConnector", Source: "internal/config/billing_connectors.go", Shape: "scalar", Terminal: true},
		{Path: "billing_connectors[].max_days", Type: "int", Owner: "BillingConnector", Source: "internal/config/billing_connectors.go", Shape: "scalar", Terminal: true},
		{Path: "billing_connectors[].provider_id", Type: "string", Owner: "BillingConnector", Source: "internal/config/billing_connectors.go", Shape: "scalar", Terminal: true},
		{Path: "billing_connectors[].source", Type: "string", Owner: "BillingConnector", Source: "internal/config/billing_connectors.go", Shape: "scalar", Terminal: true},
		// Generic durable queues.
		{Path: "durable_queues", Type: "DurableQueuesConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "durable_queues.poll_interval_ms", Type: "int", Owner: "DurableQueuesConfig", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.log_delivery", Type: "QueueProfile", Owner: "DurableQueuesConfig", Source: "internal/config/durable_queues.go", Shape: "object"},
		{Path: "durable_queues.log_delivery.max_depth", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.log_delivery.max_attempts", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.log_delivery.max_payload_bytes", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.log_delivery.visibility_timeout_seconds", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.log_delivery.heartbeat_seconds", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.log_delivery.job_timeout_seconds", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.log_delivery.backoff_base_seconds", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.log_delivery.backoff_max_seconds", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.log_delivery.concurrency", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.log_delivery.completed_retention_hours", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.log_delivery.dead_letter_retention_hours", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		// Sandboxed extension runtime and code mode bounds.
		{Path: "guardrails[].provider.extension", Type: "string", Owner: "GuardrailProvider", Source: "internal/config/guardrails.go", Shape: "scalar", Terminal: true},
		{Path: "extensions", Type: "ExtensionsConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "extensions.trusted_keys", Type: "[]SkillTrustedKey", Owner: "ExtensionsConfig", Source: "internal/config/extensions.go", Shape: "list"},
		{Path: "extensions.trusted_keys[].id", Type: "string", Owner: "SkillTrustedKey", Source: "internal/config/skill_signing.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.trusted_keys[].public_key", Type: "string", Owner: "SkillTrustedKey", Source: "internal/config/skill_signing.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.max_module_bytes", Type: "int", Owner: "ExtensionsConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.max_memory_pages", Type: "int", Owner: "ExtensionsConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.max_timeout_ms", Type: "int", Owner: "ExtensionsConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.max_input_bytes", Type: "int", Owner: "ExtensionsConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.max_output_bytes", Type: "int", Owner: "ExtensionsConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.max_concurrency", Type: "int", Owner: "ExtensionsConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.team_max_concurrency", Type: "int", Owner: "ExtensionsConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.audit_retention_days", Type: "int", Owner: "ExtensionsConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.http", Type: "ExtensionHTTPConfig", Owner: "ExtensionsConfig", Source: "internal/config/extensions.go", Shape: "object"},
		{Path: "extensions.http.max_calls", Type: "int", Owner: "ExtensionHTTPConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.http.timeout_ms", Type: "int", Owner: "ExtensionHTTPConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.http.max_response_bytes", Type: "int", Owner: "ExtensionHTTPConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.http.allow_loopback_http", Type: "bool", Owner: "ExtensionHTTPConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.http.allowed_private_cidrs", Type: "[]string", Owner: "ExtensionHTTPConfig", Source: "internal/config/extensions.go", Shape: "list", Terminal: true},
		{Path: "extensions.code_mode", Type: "CodeModeConfig", Owner: "ExtensionsConfig", Source: "internal/config/extensions.go", Shape: "object"},
		{Path: "extensions.code_mode.max_program_bytes", Type: "int", Owner: "CodeModeConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.code_mode.max_steps", Type: "int", Owner: "CodeModeConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.code_mode.timeout_ms", Type: "int", Owner: "CodeModeConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.code_mode.step_timeout_ms", Type: "int", Owner: "CodeModeConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.code_mode.max_result_bytes", Type: "int", Owner: "CodeModeConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.code_mode.max_step_bytes", Type: "int", Owner: "CodeModeConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.code_mode.memory_pages", Type: "int", Owner: "CodeModeConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.code_mode.heap_bytes", Type: "int", Owner: "CodeModeConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.code_mode.search_limit", Type: "int", Owner: "CodeModeConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		{Path: "extensions.code_mode.team_concurrency", Type: "int", Owner: "CodeModeConfig", Source: "internal/config/extensions.go", Shape: "scalar", Terminal: true},
		// Manual media unit prices for models no catalog prices.
		{Path: "price_book[].unit", Type: "string", Owner: "ManualPrice", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "price_book[].unit_price", Type: "string", Owner: "ManualPrice", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		// Generic guardrail API redactions and per-guardrail check deadline.
		{Path: "guardrails[].provider.apply_redactions", Type: "bool", Owner: "GuardrailProvider", Source: "internal/config/guardrails.go", Shape: "scalar", Terminal: true},
		{Path: "guardrails[].provider.timeout", Type: "string", Owner: "GuardrailProvider", Source: "internal/config/guardrails.go", Shape: "scalar", Terminal: true},
		// GPT Image token prices and the per-image output ceiling.
		{Path: "quotas.rates[].image_input_usd_per_million", Type: "string", Owner: "QuotaRate", Source: "internal/config/quota.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.rates[].image_output_usd_per_million", Type: "string", Owner: "QuotaRate", Source: "internal/config/quota.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.rates[].image_output_tokens", Type: "int64", Owner: "QuotaRate", Source: "internal/config/quota.go", Shape: "scalar", Terminal: true},
		// Optional analytics store, renamed in place from clickhouse by
		// With its engine.
		{Path: "analytics_store", Type: "AnalyticsStoreConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "analytics_store.engine", Type: "AnalyticsStoreEngine", Owner: "AnalyticsStoreConfig", Source: "internal/config/analytics_store.go", Shape: "scalar", Terminal: true},
		{Path: "analytics_store.addresses", Type: "[]string", Owner: "AnalyticsStoreConfig", Source: "internal/config/analytics_store.go", Shape: "list", Terminal: true},
		{Path: "analytics_store.database", Type: "string", Owner: "AnalyticsStoreConfig", Source: "internal/config/analytics_store.go", Shape: "scalar", Terminal: true},
		{Path: "analytics_store.username_env", Type: "string", Owner: "AnalyticsStoreConfig", Source: "internal/config/analytics_store.go", Shape: "scalar", Terminal: true},
		{Path: "analytics_store.password_env", Type: "string", Owner: "AnalyticsStoreConfig", Source: "internal/config/analytics_store.go", Shape: "scalar", Terminal: true},
		{Path: "analytics_store.tls", Type: "AnalyticsStoreTLS", Owner: "AnalyticsStoreConfig", Source: "internal/config/analytics_store.go", Shape: "object"},
		{Path: "analytics_store.tls.mode", Type: "string", Owner: "AnalyticsStoreTLS", Source: "internal/config/analytics_store.go", Shape: "scalar", Terminal: true},
		{Path: "analytics_store.tls.root_cert_file_env", Type: "string", Owner: "AnalyticsStoreTLS", Source: "internal/config/analytics_store.go", Shape: "scalar", Terminal: true},
		{Path: "analytics_store.tls.server_name", Type: "string", Owner: "AnalyticsStoreTLS", Source: "internal/config/analytics_store.go", Shape: "scalar", Terminal: true},
		{Path: "analytics_store.dial_timeout", Type: "string", Owner: "AnalyticsStoreConfig", Source: "internal/config/analytics_store.go", Shape: "scalar", Terminal: true},
		{Path: "analytics_store.query_timeout", Type: "string", Owner: "AnalyticsStoreConfig", Source: "internal/config/analytics_store.go", Shape: "scalar", Terminal: true},
		{Path: "analytics_store.max_open_connections", Type: "int", Owner: "AnalyticsStoreConfig", Source: "internal/config/analytics_store.go", Shape: "scalar", Terminal: true},
		{Path: "analytics_store.copy", Type: "AnalyticsStoreCopy", Owner: "AnalyticsStoreConfig", Source: "internal/config/analytics_store.go", Shape: "object"},
		{Path: "analytics_store.copy.batch_size", Type: "int", Owner: "AnalyticsStoreCopy", Source: "internal/config/analytics_store.go", Shape: "scalar", Terminal: true},
		{Path: "analytics_store.copy.interval", Type: "string", Owner: "AnalyticsStoreCopy", Source: "internal/config/analytics_store.go", Shape: "scalar", Terminal: true},
		{Path: "analytics_store.copy.gap_grace", Type: "string", Owner: "AnalyticsStoreCopy", Source: "internal/config/analytics_store.go", Shape: "scalar", Terminal: true},
		{Path: "analytics_store.copy.max_lag", Type: "string", Owner: "AnalyticsStoreCopy", Source: "internal/config/analytics_store.go", Shape: "scalar", Terminal: true},
		// Single charge recovery bounds.
		{Path: "charge_accounting", Type: "ChargeAccountingConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "charge_accounting.recovery_batch", Type: "int", Owner: "ChargeAccountingConfig", Source: "internal/config/charge_accounting.go", Shape: "scalar", Terminal: true},
		{Path: "charge_accounting.recovery_grace_seconds", Type: "int", Owner: "ChargeAccountingConfig", Source: "internal/config/charge_accounting.go", Shape: "scalar", Terminal: true},
		// Budget charge consistency tolerance.
		{Path: "charge_accounting.consistency_tolerance_usd", Type: "string", Owner: "ChargeAccountingConfig", Source: "internal/config/charge_accounting.go", Shape: "scalar", Terminal: true},
		// Background Responses under budgets.
		{Path: "charge_accounting.background_poll_seconds", Type: "int", Owner: "ChargeAccountingConfig", Source: "internal/config/charge_accounting.go", Shape: "scalar", Terminal: true},
		{Path: "charge_accounting.background_max_age_seconds", Type: "int", Owner: "ChargeAccountingConfig", Source: "internal/config/charge_accounting.go", Shape: "scalar", Terminal: true},
		// In-band stream cost.
		{Path: "server.response_headers.stream_cost", Type: "bool", Owner: "ResponseHeaders", Source: "internal/config/response_headers.go", Shape: "scalar", Terminal: true},
		// Cost in the body of a buffered answer.
		{Path: "server.response_headers.body_cost", Type: "bool", Owner: "ResponseHeaders", Source: "internal/config/response_headers.go", Shape: "scalar", Terminal: true},
		// The caller's own quota left on admitted answers.
		{Path: "server.response_headers.quota_remaining", Type: "bool", Owner: "ResponseHeaders", Source: "internal/config/response_headers.go", Shape: "scalar", Terminal: true},
		// Teams whose keys may add a guardrail to one request.
		{Path: "guardrails[].selectable_teams", Type: "[]string", Owner: "Guardrail", Source: "internal/config/guardrails.go", Shape: "list", Terminal: true},
		// Webhook signing secret rotation.
		{Path: "alerting.signing_overlap", Type: "string", Owner: "AlertingConfig", Source: "internal/config/alerting.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.channels[].previous_signing_secret_env", Type: "string", Owner: "AlertChannel", Source: "internal/config/alerting.go", Shape: "scalar", Terminal: true},
		// Usage tag defaults per model alias and per key.
		{Path: "usage_tags.defaults_by_model", Type: "map[string]map[string]string", Owner: "UsageTagPolicy", Source: "internal/config/usage_tags.go", Shape: "map", Terminal: true},
		{Path: "usage_tags.defaults_by_key", Type: "map[string]map[string]string", Owner: "UsageTagPolicy", Source: "internal/config/usage_tags.go", Shape: "map", Terminal: true},
		// IdP groups to team membership.
		{Path: "admin.idp_team_sync", Type: "*IdPTeamSync", Owner: "Admin", Source: "internal/config/config.go", Shape: "object"},
		{Path: "admin.idp_team_sync.source", Type: "string", Owner: "IdPTeamSync", Source: "internal/config/idp_team_sync.go", Shape: "scalar", Terminal: true},
		{Path: "admin.idp_team_sync.oidc_groups_claim", Type: "string", Owner: "IdPTeamSync", Source: "internal/config/idp_team_sync.go", Shape: "scalar", Terminal: true},
		{Path: "admin.idp_team_sync.saml_groups_attribute", Type: "string", Owner: "IdPTeamSync", Source: "internal/config/idp_team_sync.go", Shape: "scalar", Terminal: true},
		{Path: "admin.idp_team_sync.mappings", Type: "[]IdPTeamMapping", Owner: "IdPTeamSync", Source: "internal/config/idp_team_sync.go", Shape: "list"},
		{Path: "admin.idp_team_sync.mappings[].group", Type: "string", Owner: "IdPTeamMapping", Source: "internal/config/idp_team_sync.go", Shape: "scalar", Terminal: true},
		{Path: "admin.idp_team_sync.mappings[].team", Type: "string", Owner: "IdPTeamMapping", Source: "internal/config/idp_team_sync.go", Shape: "scalar", Terminal: true},
		// Invitations by e-mail.
		{Path: "admin.invitation_email", Type: "*InvitationEmail", Owner: "Admin", Source: "internal/config/config.go", Shape: "object"},
		{Path: "admin.invitation_email.host", Type: "string", Owner: "InvitationEmail", Source: "internal/config/invitation_email.go", Shape: "scalar", Terminal: true},
		{Path: "admin.invitation_email.port", Type: "int", Owner: "InvitationEmail", Source: "internal/config/invitation_email.go", Shape: "scalar", Terminal: true},
		{Path: "admin.invitation_email.tls", Type: "string", Owner: "InvitationEmail", Source: "internal/config/invitation_email.go", Shape: "scalar", Terminal: true},
		{Path: "admin.invitation_email.username", Type: "string", Owner: "InvitationEmail", Source: "internal/config/invitation_email.go", Shape: "scalar", Terminal: true},
		{Path: "admin.invitation_email.password_env", Type: "string", Owner: "InvitationEmail", Source: "internal/config/invitation_email.go", Shape: "scalar", Terminal: true},
		{Path: "admin.invitation_email.from", Type: "string", Owner: "InvitationEmail", Source: "internal/config/invitation_email.go", Shape: "scalar", Terminal: true},
		{Path: "admin.invitation_email.console_url", Type: "string", Owner: "InvitationEmail", Source: "internal/config/invitation_email.go", Shape: "scalar", Terminal: true},
		{Path: "admin.invitation_email.default_expiry_hours", Type: "int", Owner: "InvitationEmail", Source: "internal/config/invitation_email.go", Shape: "scalar", Terminal: true},
		{Path: "admin.invitation_email.allow_plaintext_loopback", Type: "bool", Owner: "InvitationEmail", Source: "internal/config/invitation_email.go", Shape: "scalar", Terminal: true},
		{Path: "admin.invitation_email.allowed_private_cidrs", Type: "[]string", Owner: "InvitationEmail", Source: "internal/config/invitation_email.go", Shape: "list", Terminal: true},
		// Organization admins: verified e-mail for SSO claims, JIT routing.
		{Path: "admin.invitation_email.require_verified_email", Type: "*bool", Owner: "InvitationEmail", Source: "internal/config/invitation_email.go", Shape: "scalar", Terminal: true},
		{Path: "organizations[].jit_email_domains", Type: "[]string", Owner: "Organization", Source: "internal/config/organizations.go", Shape: "list", Terminal: true},
		// Organization model aliases.
		{Path: "organizations[].model_aliases", Type: "[]OrganizationModelAlias", Owner: "Organization", Source: "internal/config/organizations.go", Shape: "list"},
		{Path: "organizations[].model_aliases[].id", Type: "string", Owner: "OrganizationModelAlias", Source: "internal/config/organization_model_aliases.go", Shape: "scalar", Terminal: true},
		{Path: "organizations[].model_aliases[].alias_of", Type: "string", Owner: "OrganizationModelAlias", Source: "internal/config/organization_model_aliases.go", Shape: "scalar", Terminal: true},
		{Path: "organizations[].model_aliases[].disabled", Type: "bool", Owner: "OrganizationModelAlias", Source: "internal/config/organization_model_aliases.go", Shape: "scalar", Terminal: true},
		// Budget policies over a subject list.
		{Path: "quotas.policies[].subjects", Type: "[]QuotaSubjectRef", Owner: "QuotaPolicy", Source: "internal/config/quota.go", Shape: "list"},
		{Path: "quotas.policies[].subjects[].subject", Type: "string", Owner: "QuotaSubjectRef", Source: "internal/config/quota_subject_lists.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.policies[].subjects[].id", Type: "string", Owner: "QuotaSubjectRef", Source: "internal/config/quota_subject_lists.go", Shape: "scalar", Terminal: true},
		// Routing affinity.
		{Path: "models[].affinity", Type: "*RoutingAffinityPolicy", Owner: "Model", Source: "internal/config/config.go", Shape: "object"},
		{Path: "models[].affinity.mode", Type: "string", Owner: "RoutingAffinityPolicy", Source: "internal/config/routing_affinity.go", Shape: "scalar", Terminal: true},
		{Path: "models[].affinity.header", Type: "string", Owner: "RoutingAffinityPolicy", Source: "internal/config/routing_affinity.go", Shape: "scalar", Terminal: true},
		{Path: "models[].affinity.ttl", Type: "string", Owner: "RoutingAffinityPolicy", Source: "internal/config/routing_affinity.go", Shape: "scalar", Terminal: true},
		{Path: "models[].affinity.max_entries", Type: "int", Owner: "RoutingAffinityPolicy", Source: "internal/config/routing_affinity.go", Shape: "scalar", Terminal: true},
		// Shared routing state.
		{Path: "routing_state", Type: "RoutingStateConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "routing_state.sync_interval", Type: "string", Owner: "RoutingStateConfig", Source: "internal/config/routing_state.go", Shape: "scalar", Terminal: true},
		{Path: "routing_state.timeout", Type: "string", Owner: "RoutingStateConfig", Source: "internal/config/routing_state.go", Shape: "scalar", Terminal: true},
		{Path: "routing_state.replica_ttl", Type: "string", Owner: "RoutingStateConfig", Source: "internal/config/routing_state.go", Shape: "scalar", Terminal: true},
		// Context overflow.
		{Path: "models[].context_overflow", Type: "*ContextOverflowPolicy", Owner: "Model", Source: "internal/config/config.go", Shape: "object"},
		{Path: "models[].context_overflow.escalate", Type: "*bool", Owner: "ContextOverflowPolicy", Source: "internal/config/context_overflow.go", Shape: "scalar", Terminal: true},
		{Path: "models[].context_overflow.truncate", Type: "bool", Owner: "ContextOverflowPolicy", Source: "internal/config/context_overflow.go", Shape: "scalar", Terminal: true},
		{Path: "models[].context_overflow.summarize_model", Type: "string", Owner: "ContextOverflowPolicy", Source: "internal/config/context_overflow.go", Shape: "scalar", Terminal: true},
		{Path: "models[].context_overflow.summary_max_tokens", Type: "int", Owner: "ContextOverflowPolicy", Source: "internal/config/context_overflow.go", Shape: "scalar", Terminal: true},
		{Path: "models[].context_overflow.target_percent", Type: "int", Owner: "ContextOverflowPolicy", Source: "internal/config/context_overflow.go", Shape: "scalar", Terminal: true},
		// Exact chat cache.
		{Path: "models[].semantic_cache.share", Type: "string", Owner: "SemanticCachePolicy", Source: "internal/config/semantic_cache.go", Shape: "scalar", Terminal: true},
		// Image inputs.
		{Path: "image_inputs", Type: "ImageInputsConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "image_inputs.download", Type: "ImageDownloadConfig", Owner: "ImageInputsConfig", Source: "internal/config/image_inputs.go", Shape: "object"},
		{Path: "image_inputs.download.max_bytes", Type: "int", Owner: "ImageDownloadConfig", Source: "internal/config/image_inputs.go", Shape: "scalar", Terminal: true},
		{Path: "image_inputs.download.timeout", Type: "string", Owner: "ImageDownloadConfig", Source: "internal/config/image_inputs.go", Shape: "scalar", Terminal: true},
		{Path: "image_inputs.download.max_redirects", Type: "*int", Owner: "ImageDownloadConfig", Source: "internal/config/image_inputs.go", Shape: "scalar", Terminal: true},
		{Path: "image_inputs.download.max_images", Type: "int", Owner: "ImageDownloadConfig", Source: "internal/config/image_inputs.go", Shape: "scalar", Terminal: true},
		{Path: "image_inputs.reference_prefixes", Type: "[]string", Owner: "ImageInputsConfig", Source: "internal/config/image_inputs.go", Shape: "list", Terminal: true},
		// GitOps source of truth.
		{Path: "gitops", Type: "GitOpsConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "gitops.source_of_truth", Type: "string", Owner: "GitOpsConfig", Source: "internal/config/gitops.go", Shape: "scalar", Terminal: true},
		{Path: "gitops.prune", Type: "bool", Owner: "GitOpsConfig", Source: "internal/config/gitops.go", Shape: "scalar", Terminal: true},
		// Display currency.
		{Path: "fx", Type: "FXConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "fx.default_display_currency", Type: "string", Owner: "FXConfig", Source: "internal/config/fx.go", Shape: "scalar", Terminal: true},
		{Path: "fx.refresh_interval", Type: "string", Owner: "FXConfig", Source: "internal/config/fx.go", Shape: "scalar", Terminal: true},
		{Path: "fx.stale_after", Type: "string", Owner: "FXConfig", Source: "internal/config/fx.go", Shape: "scalar", Terminal: true},
		// Trash restore window.
		{Path: "trash", Type: "TrashConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "trash.retention_days", Type: "int", Owner: "TrashConfig", Source: "internal/config/trash.go", Shape: "scalar", Terminal: true},
		// Canary routing.
		{Path: "models[].canary", Type: "*CanaryPolicy", Owner: "Model", Source: "internal/config/config.go", Shape: "object"},
		{Path: "models[].canary.target", Type: "int", Owner: "CanaryPolicy", Source: "internal/config/canary.go", Shape: "scalar", Terminal: true},
		{Path: "models[].canary.percent", Type: "int", Owner: "CanaryPolicy", Source: "internal/config/canary.go", Shape: "scalar", Terminal: true},
		{Path: "models[].canary.sticky", Type: "string", Owner: "CanaryPolicy", Source: "internal/config/canary.go", Shape: "scalar", Terminal: true},
		{Path: "models[].canary.header", Type: "string", Owner: "CanaryPolicy", Source: "internal/config/canary.go", Shape: "scalar", Terminal: true},
		{Path: "models[].canary.shadow", Type: "*CanaryShadow", Owner: "CanaryPolicy", Source: "internal/config/canary.go", Shape: "object"},
		{Path: "models[].canary.shadow.target", Type: "int", Owner: "CanaryShadow", Source: "internal/config/canary.go", Shape: "scalar", Terminal: true},
		{Path: "models[].canary.shadow.percent", Type: "int", Owner: "CanaryShadow", Source: "internal/config/canary.go", Shape: "scalar", Terminal: true},
		{Path: "models[].canary.shadow.max_concurrency", Type: "int", Owner: "CanaryShadow", Source: "internal/config/canary.go", Shape: "scalar", Terminal: true},
		{Path: "models[].canary.auto_rollback", Type: "*CanaryAutoRollback", Owner: "CanaryPolicy", Source: "internal/config/canary.go", Shape: "object"},
		{Path: "models[].canary.auto_rollback.min_requests", Type: "int", Owner: "CanaryAutoRollback", Source: "internal/config/canary.go", Shape: "scalar", Terminal: true},
		{Path: "models[].canary.auto_rollback.max_error_rate", Type: "float64", Owner: "CanaryAutoRollback", Source: "internal/config/canary.go", Shape: "scalar", Terminal: true},
		{Path: "models[].canary.auto_rollback.max_latency", Type: "string", Owner: "CanaryAutoRollback", Source: "internal/config/canary.go", Shape: "scalar", Terminal: true},
		{Path: "models[].canary.auto_rollback.window", Type: "string", Owner: "CanaryAutoRollback", Source: "internal/config/canary.go", Shape: "scalar", Terminal: true},
		// Admission fairness.
		{Path: "models[].targets[].admission.fairness", Type: "*AdmissionFairness", Owner: "TargetAdmission", Source: "internal/config/routing.go", Shape: "object"},
		{Path: "models[].targets[].admission.fairness.by", Type: "string", Owner: "AdmissionFairness", Source: "internal/config/routing.go", Shape: "scalar", Terminal: true},
		{Path: "models[].targets[].admission.fairness.weights", Type: "map[string]int", Owner: "AdmissionFairness", Source: "internal/config/routing.go", Shape: "map", Terminal: true},
		// MCP protocol revision 2026-07-28.
		{Path: "mcp_execution.servers[].protocol_version", Type: "string", Owner: "MCPExecutionServer", Source: "internal/config/mcp_execution.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.ingress.protocol_versions", Type: "[]string", Owner: "MCPIngressConfig", Source: "internal/config/mcp_ingress.go", Shape: "list", Terminal: true},
		// Scheduled MCP health and discovery.
		{Path: "mcp_execution.servers[].scheduled_health", Type: "*bool", Owner: "MCPExecutionServer", Source: "internal/config/mcp_execution.go", Shape: "scalar", Terminal: true},
		// Static per-user MCP credentials.
		{Path: "mcp_execution.servers[].allow_user_credential", Type: "bool", Owner: "MCPExecutionServer", Source: "internal/config/mcp_execution.go", Shape: "scalar", Terminal: true},
		// Alert_delivery and fx_refresh durable queue workloads.
		{Path: "durable_queues.alert_delivery", Type: "QueueProfile", Owner: "DurableQueuesConfig", Source: "internal/config/durable_queues.go", Shape: "object"},
		{Path: "durable_queues.alert_delivery.max_depth", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.alert_delivery.max_attempts", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.alert_delivery.max_payload_bytes", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.alert_delivery.visibility_timeout_seconds", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.alert_delivery.heartbeat_seconds", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.alert_delivery.job_timeout_seconds", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.alert_delivery.backoff_base_seconds", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.alert_delivery.backoff_max_seconds", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.alert_delivery.concurrency", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.alert_delivery.completed_retention_hours", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.alert_delivery.dead_letter_retention_hours", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.fx_refresh", Type: "QueueProfile", Owner: "DurableQueuesConfig", Source: "internal/config/durable_queues.go", Shape: "object"},
		{Path: "durable_queues.fx_refresh.max_depth", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.fx_refresh.max_attempts", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.fx_refresh.max_payload_bytes", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.fx_refresh.visibility_timeout_seconds", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.fx_refresh.heartbeat_seconds", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.fx_refresh.job_timeout_seconds", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.fx_refresh.backoff_base_seconds", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.fx_refresh.backoff_max_seconds", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.fx_refresh.concurrency", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.fx_refresh.completed_retention_hours", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		{Path: "durable_queues.fx_refresh.dead_letter_retention_hours", Type: "int", Owner: "QueueProfile", Source: "internal/config/durable_queues.go", Shape: "scalar", Terminal: true},
		// SAML encrypted assertions and Single Logout.
		{Path: "admin.saml.require_encrypted_assertions", Type: "bool", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml.idp_slo_url", Type: "string", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml.slo_url", Type: "string", Owner: "SAMLSettings", Source: "internal/config/saml.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml_service_provider", Type: "*SAMLServiceProviderKeys", Owner: "Admin", Source: "internal/config/config.go", Shape: "object"},
		{Path: "admin.saml_service_provider.key_env", Type: "string", Owner: "SAMLServiceProviderKeys", Source: "internal/config/saml_sp.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml_service_provider.certificate_env", Type: "string", Owner: "SAMLServiceProviderKeys", Source: "internal/config/saml_sp.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml_service_provider.previous_key_env", Type: "string", Owner: "SAMLServiceProviderKeys", Source: "internal/config/saml_sp.go", Shape: "scalar", Terminal: true},
		{Path: "admin.saml_service_provider.previous_certificate_env", Type: "string", Owner: "SAMLServiceProviderKeys", Source: "internal/config/saml_sp.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.scheduled_health", Type: "MCPScheduledHealthConfig", Owner: "MCPExecutionConfig", Source: "internal/config/mcp_execution.go", Shape: "object"},
		{Path: "mcp_execution.scheduled_health.default_enabled", Type: "bool", Owner: "MCPScheduledHealthConfig", Source: "internal/config/mcp_scheduled_health.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.scheduled_health.interval_seconds", Type: "int", Owner: "MCPScheduledHealthConfig", Source: "internal/config/mcp_scheduled_health.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.scheduled_health.jitter_seconds", Type: "int", Owner: "MCPScheduledHealthConfig", Source: "internal/config/mcp_scheduled_health.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.scheduled_health.timeout_seconds", Type: "int", Owner: "MCPScheduledHealthConfig", Source: "internal/config/mcp_scheduled_health.go", Shape: "scalar", Terminal: true},
		{Path: "mcp_execution.scheduled_health.max_per_tick", Type: "int", Owner: "MCPScheduledHealthConfig", Source: "internal/config/mcp_scheduled_health.go", Shape: "scalar", Terminal: true},
		// Accept-queue length requested from the operating system.
		{Path: "server.listen_backlog", Type: "int", Owner: "ServerConfig", Source: "internal/config/server.go", Shape: "scalar", Terminal: true},
		// Bound of one request's database admission.
		{Path: "storage.database.admission_timeout", Type: "string", Owner: "DatabaseConfig", Source: "internal/config/storage.go", Shape: "scalar", Terminal: true},
		// The console/admin and background step bounds, the pool's
		// lock_timeout and its connection shares.
		{Path: "storage.database.admin_timeout", Type: "string", Owner: "DatabaseConfig", Source: "internal/config/storage.go", Shape: "scalar", Terminal: true},
		{Path: "storage.database.background_timeout", Type: "string", Owner: "DatabaseConfig", Source: "internal/config/storage.go", Shape: "scalar", Terminal: true},
		{Path: "storage.database.lock_timeout", Type: "string", Owner: "DatabaseConfig", Source: "internal/config/storage.go", Shape: "scalar", Terminal: true},
		{Path: "storage.database.admission_reserved_connections", Type: "*int32", Owner: "DatabaseConfig", Source: "internal/config/storage.go", Shape: "scalar", Terminal: true},
		{Path: "storage.database.admin_max_connections", Type: "*int32", Owner: "DatabaseConfig", Source: "internal/config/storage.go", Shape: "scalar", Terminal: true},
		{Path: "storage.database.background_max_connections", Type: "*int32", Owner: "DatabaseConfig", Source: "internal/config/storage.go", Shape: "scalar", Terminal: true},
		// Span store: runtime policy, writer capacity and the
		// analytics store's retention of the copied spans.
		{Path: "spans", Type: "SpansConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "spans.sample_rate", Type: "*float64", Owner: "SpansConfig", Source: "internal/config/spans.go", Shape: "scalar", Terminal: true},
		{Path: "spans.keep_always", Type: "*[]string", Owner: "SpansConfig", Source: "internal/config/spans.go", Shape: "list", Terminal: true},
		{Path: "spans.retention_days", Type: "int", Owner: "SpansConfig", Source: "internal/config/spans.go", Shape: "scalar", Terminal: true},
		{Path: "spans.max_spans_per_request", Type: "int", Owner: "SpansConfig", Source: "internal/config/spans.go", Shape: "scalar", Terminal: true},
		{Path: "spans.max_spans_per_trace", Type: "int", Owner: "SpansConfig", Source: "internal/config/spans.go", Shape: "scalar", Terminal: true},
		{Path: "spans.max_attribute_bytes", Type: "int", Owner: "SpansConfig", Source: "internal/config/spans.go", Shape: "scalar", Terminal: true},
		{Path: "spans.caller_trace", Type: "string", Owner: "SpansConfig", Source: "internal/config/spans.go", Shape: "scalar", Terminal: true},
		{Path: "spans.log_link_template", Type: "string", Owner: "SpansConfig", Source: "internal/config/spans.go", Shape: "scalar", Terminal: true},
		{Path: "spans.apm_link_template", Type: "string", Owner: "SpansConfig", Source: "internal/config/spans.go", Shape: "scalar", Terminal: true},
		{Path: "spans.retained_max_traces", Type: "*int", Owner: "SpansConfig", Source: "internal/config/spans.go", Shape: "scalar", Terminal: true},
		{Path: "spans.engine", Type: "string", Owner: "SpansConfig", Source: "internal/config/spans.go", Shape: "scalar", Terminal: true},
		{Path: "spans.queue_size", Type: "int", Owner: "SpansConfig", Source: "internal/config/spans.go", Shape: "scalar", Terminal: true},
		{Path: "spans.batch_size", Type: "int", Owner: "SpansConfig", Source: "internal/config/spans.go", Shape: "scalar", Terminal: true},
		{Path: "spans.flush_interval", Type: "string", Owner: "SpansConfig", Source: "internal/config/spans.go", Shape: "scalar", Terminal: true},
		{Path: "spans.max_connections", Type: "int", Owner: "SpansConfig", Source: "internal/config/spans.go", Shape: "scalar", Terminal: true},
		{Path: "analytics_store.spans_retention_days", Type: "int", Owner: "AnalyticsStoreConfig", Source: "internal/config/analytics_store.go", Shape: "scalar", Terminal: true},
		// Scrape of self-hosted model servers' own metrics.
		{Path: "providers[].metrics_path", Type: "string", Owner: "Provider", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].metrics_credential", Type: "bool", Owner: "Provider", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "provider_metrics", Type: "ProviderMetricsConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "provider_metrics.interval", Type: "string", Owner: "ProviderMetricsConfig", Source: "internal/config/provider_metrics.go", Shape: "scalar", Terminal: true},
		{Path: "provider_metrics.timeout", Type: "string", Owner: "ProviderMetricsConfig", Source: "internal/config/provider_metrics.go", Shape: "scalar", Terminal: true},
		{Path: "provider_metrics.max_series", Type: "int", Owner: "ProviderMetricsConfig", Source: "internal/config/provider_metrics.go", Shape: "scalar", Terminal: true},
		{Path: "provider_metrics.allow", Type: "[]string", Owner: "ProviderMetricsConfig", Source: "internal/config/provider_metrics.go", Shape: "list", Terminal: true},
		// Query language: the bounds of text search and of saved
		// views.
		{Path: "trace_query", Type: "TraceQueryConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "trace_query.text_search_max_records", Type: "*int", Owner: "TraceQueryConfig", Source: "internal/config/trace_query.go", Shape: "scalar", Terminal: true},
		{Path: "trace_query.text_search_max_record_bytes", Type: "int", Owner: "TraceQueryConfig", Source: "internal/config/trace_query.go", Shape: "scalar", Terminal: true},
		{Path: "trace_query.saved_views_per_owner", Type: "int", Owner: "TraceQueryConfig", Source: "internal/config/trace_query.go", Shape: "scalar", Terminal: true},
		{Path: "trace_query.saved_views_total", Type: "int", Owner: "TraceQueryConfig", Source: "internal/config/trace_query.go", Shape: "scalar", Terminal: true},
		// Custom dashboards: the bounds of stored dashboards.
		{Path: "dashboards", Type: "DashboardsConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "dashboards.per_owner", Type: "int", Owner: "DashboardsConfig", Source: "internal/config/dashboards.go", Shape: "scalar", Terminal: true},
		{Path: "dashboards.total", Type: "int", Owner: "DashboardsConfig", Source: "internal/config/dashboards.go", Shape: "scalar", Terminal: true},
		{Path: "dashboards.widgets_per_dashboard", Type: "int", Owner: "DashboardsConfig", Source: "internal/config/dashboards.go", Shape: "scalar", Terminal: true},
		{Path: "dashboards.versions_kept", Type: "int", Owner: "DashboardsConfig", Source: "internal/config/dashboards.go", Shape: "scalar", Terminal: true},
		{Path: "dashboards.library_per_owner", Type: "int", Owner: "DashboardsConfig", Source: "internal/config/dashboards.go", Shape: "scalar", Terminal: true},
		{Path: "dashboards.library_total", Type: "int", Owner: "DashboardsConfig", Source: "internal/config/dashboards.go", Shape: "scalar", Terminal: true},
		// Evaluators: idle windows, worker and test bounds (the
		// block's root is registered with the entries below).
		{Path: "evaluation.trace_idle", Type: "string", Owner: "EvaluationConfig", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.session_idle", Type: "string", Owner: "EvaluationConfig", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.span_delay", Type: "string", Owner: "EvaluationConfig", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.worker_concurrency", Type: "int", Owner: "EvaluationConfig", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.test_max_targets", Type: "int", Owner: "EvaluationConfig", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.max_variable_bytes", Type: "int", Owner: "EvaluationConfig", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.job_retention_days", Type: "int", Owner: "EvaluationConfig", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		// Code evaluators and on-demand runs.
		{Path: "evaluation.max_run_targets", Type: "int", Owner: "EvaluationConfig", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.code", Type: "EvaluationCodeConfig", Owner: "EvaluationConfig", Source: "internal/config/evaluation_quality.go", Shape: "object"},
		{Path: "evaluation.code.timeout_ms", Type: "int", Owner: "EvaluationCodeConfig", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.code.memory_pages", Type: "int", Owner: "EvaluationCodeConfig", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.code.heap_bytes", Type: "int", Owner: "EvaluationCodeConfig", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.code.max_program_bytes", Type: "int", Owner: "EvaluationCodeConfig", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.code.max_input_bytes", Type: "int", Owner: "EvaluationCodeConfig", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.code.max_result_bytes", Type: "int", Owner: "EvaluationCodeConfig", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.code.team_concurrency", Type: "int", Owner: "EvaluationCodeConfig", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.evaluators", Type: "[]EvaluatorDeclaration", Owner: "EvaluationConfig", Source: "internal/config/evaluation_quality.go", Shape: "list"},
		{Path: "evaluation.evaluators[].id", Type: "string", Owner: "EvaluatorDeclaration", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.evaluators[].team_id", Type: "string", Owner: "EvaluatorDeclaration", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.evaluators[].name", Type: "string", Owner: "EvaluatorDeclaration", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.evaluators[].description", Type: "string", Owner: "EvaluatorDeclaration", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.evaluators[].judge_model", Type: "string", Owner: "EvaluatorDeclaration", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.evaluators[].prompt", Type: "string", Owner: "EvaluatorDeclaration", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.evaluators[].code", Type: "string", Owner: "EvaluatorDeclaration", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.evaluators[].output", Type: "map[string]any", Owner: "EvaluatorDeclaration", Source: "internal/config/evaluation_code.go", Shape: "map", Terminal: true},
		{Path: "evaluation.evaluators[].scope", Type: "string", Owner: "EvaluatorDeclaration", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.evaluators[].filter", Type: "string", Owner: "EvaluatorDeclaration", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.evaluators[].sample_rate", Type: "float64", Owner: "EvaluatorDeclaration", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.evaluators[].runs_on", Type: "string", Owner: "EvaluatorDeclaration", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.evaluators[].status", Type: "string", Owner: "EvaluatorDeclaration", Source: "internal/config/evaluation_code.go", Shape: "scalar", Terminal: true},
		// The review block.
		{Path: "review", Type: "ReviewConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "review.annotators_per_item", Type: "int", Owner: "ReviewConfig", Source: "internal/config/review.go", Shape: "scalar", Terminal: true},
		{Path: "review.lock_timeout_seconds", Type: "int", Owner: "ReviewConfig", Source: "internal/config/review.go", Shape: "scalar", Terminal: true},
		{Path: "review.automations", Type: "ReviewAutomationsConfig", Owner: "ReviewConfig", Source: "internal/config/review.go", Shape: "object"},
		{Path: "review.automations.interval_seconds", Type: "int", Owner: "ReviewAutomationsConfig", Source: "internal/config/review.go", Shape: "scalar", Terminal: true},
		{Path: "review.automations.lookback_seconds", Type: "int", Owner: "ReviewAutomationsConfig", Source: "internal/config/review.go", Shape: "scalar", Terminal: true},
		{Path: "review.automations.sample_rate", Type: "float64", Owner: "ReviewAutomationsConfig", Source: "internal/config/review.go", Shape: "scalar", Terminal: true},
		{Path: "review.automations.max_items", Type: "int", Owner: "ReviewAutomationsConfig", Source: "internal/config/review.go", Shape: "scalar", Terminal: true},
		{Path: "review.automations.daily_cap", Type: "*int", Owner: "ReviewAutomationsConfig", Source: "internal/config/review.go", Shape: "scalar", Terminal: true},
		{Path: "review.automations.per_team", Type: "int", Owner: "ReviewAutomationsConfig", Source: "internal/config/review.go", Shape: "scalar", Terminal: true},
		{Path: "review.automations.max_matches_per_sweep", Type: "int", Owner: "ReviewAutomationsConfig", Source: "internal/config/review.go", Shape: "scalar", Terminal: true},
		// Provider request labels.
		{Path: "provider_request_labels", Type: "ProviderRequestLabelsConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "provider_request_labels.organization", Type: "string", Owner: "ProviderRequestLabelsConfig", Source: "internal/config/provider_request_labels.go", Shape: "scalar", Terminal: true},
		{Path: "provider_request_labels.team", Type: "string", Owner: "ProviderRequestLabelsConfig", Source: "internal/config/provider_request_labels.go", Shape: "scalar", Terminal: true},
		{Path: "provider_request_labels.key_id", Type: "string", Owner: "ProviderRequestLabelsConfig", Source: "internal/config/provider_request_labels.go", Shape: "scalar", Terminal: true},
		{Path: "provider_request_labels.values", Type: "string", Owner: "ProviderRequestLabelsConfig", Source: "internal/config/provider_request_labels.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.policies[].identifiers", Type: "string", Owner: "ContentCapturePolicy", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		// The OTLP resource identity, webhook headers,
		// observe-only rate policies and monitors that count traces.
		{Path: "telemetry.otlp.service_version", Type: "string", Owner: "OTLPEndpoints", Source: "internal/config/telemetry.go", Shape: "scalar", Terminal: true},
		{Path: "telemetry.otlp.deployment_environment", Type: "string", Owner: "OTLPEndpoints", Source: "internal/config/telemetry.go", Shape: "scalar", Terminal: true},
		{Path: "telemetry.otlp.console_url", Type: "string", Owner: "OTLPEndpoints", Source: "internal/config/telemetry.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.webhook_header_envs", Type: "[]string", Owner: "AlertingConfig", Source: "internal/config/alerting.go", Shape: "list", Terminal: true},
		{Path: "alerting.channels[].headers", Type: "[]AlertHeader", Owner: "AlertChannel", Source: "internal/config/alerting.go", Shape: "list"},
		{Path: "alerting.channels[].headers[].name", Type: "string", Owner: "AlertHeader", Source: "internal/config/alerting.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.channels[].headers[].value", Type: "string", Owner: "AlertHeader", Source: "internal/config/alerting.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.channels[].headers[].value_env", Type: "string", Owner: "AlertHeader", Source: "internal/config/alerting.go", Shape: "scalar", Terminal: true},
		{Path: "rate_policies[].mode", Type: "string", Owner: "RatePolicy", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].counts", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		// Evaluation metrics and monitors: the label bounds, the
		// scheduler and the monitors declared in YAML.
		{Path: "evaluation", Type: "EvaluationConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "evaluation.metrics", Type: "EvaluationMetricsConfig", Owner: "EvaluationConfig", Source: "internal/config/evaluation_quality.go", Shape: "object"},
		{Path: "evaluation.metrics.max_evaluations", Type: "int", Owner: "EvaluationMetricsConfig", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.metrics.max_value_labels", Type: "*int", Owner: "EvaluationMetricsConfig", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.metrics.team_label", Type: "bool", Owner: "EvaluationMetricsConfig", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.metrics.max_teams", Type: "int", Owner: "EvaluationMetricsConfig", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors", Type: "EvaluationMonitorsConfig", Owner: "EvaluationConfig", Source: "internal/config/evaluation_quality.go", Shape: "object"},
		{Path: "evaluation.monitors.tick", Type: "string", Owner: "EvaluationMonitorsConfig", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.max_per_team", Type: "int", Owner: "EvaluationMonitorsConfig", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.backtest_days", Type: "int", Owner: "EvaluationMonitorsConfig", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.console_url", Type: "string", Owner: "EvaluationMonitorsConfig", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items", Type: "[]Monitor", Owner: "EvaluationMonitorsConfig", Source: "internal/config/evaluation_quality.go", Shape: "list"},
		{Path: "evaluation.monitors.items[].id", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].name", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].description", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].team_id", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].type", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].evaluation", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].evaluator_id", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].assessment", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].value", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].query", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].comparison", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].threshold", Type: "float64", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].warning_threshold", Type: "*float64", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].window", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].every", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].min_count", Type: "int", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].no_data", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].renotify", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].severity", Type: "string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.monitors.items[].channels", Type: "[]string", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "list", Terminal: true},
		{Path: "evaluation.monitors.items[].disabled", Type: "bool", Owner: "Monitor", Source: "internal/config/evaluation_quality.go", Shape: "scalar", Terminal: true},
		// Alert rules: the YAML rules, the scheduler tick and who may
		// attach a channel to their own rules.
		{Path: "alerting.channels[].rule_organizations", Type: "[]string", Owner: "AlertChannel", Source: "internal/config/alerting.go", Shape: "list", Terminal: true},
		{Path: "alerting.channels[].rule_teams", Type: "[]string", Owner: "AlertChannel", Source: "internal/config/alerting.go", Shape: "list", Terminal: true},
		{Path: "alerting.alert_rules", Type: "AlertRulesConfig", Owner: "AlertingConfig", Source: "internal/config/alerting.go", Shape: "object"},
		{Path: "alerting.alert_rules.items", Type: "[]AlertRule", Owner: "AlertRulesConfig", Source: "internal/config/alert_rules.go", Shape: "list"},
		{Path: "alerting.alert_rules.items[].baseline_days", Type: "int", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].builtin", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].channels", Type: "[]string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "list", Terminal: true},
		{Path: "alerting.alert_rules.items[].cooldown", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].deprecated_models", Type: "[]AlertDeprecatedModel", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "list"},
		{Path: "alerting.alert_rules.items[].deprecated_models[].date", Type: "string", Owner: "AlertDeprecatedModel", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].deprecated_models[].model", Type: "string", Owner: "AlertDeprecatedModel", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].description", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].disabled", Type: "bool", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].every", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].filters", Type: "[]AlertRuleFilter", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "list"},
		{Path: "alerting.alert_rules.items[].filters[].field", Type: "string", Owner: "AlertRuleFilter", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].filters[].op", Type: "string", Owner: "AlertRuleFilter", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].filters[].values", Type: "[]string", Owner: "AlertRuleFilter", Source: "internal/config/alert_rules.go", Shape: "list", Terminal: true},
		{Path: "alerting.alert_rules.items[].group_by", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].query", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].id", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].metric", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].min_samples", Type: "int", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].minimum_increase", Type: "float64", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].mode", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].multiplier", Type: "float64", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].name", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].operator", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].organization_id", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].schedule", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].scope", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].severity", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].signal", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].team_id", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].threshold", Type: "float64", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.items[].window", Type: "string", Owner: "AlertRule", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		{Path: "alerting.alert_rules.tick", Type: "string", Owner: "AlertRulesConfig", Source: "internal/config/alert_rules.go", Shape: "scalar", Terminal: true},
		// Local inference: the boot settings and the pools.
		{Path: "local_inference", Type: "LocalInferenceConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "local_inference.container_images", Type: "[]string", Owner: "LocalInferenceConfig", Source: "internal/config/local_inference.go", Shape: "list", Terminal: true},
		{Path: "local_inference.model_dirs", Type: "[]string", Owner: "LocalInferenceConfig", Source: "internal/config/local_inference.go", Shape: "list", Terminal: true},
		{Path: "local_inference.pools", Type: "[]LocalInferencePool", Owner: "LocalInferenceConfig", Source: "internal/config/local_inference.go", Shape: "list"},
		{Path: "local_inference.pools[].alias", Type: "string", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].api_key_env", Type: "string", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].backend", Type: "string", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].context_tokens", Type: "int", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].disabled", Type: "bool", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].endpoints", Type: "[]LocalInferenceEndpoint", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "list"},
		{Path: "local_inference.pools[].endpoints[].device", Type: "string", Owner: "LocalInferenceEndpoint", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].endpoints[].url", Type: "string", Owner: "LocalInferenceEndpoint", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].extra_args", Type: "[]string", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "list", Terminal: true},
		{Path: "local_inference.pools[].gpu", Type: "LocalInferenceGPU", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "object"},
		{Path: "local_inference.pools[].gpu.devices", Type: "[]string", Owner: "LocalInferenceGPU", Source: "internal/config/local_inference.go", Shape: "list", Terminal: true},
		{Path: "local_inference.pools[].gpu.memory_fraction", Type: "float64", Owner: "LocalInferenceGPU", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].gpu.mode", Type: "string", Owner: "LocalInferenceGPU", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].gpu.share_device", Type: "bool", Owner: "LocalInferenceGPU", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].health", Type: "LocalInferenceHealth", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "object"},
		{Path: "local_inference.pools[].health.interval", Type: "string", Owner: "LocalInferenceHealth", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].health.path", Type: "string", Owner: "LocalInferenceHealth", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].health.ready_timeout", Type: "string", Owner: "LocalInferenceHealth", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].health.unhealthy_after", Type: "int", Owner: "LocalInferenceHealth", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].id", Type: "string", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].image", Type: "string", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].mode", Type: "string", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].model", Type: "string", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].port_base", Type: "int", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].replicas", Type: "int", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].restart", Type: "LocalInferenceRestart", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "object"},
		{Path: "local_inference.pools[].restart.backoff", Type: "string", Owner: "LocalInferenceRestart", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].restart.max_per_hour", Type: "int", Owner: "LocalInferenceRestart", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].routing_strategy", Type: "string", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].scrape_metrics", Type: "*bool", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].slots", Type: "int", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].stop_grace", Type: "string", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.pools[].weights", Type: "string", Owner: "LocalInferencePool", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.runtimes", Type: "LocalInferenceRuntimes", Owner: "LocalInferenceConfig", Source: "internal/config/local_inference.go", Shape: "object"},
		{Path: "local_inference.runtimes.container", Type: "string", Owner: "LocalInferenceRuntimes", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.runtimes.llama_cpp", Type: "string", Owner: "LocalInferenceRuntimes", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.runtimes.mlx", Type: "string", Owner: "LocalInferenceRuntimes", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.runtimes.nvidia_smi", Type: "string", Owner: "LocalInferenceRuntimes", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.runtimes.ollama", Type: "string", Owner: "LocalInferenceRuntimes", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		{Path: "local_inference.supervise", Type: "bool", Owner: "LocalInferenceConfig", Source: "internal/config/local_inference.go", Shape: "scalar", Terminal: true},
		// Speech delivery and declared voices of an audio_speech alias.
		{Path: "models[].speech", Type: "*SpeechPolicy", Owner: "Model", Source: "internal/config/config.go", Shape: "object"},
		{Path: "models[].speech.delivery", Type: "string", Owner: "SpeechPolicy", Source: "internal/config/speech.go", Shape: "scalar", Terminal: true},
		{Path: "models[].speech.buffer_max_mib", Type: "int", Owner: "SpeechPolicy", Source: "internal/config/speech.go", Shape: "scalar", Terminal: true},
		{Path: "models[].speech.voices", Type: "[]string", Owner: "SpeechPolicy", Source: "internal/config/speech.go", Shape: "list", Terminal: true},
		// File inputs and the per-alias default slice.
		{Path: "file_inputs", Type: "FileInputsConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "file_inputs.reference_prefixes", Type: "[]string", Owner: "FileInputsConfig", Source: "internal/config/file_inputs.go", Shape: "list", Terminal: true},
		{Path: "file_inputs.page_tokens", Type: "int", Owner: "FileInputsConfig", Source: "internal/config/file_inputs.go", Shape: "scalar", Terminal: true},
		{Path: "models[].file_defaults", Type: "*FileDefaults", Owner: "Model", Source: "internal/config/config.go", Shape: "object"},
		{Path: "models[].file_defaults.resolution", Type: "string", Owner: "FileDefaults", Source: "internal/config/file_inputs.go", Shape: "scalar", Terminal: true},
		{Path: "models[].file_defaults.start_page", Type: "int", Owner: "FileDefaults", Source: "internal/config/file_inputs.go", Shape: "scalar", Terminal: true},
		{Path: "models[].file_defaults.end_page", Type: "int", Owner: "FileDefaults", Source: "internal/config/file_inputs.go", Shape: "scalar", Terminal: true},
		{Path: "models[].file_defaults.document_layers", Type: "[]string", Owner: "FileDefaults", Source: "internal/config/file_inputs.go", Shape: "list", Terminal: true},
		{Path: "models[].file_defaults.sheet_index", Type: "int", Owner: "FileDefaults", Source: "internal/config/file_inputs.go", Shape: "scalar", Terminal: true},
		{Path: "models[].file_defaults.visible_cells", Type: "string", Owner: "FileDefaults", Source: "internal/config/file_inputs.go", Shape: "scalar", Terminal: true},
		{Path: "models[].file_defaults.spreadsheet_layers", Type: "[]string", Owner: "FileDefaults", Source: "internal/config/file_inputs.go", Shape: "list", Terminal: true},
		// Trajectory strategy of an auto-routed alias.
		{Path: "models[].auto_route.trajectory", Type: "*TrajectoryRouting", Owner: "AutoRoute", Source: "internal/config/auto_route.go", Shape: "object", Terminal: false},
		{Path: "models[].auto_route.trajectory.confidence_threshold", Type: "float64", Owner: "TrajectoryRouting", Source: "internal/config/trajectory_routing.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.trajectory.hold", Type: "*TrajectoryHold", Owner: "TrajectoryRouting", Source: "internal/config/trajectory_routing.go", Shape: "object", Terminal: false},
		{Path: "models[].auto_route.trajectory.hold.escalation_turns", Type: "*int", Owner: "TrajectoryHold", Source: "internal/config/trajectory_routing.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.trajectory.hold.header", Type: "string", Owner: "TrajectoryHold", Source: "internal/config/trajectory_routing.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.trajectory.hold.max_entries", Type: "int", Owner: "TrajectoryHold", Source: "internal/config/trajectory_routing.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.trajectory.hold.min_cheaper_turns", Type: "int", Owner: "TrajectoryHold", Source: "internal/config/trajectory_routing.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.trajectory.hold.ttl", Type: "string", Owner: "TrajectoryHold", Source: "internal/config/trajectory_routing.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.trajectory.overrides", Type: "*TrajectoryOverrides", Owner: "TrajectoryRouting", Source: "internal/config/trajectory_routing.go", Shape: "object", Terminal: false},
		{Path: "models[].auto_route.trajectory.overrides.compaction_markers", Type: "[]string", Owner: "TrajectoryOverrides", Source: "internal/config/trajectory_routing.go", Shape: "list", Terminal: true},
		{Path: "models[].auto_route.trajectory.overrides.critical_error", Type: "*bool", Owner: "TrajectoryOverrides", Source: "internal/config/trajectory_routing.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.trajectory.overrides.repeated_failure", Type: "*bool", Owner: "TrajectoryOverrides", Source: "internal/config/trajectory_routing.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.trajectory.tool_classes", Type: "*TrajectoryToolClasses", Owner: "TrajectoryRouting", Source: "internal/config/trajectory_routing.go", Shape: "object", Terminal: false},
		{Path: "models[].auto_route.trajectory.tool_classes.mutate", Type: "[]string", Owner: "TrajectoryToolClasses", Source: "internal/config/trajectory_routing.go", Shape: "list", Terminal: true},
		{Path: "models[].auto_route.trajectory.tool_classes.neutral", Type: "[]string", Owner: "TrajectoryToolClasses", Source: "internal/config/trajectory_routing.go", Shape: "list", Terminal: true},
		{Path: "models[].auto_route.trajectory.tool_classes.observe", Type: "[]string", Owner: "TrajectoryToolClasses", Source: "internal/config/trajectory_routing.go", Shape: "list", Terminal: true},
		{Path: "models[].auto_route.trajectory.tool_classes.plan", Type: "[]string", Owner: "TrajectoryToolClasses", Source: "internal/config/trajectory_routing.go", Shape: "list", Terminal: true},
		{Path: "models[].auto_route.trajectory.window", Type: "int", Owner: "TrajectoryRouting", Source: "internal/config/trajectory_routing.go", Shape: "scalar", Terminal: true},
		// Modality routing on auto routes and the declared input of an alias.
		{Path: "models[].input_modalities", Type: "[]string", Owner: "Model", Source: "internal/config/config.go", Shape: "list", Terminal: true},
		{Path: "models[].auto_route.modality_routing", Type: "bool", Owner: "AutoRoute", Source: "internal/config/auto_route.go", Shape: "scalar", Terminal: true},
		// Session hold on semantic and complexity auto routes.
		{Path: "models[].auto_route.session", Type: "*AutoRouteSession", Owner: "AutoRoute", Source: "internal/config/auto_route.go", Shape: "object"},
		{Path: "models[].auto_route.session.mode", Type: "string", Owner: "AutoRouteSession", Source: "internal/config/auto_route.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.session.header", Type: "string", Owner: "AutoRouteSession", Source: "internal/config/auto_route.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.session.ttl", Type: "string", Owner: "AutoRouteSession", Source: "internal/config/auto_route.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.session.max_entries", Type: "int", Owner: "AutoRouteSession", Source: "internal/config/auto_route.go", Shape: "scalar", Terminal: true},
		// Request conditions on target eligibility.
		{Path: "models[].targets[].when.request", Type: "*TargetRequestWhen", Owner: "TargetWhen", Source: "internal/config/target_when.go", Shape: "object"},
		{Path: "models[].targets[].when.request.tools", Type: "*bool", Owner: "TargetRequestWhen", Source: "internal/config/target_request_when.go", Shape: "scalar", Terminal: true},
		{Path: "models[].targets[].when.request.images", Type: "*bool", Owner: "TargetRequestWhen", Source: "internal/config/target_request_when.go", Shape: "scalar", Terminal: true},
		{Path: "models[].targets[].when.request.stream", Type: "*bool", Owner: "TargetRequestWhen", Source: "internal/config/target_request_when.go", Shape: "scalar", Terminal: true},
		{Path: "models[].targets[].when.request.max_tokens_above", Type: "*int64", Owner: "TargetRequestWhen", Source: "internal/config/target_request_when.go", Shape: "scalar", Terminal: true},
		{Path: "models[].targets[].when.request.max_tokens_up_to", Type: "*int64", Owner: "TargetRequestWhen", Source: "internal/config/target_request_when.go", Shape: "scalar", Terminal: true},
		// Complexity score tuning: weights, keyword lists, length thresholds.
		{Path: "models[].auto_route.complexity", Type: "*ComplexityTuning", Owner: "AutoRoute", Source: "internal/config/auto_route.go", Shape: "object"},
		{Path: "models[].auto_route.complexity.weights", Type: "*ComplexityWeights", Owner: "ComplexityTuning", Source: "internal/config/auto_route.go", Shape: "object"},
		{Path: "models[].auto_route.complexity.weights.tokens", Type: "*float64", Owner: "ComplexityWeights", Source: "internal/config/auto_route.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.complexity.weights.code", Type: "*float64", Owner: "ComplexityWeights", Source: "internal/config/auto_route.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.complexity.weights.reasoning", Type: "*float64", Owner: "ComplexityWeights", Source: "internal/config/auto_route.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.complexity.weights.technical", Type: "*float64", Owner: "ComplexityWeights", Source: "internal/config/auto_route.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.complexity.weights.simple", Type: "*float64", Owner: "ComplexityWeights", Source: "internal/config/auto_route.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.complexity.weights.multi_step", Type: "*float64", Owner: "ComplexityWeights", Source: "internal/config/auto_route.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.complexity.weights.questions", Type: "*float64", Owner: "ComplexityWeights", Source: "internal/config/auto_route.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.complexity.keywords", Type: "*ComplexityKeywords", Owner: "ComplexityTuning", Source: "internal/config/auto_route.go", Shape: "object"},
		{Path: "models[].auto_route.complexity.keywords.mode", Type: "string", Owner: "ComplexityKeywords", Source: "internal/config/auto_route.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.complexity.keywords.code", Type: "[]string", Owner: "ComplexityKeywords", Source: "internal/config/auto_route.go", Shape: "list", Terminal: true},
		{Path: "models[].auto_route.complexity.keywords.reasoning", Type: "[]string", Owner: "ComplexityKeywords", Source: "internal/config/auto_route.go", Shape: "list", Terminal: true},
		{Path: "models[].auto_route.complexity.keywords.technical", Type: "[]string", Owner: "ComplexityKeywords", Source: "internal/config/auto_route.go", Shape: "list", Terminal: true},
		{Path: "models[].auto_route.complexity.keywords.simple", Type: "[]string", Owner: "ComplexityKeywords", Source: "internal/config/auto_route.go", Shape: "list", Terminal: true},
		{Path: "models[].auto_route.complexity.token_thresholds", Type: "*ComplexityTokenThresholds", Owner: "ComplexityTuning", Source: "internal/config/auto_route.go", Shape: "object"},
		{Path: "models[].auto_route.complexity.token_thresholds.simple", Type: "int", Owner: "ComplexityTokenThresholds", Source: "internal/config/auto_route.go", Shape: "scalar", Terminal: true},
		{Path: "models[].auto_route.complexity.token_thresholds.complex", Type: "int", Owner: "ComplexityTokenThresholds", Source: "internal/config/auto_route.go", Shape: "scalar", Terminal: true},
		// Agent recognition: the rules, the task capture mode and the
		// transcript ingest bounds.
		{Path: "agent_recognition", Type: "AgentRecognitionConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "agent_recognition.builtin_clients", Type: "*bool", Owner: "AgentRecognitionConfig", Source: "internal/config/agent_recognition.go", Shape: "scalar", Terminal: true},
		{Path: "agent_recognition.clients", Type: "[]AgentClientRule", Owner: "AgentRecognitionConfig", Source: "internal/config/agent_recognition.go", Shape: "list"},
		{Path: "agent_recognition.clients[].agent_headers", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.clients[].agent_type_headers", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.clients[].auxiliary_system_prefixes", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.clients[].class_header", Type: "string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "scalar", Terminal: true},
		{Path: "agent_recognition.clients[].class_values", Type: "map[string]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "map", Terminal: true},
		{Path: "agent_recognition.clients[].compaction_request_prefixes", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.clients[].context_prefixes", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.clients[].continuation_prefixes", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.clients[].identity_headers", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.clients[].name", Type: "string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "scalar", Terminal: true},
		{Path: "agent_recognition.clients[].parent_agent_headers", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.clients[].parent_run_headers", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.clients[].run_body_fields", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.clients[].run_headers", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.clients[].source", Type: "string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "scalar", Terminal: true},
		{Path: "agent_recognition.clients[].spawn_prompt_fields", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.clients[].spawn_tools", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.clients[].subagent_system_contains", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.clients[].system_prompt_contains", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.clients[].task_wrappers", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.clients[].user_agent_prefixes", Type: "[]string", Owner: "AgentClientRule", Source: "internal/config/agent_recognition.go", Shape: "list", Terminal: true},
		{Path: "agent_recognition.derive_run", Type: "*bool", Owner: "AgentRecognitionConfig", Source: "internal/config/agent_recognition.go", Shape: "scalar", Terminal: true},
		{Path: "agent_recognition.link_window_minutes", Type: "int", Owner: "AgentRecognitionConfig", Source: "internal/config/agent_recognition.go", Shape: "scalar", Terminal: true},
		{Path: "agent_recognition.max_tool_steps", Type: "int", Owner: "AgentRecognitionConfig", Source: "internal/config/agent_recognition.go", Shape: "scalar", Terminal: true},
		{Path: "agent_recognition.retention_days", Type: "int", Owner: "AgentRecognitionConfig", Source: "internal/config/agent_recognition.go", Shape: "scalar", Terminal: true},
		{Path: "agent_recognition.task_capture", Type: "string", Owner: "AgentRecognitionConfig", Source: "internal/config/agent_recognition.go", Shape: "scalar", Terminal: true},
		{Path: "agent_recognition.transcript_ingest", Type: "AgentTranscriptIngestConfig", Owner: "AgentRecognitionConfig", Source: "internal/config/agent_recognition.go", Shape: "object"},
		{Path: "agent_recognition.transcript_ingest.max_request_bytes", Type: "int", Owner: "AgentTranscriptIngestConfig", Source: "internal/config/agent_recognition.go", Shape: "scalar", Terminal: true},
		{Path: "agent_recognition.transcript_ingest.max_spans", Type: "int", Owner: "AgentTranscriptIngestConfig", Source: "internal/config/agent_recognition.go", Shape: "scalar", Terminal: true},
		{Path: "agent_recognition.unknown_client", Type: "string", Owner: "AgentRecognitionConfig", Source: "internal/config/agent_recognition.go", Shape: "scalar", Terminal: true},
		// Credential-named fields in provider error answers.
		{Path: "security.provider_errors", Type: "*ProviderErrorPolicy", Owner: "SecurityConfig", Source: "internal/config/managed_key_cache.go", Shape: "object"},
		{Path: "security.provider_errors.credential_field_names", Type: "*[]string", Owner: "ProviderErrorPolicy", Source: "internal/config/provider_errors.go", Shape: "list", Terminal: true},
		// Topics: the model slots, the bounds, the schedules and the
		// finding thresholds.
		{Path: "topics", Type: "TopicsConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "topics.budget_usd_per_day", Type: "*float64", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.embedding_dimensions", Type: "int", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.embedding_model", Type: "string", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.findings", Type: "TopicsFindings", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "object"},
		{Path: "topics.findings.cache_prefix_tokens", Type: "int", Owner: "TopicsFindings", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.findings.channels", Type: "[]string", Owner: "TopicsFindings", Source: "internal/config/topics.go", Shape: "list", Terminal: true},
		{Path: "topics.findings.interval", Type: "string", Owner: "TopicsFindings", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.findings.large_tool_result_tokens", Type: "int", Owner: "TopicsFindings", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.findings.min_impact_usd", Type: "*float64", Owner: "TopicsFindings", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.findings.min_units", Type: "int", Owner: "TopicsFindings", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.findings.negative_share", Type: "float64", Owner: "TopicsFindings", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.findings.pass_rate_drop", Type: "float64", Owner: "TopicsFindings", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.findings.retry_loop_min", Type: "int", Owner: "TopicsFindings", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.findings.severity", Type: "string", Owner: "TopicsFindings", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.findings.spike_ratio", Type: "float64", Owner: "TopicsFindings", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.findings.tool_error_min", Type: "int", Owner: "TopicsFindings", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.findings.verbose_ratio", Type: "float64", Owner: "TopicsFindings", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.findings.window", Type: "string", Owner: "TopicsFindings", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.fit_max_summaries", Type: "int", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.label_split_min", Type: "*int", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.max_input_chars", Type: "int", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.max_maps_per_team", Type: "int", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.max_topics_per_facet", Type: "int", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.metric_topic_labels", Type: "int", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.min_topic_members", Type: "int", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.naming_model", Type: "string", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.readiness_idle", Type: "string", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.refit", Type: "TopicsRefit", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "object"},
		{Path: "topics.refit.min_summaries", Type: "int", Owner: "TopicsRefit", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.refit.schedule", Type: "string", Owner: "TopicsRefit", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.refit.window_days", Type: "int", Owner: "TopicsRefit", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.refresh_cooldown", Type: "string", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.retention_days", Type: "int", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.setup_backfill", Type: "*int", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.snapshot_max_new_summaries", Type: "*int", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.summary_model", Type: "string", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.worker", Type: "TopicsWorker", Owner: "TopicsConfig", Source: "internal/config/topics.go", Shape: "object"},
		{Path: "topics.worker.batch_size", Type: "int", Owner: "TopicsWorker", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.worker.concurrency", Type: "int", Owner: "TopicsWorker", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		{Path: "topics.worker.interval", Type: "string", Owner: "TopicsWorker", Source: "internal/config/topics.go", Shape: "scalar", Terminal: true},
		// Prompt revision on traffic.
		{Path: "prompt_tracking", Type: "PromptTrackingConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "prompt_tracking.declared_headers", Type: "*bool", Owner: "PromptTrackingConfig", Source: "internal/config/prompt_tracking.go", Shape: "scalar", Terminal: true},
		{Path: "prompt_tracking.render_token_ttl", Type: "string", Owner: "PromptTrackingConfig", Source: "internal/config/prompt_tracking.go", Shape: "scalar", Terminal: true},
		{Path: "prompts[].variable_roles", Type: "map[string]string", Owner: "PromptDefinition", Source: "internal/config/prompts.go", Shape: "map", Terminal: true},
		// Remote experiments.
		{Path: "evaluation.remote_experiments", Type: "EvaluationRemoteConfig", Owner: "EvaluationConfig", Source: "internal/config/evaluation_quality.go", Shape: "object"},
		{Path: "evaluation.remote_experiments.timeout_ms", Type: "int", Owner: "EvaluationRemoteConfig", Source: "internal/config/evaluation_remote.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.remote_experiments.max_timeout_ms", Type: "int", Owner: "EvaluationRemoteConfig", Source: "internal/config/evaluation_remote.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.remote_experiments.max_retries", Type: "int", Owner: "EvaluationRemoteConfig", Source: "internal/config/evaluation_remote.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.remote_experiments.max_concurrency", Type: "int", Owner: "EvaluationRemoteConfig", Source: "internal/config/evaluation_remote.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.remote_experiments.max_batch_items", Type: "int", Owner: "EvaluationRemoteConfig", Source: "internal/config/evaluation_remote.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.remote_experiments.callback_wait", Type: "string", Owner: "EvaluationRemoteConfig", Source: "internal/config/evaluation_remote.go", Shape: "scalar", Terminal: true},
		{Path: "evaluation.remote_experiments.allowed_private_cidrs", Type: "[]string", Owner: "EvaluationRemoteConfig", Source: "internal/config/evaluation_remote.go", Shape: "list", Terminal: true},
		{Path: "evaluation.remote_experiments.allow_loopback_http", Type: "bool", Owner: "EvaluationRemoteConfig", Source: "internal/config/evaluation_remote.go", Shape: "scalar", Terminal: true},
		// Judge guardrails and the teams a canary trusts.
		{Path: "models[].canary.auto_rollback.evaluation_teams", Type: "[]string", Owner: "CanaryAutoRollback", Source: "internal/config/canary.go", Shape: "list", Terminal: true},
		{Path: "guardrails[].provider.evaluator", Type: "string", Owner: "GuardrailProvider", Source: "internal/config/guardrails.go", Shape: "scalar", Terminal: true},
		{Path: "guardrails[].provider.max_input_chars", Type: "int", Owner: "GuardrailProvider", Source: "internal/config/guardrails.go", Shape: "scalar", Terminal: true},
		{Path: "guardrails[].provider.max_tokens", Type: "int", Owner: "GuardrailProvider", Source: "internal/config/guardrails.go", Shape: "scalar", Terminal: true},
		// OTLP ingest of application spans.
		{Path: "otlp_ingest", Type: "OTLPIngestConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "otlp_ingest.keep", Type: "string", Owner: "OTLPIngestConfig", Source: "internal/config/otlp_ingest.go", Shape: "scalar", Terminal: true},
		{Path: "otlp_ingest.max_concurrent_uploads", Type: "int", Owner: "OTLPIngestConfig", Source: "internal/config/otlp_ingest.go", Shape: "scalar", Terminal: true},
		{Path: "otlp_ingest.max_request_bytes", Type: "int", Owner: "OTLPIngestConfig", Source: "internal/config/otlp_ingest.go", Shape: "scalar", Terminal: true},
		{Path: "otlp_ingest.max_spans_per_request", Type: "int", Owner: "OTLPIngestConfig", Source: "internal/config/otlp_ingest.go", Shape: "scalar", Terminal: true},
		{Path: "otlp_ingest.max_traces_per_request", Type: "int", Owner: "OTLPIngestConfig", Source: "internal/config/otlp_ingest.go", Shape: "scalar", Terminal: true},
		// Provider-native batches.
		{Path: "provider_batches", Type: "ProviderBatchesConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "provider_batches.poll_seconds", Type: "int", Owner: "ProviderBatchesConfig", Source: "internal/config/provider_batches.go", Shape: "scalar", Terminal: true},
		{Path: "provider_batches.max_wait_hours", Type: "int", Owner: "ProviderBatchesConfig", Source: "internal/config/provider_batches.go", Shape: "scalar", Terminal: true},
		{Path: "provider_batches.on_failure", Type: "string", Owner: "ProviderBatchesConfig", Source: "internal/config/provider_batches.go", Shape: "scalar", Terminal: true},
		{Path: "models[].batch", Type: "string", Owner: "Model", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].batch", Type: "*ProviderBatchStorage", Owner: "Provider", Source: "internal/config/config.go", Shape: "object"},
		{Path: "providers[].batch.input_uri", Type: "string", Owner: "ProviderBatchStorage", Source: "internal/config/provider_batches.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].batch.output_uri", Type: "string", Owner: "ProviderBatchStorage", Source: "internal/config/provider_batches.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].batch.role_arn", Type: "string", Owner: "ProviderBatchStorage", Source: "internal/config/provider_batches.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].batch.storage_url", Type: "string", Owner: "ProviderBatchStorage", Source: "internal/config/provider_batches.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].batch.control_url", Type: "string", Owner: "ProviderBatchStorage", Source: "internal/config/provider_batches.go", Shape: "scalar", Terminal: true},
		// Per-attempt timeout of an alias.
		{Path: "models[].attempt_timeout", Type: "string", Owner: "Model", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		// Drop presets and the thinking mode of a Claude target.
		{Path: "models[].targets[].drop_presets", Type: "[]string", Owner: "Target", Source: "internal/config/config.go", Shape: "list", Terminal: true},
		{Path: "models[].targets[].thinking_mode", Type: "string", Owner: "Target", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		// The output limit a reservation may hold.
		{Path: "quotas.settings.max_output_tokens", Type: "int64", Owner: "QuotaSettings", Source: "internal/config/quota_settings.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.rates[].max_output_tokens", Type: "int64", Owner: "QuotaRate", Source: "internal/config/quota.go", Shape: "scalar", Terminal: true},
		// Bounded lock waits of the schema steps and static Vertex AI labels.
		{Path: "storage.database.migration_lock_timeout", Type: "string", Owner: "DatabaseConfig", Source: "internal/config/storage.go", Shape: "scalar", Terminal: true},
		{Path: "storage.database.migration_lock_attempts", Type: "int", Owner: "DatabaseConfig", Source: "internal/config/storage.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].request_labels", Type: "map[string]string", Owner: "Provider", Source: "internal/config/config.go", Shape: "map", Terminal: true},
		{Path: "request_ceilings", Type: "[]RequestCeiling", Owner: "Config", Source: "internal/config/config.go", Shape: "list"},
		{Path: "request_ceilings[].organization", Type: "string", Owner: "RequestCeiling", Source: "internal/config/request_ceilings.go", Shape: "scalar", Terminal: true},
		{Path: "request_ceilings[].team", Type: "string", Owner: "RequestCeiling", Source: "internal/config/request_ceilings.go", Shape: "scalar", Terminal: true},
		{Path: "request_ceilings[].key", Type: "string", Owner: "RequestCeiling", Source: "internal/config/request_ceilings.go", Shape: "scalar", Terminal: true},
		{Path: "request_ceilings[].end_user", Type: "string", Owner: "RequestCeiling", Source: "internal/config/request_ceilings.go", Shape: "scalar", Terminal: true},
		{Path: "request_ceilings[].max_output_tokens", Type: "int", Owner: "RequestCeiling", Source: "internal/config/request_ceilings.go", Shape: "scalar", Terminal: true},
		{Path: "request_ceilings[].reasoning_effort", Type: "string", Owner: "RequestCeiling", Source: "internal/config/request_ceilings.go", Shape: "scalar", Terminal: true},
		{Path: "request_ceilings[].default_model", Type: "string", Owner: "RequestCeiling", Source: "internal/config/request_ceilings.go", Shape: "scalar", Terminal: true},
		// M7 ai's default and allowed models.
		{Path: "ask_ai", Type: "AskAISettings", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "ask_ai.model", Type: "string", Owner: "AskAISettings", Source: "internal/config/ask_ai.go", Shape: "scalar", Terminal: true},
		{Path: "ask_ai.models", Type: "[]string", Owner: "AskAISettings", Source: "internal/config/ask_ai.go", Shape: "list", Terminal: true},
		// X16 Vertex AI Priority PayGo per connection.
		{Path: "providers[].priority_paygo", Type: "string", Owner: "Provider", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		// Settle-on-disconnect overrides per alias and per key.
		{Path: "models[].stream_settle_on_disconnect", Type: "string", Owner: "Model", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "keys[].stream_settle_on_disconnect", Type: "string", Owner: "Key", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "keys[].cache_only", Type: "bool", Owner: "Key", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		{Path: "keys[].cache_group", Type: "string", Owner: "Key", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		// Conversion rates of prices published in another currency.
		{Path: "fx.price_rates", Type: "map[string]string", Owner: "FXConfig", Source: "internal/config/fx.go", Shape: "map", Terminal: true},
		// Watsonx.ai project and the OAuth client of SAP AI Core.
		{Path: "providers[].auth.project", Type: "string", Owner: "ProviderAuth", Source: "internal/config/provider_auth.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].auth.token_url", Type: "string", Owner: "ProviderAuth", Source: "internal/config/provider_auth.go", Shape: "scalar", Terminal: true},
		{Path: "providers[].auth.client_id", Type: "string", Owner: "ProviderAuth", Source: "internal/config/provider_auth.go", Shape: "scalar", Terminal: true},
		// Budget fallbacks on a quota policy.
		{Path: "quotas.policies[].budget_fallbacks", Type: "[]QuotaBudgetFallback", Owner: "QuotaPolicy", Source: "internal/config/quota.go", Shape: "list"},
		{Path: "quotas.policies[].budget_fallbacks[].at_percent", Type: "int", Owner: "QuotaBudgetFallback", Source: "internal/config/quota_budget_fallbacks.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.policies[].budget_fallbacks[].model", Type: "string", Owner: "QuotaBudgetFallback", Source: "internal/config/quota_budget_fallbacks.go", Shape: "scalar", Terminal: true},
		{Path: "quotas.policies[].budget_fallbacks[].from", Type: "[]string", Owner: "QuotaBudgetFallback", Source: "internal/config/quota_budget_fallbacks.go", Shape: "list", Terminal: true},
		// Budgets per AI coding tool: the clients a quota policy counts.
		{Path: "quotas.policies[].clients", Type: "[]string", Owner: "QuotaPolicy", Source: "internal/config/quota.go", Shape: "list", Terminal: true},
		// Response models a target may answer with.
		{Path: "models[].targets[].response_models", Type: "[]string", Owner: "Target", Source: "internal/config/config.go", Shape: "list", Terminal: true},
		// Redaction of stored content.
		{Path: "content_capture.redaction", Type: "ContentRedactionService", Owner: "ContentCaptureConfig", Source: "internal/config/content_capture.go", Shape: "object"},
		{Path: "content_capture.redaction.url", Type: "string", Owner: "ContentRedactionService", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.redaction.timeout_ms", Type: "int", Owner: "ContentRedactionService", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.redaction.threshold", Type: "float64", Owner: "ContentRedactionService", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.redaction.language", Type: "string", Owner: "ContentRedactionService", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.policies[].redaction", Type: "ContentRedaction", Owner: "ContentCapturePolicy", Source: "internal/config/content_capture.go", Shape: "object"},
		{Path: "content_capture.policies[].redaction.level", Type: "string", Owner: "ContentRedaction", Source: "internal/config/content_capture.go", Shape: "scalar", Terminal: true},
		{Path: "content_capture.policies[].redaction.entities", Type: "[]string", Owner: "ContentRedaction", Source: "internal/config/content_capture.go", Shape: "list", Terminal: true},
		{Path: "content_capture.policies[].redaction.allow", Type: "[]string", Owner: "ContentRedaction", Source: "internal/config/content_capture.go", Shape: "list", Terminal: true},
		// The variable of the one-use setup token.
		{Path: "admin.setup_token_env", Type: "string", Owner: "Admin", Source: "internal/config/config.go", Shape: "scalar", Terminal: true},
		// The protocol an agent speaks (A2A or AG-UI).
		{Path: "agents[].protocol", Type: "string", Owner: "Agent", Source: "internal/config/agents.go", Shape: "scalar", Terminal: true},
		// Management MCP: the admin API as the gateway's own MCP tools.
		{Path: "management_mcp", Type: "ManagementMCPConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "management_mcp.tools", Type: "[]string", Owner: "ManagementMCPConfig", Source: "internal/config/management_mcp.go", Shape: "list", Terminal: true},
		{Path: "management_mcp.writes", Type: "string", Owner: "ManagementMCPConfig", Source: "internal/config/management_mcp.go", Shape: "scalar", Terminal: true},
		{Path: "management_mcp.max_result_bytes", Type: "int", Owner: "ManagementMCPConfig", Source: "internal/config/management_mcp.go", Shape: "scalar", Terminal: true},
		{Path: "management_mcp.calls_per_minute", Type: "int", Owner: "ManagementMCPConfig", Source: "internal/config/management_mcp.go", Shape: "scalar", Terminal: true},
		{Path: "management_mcp.proposal_ttl_seconds", Type: "int", Owner: "ManagementMCPConfig", Source: "internal/config/management_mcp.go", Shape: "scalar", Terminal: true},
		// Artifacts: pages agents publish over MCP.
		{Path: "artifacts", Type: "ArtifactsConfig", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "artifacts.public_links", Type: "bool", Owner: "ArtifactsConfig", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.max_content_bytes", Type: "int", Owner: "ArtifactsConfig", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.max_title_chars", Type: "int", Owner: "ArtifactsConfig", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.max_per_user", Type: "int", Owner: "ArtifactsConfig", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.max_invites", Type: "*int", Owner: "ArtifactsConfig", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.max_audience", Type: "string", Owner: "ArtifactsConfig", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.audience_caps", Type: "ArtifactAudienceCaps", Owner: "ArtifactsConfig", Source: "internal/config/artifacts.go", Shape: "object"},
		{Path: "artifacts.audience_caps.organizations", Type: "map[string]string", Owner: "ArtifactAudienceCaps", Source: "internal/config/artifacts.go", Shape: "map", Terminal: true},
		{Path: "artifacts.audience_caps.teams", Type: "map[string]string", Owner: "ArtifactAudienceCaps", Source: "internal/config/artifacts.go", Shape: "map", Terminal: true},
		{Path: "artifacts.calls_per_minute", Type: "int", Owner: "ArtifactsConfig", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.public_views_per_minute", Type: "int", Owner: "ArtifactsConfig", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.max_concurrent_large_publishes", Type: "int", Owner: "ArtifactsConfig", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.max_large_publishes_per_key", Type: "int", Owner: "ArtifactsConfig", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.storage", Type: "ArtifactStorage", Owner: "ArtifactsConfig", Source: "internal/config/artifacts.go", Shape: "object"},
		{Path: "artifacts.storage.location", Type: "string", Owner: "ArtifactStorage", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.storage.object_store", Type: "ArtifactObjectStore", Owner: "ArtifactStorage", Source: "internal/config/artifacts.go", Shape: "object"},
		{Path: "artifacts.storage.object_store.engine", Type: "string", Owner: "ArtifactObjectStore", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.storage.object_store.bucket", Type: "string", Owner: "ArtifactObjectStore", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.storage.object_store.region", Type: "string", Owner: "ArtifactObjectStore", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.storage.object_store.prefix", Type: "string", Owner: "ArtifactObjectStore", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.storage.object_store.credential", Type: "string", Owner: "ArtifactObjectStore", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.storage.object_store.profile", Type: "string", Owner: "ArtifactObjectStore", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.storage.object_store.account_url", Type: "string", Owner: "ArtifactObjectStore", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.storage.object_store.container", Type: "string", Owner: "ArtifactObjectStore", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.storage.object_store.endpoint", Type: "string", Owner: "ArtifactObjectStore", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		{Path: "artifacts.storage.object_store.allow_insecure_http", Type: "bool", Owner: "ArtifactObjectStore", Source: "internal/config/artifacts.go", Shape: "scalar", Terminal: true},
		// Boot declarations for signed event webhook delivery.
		{Path: "event_webhooks", Type: "EventWebhookSettings", Owner: "Config", Source: "internal/config/config.go", Shape: "object"},
		{Path: "event_webhooks.endpoints", Type: "[]EventWebhookDeclaration", Owner: "EventWebhookSettings", Source: "internal/config/event_webhooks.go", Shape: "list"},
		{Path: "event_webhooks.endpoints[].id", Type: "string", Owner: "EventWebhookDeclaration", Source: "internal/config/event_webhooks.go", Shape: "scalar", Terminal: true},
		{Path: "event_webhooks.endpoints[].version", Type: "int64", Owner: "EventWebhookDeclaration", Source: "internal/config/event_webhooks.go", Shape: "scalar", Terminal: true},
		{Path: "event_webhooks.endpoints[].delete", Type: "bool", Owner: "EventWebhookDeclaration", Source: "internal/config/event_webhooks.go", Shape: "scalar", Terminal: true},
		{Path: "event_webhooks.endpoints[].url", Type: "string", Owner: "EventWebhookDeclaration", Source: "internal/config/event_webhooks.go", Shape: "scalar", Terminal: true},
		{Path: "event_webhooks.endpoints[].events", Type: "[]string", Owner: "EventWebhookDeclaration", Source: "internal/config/event_webhooks.go", Shape: "list", Terminal: true},
		{Path: "event_webhooks.endpoints[].enabled", Type: "*bool", Owner: "EventWebhookDeclaration", Source: "internal/config/event_webhooks.go", Shape: "scalar", Terminal: true},
		{Path: "event_webhooks.endpoints[].signing_secret_env", Type: "string", Owner: "EventWebhookDeclaration", Source: "internal/config/event_webhooks.go", Shape: "scalar", Terminal: true},
	}
	deltaPaths := map[string]bool{}
	for _, f := range delta {
		deltaPaths[f.Path] = true
	}
	historical, added := []configurationContractField{}, []configurationContractField{}
	for _, f := range current {
		if deltaPaths[f.Path] {
			added = append(added, f)
		} else {
			historical = append(historical, f)
		}
	}
	if err = compareConfigurationContract(delta, added); err != nil {
		t.Fatal("registered policy/publication schema delta changed", err)
	}
	if err = compareConfigurationContract(baseline.Fields, historical); err != nil {
		t.Fatal(err)
	}
	groups := map[string]int{}
	roots := map[string]bool{}
	terminal := map[string]bool{}
	containers := 0
	for _, r := range baseline.Fields {
		if r.Group == "" || r.Treatment == "" {
			t.Fatal("inventory path lacks registered disposition")
		}
		groups[r.Group]++
		root := strings.Split(strings.Split(strings.Split(r.Path, ".")[0], "[]")[0], "{}")[0]
		roots[root] = true
		if r.Terminal {
			terminal[r.Path] = true
		} else {
			containers++
		}
	}
	expected := map[string]int{"server-lifecycle": 5, "network-connections": 9, "network-storage": 3, "storage": 9, "admission-runtime": 11, "stream-clocks-resilience": 25, "cache": 28, "observability-limits": 84, "bootstrap-trust-providers": 74, "routing-guardrails-finance": 150, "entity-schemas-presentation": 121, "registry-closure": 1}
	if len(current) != len(baseline.Fields)+len(delta) || len(roots) != 43 || len(terminal) != 439 || containers != 81 || !reflect.DeepEqual(groups, expected) {
		t.Fatal("finite registered inventory partition changed")
	}
	b, err := json.Marshal(ParameterDefinitionsV11())
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Version    int `json:"version"`
		Parameters []struct {
			Key string `json:"key"`
		} `json:"parameters"`
	}
	if json.Unmarshal(b, &catalog) != nil || catalog.Version != 11 || len(catalog.Parameters) != 100 {
		t.Fatal("consumed catalog count changed")
	}
	seen := map[string]bool{}
	for _, d := range catalog.Parameters {
		if !terminal[d.Key] || seen[d.Key] {
			t.Fatal("public definition has no unique frozen terminal")
		}
		seen[d.Key] = true
	}
	if len(terminal)-len(seen) != 339 {
		t.Fatal("domain schema partition changed")
	}
}
func TestConfigurationInventoryRejectsTopologyDrift(t *testing.T) {
	want := []configurationContractField{{Path: "field", Type: "string", Owner: "Config", Source: "source.go", Shape: "scalar", Terminal: true}}
	for _, mutate := range []func([]configurationContractField) []configurationContractField{
		func(r []configurationContractField) []configurationContractField { return nil },
		func(r []configurationContractField) []configurationContractField { return append(r, r[0]) },
		func(r []configurationContractField) []configurationContractField {
			r[0].Path = "PRIVATE_CANARY"
			return r
		},
		func(r []configurationContractField) []configurationContractField { r[0].Type = "int"; return r },
		func(r []configurationContractField) []configurationContractField { r[0].Owner = "Other"; return r },
		func(r []configurationContractField) []configurationContractField { r[0].Source = "other.go"; return r },
		func(r []configurationContractField) []configurationContractField { r[0].Shape = "map"; return r },
		func(r []configurationContractField) []configurationContractField { r[0].Terminal = false; return r },
	} {
		got := mutate(append([]configurationContractField{}, want...))
		err := compareConfigurationContract(want, got)
		if err == nil || strings.Contains(err.Error(), "PRIVATE_CANARY") {
			t.Fatal("drift accepted or error disclosed source value")
		}
	}
	if compareConfigurationContract(append(want, want[0]), append(want, want[0])) == nil {
		t.Fatal("duplicate baseline accepted")
	}
	if compareConfigurationContract(want, append([]configurationContractField{}, want...)) != nil {
		t.Fatal("unchanged topology rejected")
	}
}
func TestConfigurationInventoryExtractorUsesOnlyReachableTaggedFields(t *testing.T) {
	dir := t.TempDir()
	source := "package fixture\ntype Config struct { Pointer *Child `yaml:\"pointer\"`; List []Child `yaml:\"list\"`; Map map[string]Child `yaml:\"map\"`; Ignored string `yaml:\"-\"`; Untagged string; hidden string `yaml:\"hidden\"` }\ntype Child struct { Value string `yaml:\"value,omitempty\"` }\ntype Unreachable struct { Private string `yaml:\"PRIVATE_CANARY\"` }\n"
	path := filepath.Join(dir, "schema.go")
	if os.WriteFile(path, []byte(source), 0600) != nil {
		t.Fatal("fixture write failed")
	}
	rows, err := extractConfigurationContract(dir, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{}
	for _, r := range rows {
		paths = append(paths, r.Path)
	}
	if !reflect.DeepEqual(paths, []string{"list", "list[].value", "map", "map{}.value", "pointer", "pointer.value"}) {
		t.Fatal("extractor changed reachable tag grammar")
	}
	// Source cycles fail in bounded, value-free fashion rather than recursing.
	if os.WriteFile(path, []byte("package fixture\ntype Config struct { Child *Config `yaml:\"PRIVATE_CANARY\"` }"), 0600) != nil {
		t.Fatal("fixture write failed")
	}
	_, err = extractConfigurationContract(dir, "fixture")
	if err == nil || strings.Contains(err.Error(), "PRIVATE_CANARY") {
		t.Fatal("cycle accepted or source value disclosed")
	}
}

func TestConfigurationInventoryTraversesNamedOIDCInlineTrust(t *testing.T) {
	dir := t.TempDir()
	source := "package fixture\ntype Config struct { Providers []Provider `yaml:\"providers\"` }\ntype Provider struct { ID string `yaml:\"id\"`; Trust `yaml:\",inline\"` }\ntype Trust struct { Issuer string `yaml:\"issuer_url\"`; SecretRef string `yaml:\"client_secret_env\"` }\n"
	if e := os.WriteFile(filepath.Join(dir, "schema.go"), []byte(source), 0600); e != nil {
		t.Fatal(e)
	}
	rows, e := extractConfigurationContract(dir, "fixture")
	if e != nil {
		t.Fatal(e)
	}
	paths := []string{}
	for _, r := range rows {
		paths = append(paths, r.Path)
	}
	if !reflect.DeepEqual(paths, []string{"providers", "providers[].client_secret_env", "providers[].id", "providers[].issuer_url"}) {
		t.Fatal("inline trust missing from finite reachable inventory", paths)
	}
}
