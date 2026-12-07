package config

import (
	"errors"
	"strconv"
	"time"

	"go.yaml.in/yaml/v3"
)

// NetworkApplied contains only the nine bounded, safe startup facts. RequestTimeout
// is the global operation default; InflightWait belongs to admission. Neither is
// http.Client.Timeout, a per-model override, or an active stream's clock snapshot.
type NetworkApplied struct {
	RequestTimeout, ResponseHeaderTimeout, ConnectTimeout    time.Duration
	TLSHandshakeTimeout, IdleConnectionTimeout, InflightWait time.Duration
	MaxIdleConnections, MaxIdleConnectionsPerHost            int
	ForceIPv4                                                bool
}

type networkBoot struct {
	originKnown, captured bool
	explicit              [9]bool
	values                NetworkApplied
}

// The primary decoder has already enforced KnownFields and strict integers.
// This reduced decode records effective merge/alias presence, including false/0.
func markNetworkOrigins(doc *yaml.Node, c *Config) error {
	var fields struct {
		Network struct {
			RequestTimeout            string `yaml:"request_timeout"`
			ResponseHeaderTimeout     string `yaml:"response_header_timeout"`
			ConnectTimeout            string `yaml:"connect_timeout"`
			TLSHandshakeTimeout       string `yaml:"tls_handshake_timeout"`
			IdleConnectionTimeout     string `yaml:"idle_connection_timeout"`
			MaxIdleConnections        *int   `yaml:"max_idle_connections"`
			MaxIdleConnectionsPerHost *int   `yaml:"max_idle_connections_per_host"`
			ForceIPv4                 *bool  `yaml:"force_ipv4"`
			InflightWait              string `yaml:"inflight_wait"`
		} `yaml:"network"`
	}
	if err := doc.Decode(&fields); err != nil {
		return errors.New("network configuration provenance is unavailable")
	}
	n := fields.Network
	c.Network.boot = networkBoot{originKnown: true, explicit: [9]bool{n.RequestTimeout != "", n.ResponseHeaderTimeout != "", n.ConnectTimeout != "", n.TLSHandshakeTimeout != "", n.IdleConnectionTimeout != "", n.MaxIdleConnections != nil, n.MaxIdleConnectionsPerHost != nil, n.ForceIPv4 != nil, n.InflightWait != ""}}
	return nil
}

// CaptureSettings runs once after successful owned transport/admission creation.
// No secrets, ENV, DNS, file or live-socket state is read during capture/projection.
func (n Network) CaptureSettings(actual NetworkApplied) (Network, error) {
	want := NetworkApplied{RequestTimeout: n.TotalTimeout(), ResponseHeaderTimeout: n.HeaderTimeout(), ConnectTimeout: n.DialTimeout(), TLSHandshakeTimeout: n.HandshakeTimeout(), IdleConnectionTimeout: n.IdleTimeout(), InflightWait: n.AdmissionWait(), MaxIdleConnections: n.IdleConnections(), MaxIdleConnectionsPerHost: n.IdlePerHost(), ForceIPv4: n.ForceIPv4}
	if actual != want || !validNetworkApplied(actual) {
		return Network{}, errors.New("network startup settings differ from applied configuration")
	}
	// A malformed wait must not become an apparent valid zero through DurationOr.
	if _, err := time.ParseDuration(n.InflightWait); n.InflightWait != "" && err != nil {
		return Network{}, errors.New("network startup settings are unavailable")
	}
	n.boot.captured, n.boot.values = n.boot.originKnown, actual
	return n, nil
}

func validNetworkApplied(v NetworkApplied) bool {
	for _, v := range []struct {
		id    durationParameterID
		value time.Duration
	}{{networkRequestParameter, v.RequestTimeout}, {networkHeaderParameter, v.ResponseHeaderTimeout}, {networkConnectParameter, v.ConnectTimeout}, {networkTLSParameter, v.TLSHandshakeTimeout}, {networkIdleParameter, v.IdleConnectionTimeout}, {networkWaitParameter, v.InflightWait}} {
		if !validDurationApplied(v.id, v.value) {
			return false
		}
	}
	return validIntegerApplied(networkIdleTotalParameter, v.MaxIdleConnections) && validIntegerApplied(networkIdleHostParameter, v.MaxIdleConnectionsPerHost) && v.MaxIdleConnectionsPerHost <= v.MaxIdleConnections
}

func (n Network) Settings() []BootSetting {
	definitions := networkParameterDefinitions()
	v := n.boot.values
	values := [9]string{httpDurationString(v.RequestTimeout), httpDurationString(v.ResponseHeaderTimeout), httpDurationString(v.ConnectTimeout), httpDurationString(v.TLSHandshakeTimeout), httpDurationString(v.IdleConnectionTimeout), strconv.Itoa(v.MaxIdleConnections), strconv.Itoa(v.MaxIdleConnectionsPerHost), strconv.FormatBool(v.ForceIPv4), httpDurationString(v.InflightWait)}
	rows := make([]BootSetting, 9)
	for i, definition := range definitions {
		key, fallback := definition.bootSpec()
		rows[i] = BootSetting{Key: key, Group: "network", Default: fallback, RestartRequired: true}
		if n.boot.captured {
			value, source := values[i], "default"
			if n.boot.explicit[i] {
				source = "yaml"
			}
			rows[i].Value, rows[i].Source = &value, &source
		}
	}
	return rows
}
