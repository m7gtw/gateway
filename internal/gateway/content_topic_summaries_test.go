package gateway

import (
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestTopicSummarySealing(t *testing.T) {
	k1 := config.ContentKey{Ref: "k1", Key: []byte(strings.Repeat("a", 32))}
	k2 := config.ContentKey{Ref: "k2", Key: []byte(strings.Repeat("b", 32))}
	row := store.TopicSummary{TeamID: "team-a", OrganizationID: "org-a", UnitType: "trace", UnitID: "u1", Facet: "intent", FacetVersion: 1}
	if err := sealTopicSummary(k1, &row, "Export orders to a file"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(row.Ciphertext), "Export") || row.KeyRef != "k1" {
		t.Fatal("the summary is not sealed")
	}
	if text, err := openTopicSummary([]config.ContentKey{k2, k1}, row); err != nil || text != "Export orders to a file" {
		t.Fatal(text, err)
	}
	// Bound to its row: another team, organization, unit, facet or version
	// does not open it.
	for _, change := range []func(*store.TopicSummary){func(r *store.TopicSummary) { r.TeamID = "team-b" }, func(r *store.TopicSummary) { r.OrganizationID = "org-b" }, func(r *store.TopicSummary) { r.UnitID = "u2" },
		func(r *store.TopicSummary) { r.Facet = "issues" }, func(r *store.TopicSummary) { r.FacetVersion = 2 }, func(r *store.TopicSummary) { r.UnitType = "session" }} {
		moved := row
		change(&moved)
		if _, err := openTopicSummary([]config.ContentKey{k1}, moved); err == nil {
			t.Fatal("a moved summary opened")
		}
	}
	if _, err := openTopicSummary([]config.ContentKey{k2}, row); err == nil {
		t.Fatal("opened without its key")
	}
	// Rotation: the data key moves under the current content key.
	wrapped, err := TopicSummaryRewrapTransform([]config.ContentKey{k2, k1})(row)
	if err != nil {
		t.Fatal(err)
	}
	rotated := row
	rotated.KeyRef, rotated.WrappedKey = "k2", wrapped
	if text, err := openTopicSummary([]config.ContentKey{k2}, rotated); err != nil || text != "Export orders to a file" {
		t.Fatal("after the rewrap", text, err)
	}
	if _, err := TopicSummaryRewrapTransform([]config.ContentKey{k2})(row); err != store.ErrContentRewrapUnknownKey {
		t.Fatal("a rewrap from an unconfigured key", err)
	}
}
