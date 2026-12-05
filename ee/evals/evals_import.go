package evals

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Batch dataset items: CSV import and items from traffic
// captures, besides one item at a time. Both write in a single transaction: an
// error on any row does not leave the dataset half written.

const (
	datasetImportMaxBytes = 1 << 20
	datasetImportMaxItems = 1000
)

// datasetForWrite resolves the dataset a batch writes to, enforcing the
// caller's team scope.
func (s *module) datasetForWrite(w http.ResponseWriter, r *http.Request) (store.EvalDataset, evaltypes.Scope, bool) {
	_, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return store.EvalDataset{}, scope, false
	}
	d, err := s.Store().GetDataset(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err == nil && !scope.All && !corekit.ContainsString(scope.Teams, d.TeamID) {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return d, scope, false
	}
	return d, scope, true
}

// importCell turns a cell into JSON: a cell that is valid JSON keeps its type
// (an object, a list, 42, true), anything else becomes a JSON string. An
// empty cell is absent.
func importCell(cell string) json.RawMessage {
	cell = strings.TrimSpace(cell)
	if cell == "" {
		return nil
	}
	if json.Valid([]byte(cell)) {
		return json.RawMessage(cell)
	}
	quoted, _ := json.Marshal(cell)
	return quoted
}

// importIsJSON tells the two import formats apart by the body: JSON when
// it starts with "[" (after a BOM and spaces), or with "{" under
// application/json (answered with the JSON importer's own error), unless
// the request says text/csv. The route took CSV before the JSON format
// existed, and clients send CSV under a default application/json, so the
// Content-Type alone does not decide; a CSV header cannot start with "["
// or "{" (no such column).
func importIsJSON(contentType string, body []byte) bool {
	mt, _, _ := mime.ParseMediaType(contentType)
	if mt == "text/csv" {
		return false
	}
	rest := strings.TrimLeft(strings.TrimPrefix(string(body), "\uFEFF"), " \t\r\n")
	return strings.HasPrefix(rest, "[") || mt == "application/json" && strings.HasPrefix(rest, "{")
}

// contentItemID derives a stable ID from the input, so importing the same
// file again versions the same items instead of duplicating them.
func contentItemID(prefix string, input []byte) string {
	sum := sha256.Sum256(input)
	return prefix + hex.EncodeToString(sum[:8])
}

