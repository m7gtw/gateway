package gateway

// What single sign-on puts on the wire, as the tests of this package speak
// it to the linked routes: the cookies the console sets and the identifiers
// the OIDC, SAML and XML standards fix. They are written out here, not read
// from ee/sso, so a change of any of them there fails these tests.
const (
	samlLogoutFlowCookie = "__Host-m7gtw_saml_logout"
	samlLogoutInfoCookie = "__Host-m7gtw_saml_slo"

	samlStatusSuccess = "urn:oasis:names:tc:SAML:2.0:status:Success"
)
