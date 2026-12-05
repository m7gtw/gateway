package evals

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Public datasets and experiments API. A gateway key of a team
// reads that team's datasets and runs (evals:read) and opens runs whose items
// it links after running its own application (evals:write), the usual
// pattern for experiments in CI. The key never names a team: every
// lookup is bound to the key's team, so another team's objects answer 404.
// Dataset content stays console-only: a CI credential cannot rewrite the
// ground truth it is measured against.

// publicRunMaxItems matches the console runner's dataset limit, so a
// comparison never loads more than a console run would. A variable only so
// a test can reach the limit.
var publicRunMaxItems = 2000

func (s *module) publicEvalRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/datasets", s.listPublicDatasets)
	mux.HandleFunc("GET /v1/datasets/{name}", s.getPublicDataset)
	mux.HandleFunc("GET /v1/datasets/{name}/items", s.listPublicDatasetItems)
	mux.HandleFunc("GET /v1/datasets/{name}/runs", s.listPublicRuns)
	mux.HandleFunc("GET /v1/datasets/{name}/runs/{run}", s.getPublicRun)
	mux.HandleFunc("POST /v1/dataset-runs", s.createPublicRun)
	mux.HandleFunc("POST /v1/dataset-run-items", s.linkPublicRunItem)
}

type evalPageMeta struct {
	Page       int `json:"page"`
	Limit      int `json:"limit"`
	TotalItems int `json:"total_items"`
	TotalPages int `json:"total_pages"`
}

// evalPage reads page-based pagination: page from 1, limit 1-100.
func (s *module) evalPage(w http.ResponseWriter, r *http.Request) (int, int, bool) {
	page, limit := 1, 50
	for _, p := range []struct {
		name     string
		dst      *int
		min, max int
	}{{"page", &page, 1, 100000}, {"limit", &limit, 1, 100}} {
		raw := r.URL.Query().Get(p.name)
		if raw == "" {
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < p.min || n > p.max {
			s.Problem(w, 400, "invalid_request", "page is 1 or more and limit 1-100")
			return 0, 0, false
		}
		*p.dst = n
	}
	return page, limit, true
}

func pageMeta(page, limit, total int) evalPageMeta {
	return evalPageMeta{Page: page, Limit: limit, TotalItems: total, TotalPages: (total + limit - 1) / limit}
}

// publicRun is the run as a key sees it: without the evaluator snapshot
// (judge prompts) and without the console identity that created it.
type publicRun struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Description    string          `json:"description,omitempty"`
	Metadata       json.RawMessage `json:"metadata,omitempty"`
	DatasetID      string          `json:"dataset_id"`
	DatasetName    string          `json:"dataset_name"`
	DatasetAsOf    time.Time       `json:"dataset_as_of"`
	Origin         string          `json:"origin"`
	Model          string          `json:"model,omitempty"`
	PromptID       string          `json:"prompt_id,omitempty"`
	PromptRevision int             `json:"prompt_revision,omitempty"`
	Status         string          `json:"status"`
	Total          int             `json:"total"`
	Done           int             `json:"done"`
	Failed         int             `json:"failed"`
	// DatasetItems is the size of the pinned dataset version; total counts
	// the items linked so far, so a run with total < dataset_items did not
	// run every item.
	DatasetItems    int             `json:"dataset_items,omitempty"`
	Error           string          `json:"error,omitempty"`
	CreatedAt       time.Time       `json:"created_at"`
	InputTokens     int64           `json:"input_tokens"`
	OutputTokens    int64           `json:"output_tokens"`
	AverageLatency  *float64        `json:"average_latency_ms,omitempty"`
	ScoreAggregates json.RawMessage `json:"score_aggregates,omitempty"`
}

func toPublicRun(r store.EvalRun, datasetName string) publicRun {
	return publicRun{ID: r.ID, Name: r.Name, Description: r.Description, Metadata: r.Metadata, DatasetID: r.DatasetID, DatasetName: datasetName, DatasetAsOf: r.DatasetAsOf, Origin: r.Origin, Model: r.Model, PromptID: r.PromptID, PromptRevision: r.PromptRevision, Status: r.Status, Total: r.Total, Done: r.Done, Failed: r.Failed, DatasetItems: r.DatasetItems, Error: r.Error, CreatedAt: r.CreatedAt, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, AverageLatency: r.AverageLatency, ScoreAggregates: r.ScoreAggregates}
}