func (s *module) importDatasetItems(w http.ResponseWriter, r *http.Request) {
	d, _, ok := s.datasetForWrite(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, datasetImportMaxBytes))
	if err != nil {
		s.Problem(w, 413, "invalid_request", "the CSV is limited to 1 MiB")
		return
	}
	// A BOM is dropped for both formats (the JSON decoder refuses it).
	body = bytes.TrimPrefix(body, []byte("\uFEFF"))
	if importIsJSON(r.Header.Get("Content-Type"), body) {
		s.importDatasetJSON(w, r, d, body)
		return
	}
	reader := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(body), "\uFEFF")))
	reader.FieldsPerRecord = -1
	rows, err := reader.ReadAll()
	if err != nil {
		s.Problem(w, 400, "invalid_request", "the CSV could not be parsed: "+err.Error())
		return
	}
	if len(rows) < 2 {
		s.Problem(w, 400, "invalid_request", "the CSV needs a header row and at least one item")
		return
	}
	if len(rows)-1 > datasetImportMaxItems {
		s.Problem(w, 400, "invalid_request", fmt.Sprintf("at most %d items per import", datasetImportMaxItems))
		return
	}
	column := map[string]int{}
	for i, name := range rows[0] {
		name = strings.ToLower(strings.TrimSpace(name))
		switch name {
		case "id", "input", "expected_output", "metadata":
			if _, dup := column[name]; dup {
				s.Problem(w, 400, "invalid_request", "column "+name+" appears twice")
				return
			}
			column[name] = i
		default:
			s.Problem(w, 400, "invalid_request", "unknown column "+name+"; use id, input, expected_output and metadata")
			return
		}
	}
	if _, ok := column["input"]; !ok {
		s.Problem(w, 400, "invalid_request", "the CSV needs an input column")
		return
	}
	get := func(row []string, name string) string {
		i, ok := column[name]
		if !ok || i >= len(row) {
			return ""
		}
		return row[i]
	}
	items := make([]store.EvalDatasetItem, 0, len(rows)-1)
	seen := map[string]int{}
	for n, row := range rows[1:] {
		line := n + 2 // header is line 1
		item := store.EvalDatasetItem{Input: importCell(get(row, "input")), ExpectedOutput: importCell(get(row, "expected_output")), Metadata: importCell(get(row, "metadata"))}
		if item.Input == nil {
			s.Problem(w, 400, "invalid_request", fmt.Sprintf("line %d: input is empty", line))
			return
		}
		if item.Metadata != nil && item.Metadata[0] != '{' {
			s.Problem(w, 400, "invalid_request", fmt.Sprintf("line %d: metadata must be a JSON object", line))
			return
		}
		item.ID = strings.TrimSpace(get(row, "id"))
		if item.ID == "" {
			item.ID = contentItemID("csv-", item.Input)
		}
		if !evaltypes.DatasetItemIDPattern.MatchString(item.ID) {
			s.Problem(w, 400, "invalid_request", fmt.Sprintf("line %d: item IDs are 1-64 characters: letters, digits, dash, underscore, dot", line))
			return
		}
		if first, dup := seen[item.ID]; dup {
			s.Problem(w, 400, "invalid_request", fmt.Sprintf("line %d repeats the item ID of line %d", line, first))
			return
		}
		seen[item.ID] = line
		if field := datasetSchemaViolation(d, item.Input, item.ExpectedOutput); field != "" {
			s.Problem(w, 400, "schema_violation", fmt.Sprintf("line %d: %s does not match the dataset schema", line, field))
			return
		}
		items = append(items, item)
	}
	session, _ := s.ReadSession(r)
	write := s.datasetWrite(r, session, d.TeamID, "csv", corekit.BoundText(strings.TrimSpace(r.URL.Query().Get("note")), 500))
	stampItems(write, items)
	saved, err := s.Store().WriteDatasetItems(r.Context(), d.ID, items, nil, write)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"imported": len(saved), "items": saved})
}

var errCaptureTeam = errors.New("capture belongs to another team")

// captureLookupError: the capture could not be looked up (storage), which
// says nothing about whether it exists.
type captureLookupError struct{ err error }

func (e captureLookupError) Error() string { return e.err.Error() }
func (e captureLookupError) Unwrap() error { return e.err }

// errCaptureUnreadable: the capture can no longer be decrypted.
var errCaptureUnreadable = errors.New("the capture can no longer be decrypted")

// datasetSchemaError: an item built from a capture does not fit the
// dataset's schema; field names the side that does not.
type datasetSchemaError struct{ field string }

func (e datasetSchemaError) Error() string {
	return e.field + " does not match the dataset schema"
}

