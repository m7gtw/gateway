package sso

import (
	"strings"
	"testing"

	"github.com/russellhaering/gosaml2/types"
)

// Only the configured names are read; values of one Name merge (Keycloak
// sends one Attribute per role); anything unusable counts as absent.
func TestSAMLJITClaimsReadOnlyTheConfiguredNames(t *testing.T) {
	attribute := func(name string, values ...string) types.Attribute {
		a := types.Attribute{Name: name}
		for _, v := range values {
			a.Values = append(a.Values, types.AttributeValue{Value: " " + v + " "})
		}
		return a
	}
	statement := func(attributes ...types.Attribute) *types.AttributeStatement {
		return &types.AttributeStatement{Attributes: attributes}
	}
	email, groups := samlJITClaims(statement(attribute("Role", "a"), attribute("groups", "g1"), attribute("groups", "g2"), attribute("email", "ana@example.com")), "email", "groups", "")
	if email != "ana@example.com" || strings.Join(groups, ",") != "g1,g2" {
		t.Fatal(email, groups)
	}
	if email, groups := samlJITClaims(nil, "email", "groups", ""); email != "" || groups != nil {
		t.Fatal("no statement", email, groups)
	}
	many := make([]string, 129)
	for i := range many {
		many[i] = "g"
	}
	for name, c := range map[string]struct {
		statement   *types.AttributeStatement
		email       string
		groupsEmpty bool
	}{
		"two e-mails":        {statement(attribute("email", "a@example.com", "b@example.com")), "", true},
		"long e-mail":        {statement(attribute("email", strings.Repeat("a", 321))), "", true},
		"too many groups":    {statement(attribute("email", "ana@example.com"), attribute("groups", many...)), "ana@example.com", true},
		"control in a group": {statement(attribute("groups", "a\nb"), attribute("groups", "a\x00b")), "", true},
		"unverified e-mail":  {statement(attribute("email", "ana@example.com"), attribute("email_verified", "false")), "", true},
	} {
		verified := ""
		if name == "unverified e-mail" {
			verified = "email_verified"
		}
		email, groups := samlJITClaims(c.statement, "email", "groups", verified)
		if email != c.email || (len(groups) == 0) != c.groupsEmpty {
			t.Fatal(name, email, groups)
		}
	}
	if email, _ := samlJITClaims(statement(attribute("email", "ana@example.com"), attribute("email_verified", "true")), "email", "groups", "email_verified"); email != "ana@example.com" {
		t.Fatal("verified e-mail refused")
	}
}
