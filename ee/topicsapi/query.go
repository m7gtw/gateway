package topicsapi

import (
	"context"

	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// The topic term of the query language. The explorer writes
// topic.<facet>:"<name>", topic.<facet>:outlier, topic.<facet>:none,
// topic.<facet>:* or topic.id:<id>; the gateway resolves the term to the
// topics (or the maps) it names among the maps the reader sees, and each
// engine reads the result as a semi-join on the assignments. A topic's
// units are never listed, so a topic of any size filters exactly.

// resolveTopicTermIn is resolveTopicTerm for a visibility the caller
// built: an evaluator's team and its organization, as a rule reads them.
func (s *module) resolveTopicTermIn(ctx context.Context, t querylang.TopicTerm, v store.TopicVisibility) (*querylang.Expr, error) {
	if !s.topicsOn(s.Running()) {
		return nil, querylang.Errorf("topic terms need the topics feature, which is off")
	}
	var found store.ResolvedTopics
	var err error
	switch t.Mode {
	case querylang.TopicID:
		found, err = s.Store().ResolveTopics(ctx, v, "", "", false, t.Value)
	case querylang.TopicName:
		found, err = s.Store().ResolveTopics(ctx, v, t.Facet, t.Value, t.Prefix, "")
	default:
		found, err = s.Store().ResolveTopics(ctx, v, t.Facet, "", false, "")
	}
	if err != nil {
		return nil, err
	}
	set := querylang.UnitSet{Mode: querylang.TopicAny, TopicIDs: found.TopicIDs, MapIDs: found.MapIDs, Facet: t.Facet, ByTrace: found.ByTrace, BySession: found.BySession}
	switch t.Mode {
	case querylang.TopicOutlier, querylang.TopicNone:
		set.Mode, set.TopicIDs = t.Mode, nil
	}
	if set.Mode == querylang.TopicAny && len(set.TopicIDs) == 0 {
		// A name no topic holds, or one the reader does not see: nothing.
		return &querylang.Expr{Kind: querylang.KindFalse}, nil
	}
	if len(set.MapIDs) == 0 {
		if set.Mode == querylang.TopicNone {
			return &querylang.Expr{Kind: querylang.KindTrue}, nil
		}
		return &querylang.Expr{Kind: querylang.KindFalse}, nil
	}
	return &querylang.Expr{Kind: querylang.KindUnits, Units: set}, nil
}
