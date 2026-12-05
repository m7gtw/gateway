package store

import (
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"time"
)

var ErrSkillNotFound = errors.New("skill not found")
var ErrSkillUnavailable = errors.New("skill unavailable")
var ErrSkillBaseChanged = errors.New("skill YAML base changed")
var ErrSkillCapacity = errors.New("skill registry capacity reached")

// ErrSkillIntegrity: a stored revision no longer decodes to its recorded
// content and files hashes (tampered or corrupted row); it is never served.
var ErrSkillIntegrity = errors.New("stored skill revision failed its integrity check")

type SkillState struct {
	ID                     string     `json:"id"`
	Team                   string     `json:"team"`
	Name                   string     `json:"name"`
	Description            string     `json:"description"`
	Version                int64      `json:"version"`
	CurrentRevision        int        `json:"current_revision"`
	PublishedRevision      *int       `json:"published_revision"`
	RevisionCount          int        `json:"revision_count"`
	Source                 string     `json:"source"`
	Disabled               bool       `json:"disabled"`
	Deleted                bool       `json:"deleted"`
	BaseFingerprint        string     `json:"base_fingerprint"`
	CurrentBaseFingerprint string     `json:"current_base_fingerprint"`
	BaseChanged            bool       `json:"base_changed"`
	ReferencesActive       bool       `json:"references_active"`
	OwnerActive            bool       `json:"owner_active"`
	ContentHash            string     `json:"content_hash"`
	UpdatedAt              *time.Time `json:"updated_at,omitempty"`
}
type SkillRevision struct {
	Revision    int        `json:"revision"`
	ContentHash string     `json:"content_hash"`
	FilesSHA256 string     `json:"files_sha256"`
	Source      string     `json:"source"`
	CreatedAt   *time.Time `json:"created_at,omitempty"`
}
type SkillVersion struct {
	SkillRevision
	Skill config.SkillDefinition `json:"skill"`
}
type SkillDetail struct {
	DeclaredBase *config.SkillDefinition `json:"declared_base,omitempty"`
	Entry        SkillState              `json:"entry"`
	Skill        config.SkillDefinition  `json:"skill"`
	FilesSHA256  string                  `json:"files_sha256"`
	// Signature fields are computed by the server from the boot trusted keys;
	// they are never stored.
	SignatureStatus string `json:"signature_status,omitempty"`
	SignatureKeyID  string `json:"signature_key_id,omitempty"`
	SigningRequired bool   `json:"signing_required"`
}
type SkillFilter struct {
	Search string
	Team   string
	Limit  int
	Offset int
}
type SkillPage struct {
	Items     []SkillState `json:"items"`
	Total     int          `json:"total"`
	Limit     int          `json:"limit"`
	Offset    int          `json:"offset"`
	Truncated bool         `json:"truncated"`
}
type SkillHistory struct {
	Entry SkillState      `json:"entry"`
	Items []SkillRevision `json:"items"`
}
