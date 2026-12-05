// Package reviewcalibration is the Enterprise calibration of judges against
// reviewers (review_multi_annotator, reviews:calibrate), under the m7gtw
// Enterprise License.
package reviewcalibration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

// Calibration (reviews:calibrate): how each judge agrees with
// the people who reviewed the same traffic. For one human label it pairs
// the reviewers' values with each judge's results and answers the figures
// of the agreement endpoint (GET /evals/agreement) for every pair set, so
// the two never disagree on the same data. Two things the agreement
// endpoint cannot do are its own:
//
//   - a label and a judge may share a name (a label created from an
//     evaluator): the two sides are told apart by who produced the result,
//     a person or a judge;
//   - pair_by=trace pairs results that sit on the same trace whatever
//     their scope (a reviewer's verdict on the trace with a judge's result
//     on one of its spans); the default, pair_by=target, pairs results of
//     the same target, as agreement does.
//
// On an item several people reviewed, basis=final (the default) reads the
// item's final value and basis=annotators every reviewer's own.

const (
	calibrationMaxPairs         = 10000
	calibrationMaxDisagreements = 50
)

type module struct{ h eehooks.ReviewHost }

func init() {
	eehooks.ReviewRoutes = append(eehooks.ReviewRoutes, eehooks.ReviewRoute{Pattern: "GET /api/admin/evals/calibration", Handler: func(h eehooks.ReviewHost) http.HandlerFunc { return (&module{h: h}).reviewCalibration }})
}

func invalid(msg string) error { return eehooks.EvalInvalidInput{Msg: msg} }

func humanSource(source string) bool { return source == "human" || source == "annotation" }
func judgeSource(source string) bool { return source == "llm" || source == "code" || source == "eval" }

// reviewRoleOf reads the role a queue wrote on a human result: annotator,
// final or "" (a result of one reviewer, or written outside a queue).
func reviewRoleOf(sc store.EvalScore) string {
	if len(sc.Metadata) == 0 {
		return ""
	}
	var m struct {
		Review struct {
			Role string `json:"role"`
		} `json:"review"`
	}
	if json.Unmarshal(sc.Metadata, &m) != nil {
		return ""
	}
	return m.Review.Role
}

// calibrationRows reads the counted results of one name of a team within
// [from, to), from both engines when the analytics store holds evaluation
// results. The organization is "": calibration is read for a team the
// reviewer covers, so its rows are those of the team's current
// organization (the agreement endpoint's rule for a team read as a team).
// A period holding more than maxEngineFigureRows results is refused, as
// score analytics refuses it, instead of being cut to its oldest rows.
func (m *module) calibrationRows(ctx context.Context, team, name string, from, to time.Time) ([]store.EvalScore, error) {
	rows, over, err := m.h.EvaluationValueRows(ctx, team, name, from, to)
	if err == nil && over {
		return nil, errCalibrationPeriod
	}
	return rows, err
}

// errCalibrationPeriod: the period holds more results of one name than a
// calibration reads.
var errCalibrationPeriod = invalid("this period holds more than 100000 results of the label or a judge; choose a shorter period")

// calibrationProblem answers a read failure: 400 for a period holding too
// many results, else as any result read.
func (m *module) calibrationProblem(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errCalibrationPeriod) {
		m.h.InputProblem(w, r, err, 400, "invalid_request")
		return
	}
	m.h.ResultProblem(w, r, err)
}

// calibrationWindow is the period a calibration reads: from and to (RFC
// 3339) when given, else the 30 days before now, as score analytics.
func calibrationWindow(q url.Values, now time.Time) (time.Time, time.Time, error) {
	from, to := time.Time{}, now.UTC()
	for _, p := range []struct {
		raw  string
		dest *time.Time
	}{{q.Get("from"), &from}, {q.Get("to"), &to}} {
		if p.raw == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, p.raw)
		if err != nil {
			return from, to, invalid("from and to must be RFC 3339")
		}
		*p.dest = t.UTC()
	}
	if from.IsZero() {
		from = to.Add(-30 * 24 * time.Hour)
	}
	if d := to.Sub(from); d <= 0 || d > 400*24*time.Hour {
		return from, to, invalid("the period must be positive and at most 400 days")
	}
	return from, to, nil
}

