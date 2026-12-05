package config

import (
	"testing"
)

func TestOIDCLogoutRequiresBootIdentityStorageAndFreshEpoch(t *testing.T) {
	t.Setenv("OIDC_LOGOUT_TEST_DB", "postgres://synthetic-unused-database")
	c := &Config{Features: map[string]bool{"oidc_login": true, "oidc_backchannel_logout": true, "ui": true, "console_users": true}, Storage: Storage{DatabaseURLEnv: "OIDC_LOGOUT_TEST_DB"}, Admin: Admin{OIDC: &OIDC{SessionEpoch: "rollout-v1"}}}
	if e := c.ValidateOIDCLogout(); e != nil {
		t.Fatal(e)
	}
	if RuntimeMutableFeature("oidc_backchannel_logout") {
		t.Fatal("logout flag must require rollout")
	}
	for _, flag := range []string{"oidc_login", "ui", "console_users"} {
		c.Features[flag] = false
		if e := c.ValidateOIDCLogout(); e == nil {
			t.Fatal("missing dependency accepted", flag)
		}
		c.Features[flag] = true
	}
	for _, epoch := range []string{"", "unsafe epoch", "x\r\n"} {
		c.Admin.OIDC.SessionEpoch = epoch
		if e := c.ValidateOIDCLogout(); e == nil {
			t.Fatal("invalid epoch accepted")
		}
	}
	c.Admin.OIDC.SessionEpoch = "rollout-v2"
	t.Setenv("OIDC_LOGOUT_TEST_DB", "")
	if e := c.ValidateOIDCLogout(); e == nil {
		t.Fatal("missing DB accepted")
	}
	c.Features["oidc_backchannel_logout"] = false
	if e := c.ValidateOIDCLogout(); e != nil {
		t.Fatal("disabled flag should not require new session state")
	}
}
