package config

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

func TestEntityV11RequiredNullChoicesAndOwnership(t *testing.T) {
	prior, _ := json.Marshal(ParameterDefinitionsV10())
	if fmt.Sprintf("%x", sha256.Sum256(prior)) != "bad7f3d0761fb3430996224c7acc136db2f7899f3dddee165dc55877a4cdf346" {
		t.Fatal("V10 bytes changed")
	}
	c := ParameterDefinitionsV11()
	if c.Version != 11 || len(c.Parameters) != 100 {
		t.Fatal("V11 size")
	}
	if !reflect.DeepEqual(c.Parameters[:96], ParameterDefinitionsV10().Parameters) {
		t.Fatal("legacy prefix changed")
	}
	want := [][]string{{"virtual", "service_account"}, {"user", "workload"}, {"streamable_http"}, {"flat_strings_v1"}}
	for i, key := range []string{"keys[].kind", "keys[].owner.kind", "mcp_servers[].transport", "prompts[].schema_profile"} {
		d := c.Parameters[96+i].(schemaEnumDefinition)
		if d.Key != key || d.Default != nil || d.Presence != "required" || !reflect.DeepEqual(d.Values, want[i]) || !reflect.DeepEqual(d.Sources, []string{"yaml", "console"}) || d.RestartRequired || !d.YAMLRequiresRestart {
			t.Fatal("entity literals", i)
		}
		d.Values[0] = "changed"
		d.Sources[0] = "changed"
		if ParameterDefinitionsV11().Parameters[96+i].(schemaEnumDefinition).Values[0] != want[i][0] {
			t.Fatal("shared metadata ownership")
		}
	}
	for _, bad := range []string{"", "unknown", "VIRTUAL", "*"} {
		if ValidKeyKind(bad) || ValidOwnerKind(bad) || ValidMCPTransport(bad) {
			t.Fatal("invented entity choice")
		}
	}
	if a := testing.AllocsPerRun(100, func() { ValidKeyKind("virtual"); ValidOwnerKind("user"); ValidMCPTransport("streamable_http") }); a != 0 {
		t.Fatal("descriptor built on validation path", a)
	}
}
