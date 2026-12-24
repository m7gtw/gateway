package config

import "testing"

func TestQuotaContractReviewFlagsDefaultOnAndAreBootFenced(t *testing.T) {
	for _, flag := range []string{"budget_limits", "tpm_limits", "quota_management"} {
		t.Run(flag, func(t *testing.T) {
			c := extensionConfig(t)
			if !editionDefault(flag) || !KnownFeature(flag) {
				t.Fatal("quota feature must be registered and default on")
			}
			if RuntimeMutableFeature(flag) != (flag == "quota_management") {
				t.Fatal("enforcement requires rollout; management may be runtime")
			}
			c.Features[flag] = true
			c.Features["durable_usage"] = true
			if err := c.Validate(); err != nil {
				t.Fatalf("positive quota config: %v", err)
			}
			if flag != "quota_management" {
				c.Features["durable_usage"] = false
				if err := c.Validate(); err == nil {
					t.Fatal("quota enforcement accepted without durable usage")
				}
				c.Features["durable_usage"] = true
			} else {
				c.Features["ui"] = false
				if err := c.Validate(); err == nil {
					t.Fatal("quota management accepted without console")
				}
				c.Features["ui"] = true
			}
			t.Setenv(c.Storage.DatabaseURLEnv, "")
			if err := c.Validate(); err == nil {
				t.Fatal("quota feature accepted an unset PostgreSQL secret")
			}
			c.Storage.DatabaseURLEnv = ""
			if err := c.Validate(); err == nil {
				t.Fatal("quota feature accepted without PostgreSQL")
			}
		})
	}
}
