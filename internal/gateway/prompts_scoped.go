package gateway

import (
	"context"
	"net/http"

	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

// Team-scoped prompt reading (prompt_scoped_read, prompt_entitlements): the
// registry as a team role sees it, under its teams and its plan. The
// projections are the Enterprise module's (ee/promptscoped); promptsEnabled
// refuses a scoped reader before these are reached when the flag is off.

func (s *Server) scopedPromptEntries(ctx context.Context, r *http.Request, teams []string) ([]promptEntry, error) {
	if eehooks.ScopedPromptEntries == nil {
		return []promptEntry{}, nil
	}
	return eehooks.ScopedPromptEntries(serverHost{s}, ctx, r, teams)
}

func (s *Server) scopedPromptDetail(w http.ResponseWriter, r *http.Request, ctx context.Context, id string, revision int, historical bool) {
	if eehooks.ScopedPromptDetail == nil {
		s.promptFailure(w, r, store.ErrPromptNotFound)
		return
	}
	eehooks.ScopedPromptDetail(serverHost{s}, w, r, ctx, id, revision, historical)
}

func (s *Server) scopedPromptHistory(w http.ResponseWriter, r *http.Request, ctx context.Context, id string) {
	if eehooks.ScopedPromptHistory == nil {
		s.promptFailure(w, r, store.ErrPromptNotFound)
		return
	}
	eehooks.ScopedPromptHistory(serverHost{s}, w, r, ctx, id)
}
