package config

import "errors"

// ClientSourceMetadata (client_source_metadata) persists the
// canonical client address of an inference request in its own table, apart
// from immutable usage and financial records, with its own short retention.
// Zero values mean the documented defaults.
type ClientSourceMetadata struct {
	// RetentionDays bounds how long an address is kept: 1 to 30, default 7.
	RetentionDays int `yaml:"retention_days" json:"retention_days"`
	// Read selects who may see addresses: global (global admin and viewer
	// roles only, the default) or team (also team roles with logs:read, for
	// their own teams' requests).
	Read string `yaml:"read" json:"read"`
}

const (
	ClientSourceDefaultRetentionDays = 7
	ClientSourceMaxRetentionDays     = 30
	ClientSourceReadGlobal           = "global"
	ClientSourceReadTeam             = "team"
)

func (c ClientSourceMetadata) EffectiveRetentionDays() int {
	if c.RetentionDays == 0 {
		return ClientSourceDefaultRetentionDays
	}
	return c.RetentionDays
}

func (c ClientSourceMetadata) EffectiveRead() string {
	if c.Read == "" {
		return ClientSourceReadGlobal
	}
	return c.Read
}

func (c ClientSourceMetadata) Validate() error {
	if c.RetentionDays < 0 || c.RetentionDays > ClientSourceMaxRetentionDays {
		return errors.New("client_source_metadata.retention_days must be 1 to 30 (0 or omitted means 7)")
	}
	if c.Read != "" && c.Read != ClientSourceReadGlobal && c.Read != ClientSourceReadTeam {
		return errors.New("client_source_metadata.read must be global or team")
	}
	return nil
}
