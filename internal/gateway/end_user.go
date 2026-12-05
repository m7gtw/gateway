package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"net/http"
)

const endUserHeader = "X-Gateway-End-User"

// captureHeaderEndUser applies the explicit header contract: an invalid value
// is rejected rather than silently dropped.
func (s *Server) captureHeaderEndUser(w http.ResponseWriter, r *http.Request) bool {
	values := r.Header.Values(endUserHeader)
	if len(values) == 0 || !s.current(r).Features["end_user_tracking"] {
		return true
	}
	if len(values) != 1 || !corekit.ValidEndUser(values[0]) {
		problem(w, 400, "invalid_end_user", "X-Gateway-End-User must be one value of 1–128 printable characters")
		return false
	}
	if u := usageFor(r); u != nil {
		u.endUser = values[0]
	}
	return true
}

// captureBodyEndUser reads the OpenAI "user" field when no header was sent.
// The field belongs to the provider contract and is forwarded unchanged, so
// an unusable value only leaves the end user unknown.
func (s *Server) captureBodyEndUser(r *http.Request, body map[string]json.RawMessage) {
	u := usageFor(r)
	if u == nil || u.endUser != "" || !s.current(r).Features["end_user_tracking"] {
		return
	}
	var v string
	if raw, ok := body["user"]; ok && json.Unmarshal(raw, &v) == nil && corekit.ValidEndUser(v) {
		u.endUser = v
	}
}

// captureHeaderSession groups the requests of one conversation or agent run.
// Like the end user, it is caller-declared metadata and never authorization.
func (s *Server) captureHeaderSession(w http.ResponseWriter, r *http.Request) bool {
	values := r.Header.Values(corekit.SessionHeader)
	if len(values) == 0 || !s.current(r).Features["session_tracking"] {
		return true
	}
	if len(values) != 1 || !corekit.ValidEndUser(values[0]) {
		problem(w, 400, "invalid_session_id", "X-Gateway-Session-Id must be one value of 1–128 printable characters")
		return false
	}
	if u := usageFor(r); u != nil {
		u.sessionID = values[0]
	}
	return true
}

const feedbackKeyHeader = "X-Gateway-Feedback-Key"

// captureHeaderFeedbackKey records the external ID feedback joins on
// (evaluation_results): stored on the request log row and the
// request span, never a usage tag, a metric label or an analytics
// dimension. With the flag off the header is ignored, as before.
func (s *Server) captureHeaderFeedbackKey(w http.ResponseWriter, r *http.Request) bool {
	values := r.Header.Values(feedbackKeyHeader)
	if len(values) == 0 || !evaltypes.ResultsOn(s.current(r)) {
		return true
	}
	if len(values) != 1 || !corekit.ValidFeedbackKey(values[0]) {
		problem(w, 400, "invalid_feedback_key", "X-Gateway-Feedback-Key must be one value of 1–200 printable ASCII characters without spaces")
		return false
	}
	if u := usageFor(r); u != nil {
		u.feedbackKey = values[0]
	}
	return true
}

// attemptCount reports upstream sends (retries and fallbacks included) under
// request_attempts; zero sends stay unknown rather than 0.
func attemptCount(c *config.Config, u *usageState) *int {
	if !c.Features["request_attempts"] || u == nil || u.attempts == 0 {
		return nil
	}
	n := u.attempts
	if n > 100 {
		n = 100
	}
	return &n
}