// publicScore omits who created the score: an annotation names a console
// user, which a key does not need.
type publicScore struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	DataType    string          `json:"data_type"`
	Value       *float64        `json:"value,omitempty"`
	StringValue string          `json:"string_value,omitempty"`
	Comment     string          `json:"comment,omitempty"`
	Source      string          `json:"source"`
	ConfigID    string          `json:"config_id,omitempty"`
	Metadata    json.RawMessage `json:"metadata,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
}

type publicRunItem struct {
	RunID        string          `json:"run_id"`
	ItemID       string          `json:"item_id"`
	ScoreTarget  string          `json:"score_target"`
	Status       string          `json:"status"`
	Input        json.RawMessage `json:"input"`
	Expected     json.RawMessage `json:"expected_output,omitempty"`
	Output       string          `json:"output,omitempty"`
	Error        string          `json:"error,omitempty"`
	LatencyMS    int64           `json:"latency_ms"`
	InputTokens  int64           `json:"input_tokens"`
	OutputTokens int64           `json:"output_tokens"`
	RequestID    string          `json:"request_id,omitempty"`
	Scores       []publicScore   `json:"scores"`
	// TraceID and Cost are returned with fields=trace and fields=cost.
	TraceID string            `json:"trace_id,omitempty"`
	Cost    *store.LedgerCost `json:"cost,omitempty"`
}

func toPublicRunItem(it store.EvalRunItem) publicRunItem {
	out := publicRunItem{RunID: it.RunID, ItemID: it.ItemID, ScoreTarget: it.RunID + "/" + it.ItemID, Status: it.Status, Input: it.Input, Expected: it.Expected, Output: it.Output, Error: it.Error, LatencyMS: it.LatencyMS, InputTokens: it.InputTokens, OutputTokens: it.OutputTokens, RequestID: it.RequestID, Scores: []publicScore{}}
	for _, sc := range it.Scores {
		out.Scores = append(out.Scores, publicScore{ID: sc.ID, Name: sc.Name, DataType: sc.DataType, Value: sc.Value, StringValue: sc.StringVal, Comment: sc.Comment, Source: sc.Source, ConfigID: sc.ConfigID, Metadata: sc.Metadata, CreatedAt: sc.CreatedAt})
	}
	return out
}

// publicDataset resolves {name} within the key's team.
func (s *module) publicDataset(w http.ResponseWriter, r *http.Request, k *config.Key, name string) (store.EvalDataset, bool) {
	d, err := s.Store().DatasetByName(r.Context(), k.Team, name)
	if err != nil {
		s.EvalProblem(w, r, err)
		return d, false
	}
	return d, true
}

func (s *module) listPublicDatasets(w http.ResponseWriter, r *http.Request) {
	k := s.EvalKey(w, r, "evals:read")
	if k == nil {
		return
	}
	page, limit, ok := s.evalPage(w, r)
	if !ok {
		return
	}
	items, total, err := s.Store().DatasetsPage(r.Context(), k.Team, limit, (page-1)*limit)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items, "meta": pageMeta(page, limit, total)})
}

func (s *module) getPublicDataset(w http.ResponseWriter, r *http.Request) {
	k := s.EvalKey(w, r, "evals:read")
	if k == nil {
		return
	}
	if d, ok := s.publicDataset(w, r, k, r.PathValue("name")); ok {
		corekit.WriteManagedJSON(w, 200, d)
	}
}

// listPublicDatasetItems pages the items valid at one instant. Without
// as_of the instant is the database's now, returned so the next pages read
// the same version of the dataset (the version parameter).
func (s *module) listPublicDatasetItems(w http.ResponseWriter, r *http.Request) {
	k := s.EvalKey(w, r, "evals:read")
	if k == nil {
		return
	}
	page, limit, ok := s.evalPage(w, r)
	if !ok {
		return
	}
	var asOf time.Time
	if raw := r.URL.Query().Get("as_of"); raw != "" {
		var err error
		if asOf, err = time.Parse(time.RFC3339Nano, raw); err != nil {
			s.Problem(w, 400, "invalid_request", "as_of must be RFC 3339")
			return
		}
	}
	d, ok := s.publicDataset(w, r, k, r.PathValue("name"))
	if !ok {
		return
	}
	if asOf.IsZero() {
		now, err := s.Store().DatabaseNow(r.Context())
		if err != nil {
			s.EvalProblem(w, r, err)
			return
		}
		asOf = now
	}
	items, total, err := s.Store().DatasetItemsPage(r.Context(), d.ID, asOf, limit, (page-1)*limit)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items, "meta": pageMeta(page, limit, total), "as_of": asOf.UTC().Format(time.RFC3339Nano)})
}

func (s *module) listPublicRuns(w http.ResponseWriter, r *http.Request) {
	k := s.EvalKey(w, r, "evals:read")
	if k == nil {
		return
	}
	page, limit, ok := s.evalPage(w, r)
	if !ok {
		return
	}
	d, ok := s.publicDataset(w, r, k, r.PathValue("name"))
	if !ok {
		return
	}
	runs, total, err := s.Store().RunsPage(r.Context(), d.ID, limit, (page-1)*limit)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	data := make([]publicRun, 0, len(runs))
	for _, run := range runs {
		data = append(data, toPublicRun(run, d.Name))
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": data, "meta": pageMeta(page, limit, total)})
}

// getPublicRun returns a run of the dataset, by ID or by a name only one of
// its runs has, with one page of its items and their scores.
func (s *module) getPublicRun(w http.ResponseWriter, r *http.Request) {
	k := s.EvalKey(w, r, "evals:read")
	if k == nil {
		return
	}
	page, limit, ok := s.evalPage(w, r)
	if !ok {
		return
	}
	d, ok := s.publicDataset(w, r, k, r.PathValue("name"))
	if !ok {
		return
	}
	run, err := s.Store().RunByRef(r.Context(), k.Team, d.ID, r.PathValue("run"))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	items, err := s.Store().RunItems(r.Context(), run.ID)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	// fields: core and evaluations (the item results) by
	// default, as before; cost adds the ledger cost of the run and of each
	// item (with usage_valuation), trace each item's trace ID.
	fields, ok := s.PublicFields(w, r, []string{"core", "evaluations", "cost", "trace"}, []string{"evaluations"})
	if !ok {
		return
	}
	c := s.Config(r)
	var runCost *store.LedgerCost
	var itemCosts map[string]store.LedgerCost
	if fields["cost"] && c.Features["usage_valuation"] {
		if runCosts, costs, cerr := s.Store().EvalLedgerCosts(r.Context(), []string{run.ID}); cerr != nil {
			s.Log().WarnContext(r.Context(), "eval_run_cost_unavailable", "run_id", run.ID, "error", cerr)
		} else {
			if rc, ok := runCosts[run.ID]; ok {
				runCost = &rc
			}
			itemCosts = costs[run.ID]
		}
	}
	data := []publicRunItem{}
	for i := (page - 1) * limit; i < len(items) && i < page*limit; i++ {
		it := toPublicRunItem(items[i])
		if !fields["evaluations"] {
			it.Scores = nil
		}
		if ic, ok := itemCosts[items[i].ItemID]; ok {
			it.Cost = &ic
		}
		if fields["trace"] && it.RequestID != "" && s.SpanWriterOn() && c.Features["span_store"] {
			if trace, _, _, err := s.TraceOfRequest(r.Context(), it.RequestID, []string{k.Team}); err == nil {
				it.TraceID = trace
			}
		}
		data = append(data, it)
	}
	pr := toPublicRun(run, d.Name)
	body := map[string]any{"run": pr, "items": data, "meta": pageMeta(page, limit, len(items))}
	if runCost != nil {
		body["cost"] = runCost
	}
	corekit.WriteManagedJSON(w, 200, body)
}

type runFields struct {
	Name        string
	Description string
	Metadata    json.RawMessage
	Model       string
}

// validRunFields checks what a client may say about a run it opens.
func validRunFields(f runFields) error {
	if !corekit.ValidName(f.Name, 120) {
		return errors.New("run name must be 1-120 characters")
	}
	if utf8.RuneCountInString(f.Description) > 1000 {
		return errors.New("description is limited to 1000 characters")
	}
	if f.Model != "" && !corekit.ValidName(f.Model, 120) {
		return errors.New("model is a label of at most 120 characters")
	}
	return validEvalMetadata(f.Metadata)
}

func validEvalMetadata(raw json.RawMessage) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var obj map[string]any
	if len(raw) > 4096 || json.Unmarshal(raw, &obj) != nil {
		return errors.New("metadata is a JSON object of at most 4 KiB")
	}
	return nil
}

func (s *module) createPublicRun(w http.ResponseWriter, r *http.Request) {
	k := s.EvalKey(w, r, "evals:write")
	if k == nil {
		return
	}
	var in struct {
		DatasetName string          `json:"dataset_name"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Metadata    json.RawMessage `json:"metadata"`
		Model       string          `json:"model"`
	}
	if !s.DecodeEvalBody(w, r, &in, 16<<10) {
		return
	}
	if err := validRunFields(runFields{in.Name, in.Description, in.Metadata, in.Model}); err != nil {
		s.Problem(w, 400, "invalid_request", err.Error())
		return
	}
	d, ok := s.publicDataset(w, r, k, in.DatasetName)
	if !ok {
		return
	}
	runOrganization, orgErr := s.RecordedOrganization(r.Context(), k.Team)
	if orgErr != nil {
		s.EvalProblem(w, r, orgErr)
		return
	}
	run, _, err := s.Store().CreateAPIRun(r.Context(), store.EvalRun{ID: evaltypes.EvalID("run"), TeamID: k.Team, OrganizationID: runOrganization, Name: in.Name, DatasetID: d.ID, Model: in.Model, Description: in.Description, Metadata: in.Metadata, CreatedBy: "key:" + k.ID}, false, s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 201, toPublicRun(run, d.Name))
}