func calibrationKey(sc store.EvalScore, byTrace bool) string {
	if byTrace {
		if sc.TraceID == "" {
			return ""
		}
		return "trace\x00" + sc.TraceID
	}
	return sc.TargetType + "\x00" + sc.TargetID
}

// calibrationPairs pairs human rows with judge rows by key, at most
// calibrationMaxPairs, and counts the rows of each side left alone.
func calibrationPairs(human, judge []store.EvalScore, byTrace bool) (pairs [][2]store.EvalScore, aloneHuman, aloneJudge int) {
	byKey := map[string][]store.EvalScore{}
	for _, j := range judge {
		if k := calibrationKey(j, byTrace); k != "" {
			byKey[k] = append(byKey[k], j)
		}
	}
	matched := map[string]bool{}
	pairs = [][2]store.EvalScore{}
	for _, h := range human {
		k := calibrationKey(h, byTrace)
		if k == "" || len(byKey[k]) == 0 {
			aloneHuman++
			continue
		}
		matched[k] = true
		for _, j := range byKey[k] {
			if len(pairs) == calibrationMaxPairs {
				break
			}
			pairs = append(pairs, [2]store.EvalScore{h, j})
		}
	}
	for k, rows := range byKey {
		if !matched[k] {
			aloneJudge += len(rows)
		}
	}
	return pairs, aloneHuman, aloneJudge
}

func scoreText(sc store.EvalScore) string {
	if sc.Value != nil {
		return strconv.FormatFloat(*sc.Value, 'g', -1, 64)
	}
	return sc.StringVal
}

