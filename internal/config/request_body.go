package config

import (
	"errors"
	"fmt"
)

// Request body limits. Every inference route reads the whole body
// before routing, so its size is bounded before the model is known. The
// built-in defaults are 1 MiB for Chat Completions and 8 MiB for the other
// inference routes; network.max_request_body_mib replaces both, and
// models[].max_request_body_mib replaces it for one alias, for example a
// vision alias that receives base64 images.
const (
	DefaultChatRequestBodyMiB = 1
	DefaultRequestBodyMiB     = 8
	// MinRequestBodyMiB and MaxRequestBodyMiB bound an explicit limit. The
	// upper bound keeps one chunked request from reserving more than a
	// quarter of the default 256 MiB request buffer; providers refuse bodies
	// well below it (tens of MiB) anyway.
	MinRequestBodyMiB = 1
	MaxRequestBodyMiB = 64
)

// ValidRequestBodyMiB reports whether an explicit limit is within bounds.
func ValidRequestBodyMiB(v int) bool {
	return v >= MinRequestBodyMiB && v <= MaxRequestBodyMiB
}

// RequestBodyBytes is the route limit without an alias override: the
// configured value, or the built-in default of the route.
func (n Network) RequestBodyBytes(chat bool) int64 {
	switch {
	case n.MaxRequestBodyMiB > 0:
		return int64(n.MaxRequestBodyMiB) << 20
	case chat:
		return DefaultChatRequestBodyMiB << 20
	default:
		return DefaultRequestBodyMiB << 20
	}
}

// RequestBodySource is "yaml" when network.max_request_body_mib is set and
// "default" otherwise.
func (n Network) RequestBodySource() string {
	if n.MaxRequestBodyMiB > 0 {
		return "yaml"
	}
	return "default"
}

// RequestBodyLimit is the limit for a request to model m on a route; a nil
// model (not resolved yet, or unknown) has the route limit. An alias_of entry
// resolves to its canonical model, whose override it shares.
func (c *Config) RequestBodyLimit(m *Model, chat bool) int64 {
	if m != nil && m.MaxRequestBodyMiB > 0 {
		return int64(m.MaxRequestBodyMiB) << 20
	}
	return c.Network.RequestBodyBytes(chat)
}

// RequestBodyCeiling is how much a route reads before it knows the model:
// its own limit or the largest alias override, whichever is larger. The
// route then applies the limit of the model the body names.
func (c *Config) RequestBodyCeiling(chat bool) int64 {
	limit := c.Network.RequestBodyBytes(chat)
	for i := range c.Models {
		if v := int64(c.Models[i].MaxRequestBodyMiB) << 20; v > limit {
			limit = v
		}
	}
	return limit
}

func (c *Config) validateRequestBodyLimits() error {
	if v := c.Network.MaxRequestBodyMiB; v != 0 && !ValidRequestBodyMiB(v) {
		return fmt.Errorf("network.max_request_body_mib must be %d-%d, or 0 for the route defaults", MinRequestBodyMiB, MaxRequestBodyMiB)
	}
	// An explicit request buffer must hold one request of the largest
	// accepted size, or such a request could never be admitted alone.
	largest := max(c.RequestBodyCeiling(true), c.RequestBodyCeiling(false))
	if c.Network.MaxBufferedRequestMiB > 0 && int64(c.Network.MaxBufferedRequestMiB)<<20 < largest {
		return errors.New("network.max_buffered_request_mib must be at least the largest request body limit (network.max_request_body_mib or a models[].max_request_body_mib)")
	}
	return nil
}
