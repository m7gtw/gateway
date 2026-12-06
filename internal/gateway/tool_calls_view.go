package gateway

import (
	"context"
	"errors"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// The tool calls view (tool_call_analytics): per tool, the calls,
// the errors, the success and error rate and the average latency, with
// calls and errors over time, read from the tool spans the gateway already
// stores (gateway-run MCP tools, and the tools a client reported). The
// read is the trace explorer's: the same gate, the same reader scope and
// the same query language, on either span engine.

const toolCallAnalyticsFlag = "tool_call_analytics"

// toolSeriesTop is how many tools get their own series; the rest are
// summed into "other".
const toolSeriesTop = 8

// toolRow is one tool's figures over the range.
type toolRow struct {
	// Tool is the tool's name as its span names it (execute_tool <tool>
	// without the prefix; "client tool" for the tools clients reported,
	// whose names are structure kept in the attributes).
	Tool   string `json:"tool"`
	Name   string `json:"name"`
	Server string `json:"server,omitempty"`
	Calls  int64  `json:"calls"`
	Errors int64  `json:"errors"`
	// SuccessRate and ErrorRate are fractions of Calls.
	SuccessRate float64 `json:"success_rate"`
	ErrorRate   float64 `json:"error_rate"`
	// AvgLatencyMS is the mean duration of the calls with one (a client
	// reported tool has none); nil when none has.
	AvgLatencyMS *float64 `json:"avg_latency_ms"`
	Timed        int64    `json:"timed_calls"`
	durationUS   int64
}

type toolPoint struct {
	At     time.Time `json:"at"`
	Calls  int64     `json:"calls"`
	Errors int64     `json:"errors"`
}

type toolSeries struct {
	Key    string      `json:"key"`
	Folded bool        `json:"folded,omitempty"`
	Points []toolPoint `json:"points"`
}

type toolTotals struct {
	Calls        int64    `json:"calls"`
	Errors       int64    `json:"errors"`
	SuccessRate  *float64 `json:"success_rate"`
	ErrorRate    *float64 `json:"error_rate"`
	AvgLatencyMS *float64 `json:"avg_latency_ms"`
	Tools        int      `json:"tools"`
}

// explorerToolCells reads the tool cells from the engine that holds the
// spans.
func (s *Server) explorerToolCells(ctx context.Context, q store.TraceQuery, byStep bool) ([]store.ToolCell, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.ToolCells(ctx, q, byStep)
	}
	ch, err := s.engineSpansFor(ctx, q.Teams)
	if err != nil {
		return nil, err
	}
	out, err := ch.ToolCells(ctx, q, byStep)
	if err != nil && !errors.Is(err, store.ErrTraceQuery) {
		return nil, &copyReadError{Err: err}
	}
	return out, err
}

func toolKey(c store.ToolCell) string { return c.Server + "\x00" + c.Name }

func toolRatio(a, b int64) float64 {
	if b == 0 {
		return 0
	}
	return math.Round(float64(a)/float64(b)*10000) / 10000
}

func meanMS(durationUS, n int64) *float64 {
	if n == 0 {
		return nil
	}
	v := math.Round(float64(durationUS)/float64(n)/100) / 10
	return &v
}

// toolOtherKey is the key of the folded series: no tool span is named so.
const toolOtherKey = "(other tools)"

