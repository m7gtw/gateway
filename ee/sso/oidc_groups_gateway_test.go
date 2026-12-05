package sso

import (
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func gatewayGroupOIDC(t *testing.T) (*gateway.Server, *gatewaytest.FakeOIDC) {
	t.Helper()
	f := gatewaytest.NewFakeOIDC(t)
	s := gatewayOIDC(t, f)
	c := gatewaytest.Running(s)
	c.Features["oidc_group_policy"] = true
	c.Admin.OIDC.SessionEpoch = "groups-reviewed-v1"
	c.Admin.OIDC.GroupPolicy = &config.OIDCGroupPolicy{Claim: "groups", Match: "any", RequiredGroups: []string{"engineering", "operators"}}
	return s, f
}
