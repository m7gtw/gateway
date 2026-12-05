package config

import (
	"errors"
	"regexp"
)

func (c *Config) ValidateOIDCLogout() error {
	if c.Features["oidc_epoch_guard"] && (!c.Features["oidc_login"] || Secret(c.Storage.DatabaseURLEnv) == "") {
		return errors.New("oidc_epoch_guard requires oidc_login and PostgreSQL")
	}
	if !c.Features["oidc_backchannel_logout"] {
		return nil
	}
	if !c.Features["oidc_login"] || !c.Features["ui"] || !c.Features["console_users"] || c.Admin.OIDC == nil && len(c.Admin.OIDCProviders) == 0 || Secret(c.Storage.DatabaseURLEnv) == "" {
		return errors.New("oidc_backchannel_logout requires oidc_login, ui, console_users and PostgreSQL")
	}
	if c.Admin.OIDC == nil {
		return nil
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`).MatchString(c.Admin.OIDC.SessionEpoch) {
		return errors.New("oidc_backchannel_logout requires a new nonempty admin.oidc.session_epoch")
	}
	return nil
}
