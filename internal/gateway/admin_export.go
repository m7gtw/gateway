package gateway

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

const maxLogExportRows = 10000

// csvCell prevents spreadsheet applications from interpreting metadata as a
// formula, including after leading whitespace. CSV quoting alone is not enough.
func csvCell(value string) string {
	trimmed := strings.TrimLeft(value, " \t\r\n\ufeff")
	if trimmed != "" && strings.ContainsRune("=+-@", rune(trimmed[0])) {
		return "'" + value
	}
	return value
}

func (s *Server) adminLogsExport(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	session, _ := s.readSession(r)
	team, ok := recordedScope(w, r, s.current(r), session)
	if !ok {
		return
	}
	c := s.current(r)
	if !c.Features["request_logs"] || !c.Features["request_log_export"] || !c.Features["usage_analytics"] {
		problem(w, 404, "feature_disabled", "Request log export is disabled")
		return
	}
	if s.usageReader == nil {
		s.fail(w, r, 503, "storage_unavailable", "Log storage unavailable", errNoStorage)
		return
	}
	filter, ok := s.parseLogFilter(w, r, team)
	if !ok {
		return
	}
	filter.Limit = maxLogExportRows
	page, err := s.listUsage(r, filter, 15*time.Second)
	if page.ReadStore != nil {
		// The export follows the log page's store; the CSV has no column for it.
		w.Header().Set("X-Read-Store", page.ReadStore.Source)
	}
	if corekit.IsTraceQueryError(err) {
		s.logQueryFailure(w, r, err)
		return
	}
	if err != nil {
		s.failAs(w, r, "admin_logs_export_failed", 503, "storage_unavailable", "Log export unavailable", err)
		return
	}
	var output bytes.Buffer
	writer := csv.NewWriter(&output)
	headers := []string{"at", "request_id", "trace_id", "principal", "key_id", "team", "operation", "model", "provider", "status", "duration_ms", "input_tokens", "output_tokens"}
	if s.current(r).Features["usage_tags"] {
		headers = append(headers, "tags")
	}
	ownership := s.current(r).Features["identity_ownership"]
	if ownership {
		headers = append(headers, "owner_kind", "owner_id")
	}
	endUsers, timing := s.current(r).Features["end_user_tracking"], s.current(r).Features["request_timing"]
	if endUsers {
		headers = append(headers, "end_user")
	}
	if timing {
		headers = append(headers, "ttfb_ms")
	}
	sessions := s.current(r).Features["session_tracking"]
	if sessions {
		headers = append(headers, "session_id")
	}
	attempts := s.current(r).Features["request_attempts"]
	if attempts {
		headers = append(headers, "attempts")
	}
	// The model alias the client sent, beside the canonical model.
	aliases := s.current(r).FeatureOn("model_aliases")
	if aliases {
		headers = append(headers, "requested_model")
	}
	// The stored client address, only for sessions that may read
	// it, looked up for the already-authorized rows.
	var clientIPs map[store.ClientSourceKey]string
	if s.clientSourceReadable(r, session) {
		headers = append(headers, "client_ip")
		lookup, cancelLookup := context.WithTimeout(r.Context(), 5*time.Second)
		ips, lookupErr := s.clientSourcesOf(lookup, page.Items)
		cancelLookup()
		if lookupErr != nil {
			s.failAs(w, r, "admin_logs_export_failed", 503, "storage_unavailable", "Export temporarily unavailable", lookupErr)
			return
		}
		clientIPs = ips
	}
	if err := writer.Write(headers); err != nil {
		s.fail(w, r, 500, "export_failed", "Cannot create CSV", err)
		return
	}
	for _, event := range page.Items {
		input, outputTokens := "", ""
		if event.InputTokens != nil {
			input = strconv.FormatInt(*event.InputTokens, 10)
		}
		if event.OutputTokens != nil {
			outputTokens = strconv.FormatInt(*event.OutputTokens, 10)
		}
		row := []string{event.At.UTC().Format(time.RFC3339Nano), csvCell(event.RequestID), csvCell(event.TraceID), csvCell(event.Principal), csvCell(event.KeyID), csvCell(event.Team), csvCell(event.Operation), csvCell(event.Model), csvCell(event.Provider), strconv.Itoa(event.Status), strconv.FormatInt(event.DurationMS, 10), input, outputTokens}
		if s.current(r).Features["usage_tags"] {
			raw, _ := json.Marshal(event.Tags)
			if len(event.Tags) == 0 {
				raw = []byte("{}")
			}
			row = append(row, csvCell(string(raw)))
		}
		if ownership {
			row = append(row, csvCell(event.OwnerKind), csvCell(event.OwnerID))
		}
		if endUsers {
			row = append(row, csvCell(event.EndUser))
		}
		if timing {
			ttfbCell := ""
			if event.TTFBMS != nil {
				ttfbCell = strconv.FormatInt(*event.TTFBMS, 10)
			}
			row = append(row, ttfbCell)
		}
		if sessions {
			row = append(row, csvCell(event.SessionID))
		}
		if attempts {
			cell := ""
			if event.Attempts != nil {
				cell = strconv.Itoa(*event.Attempts)
			}
			row = append(row, cell)
		}
		if aliases {
			row = append(row, csvCell(event.RequestedModel))
		}
		if clientIPs != nil {
			row = append(row, clientIPs[store.ClientSourceKey{RequestID: event.RequestID, TraceID: event.TraceID, KeyID: event.KeyID}])
		}
		if err := writer.Write(row); err != nil {
			s.fail(w, r, 500, "export_failed", "Cannot create CSV", err)
			return
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		s.fail(w, r, 500, "export_failed", "Cannot create CSV", err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=\"m7gtw-requests.csv\"")
	w.Header().Set("Cache-Control", "no-store")
	if page.HasMore {
		w.Header().Set("X-Export-Truncated", "true")
	}
	_, _ = w.Write(output.Bytes())
}
