package config

import (
	"errors"
	"time"
)

// SSE keepalive comments to the client. A load balancer or proxy with
// an idle timeout (60 s is common) cuts a stream whose provider is silent for
// longer, for example while a reasoning model thinks before its first token.
// With network.client_keepalive_interval set, the gateway writes the SSE
// comment ": keepalive" to the client after that much silence on the wire.
//
// It is off by default: a comment is valid SSE and the official SDKs skip
// it, but it changes the bytes a client receives, and a hand-written parser
// that treats every block as JSON would fail on it. Operators who know their
// clients and their idle timeouts turn it on.
const (
	MinClientKeepaliveInterval = time.Second
	MaxClientKeepaliveInterval = 5 * time.Minute
)

// ClientKeepalive is the applied interval; zero means off.
func (n Network) ClientKeepalive() time.Duration {
	if n.ClientKeepaliveInterval == "" {
		return 0
	}
	d, err := time.ParseDuration(n.ClientKeepaliveInterval)
	if err != nil {
		return 0
	}
	return d
}

// ClientKeepaliveSource is "yaml" when the interval is declared and
// "default" otherwise.
func (n Network) ClientKeepaliveSource() string {
	if n.ClientKeepaliveInterval == "" {
		return "default"
	}
	return "yaml"
}

func (n Network) validateClientKeepalive() error {
	if n.ClientKeepaliveInterval == "" {
		return nil
	}
	d, err := time.ParseDuration(n.ClientKeepaliveInterval)
	if err != nil || (d != 0 && (d < MinClientKeepaliveInterval || d > MaxClientKeepaliveInterval)) {
		return errors.New("network.client_keepalive_interval must be a duration from 1s to 5m, or empty or 0s for off")
	}
	return nil
}
