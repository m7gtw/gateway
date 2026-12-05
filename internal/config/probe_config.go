package config

import (
	"errors"
	"os"
)

// ReadProbeConfig deliberately does not expand presets or resolve credentials.
// Only a missing implicit default file may select the standalone listen default.
func ReadProbeConfig(path string, implicit bool) (ServerConfig, string, error) {
	raw, err := os.ReadFile(path) // #nosec G304 -- local configuration path selected by the operator
	if err != nil {
		if implicit && errors.Is(err, os.ErrNotExist) {
			return ServerConfig{}, ":8080", nil
		}
		return ServerConfig{}, "", errors.New("probe configuration could not be read")
	}
	return ReadProbeYAML(raw)
}

// ReadProbeYAML selects listener/probe fields without resolving credentials.
func ReadProbeYAML(raw []byte) (ServerConfig, string, error) {
	c, err := decodeConfig(raw, true)
	if err != nil {
		return ServerConfig{}, "", errors.New("probe configuration must contain one structurally valid YAML document")
	}
	listen := c.Listen
	if listen == "" {
		listen = ":8080"
	}
	return c.Server, listen, nil
}
