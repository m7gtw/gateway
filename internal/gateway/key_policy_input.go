package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"time"
)

// Key expiry is a choice at issuance, not an inferred default. Preserve a
// relative duration until the transaction reads the authoritative DB clock.
func decodeKeyExpiry(fields map[string]json.RawMessage) (*time.Time, string, error) {
	at, hasAt := fields["expires_at"]
	relative, hasRelative := fields["expires_in"]
	if hasAt && hasRelative {
		return nil, "", errors.New("expiry forms are mutually exclusive")
	}
	if !hasAt && !hasRelative || hasAt && bytes.Equal(bytes.TrimSpace(at), []byte("null")) || hasRelative && bytes.Equal(bytes.TrimSpace(relative), []byte("null")) {
		return nil, "", nil
	}
	var value string
	if hasAt {
		if json.Unmarshal(at, &value) != nil || value == "" {
			return nil, "", errors.New("absolute expiry required")
		}
		parsed, err := time.Parse(time.RFC3339Nano, value)
		if err != nil || parsed.IsZero() || parsed.Year() < 1 || parsed.UTC().Year() < 1 || parsed.UTC().Year() > 9999 {
			return nil, "", errors.New("invalid absolute expiry")
		}
		parsed = parsed.UTC()
		return &parsed, "", nil
	}
	if json.Unmarshal(relative, &value) != nil {
		return nil, "", errors.New("positive duration required")
	}
	if _, err := config.ParseKeyDuration(value, false); err != nil {
		return nil, "", err
	}
	return nil, value, nil
}
