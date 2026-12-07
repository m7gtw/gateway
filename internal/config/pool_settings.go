package config

import (
	"errors"
	"strconv"

	"go.yaml.in/yaml/v3"
)

// poolBoot holds only scalar origin/application facts. Raw configuration and
// transport/pool behavior stay unchanged; no endpoint or credential is captured.
type poolBoot struct {
	originKnown, explicitMax, explicitMin bool
	captured                              bool
	max, min                              int64
}

// markPoolOrigins runs only after the complete strict schema decoder accepts
// the document. yaml.v3 supplies effective merge/alias precedence for these
// three fields; this reduced pass never replaces the strict primary decoder.
func markPoolOrigins(doc *yaml.Node, c *Config) error {
	var fields struct {
		Network struct {
			Max *int `yaml:"max_connections_per_host"`
		} `yaml:"network"`
		Storage struct {
			Database struct {
				Max *int32 `yaml:"max_connections"`
				Min *int32 `yaml:"min_connections"`
			} `yaml:"database"`
		} `yaml:"storage"`
	}
	if err := doc.Decode(&fields); err != nil {
		return errors.New("pool configuration provenance is unavailable")
	}
	c.Network.pool = poolBoot{originKnown: true, explicitMax: fields.Network.Max != nil}
	c.Storage.Database.pool = poolBoot{originKnown: true, explicitMax: fields.Storage.Database.Max != nil, explicitMin: fields.Storage.Database.Min != nil}
	return nil
}

// CapturePoolCeiling is called during startup after inspecting the constructed
// transports. A programmatic factory without decoded provenance stays unknown.
func (n Network) CapturePoolCeiling(actual int) (Network, error) {
	if !validIntegerApplied(networkMaxConnectionsParameter, actual) || actual != n.MaxConnectionsPerHost {
		return Network{}, errors.New("upstream connection ceiling differs from applied configuration")
	}
	n.pool.captured = n.pool.originKnown
	n.pool.max = int64(actual)
	return n, nil
}

// CapturePoolLimits records bounds from the successfully opened pgx pool, not
// currently live connections, server max_connections or database health.
func (p DatabaseConfig) CapturePoolLimits(actualMax, actualMin int32) (DatabaseConfig, error) {
	normal := p.Normalized()
	if !validIntegerApplied(postgresMaxConnectionsParameter, int(actualMax)) || !validIntegerApplied(postgresMinConnectionsParameter, int(actualMin)) || actualMin > actualMax || actualMax != normal.MaxConns || actualMin != *normal.MinConns {
		return DatabaseConfig{}, errors.New("postgres pool bounds differ from applied configuration")
	}
	p.pool.captured = p.pool.originKnown
	p.pool.max, p.pool.min = int64(actualMax), int64(actualMin)
	return p, nil
}

func (c *Config) PoolSettings() []BootSetting {
	row := func(id integerParameterID, value int64, boot poolBoot, explicit bool) BootSetting {
		spec := integerDefinition(id)
		out := BootSetting{Key: spec.Key, Group: spec.Group, Default: spec.Default, RestartRequired: true}
		if boot.captured {
			value, source := strconv.FormatInt(value, 10), "default"
			if explicit {
				source = "yaml"
			}
			out.Value, out.Source = &value, &source
		}
		return out
	}
	n, p := c.Network.pool, c.Storage.Database.pool
	return []BootSetting{
		row(networkMaxConnectionsParameter, n.max, n, n.explicitMax),
		row(postgresMaxConnectionsParameter, p.max, p, p.explicitMax),
		row(postgresMinConnectionsParameter, p.min, p, p.explicitMin),
	}
}
