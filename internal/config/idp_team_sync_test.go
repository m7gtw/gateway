package config

import "testing"

func TestIdPTeamSyncValidation(t *testing.T) {
	ok := IdPTeamSync{Mappings: []IdPTeamMapping{{Group: "cn=eng,ou=groups", Team: "team_eng"}, {Group: "00000000-0000-0000-0000-000000000001", Team: "team_eng"}}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if e := ok.Effective(); e.Source != "login" || e.OIDCGroupsClaim != "groups" || e.SAMLGroupsAttribute != "groups" {
		t.Fatal("defaults", e)
	}
	for name, bad := range map[string]IdPTeamSync{
		"source":          {Source: "both"},
		"reserved claim":  {OIDCGroupsClaim: "email"},
		"empty group":     {Mappings: []IdPTeamMapping{{Group: "", Team: "team_eng"}}},
		"control in name": {Mappings: []IdPTeamMapping{{Group: "a\nb", Team: "team_eng"}}},
		"bad team":        {Mappings: []IdPTeamMapping{{Group: "g", Team: "team eng"}}},
		"duplicate":       {Mappings: []IdPTeamMapping{{Group: "g", Team: "t"}, {Group: "g", Team: "t"}}},
	} {
		if err := bad.Validate(); err == nil {
			t.Fatal(name, "accepted")
		}
	}
	c := &Config{Features: map[string]bool{"idp_team_sync": true, "console_users": true, "team_management": true, "team_scoped_console": true}}
	if err := c.validateIdPTeamSync(); err == nil {
		t.Fatal("a sync without an IdP source")
	}
	c.Features["oidc_login"] = true
	if err := c.validateIdPTeamSync(); err == nil {
		t.Fatal("PostgreSQL is required")
	}
}