// runItemOutput turns the client's output into the stored text: a JSON
// string as itself, any other JSON value as its compact JSON.
func runItemOutput(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		text = string(raw)
	}
	if len(text) > 64<<10 {
		return "", errors.New("output is limited to 64 KiB")
	}
	return text, nil
}

// linkPublicRunItem records the result of one dataset item in an API run,
// the gateway's dataset-run-items. The run is named by run_id, or by
// dataset_name and run_name, opened on first use. The item is read at the
// run's dataset instant, so every item of a run comes from one version of
// the dataset. A request_id links the gateway request that produced the
// output: it must be of the key's team, and latency and tokens then come
// from the usage ledger, not from the client.
func (s *module) linkPublicRunItem(w http.ResponseWriter, r *http.Request) {
	k := s.EvalKey(w, r, "evals:write")
	if k == nil {
		return
	}
	var in struct {
		RunID          string          `json:"run_id"`
		DatasetName    string          `json:"dataset_name"`
		RunName        string          `json:"run_name"`
		RunDescription string          `json:"run_description"`
		RunMetadata    json.RawMessage `json:"run_metadata"`
		ItemID         string          `json:"item_id"`
		Output         json.RawMessage `json:"output"`
		Error          string          `json:"error"`
		RequestID      string          `json:"request_id"`
		LatencyMS      *int64          `json:"latency_ms"`
	}
	if !s.DecodeEvalBody(w, r, &in, 256<<10) {
		return
	}
	bad := func(msg string) { s.Problem(w, 400, "invalid_run_item", msg) }
	byID := in.RunID != ""
	if byID == (in.DatasetName != "" || in.RunName != "") || (byID && (in.RunDescription != "" || len(in.RunMetadata) > 0)) || (!byID && in.DatasetName == "") {
		bad("name the run by run_id, or by dataset_name and run_name (with optional run_description and run_metadata)")
		return
	}
	if !byID {
		if err := validRunFields(runFields{Name: in.RunName, Description: in.RunDescription, Metadata: in.RunMetadata}); err != nil {
			bad(err.Error())
			return
		}
	}
	if !evaltypes.DatasetItemIDPattern.MatchString(in.ItemID) {
		bad("item_id is 1-64 characters: letters, digits, dash, underscore, dot")
		return
	}
	output, err := runItemOutput(in.Output)
	if err != nil {
		bad(err.Error())
		return
	}
	if utf8.RuneCountInString(in.Error) > 2000 {
		bad("error is limited to 2000 characters")
		return
	}
	if output != "" && in.Error != "" {
		bad("send output or error, not both")
		return
	}
	item := store.EvalRunItem{ItemID: in.ItemID, Status: "completed", Output: output, Error: in.Error, RequestID: in.RequestID}
	if in.RequestID != "" {
		if in.LatencyMS != nil {
			bad("latency_ms comes from the usage ledger when request_id is set")
			return
		}
		if len(in.RequestID) > 128 || strings.ContainsAny(in.RequestID, " \r\n\x00") {
			bad("request_id is at most 128 characters without spaces")
			return
		}
		ledger, err := s.awaitRequestLedger(r.Context(), in.RequestID, k.Team)
		if errors.Is(err, store.ErrIdentityNotFound) || (err == nil && ledger.Team != k.Team) {
			// Same answer, after the same wait, for another team's request
			// and for none: the ID space of other teams is not probed
			// through this route, by content or by timing.
			s.Problem(w, 400, "request_not_found", "request_id is not a recorded request of this team (link after reading the whole response)")
			return
		}
		if err != nil {
			s.EvalProblem(w, r, err)
			return
		}
		if ledger.Status >= 400 {
			if output != "" {
				bad("the request failed with status " + strconv.Itoa(ledger.Status) + "; send error instead of output")
				return
			}
			if item.Error == "" {
				item.Error = "request answered " + strconv.Itoa(ledger.Status)
			}
		}
		item.LatencyMS, item.InputTokens, item.OutputTokens = ledger.DurationMS, ledger.InputTokens, ledger.OutputTokens
	} else if in.LatencyMS != nil {
		if *in.LatencyMS < 0 || *in.LatencyMS > 3_600_000 {
			bad("latency_ms is 0-3600000")
			return
		}
		item.LatencyMS = *in.LatencyMS
	}
	if item.Error != "" {
		item.Status = "failed"
	} else if output == "" {
		bad("output (or error) is required")
		return
	}

	var run store.EvalRun
	var d store.EvalDataset
	if byID {
		// The run lookup is the team boundary; its dataset is of the same team.
		run, err = s.Store().GetRun(r.Context(), in.RunID, false, []string{k.Team})
		if err == nil {
			d, err = s.Store().GetDataset(r.Context(), run.DatasetID, false, []string{run.TeamID})
		}
		if err != nil {
			s.EvalProblem(w, r, err)
			return
		}
	} else {
		var ok bool
		if d, ok = s.publicDataset(w, r, k, in.DatasetName); !ok {
			return
		}
		// A typo'd item must not leave an empty run behind: check it at the
		// database's now, the instant a new run would read.
		now, err := s.Store().DatabaseNow(r.Context())
		if err == nil {
			_, err = s.Store().DatasetItemAt(r.Context(), d.ID, in.ItemID, now)
		}
		if errors.Is(err, store.ErrIdentityNotFound) {
			s.Problem(w, 404, "item_not_found", "Item not found in the dataset")
			return
		}
		if err != nil {
			s.EvalProblem(w, r, err)
			return
		}
		runOrganization, orgErr := s.RecordedOrganization(r.Context(), k.Team)
		if orgErr != nil {
			s.EvalProblem(w, r, orgErr)
			return
		}
		run, _, err = s.Store().CreateAPIRun(r.Context(), store.EvalRun{ID: evaltypes.EvalID("run"), TeamID: k.Team, OrganizationID: runOrganization, Name: in.RunName, DatasetID: d.ID, Description: in.RunDescription, Metadata: in.RunMetadata, CreatedBy: "key:" + k.ID}, true, s.RequestID(r))
		if err != nil {
			s.EvalProblem(w, r, err)
			return
		}
	}
	if run.Origin != "api" {
		s.Problem(w, 409, "invalid_state", "Runs started in the console are executed by the gateway; link items only to runs opened through the API")
		return
	}
	version, err := s.Store().DatasetItemAt(r.Context(), d.ID, in.ItemID, run.DatasetAsOf)
	if errors.Is(err, store.ErrIdentityNotFound) {
		s.Problem(w, 404, "item_not_found", "Item not found in the dataset version of this run (the run reads the dataset at dataset_as_of)")
		return
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	item.RunID, item.Input, item.Expected = run.ID, version.Input, version.ExpectedOutput
	created, err := s.Store().LinkRunItem(r.Context(), item, publicRunMaxItems)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	status := 200
	if created {
		status = 201
	}
	out := toPublicRunItem(item)
	// gateway:problem-client the local created flag selects only success status 200 or 201
	corekit.WriteManagedJSON(w, status, map[string]any{"item": out, "run": map[string]string{"id": run.ID, "name": run.Name, "dataset_name": d.Name}})
}

// ledgerLinkWait bounds how long a run-item link waits for its request to
// reach the usage ledger. The ledger row is written after the response
// leaves, so a CI loop that links right after reading the answer (the
// documented flow) used to see request_not_found on a request that was fine;
// a test shortens it.
var ledgerLinkWait = 3 * time.Second

// awaitRequestLedger reads the ledger row of a request of the team,
// polling until the row exists for that team or ledgerLinkWait ends. An
// unknown request and another team's request take the same time.
func (s *module) awaitRequestLedger(ctx context.Context, requestID, team string) (store.LedgerRequest, error) {
	deadline := time.Now().Add(ledgerLinkWait)
	for {
		ledger, err := s.Store().RequestLedger(ctx, requestID)
		if err == nil && ledger.Team == team {
			return ledger, nil
		}
		if err != nil && !errors.Is(err, store.ErrIdentityNotFound) {
			return ledger, err
		}
		if !time.Now().Before(deadline) {
			return store.LedgerRequest{}, store.ErrIdentityNotFound
		}
		select {
		case <-ctx.Done():
			return store.LedgerRequest{}, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
