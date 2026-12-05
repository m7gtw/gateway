package gateway

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

func (s *Server) promptsDetail(w http.ResponseWriter, r *http.Request) {
	if !s.promptsEnabled(w, r, false, false) {
		return
	}
	id, ok := promptIDFromRequest(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if session, _ := s.readSession(r); session.Role != "admin" {
		s.scopedPromptDetail(w, r, ctx, id, 0, false)
		return
	}
	entry, err := s.promptEntry(ctx, r, id)
	if err != nil {
		s.promptFailure(w, r, err)
		return
	}
	base, err := s.promptBase(r, id)
	if err != nil {
		s.promptFailure(w, r, err)
		return
	}
	if entry.CurrentRevision == 0 || (entry.Source == "yaml" && base.Definition != nil) {
		adminJSONResponse(w, map[string]any{"entry": entry, "prompt": base.Definition, "published_revision": entry.PublishedRevision})
		return
	}
	_, version, err := s.store.PromptDetail(ctx, id, 0)
	if err != nil {
		s.promptFailure(w, r, err)
		return
	}
	adminJSONResponse(w, map[string]any{"entry": entry, "prompt": version.Prompt, "published_revision": entry.PublishedRevision})
}

func (s *Server) promptsVersions(w http.ResponseWriter, r *http.Request) {
	if !s.promptsEnabled(w, r, false, false) {
		return
	}
	id, ok := promptIDFromRequest(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if session, _ := s.readSession(r); session.Role != "admin" {
		s.scopedPromptHistory(w, r, ctx, id)
		return
	}
	entry, err := s.promptEntry(ctx, r, id)
	if err != nil {
		s.promptFailure(w, r, err)
		return
	}
	versions := []store.PromptRevision{}
	if entry.CurrentRevision > 0 {
		versions, err = s.store.PromptVersions(ctx, id)
		if err != nil {
			s.promptFailure(w, r, err)
			return
		}
	}
	adminJSONResponse(w, map[string]any{"items": versions, "entry": entry})
}

func (s *Server) promptsVersion(w http.ResponseWriter, r *http.Request) {
	if !s.promptsEnabled(w, r, false, false) {
		return
	}
	id, ok := promptIDFromRequest(w, r)
	if !ok {
		return
	}
	revision, err := strconv.Atoi(r.PathValue("revision"))
	if err != nil || revision < 1 || revision > 100 {
		problem(w, 400, "invalid_revision", "Revision must be 1–100")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if session, _ := s.readSession(r); session.Role != "admin" {
		s.scopedPromptDetail(w, r, ctx, id, revision, true)
		return
	}
	_, version, err := s.store.PromptDetail(ctx, id, revision)
	if errors.Is(err, store.ErrPromptNotFound) {
		s.promptFailure(w, r, err)
		return
	}
	if err != nil {
		s.promptFailure(w, r, err)
		return
	}
	adminJSONResponse(w, version)
}
