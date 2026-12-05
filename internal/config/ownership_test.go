package config

import (
	"strings"
	"testing"
)

func TestIdentityOwnershipOptInAndDependencies(t *testing.T) {
	c := extensionConfig(t)
	if c.Features["identity_ownership"] || !KnownFeature("identity_ownership") || !RuntimeMutableFeature("identity_ownership") {
		t.Fatal("ownership must be registered, runtime mutable and disabled by default")
	}
	c.Features["identity_ownership"] = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, dep := range []string{"identity_management", "console_users"} {
		d := extensionConfig(t)
		d.Features["identity_ownership"] = true
		d.Features[dep] = false
		if err := d.ValidateOwnership(); err == nil {
			t.Fatalf("ownership without %s accepted", dep)
		}
	}
}

func TestDeclaredWorkloadsAndKeyOwners(t *testing.T) {
	user := "usr_" + strings.Repeat("a", 32)
	valid := func() *Config {
		c := extensionConfig(t)
		c.Workloads = []Workload{{ID: "billing-agent", Team: c.Keys[0].Team, Name: "Billing agent", Responsible: user}}
		if c.Keys[0].Team == "" {
			c.Keys[0].Team = "team_cfg"
			c.Workloads[0].Team = "team_cfg"
		}
		c.Keys[0].Owner = &KeyOwner{Kind: OwnerKindWorkload, ID: "billing-agent"}
		return c
	}
	if err := valid().Validate(); err != nil {
		t.Fatal(err)
	}
	// Latent configuration is validated even with the flag off.
	cases := map[string]func(*Config){
		"reserved console prefix": func(c *Config) {
			c.Workloads[0].ID = "wl_" + strings.Repeat("a", 24)
			c.Keys[0].Owner.ID = c.Workloads[0].ID
		},
		"duplicate workload":      func(c *Config) { c.Workloads = append(c.Workloads, c.Workloads[0]) },
		"invalid team":            func(c *Config) { c.Workloads[0].Team = "Bad Team" },
		"untrimmed name":          func(c *Config) { c.Workloads[0].Name = " Billing" },
		"control character":       func(c *Config) { c.Workloads[0].Description = "a\x00b" },
		"responsible not user ID": func(c *Config) { c.Workloads[0].Responsible = "alice@example.com" },
		"cross-team owner":        func(c *Config) { c.Workloads[0].Team = "team_other" },
		"unknown workload owner":  func(c *Config) { c.Keys[0].Owner.ID = "missing" },
		"console workload in YAML": func(c *Config) {
			c.Keys[0].Owner.ID = "wl_" + strings.Repeat("b", 24)
		},
		"unknown kind":      func(c *Config) { c.Keys[0].Owner.Kind = "team" },
		"user owner bad ID": func(c *Config) { c.Keys[0].Owner = &KeyOwner{Kind: OwnerKindUser, ID: "alice"} },
		"user owner no team": func(c *Config) {
			c.Keys[0].Owner = &KeyOwner{Kind: OwnerKindUser, ID: user}
			c.Keys[0].Team = ""
			c.Workloads = nil
		},
		"too many workloads": func(c *Config) { c.Workloads = make([]Workload, MaxWorkloads+1) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c := valid()
			mutate(c)
			if c.Validate() == nil {
				t.Fatal("invalid ownership accepted")
			}
		})
	}
	c := valid()
	c.Keys[0].Owner = &KeyOwner{Kind: OwnerKindUser, ID: user}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if refs := c.DeclaredUserReferences(); len(refs) != 1 || refs[0] != user {
		t.Fatal("deduplicated user references", refs)
	}
}

func TestKeyOwnerCloneIsDeep(t *testing.T) {
	o := &KeyOwner{Kind: OwnerKindWorkload, ID: "billing"}
	clone := CloneKeyOwner(o)
	clone.ID = "changed"
	if o.ID != "billing" || CloneKeyOwner(nil) != nil {
		t.Fatal("clone aliases the declared owner")
	}
}

func TestEntityOptionalOwnerBlockNeverInventsARequiredKind(t *testing.T) {
	if ValidateOwnerShape(nil) != nil {
		t.Fatal("nil owner denied")
	}
	for _, kind := range []string{"", "team", "user", "workload"} {
		id := "usr_" + strings.Repeat("a", 32)
		if kind == "workload" {
			id = "wl_" + strings.Repeat("a", 24)
		}
		if (ValidateOwnerShape(&KeyOwner{Kind: kind, ID: id}) == nil) != (kind == "user" || kind == "workload") {
			t.Fatal("owner kind", kind)
		}
	}
}
