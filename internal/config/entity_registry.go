package config

import "slices"

// Entity constraints describe required fields when their enclosing entity is
// present. They neither create identities nor grant permissions or content.
type entityEnumID uint8

const (
	keyKindEntity entityEnumID = iota
	ownerKindEntity
	mcpTransportEntity
	promptProfileEntity
)

type entityEnumPolicy struct {
	key, group string
	values     []string
}

var entityEnums = [...]entityEnumPolicy{
	{"keys[].kind", "identity", []string{"virtual", "service_account"}},
	{"keys[].owner.kind", "identity", []string{OwnerKindUser, OwnerKindWorkload}},
	{"mcp_servers[].transport", "mcp", []string{"streamable_http"}},
	{"prompts[].schema_profile", "prompts", []string{PromptSchemaProfile, PromptJSONSchemaProfile}},
}

func validEntityEnum(id entityEnumID, value string) bool {
	return slices.Contains(entityEnums[id].values, value)
}
func ValidKeyKind(value string) bool      { return validEntityEnum(keyKindEntity, value) }
func ValidOwnerKind(value string) bool    { return validEntityEnum(ownerKindEntity, value) }
func ValidMCPTransport(value string) bool { return validEntityEnum(mcpTransportEntity, value) }
func ParameterDefinitionsV11() ParameterCatalogV2 {
	out := ParameterDefinitionsV10()
	out.Version = 11
	for _, p := range entityEnums {
		if p.key == "prompts[].schema_profile" {
			p.values = []string{PromptSchemaProfile}
		}
		out.Parameters = append(out.Parameters, schemaEnumDefinition{Key: p.key, Group: p.group, Kind: "schema_enum", Default: nil, Values: append([]string{}, p.values...), Presence: "required", Sources: []string{"yaml", "console"}, RestartRequired: false, YAMLRequiresRestart: true})
	}
	return out
}

// V12 expands only the prompt profile enum. Published V11 metadata is immutable.
func ParameterDefinitionsV12() ParameterCatalogV2 {
	out := ParameterDefinitionsV11()
	out.Version = 12
	for i, value := range out.Parameters {
		if d, ok := value.(schemaEnumDefinition); ok && d.Key == "prompts[].schema_profile" {
			d.Values = append([]string{}, entityEnums[promptProfileEntity].values...)
			out.Parameters[i] = d
		}
	}
	return out
}
