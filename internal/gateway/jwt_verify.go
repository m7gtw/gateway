package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/m7gtw/gateway/internal/config"
)

type jwtToken struct {
	subject, algorithm, kid   string
	expiry, issued, notBefore int64
	signed                    *jose.JSONWebSignature
}

// Prevalidate bounded claims before any JWKS fetch. Claims are untrusted until
// signature verification succeeds and can never grant a role, route or model.
func parseInferenceJWT(raw string, c *config.JWTAuthConfig, now time.Time) (jwtToken, error) {
	var token jwtToken
	if c == nil || len(raw) > 16<<10 {
		return token, errJWTInvalid
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return token, errJWTInvalid
	}
	decode := func(part string, limit int) ([]byte, error) {
		if len(part) > limit {
			return nil, errJWTInvalid
		}
		value, err := base64.RawURLEncoding.DecodeString(part)
		if err != nil || base64.RawURLEncoding.EncodeToString(value) != part {
			return nil, errJWTInvalid
		}
		return value, nil
	}
	headerRaw, err := decode(parts[0], 2048)
	if err != nil {
		return token, err
	}
	header, err := jwtJSONObject(headerRaw)
	if err != nil {
		return token, err
	}
	if len(header) != 3 {
		return token, errJWTInvalid
	}
	for name := range header {
		if name != "alg" && name != "kid" && name != "typ" {
			return token, errJWTInvalid
		}
	}
	typ, _ := header["typ"].(string)
	if typ != "at+jwt" && typ != "application/at+jwt" {
		return token, errJWTInvalid
	}
	token.algorithm, _ = header["alg"].(string)
	token.kid, _ = header["kid"].(string)
	if !slices.Contains(c.Algorithms, token.algorithm) || !validJWTKeyID(token.kid) {
		return token, errJWTInvalid
	}
	payload, err := decode(parts[1], 14<<10)
	if err != nil {
		return token, err
	}
	claims, err := jwtJSONObject(payload)
	if err != nil {
		return token, err
	}
	issuer, _ := claims["iss"].(string)
	token.subject, _ = claims["sub"].(string)
	if issuer != c.IssuerURL || !config.ValidJWTSubject(token.subject) || !jwtAudience(claims["aud"], c.Audience) {
		return token, errJWTInvalid
	}
	integer := func(name string) (int64, bool) {
		value, ok := claims[name].(json.Number)
		if !ok {
			return 0, false
		}
		n, err := value.Int64()
		return n, err == nil && n > 0 && n < 100000000000
	}
	expiry, expOK := integer("exp")
	issued, iatOK := integer("iat")
	notBefore, nbfOK := integer("nbf")
	token.expiry, token.issued, token.notBefore = expiry, issued, notBefore
	if !expOK || !iatOK || !nbfOK || !token.validAt(c, now) {
		return token, errJWTInvalid
	}
	algorithms := make([]jose.SignatureAlgorithm, 0, len(c.Algorithms))
	for _, algorithm := range c.Algorithms {
		algorithms = append(algorithms, jose.SignatureAlgorithm(algorithm))
	}
	token.signed, err = jose.ParseSignedCompact(raw, algorithms)
	if err != nil || len(token.signed.Signatures) != 1 {
		return token, errJWTInvalid
	}
	return token, nil
}

func validJWTKeyID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if r < 33 || r > 126 {
			return false
		}
	}
	return true
}
func jwtAudience(value any, want string) bool {
	if text, ok := value.(string); ok {
		return text == want
	}
	// This first profile deliberately accepts a single resource audience, including
	// its array representation. Mixed console/resource audiences are not accepted.
	values, ok := value.([]any)
	return ok && len(values) == 1 && values[0] == want
}

func (t jwtToken) validAt(c *config.JWTAuthConfig, now time.Time) bool {
	skew := int64(c.ClockSkewSeconds)
	current := now.Unix()
	return t.expiry > t.issued && t.expiry-t.issued <= int64(c.MaxTTLSeconds) && t.notBefore < t.expiry && t.issued <= current+skew && t.notBefore <= current+skew && t.expiry > current-skew && t.issued >= current-int64(c.MaxTTLSeconds)-skew
}

func (a *jwtAuthenticator) verify(ctx context.Context, raw string) (string, error) {
	// timeout-policy:outbound verification may refresh the identity provider's key set; it reads no database
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	if ctx.Err() != nil {
		return "", ErrJWTUnavailable
	}
	select {
	case a.limit <- struct{}{}:
		defer func() { <-a.limit }()
	default:
		return "", ErrJWTUnavailable
	}
	token, err := parseInferenceJWT(raw, a.trust, time.Now())
	if err != nil {
		return "", errJWTInvalid
	}
	key, err := a.key(ctx, token.kid, token.algorithm)
	if err != nil {
		return "", err
	}
	if _, err = token.signed.Verify(key.Key); err != nil {
		return "", errJWTInvalid
	}
	if ctx.Err() != nil {
		return "", ErrJWTUnavailable
	}
	// A token may expire during a cold/rotating JWKS lookup. Preflight validation
	// limits network work; this final check determines whether it can authorize.
	if !token.validAt(a.trust, time.Now()) {
		return "", errJWTInvalid
	}
	return token.subject, nil
}
