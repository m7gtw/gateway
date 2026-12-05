package cloudauth

import (
	"time"

	"golang.org/x/oauth2"
)

type googleSource struct{ inner oauth2.TokenSource }

func (g googleSource) Token() (*tokenValue, error) {
	t, err := g.inner.Token()
	if err != nil {
		return nil, err
	}
	expires := t.Expiry
	if expires.IsZero() {
		// Some ADC sources omit expiry; Google access tokens last an hour.
		expires = time.Now().Add(50 * time.Minute)
	}
	return &tokenValue{value: t.AccessToken, expires: expires}, nil
}
