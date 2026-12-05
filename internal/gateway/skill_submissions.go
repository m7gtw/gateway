package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Skill submissions: members propose, the built-in scan runs before
// anything is stored as reviewable, and a global admin other than the
// submitter approves (publishing the scanned revision) or rejects. With
// skill_submissions on, every publication path also requires a passing scan
// of the exact revision; a failed or missing scan blocks it.

var submissionID = lazyregexp.New(`^sub_[a-f0-9]{24}$`)

func (s *Server) registerSkillSubmissionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/skill-submissions", s.skillSubmissionList)
	mux.HandleFunc("GET /api/admin/skill-submissions/{id}", s.skillSubmissionGet)
	mux.HandleFunc("POST /api/admin/skill-submissions", s.skillSubmissionCreate)
	mux.HandleFunc("POST /api/admin/skill-submissions/{id}/approve", s.skillSubmissionApprove)
	mux.HandleFunc("POST /api/admin/skill-submissions/{id}/reject", s.skillSubmissionReject)
}

func (s *Server) skillSubmissionsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	w.Header().Set("Cache-Control", "private, no-store")
	if !s.requireSession(w, r, write) {
		return false
	}
	c := s.current(r)
	if !c.Features["skill_registry"] || !c.Features["skill_management"] || !c.Features["skill_submissions"] {
		problem(w, 404, "feature_disabled", "Skill submissions are disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Skill registry unavailable", errNoStorage)
		return false
	}
	return true
}

func (s *Server) skillSubmissionFailure(w http.ResponseWriter, r *http.Request, e error) {
	switch {
	case errors.Is(e, store.ErrSkillSubmissionNotFound):
		problem(w, 404, "submission_not_found", "Skill submission not found")
	case errors.Is(e, store.ErrSkillSubmissionState):
		problem(w, 409, "submission_closed", "Only a pending submission with a passed scan can be approved, and only an open one rejected")
	case errors.Is(e, store.ErrSkillSelfReview):
		problem(w, 403, "self_review_forbidden", "The submitter cannot review their own submission")
	case errors.Is(e, store.ErrSkillScanFailed):
		problem(w, 409, "scan_failed", "The content scan did not pass; the revision cannot be published")
	default:
		s.skillFailure(w, r, e)
	}
}

// skillScanGate is the publication check shared by approval and direct
// publish: the current built-in scan of the exact revision must pass, and,
// under skill_signing, its signature must verify.
func (s *Server) skillScanGate(r *http.Request) func(config.SkillDefinition) error {
	c := s.current(r)
	signing := s.skillPublicationGate(r)
	if !c.Features["skill_submissions"] {
		return signing
	}
	return func(v config.SkillDefinition) error {
		if !config.ScanSkill(v).Passed {
			return store.ErrSkillScanFailed
		}
		if signing != nil {
			return signing(v)
		}
		return nil
	}
}

