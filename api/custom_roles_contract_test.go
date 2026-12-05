package api_test

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"reflect"
	"sort"
	"testing"
)

func TestCustomRoleContractCatalogAndBindingWireStayCanonical(t *testing.T) {
	spec := keyLifecycleContract(t)
	schemas := spec["components"].(map[string]any)["schemas"].(map[string]any)
	permission := schemas["CustomRolePermission"].(map[string]any)
	got := []string{}
	for _, v := range permission["enum"].([]any) {
		got = append(got, v.(string))
	}
	want := []string{}
	for _, row := range config.CustomRolePermissionCatalog() {
		want = append(want, row.ID)
	}
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatal("API advertises different role permissions from authoritative compiler")
	}
	raw, _ := json.Marshal(identityrepo.CustomRoleBindingView{})
	var wire map[string]any
	_ = json.Unmarshal(raw, &wire)
	binding := schemas["CustomRoleBindingView"].(map[string]any)
	props := binding["properties"].(map[string]any)
	if binding["additionalProperties"] != false || len(props) != len(wire) {
		t.Fatal("binding response is not a closed producer projection")
	}
	for field := range wire {
		if props[field] == nil {
			t.Fatal("producer field missing from canonical API", field)
		}
	}
	if _, present := wire["role_id"]; !present || props["custom_role_id"] != nil {
		t.Fatal("API binding does not use the YAML name role_id")
	}
	for _, name := range []string{"CustomRoleWrite", "CustomRoleVersionWrite", "CustomRoleBindingWrite", "CustomRoleBindingRevert"} {
		body := schemas[name].(map[string]any)
		if body["additionalProperties"] != false {
			t.Fatal("writer admits unreviewed members", name)
		}
		required := map[string]bool{}
		for _, field := range body["required"].([]any) {
			required[field.(string)] = true
		}
		if !required["version"] || !required["expected_base_fingerprint"] {
			t.Fatal("writer lost version/base guards", name)
		}
		if (name == "CustomRoleBindingWrite" || name == "CustomRoleBindingRevert") && !required["user_version"] {
			t.Fatal("binding writer lost user CAS", name)
		}
	}
}