// foldToolCells turns the range's cells into per-tool rows (most calls
// first, ties by name) and totals, and the per-step cells into series of
// the top tools, the rest folded.
func foldToolCells(rangeCells, cells []store.ToolCell) ([]toolRow, []toolSeries, toolTotals) {
	rows := map[string]*toolRow{}
	var totals toolTotals
	var timed, durationUS int64
	for _, c := range rangeCells {
		k := toolKey(c)
		r := rows[k]
		if r == nil {
			r = &toolRow{Name: c.Name, Server: c.Server, Tool: strings.TrimPrefix(c.Name, "execute_tool ")}
			rows[k] = r
		}
		r.Calls, r.Errors, r.Timed, r.durationUS = r.Calls+c.Calls, r.Errors+c.Errors, r.Timed+c.Timed, r.durationUS+c.DurationUS
		totals.Calls, totals.Errors = totals.Calls+c.Calls, totals.Errors+c.Errors
		timed, durationUS = timed+c.Timed, durationUS+c.DurationUS
	}
	list := make([]toolRow, 0, len(rows))
	for _, r := range rows {
		r.SuccessRate, r.ErrorRate, r.AvgLatencyMS = toolRatio(r.Calls-r.Errors, r.Calls), toolRatio(r.Errors, r.Calls), meanMS(r.durationUS, r.Timed)
		list = append(list, *r)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Calls != list[j].Calls {
			return list[i].Calls > list[j].Calls
		}
		if list[i].Name != list[j].Name {
			return list[i].Name < list[j].Name
		}
		return list[i].Server < list[j].Server
	})
	totals.Tools = len(list)
	if totals.Calls > 0 {
		ok, bad := toolRatio(totals.Calls-totals.Errors, totals.Calls), toolRatio(totals.Errors, totals.Calls)
		totals.SuccessRate, totals.ErrorRate = &ok, &bad
	}
	totals.AvgLatencyMS = meanMS(durationUS, timed)
	top := map[string]string{}
	for i, r := range list {
		if i == toolSeriesTop {
			break
		}
		key := r.Tool
		if r.Server != "" {
			key = r.Server + " · " + r.Tool
		}
		top[r.Server+"\x00"+r.Name] = key
	}
	series := map[string]*toolSeries{}
	order := []string{}
	for _, r := range list {
		if key, ok := top[r.Server+"\x00"+r.Name]; ok {
			order = append(order, key)
		}
	}
	if len(list) > toolSeriesTop {
		order = append(order, "\x00other")
	}
	for _, c := range cells {
		key, ok := top[toolKey(c)]
		if !ok {
			key = "\x00other"
		}
		sr := series[key]
		if sr == nil {
			sr = &toolSeries{Key: key, Folded: !ok, Points: []toolPoint{}}
			if !ok {
				sr.Key = toolOtherKey
			}
			series[key] = sr
		}
		if n := len(sr.Points); n > 0 && sr.Points[n-1].At.Equal(c.At) {
			sr.Points[n-1].Calls += c.Calls
			sr.Points[n-1].Errors += c.Errors
		} else {
			sr.Points = append(sr.Points, toolPoint{At: c.At, Calls: c.Calls, Errors: c.Errors})
		}
	}
	out := make([]toolSeries, 0, len(order))
	for _, key := range order {
		if sr := series[key]; sr != nil {
			sort.SliceStable(sr.Points, func(i, j int) bool { return sr.Points[i].At.Before(sr.Points[j].At) })
			// Folded tools may share a step: merge them.
			merged := sr.Points[:0]
			for _, p := range sr.Points {
				if n := len(merged); n > 0 && merged[n-1].At.Equal(p.At) {
					merged[n-1].Calls += p.Calls
					merged[n-1].Errors += p.Errors
					continue
				}
				merged = append(merged, p)
			}
			sr.Points = merged
			out = append(out, *sr)
		}
	}
	return list, out, totals
}

// traceTools answers GET /api/admin/traces/tools: the tool spans of the
// range (and of the query, when one is given) by tool.
func (s *Server) traceTools(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.explorerReady(w, r)
	if !ok {
		return
	}
	if !s.current(r).Features[toolCallAnalyticsFlag] {
		problem(w, 404, "feature_disabled", "The tool calls view is disabled")
		return
	}
	if v := r.URL.Query().Get("scope"); v != "" && v != store.TraceScopeSpans {
		problem(w, 400, "invalid_request", "the tool calls view reads spans: scope is spans or absent")
		return
	}
	q := r.URL.Query()
	q.Set("scope", store.TraceScopeSpans)
	r.URL.RawQuery = q.Encode()
	eq, ok := s.explorerRequest(w, r, session, teams)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	// The rows and totals over the whole range, apart from the series, so
	// a range with more cells than one read holds still has exact rows.
	rangeCells, err := s.explorerToolCells(ctx, eq.query, false)
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	cells, err := s.explorerToolCells(ctx, eq.query, true)
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	truncated := len(rangeCells) > store.MaxToolCells || len(cells) > store.MaxToolCells
	rangeCells, cells = rangeCells[:min(len(rangeCells), store.MaxToolCells)], cells[:min(len(cells), store.MaxToolCells)]
	tools, series, totals := foldToolCells(rangeCells, cells)
	readStore := "database"
	if s.base.Spans.AnalyticsStoreEngine() {
		readStore = "analytics_store"
	}
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, map[string]any{"from": eq.query.From, "to": eq.query.To, "query": eq.raw, "step_seconds": store.HistogramStepOf(eq.query),
		"totals": totals, "tools": tools, "series": series, "truncated": truncated || eq.truncated, "read_store": readStore})
}