// captureDatasetItem builds the dataset item of one captured request of
// the dataset's team, as the reader in ctx may read it (the import by a
// person, and a dataset automation in its owner's name): the sent view as
// the ladder shows it, never more; text and tool traffic only, whatever
// the reader may read, because the item is read by everyone who reads the
// team's evaluations and outlives the record and its attachments.
func (s *module) captureDatasetItem(ctx context.Context, d store.EvalDataset, requestID string, includeOutput, all bool, teams []string) (store.EvalDatasetItem, error) {
	var item store.EvalDatasetItem
	// The dataset's own team's capture of this ID; a capture only of
	// another team the reader reads answers errCaptureTeam (two
	// teams may each hold a capture of the same request ID).
	capture, err := s.Store().GetCapture(ctx, d.TeamID, requestID, all, teams)
	if errors.Is(err, store.ErrIdentityNotFound) {
		if _, other := s.Store().GetCapture(ctx, "", requestID, all, teams); other == nil {
			err = errCaptureTeam
		}
	}
	if err != nil {
		if !errors.Is(err, errCaptureTeam) && !errors.Is(err, store.ErrIdentityNotFound) {
			// The lookup itself failed: not "no capture".
			err = captureLookupError{err}
		}
		return item, err
	}
	content, err := s.ShownCapture(ctx, capture)
	switch {
	case err == nil:
	case errors.Is(err, evaltypes.ErrContentForbidden), errors.Is(err, evaltypes.ErrReadNotAudited), errors.Is(err, evaltypes.ErrCaptureTruncated), errors.Is(err, evaltypes.ErrCaptureNotForEvaluation):
		return item, err
	default:
		return item, errCaptureUnreadable
	}
	item.Input, _ = json.Marshal(map[string]json.RawMessage{"messages": s.ImportedMessages(content.Input)})
	if includeOutput {
		// A reviewer's correction is the better expected
		// output; the captured answer is the fallback.
		expected := content.Output
		if fixed, err := s.Store().ListScores(ctx, store.ScoreFilter{All: true, Name: correctionName, TargetType: "request", TargetID: requestID, Limit: 10}); err == nil {
			for _, sc := range fixed {
				if sc.DataType == "correction" && sc.TeamID == d.TeamID {
					expected = sc.StringVal
				}
			}
		}
		item.ExpectedOutput, _ = json.Marshal(expected)
	}
	item.Metadata, _ = json.Marshal(map[string]string{"source": "capture", "request_id": requestID, "model": capture.Model})
	item.ID = "req-" + requestID
	if !evaltypes.DatasetItemIDPattern.MatchString(item.ID) {
		item.ID = contentItemID("req-", []byte(requestID))
	}
	if field := datasetSchemaViolation(d, item.Input, item.ExpectedOutput); field != "" {
		return item, datasetSchemaError{field}
	}
	return item, nil
}