func (s *Server) skillSubmissionCreate(w http.ResponseWriter, r *http.Request) {
	if !s.skillSubmissionsReady(w, r, true) {
		return
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Skill submissions take no query parameters on create")
		return
	}
	raw, ok := readAdminJSONObject(w, r, config.MaxSkillJSONBytes)
	if !ok {
		return
	}
	var object map[string]json.RawMessage
	_ = json.Unmarshal(raw, &object)
	if len(object) != 1 || object["skill"] == nil {
		problem(w, 400, "invalid_request", "A submission body is exactly {\"skill\": {...}}")
		return
	}
	skill, err := config.DecodeSkillJSON(object["skill"])
	if err != nil {
		problem(w, 400, "invalid_skill_shape", "Skill fields must match the required UTF-8 JSON schema")
		return
	}
	if config.ValidateSkill(skill) != nil || skill.Published || skill.Disabled {
		problem(w, 422, "invalid_skill", "A bounded valid UTF-8 skill with published=false and disabled=false is required")
		return
	}
	if c := s.current(r); c.Features["skill_signing"] && skill.Signature != nil {
		if state, _ := c.SkillSigning.SkillSignatureState(skill); state != config.SkillSignatureVerified {
			problem(w, 422, "invalid_skill_signature", "The signature does not verify with a trusted publisher key ("+state+")")
			return
		}
	}
	scan := config.ScanSkill(skill)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, err := s.store.CreateSkillSubmission(ctx, s.current(r).Skills, skill, scan, telemetry.FromContext(r.Context()).RequestID)
	if err != nil {
		s.skillSubmissionFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
	adminJSONResponse(w, v)
}

func (s *Server) skillSubmissionList(w http.ResponseWriter, r *http.Request) {
	if !s.skillSubmissionsReady(w, r, false) {
		return
	}
	status, limit, offset, valid := submissionFilter(r.URL.RawQuery)
	if !valid {
		problem(w, 400, "invalid_filter", "Filters are status (pending|scan_failed|approved|rejected), limit 1-100 and offset 0-10000")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	page, err := s.store.SkillSubmissions(ctx, status, limit, offset)
	if err != nil {
		s.skillSubmissionFailure(w, r, err)
		return
	}
	adminJSONResponse(w, page)
}

// submissionFilter accepts only status, limit and offset, each at most once.
func submissionFilter(raw string) (string, int, int, bool) {
	q, err := url.ParseQuery(raw)
	status, limit, offset := "", 25, 0
	if err != nil {
		return status, limit, offset, false
	}
	for key, values := range q {
		if len(values) != 1 {
			return status, limit, offset, false
		}
		value := values[0]
		switch key {
		case "status":
			status = value
		case "limit", "offset":
			if value == "" || strings.Trim(value, "0123456789") != "" || len(value) > 5 {
				return status, limit, offset, false
			}
			n, _ := strconv.Atoi(value)
			if key == "limit" {
				limit = n
			} else {
				offset = n
			}
		default:
			return status, limit, offset, false
		}
	}
	valid := (status == "" || status == "pending" || status == "scan_failed" || status == "approved" || status == "rejected") && limit >= 1 && limit <= 100 && offset >= 0 && offset <= 10000
	return status, limit, offset, valid
}

func submissionPathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !submissionID.MatchString(id) || r.URL.RawQuery != "" {
		problem(w, 400, "invalid_id", "Invalid submission ID")
		return "", false
	}
	return id, true
}

func (s *Server) skillSubmissionGet(w http.ResponseWriter, r *http.Request) {
	if !s.skillSubmissionsReady(w, r, false) {
		return
	}
	id, ok := submissionPathID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, err := s.store.SkillSubmission(ctx, id)
	if err != nil {
		s.skillSubmissionFailure(w, r, err)
		return
	}
	adminJSONResponse(w, v)
}

// reviewBody reads {version[, reason]} with exact member names.
func reviewBody(w http.ResponseWriter, r *http.Request, reject bool) (int64, string, bool) {
	raw, ok := readAdminJSONObject(w, r, 16<<10)
	if !ok {
		return 0, "", false
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	var version int64
	var reason string
	for name, value := range fields {
		switch {
		case name == "version":
			if json.Unmarshal(value, &version) != nil {
				version = -1
			}
		case name == "reason" && reject:
			if json.Unmarshal(value, &reason) != nil {
				reason = ""
			}
		default:
			problem(w, 400, "invalid_request", "Review fields are version and, to reject, reason")
			return 0, "", false
		}
	}
	reason = strings.TrimSpace(reason)
	if version < 1 || (reject && (reason == "" || utf8.RuneCountInString(reason) > 500 || !utf8.ValidString(reason) || strings.ContainsRune(reason, 0))) {
		problem(w, 400, "invalid_request", "A positive submission version is required, and a 1-500 character reason to reject")
		return 0, "", false
	}
	return version, reason, true
}

func (s *Server) skillSubmissionApprove(w http.ResponseWriter, r *http.Request) {
	if !s.skillSubmissionsReady(w, r, true) {
		return
	}
	id, ok := submissionPathID(w, r)
	if !ok {
		return
	}
	version, _, ok := reviewBody(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, err := s.store.ApproveSkillSubmission(ctx, s.current(r).Skills, id, version, telemetry.FromContext(r.Context()).RequestID, s.skillScanGate(r))
	if err != nil {
		s.skillSubmissionFailure(w, r, err)
		return
	}
	s.hubSkills.reset()
	adminJSONResponse(w, v)
}

func (s *Server) skillSubmissionReject(w http.ResponseWriter, r *http.Request) {
	if !s.skillSubmissionsReady(w, r, true) {
		return
	}
	id, ok := submissionPathID(w, r)
	if !ok {
		return
	}
	version, reason, ok := reviewBody(w, r, true)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, err := s.store.RejectSkillSubmission(ctx, id, version, reason, telemetry.FromContext(r.Context()).RequestID)
	if err != nil {
		s.skillSubmissionFailure(w, r, err)
		return
	}
	adminJSONResponse(w, v)
}