func (m *module) reviewCalibration(w http.ResponseWriter, r *http.Request) {
	if !m.h.ReviewSession(w, r, false) {
		return
	}
	c := m.h.Config(r)
	q := r.URL.Query()
	team := q.Get("team_id")
	// Calibration is read by the people who administer the team (and by
	// the gateway-wide roles that hold the permission).
	if team == "" || !m.h.ReviewCovers(r, team, true) {
		m.h.Problem(w, 404, "not_found", "Not found")
		return
	}
	if !m.h.ReviewOn(r.Context(), c, team) {
		m.h.Problem(w, 404, "feature_disabled", "Calibration needs the review_multi_annotator feature")
		return
	}
	byTrace := false
	switch q.Get("pair_by") {
	case "", "target":
	case "trace":
		byTrace = true
	default:
		m.h.Problem(w, 400, "invalid_request", "pair_by is target or trace")
		return
	}
	basis := q.Get("basis")
	if basis == "" {
		basis = "final"
	}
	if basis != "final" && basis != "annotators" {
		m.h.Problem(w, 400, "invalid_request", "basis is final or annotators")
		return
	}
	from, to, err := calibrationWindow(q, time.Now())
	if err != nil {
		m.h.InputProblem(w, r, err, 400, "invalid_request")
		return
	}
	evaluators, err := m.h.Store().ListEvaluators(r.Context(), false, []string{team})
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	judges := []string{}
	for _, e := range evaluators {
		if !slices.Contains(judges, e.Name) {
			judges = append(judges, e.Name)
		}
	}
	sort.Strings(judges)
	label := q.Get("label")
	if label == "" {
		// The catalogue: the labels of the team's forms and its judges.
		configs, err := m.h.Store().ListScoreConfigs(r.Context(), false, []string{team})
		if err != nil {
			m.h.EvalProblem(w, r, err)
			return
		}
		labels := []string{}
		for _, cfg := range configs {
			if !cfg.Archived {
				labels = append(labels, cfg.Name)
			}
		}
		sort.Strings(labels)
		m.h.JSON(w, 200, map[string]any{"team_id": team, "labels": labels, "judges": judges})
		return
	}
	if !m.h.ValidEvalName(label, 80) {
		m.h.Problem(w, 400, "invalid_request", "label is a score name")
		return
	}
	if one := q.Get("judge"); one != "" {
		if !m.h.ValidEvalName(one, 80) {
			m.h.Problem(w, 400, "invalid_request", "judge is a score name")
			return
		}
		judges = []string{one}
	}
	if len(judges) > 50 {
		judges = judges[:50]
	}
	labelRows, err := m.calibrationRows(r.Context(), team, label, from, to)
	if err != nil {
		m.calibrationProblem(w, r, err)
		return
	}
	human, annotators := []store.EvalScore{}, []store.EvalScore{}
	for _, sc := range labelRows {
		if !humanSource(sc.Source) {
			continue
		}
		role := reviewRoleOf(sc)
		if role == "annotator" {
			annotators = append(annotators, sc)
		}
		if (basis == "final" && role != "annotator") || (basis == "annotators" && role != "final") {
			human = append(human, sc)
		}
	}
	out := []map[string]any{}
	for _, name := range judges {
		rows := labelRows
		if name != label {
			if rows, err = m.calibrationRows(r.Context(), team, name, from, to); err != nil {
				m.calibrationProblem(w, r, err)
				return
			}
		}
		judge := []store.EvalScore{}
		for _, sc := range rows {
			// A judge under another name is everything that name holds
			// which a person did not write; under the label's own name,
			// only what a judge produced.
			if judgeSource(sc.Source) || (name != label && !humanSource(sc.Source)) {
				judge = append(judge, sc)
			}
		}
		if len(judge) == 0 {
			continue
		}
		pairs, aloneHuman, aloneJudge := calibrationPairs(human, judge, byTrace)
		entry := m.h.AgreementOf(pairs)
		entry["judge"], entry["unmatched_human"], entry["unmatched_judge"] = name, aloneHuman, aloneJudge
		entry["truncated"] = len(pairs) == calibrationMaxPairs
		differ := []map[string]any{}
		for _, p := range pairs {
			if len(differ) == calibrationMaxDisagreements {
				break
			}
			if scoreText(p[0]) != scoreText(p[1]) {
				differ = append(differ, map[string]any{"target_type": p[0].TargetType, "target_id": p[0].TargetID, "trace_id": p[0].TraceID, "human": scoreText(p[0]), "judge": scoreText(p[1]), "reviewer": p[0].CreatedBy, "judge_result_id": p[1].ID})
			}
		}
		entry["disagreements"] = differ
		out = append(out, entry)
	}
	// Between reviewers: every pair of people who reviewed the same item.
	byTarget := map[string][]store.EvalScore{}
	for _, sc := range annotators {
		k := sc.TargetType + "\x00" + sc.TargetID
		byTarget[k] = append(byTarget[k], sc)
	}
	keys := make([]string, 0, len(byTarget))
	for k := range byTarget {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	between := [][2]store.EvalScore{}
	items, unanimous := 0, 0
	for _, k := range keys {
		rows := byTarget[k]
		if len(rows) < 2 {
			continue
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].CreatedBy < rows[j].CreatedBy })
		items++
		same := true
		for i := 0; i < len(rows); i++ {
			for j := i + 1; j < len(rows); j++ {
				same = same && scoreText(rows[i]) == scoreText(rows[j])
				if len(between) < calibrationMaxPairs {
					between = append(between, [2]store.EvalScore{rows[i], rows[j]})
				}
			}
		}
		if same {
			unanimous++
		}
	}
	reviewers := m.h.AgreementOf(between)
	reviewers["items"], reviewers["unanimous"] = items, unanimous
	w.Header().Set("Cache-Control", "no-store")
	m.h.JSON(w, 200, map[string]any{"team_id": team, "label": label, "from": from, "to": to, "pair_by": map[bool]string{false: "target", true: "trace"}[byTrace], "basis": basis, "human_results": len(human), "judges": out, "reviewers": reviewers})
}