func (s *module) datasetItemsFromCaptures(w http.ResponseWriter, r *http.Request) {
	d, scope, ok := s.datasetForWrite(w, r)
	if !ok {
		return
	}
	var in struct {
		RequestIDs    []string `json:"request_ids"`
		IncludeOutput *bool    `json:"include_output"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.RequestIDs) == 0 || len(in.RequestIDs) > 100 {
		s.Problem(w, 400, "invalid_request", "request_ids takes 1 to 100 captured request IDs")
		return
	}
	// The captured answer becomes the expected output unless the caller opts
	// out; a reviewer usually corrects it afterwards.
	includeOutput := in.IncludeOutput == nil || *in.IncludeOutput
	items := make([]store.EvalDatasetItem, 0, len(in.RequestIDs))
	seen := map[string]bool{}
	// Copying a content record into a dataset is a read of it by the
	// session's user: audited before it is decrypted.
	session, _ := s.ReadSession(r)
	rctx, err := s.WithEvalReader(r.Context(), s.Config(r), session, s.RequestID(r))
	if err != nil {
		s.Fail(w, r, 503, "storage_unavailable", "Content reader grants unavailable", err)
		return
	}
	for _, requestID := range in.RequestIDs {
		if seen[requestID] {
			continue
		}
		seen[requestID] = true
		item, err := s.captureDatasetItem(rctx, d, requestID, includeOutput, scope.All, scope.Teams)
		var schema datasetSchemaError
		var lookup captureLookupError
		switch {
		case err == nil:
		case errors.Is(err, errCaptureTeam):
			s.Problem(w, 409, "capture_team_mismatch", "capture "+requestID+" belongs to another team than the dataset")
			return
		case errors.Is(err, store.ErrIdentityNotFound), errors.As(err, &lookup):
			s.Problem(w, 404, "not_found", "capture "+requestID+" not found or expired")
			return
		case errors.Is(err, evaltypes.ErrContentForbidden):
			s.Problem(w, 403, "content_read_forbidden", "Importing this team's captured content requires content_sent:read")
			return
		case errors.Is(err, evaltypes.ErrReadNotAudited):
			s.Fail(w, r, 503, "storage_unavailable", "The read could not be recorded in the audit log", err)
			return
		case errors.Is(err, evaltypes.ErrCaptureTruncated), errors.Is(err, evaltypes.ErrCaptureNotForEvaluation):
			s.Problem(w, 409, "capture_unreadable", "capture "+requestID+" cannot be read for evaluation: "+err.Error())
			return
		case errors.As(err, &schema):
			s.Problem(w, 400, "schema_violation", "capture "+requestID+": "+schema.field+" does not match the dataset schema")
			return
		default:
			s.Problem(w, 409, "capture_unreadable", "capture "+requestID+" can no longer be decrypted")
			return
		}
		items = append(items, item)
	}
	write := s.datasetWrite(r, session, d.TeamID, "capture", "")
	stampItems(write, items)
	saved, err := s.Store().WriteDatasetItems(r.Context(), d.ID, items, nil, write)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	corekit.WriteManagedJSON(w, 200, map[string]any{"added": len(saved), "items": saved})
}

// importDatasetJSON imports a JSON array of items ({id?, input,
// expected_output?, metadata?}), the dataset export's own format,
// with the CSV import's rules: at most 1000 items,
// metadata an object, one bad item rejects the whole array.
func (s *module) importDatasetJSON(w http.ResponseWriter, r *http.Request, d store.EvalDataset, body []byte) {
	var rows []struct {
		ID             string          `json:"id"`
		Input          json.RawMessage `json:"input"`
		ExpectedOutput json.RawMessage `json:"expected_output"`
		Metadata       json.RawMessage `json:"metadata"`
	}
	if err := json.Unmarshal(body, &rows); err != nil || len(rows) == 0 {
		s.Problem(w, 400, "invalid_request", "the JSON is an array of 1 or more items {id, input, expected_output, metadata}")
		return
	}
	if len(rows) > datasetImportMaxItems {
		s.Problem(w, 400, "invalid_request", fmt.Sprintf("at most %d items per import", datasetImportMaxItems))
		return
	}
	items := make([]store.EvalDatasetItem, 0, len(rows))
	seen := map[string]int{}
	for n, row := range rows {
		at := n + 1
		if len(row.Input) == 0 || string(row.Input) == "null" {
			s.Problem(w, 400, "invalid_request", fmt.Sprintf("item %d: input is empty", at))
			return
		}
		if len(row.Metadata) > 0 && string(row.Metadata) != "null" && row.Metadata[0] != '{' {
			s.Problem(w, 400, "invalid_request", fmt.Sprintf("item %d: metadata must be a JSON object", at))
			return
		}
		item := store.EvalDatasetItem{ID: strings.TrimSpace(row.ID), Input: row.Input, ExpectedOutput: row.ExpectedOutput, Metadata: row.Metadata}
		if string(item.ExpectedOutput) == "null" {
			item.ExpectedOutput = nil
		}
		if string(item.Metadata) == "null" {
			item.Metadata = nil
		}
		if item.ID == "" {
			item.ID = contentItemID("json-", item.Input)
		}
		if !evaltypes.DatasetItemIDPattern.MatchString(item.ID) {
			s.Problem(w, 400, "invalid_request", fmt.Sprintf("item %d: item IDs are 1-64 characters: letters, digits, dash, underscore, dot", at))
			return
		}
		if first, dup := seen[item.ID]; dup {
			s.Problem(w, 400, "invalid_request", fmt.Sprintf("item %d repeats the item ID of item %d", at, first))
			return
		}
		seen[item.ID] = at
		if field := datasetSchemaViolation(d, item.Input, item.ExpectedOutput); field != "" {
			s.Problem(w, 400, "schema_violation", fmt.Sprintf("item %d: %s does not match the dataset schema", at, field))
			return
		}
		items = append(items, item)
	}
	session, _ := s.ReadSession(r)
	write := s.datasetWrite(r, session, d.TeamID, "csv", corekit.BoundText(strings.TrimSpace(r.URL.Query().Get("note")), 500))
	stampItems(write, items)
	saved, err := s.Store().WriteDatasetItems(r.Context(), d.ID, items, nil, write)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"imported": len(saved), "items": saved})
}
