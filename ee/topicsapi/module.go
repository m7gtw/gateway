// Package topicsapi is Topics on a running gateway, under the
// m7gtw Enterprise License: the admin API and its MCP surface, the
// worker that selects, summarises, embeds and assigns units, the fit that
// clusters and names them, the findings and the resolution of the topic
// term of the query language. The numeric and prompt core is ee/topics.
// The core mounts the routes, runs the worker and resolves a topic term
// through internal/eehooks; the sealed format of a summary stays with the
// content keys in the core, which rewraps it at a key rotation.
package topicsapi

import (
	"context"
	"errors"
	"net/http"
	"sync"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// module is Topics on one gateway: the host it runs on. Its state (the
// settings it read, what the worker remembers between ticks) is the
// host's, kept here.
type module struct{ eehooks.TopicsHost }

// states holds one state per host, made at its first use.
var states sync.Map // eehooks.TopicsHost -> *topicsState

func (s *module) st() *topicsState {
	if v, ok := states.Load(s.TopicsHost); ok {
		return v.(*topicsState)
	}
	v, _ := states.LoadOrStore(s.TopicsHost, &topicsState{})
	return v.(*topicsState)
}

var errNoStorage = errors.New("no database configured")

// The flags the module reads beside its own.
const (
	agentRecognitionFlag = "agent_recognition"
)

// topicsOn is the gateway-wide switch.
func (s *module) topicsOn(c *config.Config) bool {
	return c != nil && c.Features[topicsFlag] && s.LicenseAvailable(c, topicsFlag)
}

// truncateAlertText cuts v to the limit of an alert's text, in runes.
func truncateAlertText(v string, limit int) string {
	runes := []rune(v)
	if len(runes) <= limit {
		return v
	}
	return string(runes[:limit])
}

// recoverWorker keeps a panic in a background goroutine from killing the
// process: the panic is logged with its stack and the goroutine ends. Use
// as `defer s.recoverWorker("name")` at the top of the goroutine.
func (s *module) recoverWorker(name string) {
	if p := recover(); p != nil {
		s.LogWorkerPanic(name, p)
	}
}

func init() {
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.TopicsRoute {
		return eehooks.TopicsRoute{Pattern: pattern, Handler: func(h eehooks.TopicsHost) http.HandlerFunc { return handler(&module{h}) }}
	}
	eehooks.TopicsRoutes = append(eehooks.TopicsRoutes,
		route("GET /api/admin/topics/settings", func(m *module) http.HandlerFunc { return m.getTopicSettings }),
		route("PUT /api/admin/topics/settings", func(m *module) http.HandlerFunc { return m.putTopicSettings }),
		route("DELETE /api/admin/topics/settings", func(m *module) http.HandlerFunc { return m.revertTopicSettings }),
		route("POST /api/admin/topics/reset", func(m *module) http.HandlerFunc { return m.resetTopics }),
		route("POST /api/admin/topics/run", func(m *module) http.HandlerFunc { return m.runTopicsNow }),
		route("POST /api/admin/topics/findings/run", func(m *module) http.HandlerFunc { return m.runTopicFindingsNow }),
		route("GET /api/admin/topics/facets", func(m *module) http.HandlerFunc { return m.listTopicFacets }),
		route("PUT /api/admin/topics/facets/{key}", func(m *module) http.HandlerFunc { return m.putTopicFacet }),
		route("DELETE /api/admin/topics/facets/{key}", func(m *module) http.HandlerFunc { return m.deleteTopicFacet }),
		route("GET /api/admin/topics/maps", func(m *module) http.HandlerFunc { return m.listTopicMaps }),
		route("POST /api/admin/topics/maps", func(m *module) http.HandlerFunc { return m.createTopicMap }),
		route("POST /api/admin/topics/maps/estimate", func(m *module) http.HandlerFunc { return m.estimateTopicMap }),
		route("GET /api/admin/topics/maps/{id}", func(m *module) http.HandlerFunc { return m.getTopicMap }),
		route("PATCH /api/admin/topics/maps/{id}", func(m *module) http.HandlerFunc { return m.patchTopicMap }),
		route("DELETE /api/admin/topics/maps/{id}", func(m *module) http.HandlerFunc { return m.deleteTopicMap }),
		route("POST /api/admin/topics/maps/{id}/refresh", func(m *module) http.HandlerFunc { return m.refreshTopicMap }),
		route("GET /api/admin/topics/maps/{id}/runs", func(m *module) http.HandlerFunc { return m.listTopicRuns }),
		route("GET /api/admin/topics/maps/{id}/topics", func(m *module) http.HandlerFunc { return m.listTopicsOfMap }),
		route("GET /api/admin/topics/maps/{id}/points", func(m *module) http.HandlerFunc { return m.listTopicPoints }),
		route("GET /api/admin/topics/summaries", func(m *module) http.HandlerFunc { return m.listTopicSummaries }),
		route("GET /api/admin/topics/assignments", func(m *module) http.HandlerFunc { return m.listTopicAssignments }),
		route("GET /api/admin/topics/units", func(m *module) http.HandlerFunc { return m.getUnitTopics }),
		route("GET /api/admin/topics/findings", func(m *module) http.HandlerFunc { return m.listTopicFindingKinds }),
		route("GET /api/admin/topics/{id}", func(m *module) http.HandlerFunc { return m.getTopic }),
		route("PATCH /api/admin/topics/{id}", func(m *module) http.HandlerFunc { return m.patchTopic }),
		route("POST /api/admin/topics/{id}/merge", func(m *module) http.HandlerFunc { return m.mergeTopic }),
		route("POST /api/admin/topics/{id}/dataset", func(m *module) http.HandlerFunc { return m.topicToDataset }),
		route("POST /api/admin/topics/{id}/evaluator", func(m *module) http.HandlerFunc { return m.topicEvaluatorDraft }),
		route("POST /api/admin/topics/mcp", func(m *module) http.HandlerFunc { return m.topicsMCP }),
	)
	eehooks.Topics = &eehooks.TopicsHooks{
		Worker: func(ctx context.Context, h eehooks.TopicsHost) { (&module{h}).topicsWorkerLoop(ctx) },
		ReadVisibility: func(h eehooks.TopicsHost, c *config.Config, session eehooks.TopicsSession) store.TopicVisibility {
			return (&module{h}).topicsAccessOf(c, session).read
		},
		ResolveTerm: func(ctx context.Context, h eehooks.TopicsHost, t querylang.TopicTerm, v store.TopicVisibility) (*querylang.Expr, error) {
			return (&module{h}).resolveTopicTermIn(ctx, t, v)
		},
		UnitFacts: func(ctx context.Context, h eehooks.TopicsHost, m store.TopicMap, team, unitID string) (map[string]querylang.UnitTopics, error) {
			return (&module{h}).unitTopicFacts(ctx, m, team, unitID)
		},
	}
}
