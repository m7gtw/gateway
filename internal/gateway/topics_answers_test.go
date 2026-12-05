package gateway

import (
	"time"

	"github.com/m7gtw/gateway/ee/topics"
	"github.com/m7gtw/gateway/internal/store"
)

// The answers of the Topics API as a client decodes them. The Topics
// module (ee/topicsapi) owns the shapes; the end-to-end tests of this
// package read them through the linked routes.

type topicMapView struct {
	store.TopicMap
	Units       *store.TopicUnitCounts            `json:"units,omitempty"`
	Assignments map[string]store.TopicFacetCounts `json:"assignments,omitempty"`
	Spend       *store.TopicSpend                 `json:"spend,omitempty"`
	CanManage   bool                              `json:"can_manage"`
}

type topicSummaryView struct {
	TeamID        string    `json:"team_id"`
	UnitID        string    `json:"unit_id"`
	UnitType      string    `json:"unit_type"`
	Facet         string    `json:"facet"`
	State         string    `json:"state"`
	Label         string    `json:"label,omitempty"`
	Summary       string    `json:"summary,omitempty"`
	ContentHidden bool      `json:"content_hidden,omitempty"`
	TopicID       string    `json:"topic_id,omitempty"`
	Assigned      bool      `json:"assigned"`
	Origin        string    `json:"origin,omitempty"`
	Distance      *float32  `json:"distance,omitempty"`
	UnitStart     time.Time `json:"unit_start"`
}

type topicFacetView struct {
	topics.Facet
	ID        string `json:"id,omitempty"`
	TeamID    string `json:"team_id,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}
