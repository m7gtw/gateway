package config

import (
	"fmt"
	"time"
)

// TrashConfig (trash_restore) bounds how long a tombstone may be
// restored. Read on every request.
type TrashConfig struct {
	// RetentionDays is the restore window after a delete or disable
	// (1..365; default 30). Tombstones are kept after it for audit; they
	// only stop being restorable.
	RetentionDays int `yaml:"retention_days,omitempty" json:"retention_days,omitempty"`
}

func (t TrashConfig) Window() time.Duration {
	days := t.RetentionDays
	if days == 0 {
		days = 30
	}
	return time.Duration(days) * 24 * time.Hour
}

// ValidateTrash checks the bounds, even with the flag off.
func (c *Config) ValidateTrash() error {
	if d := c.Trash.RetentionDays; d != 0 && (d < 1 || d > 365) {
		return fmt.Errorf("trash.retention_days must be 1 to 365")
	}
	if c.Features["trash_restore"] && (!c.Features["recycle_bin"] || !c.Features["reversible_disable"]) {
		return fmt.Errorf("trash_restore requires recycle_bin and reversible_disable")
	}
	if c.Features["reversible_disable"] && !c.Features["identity_management"] {
		return fmt.Errorf("reversible_disable requires identity_management")
	}
	return nil
}
