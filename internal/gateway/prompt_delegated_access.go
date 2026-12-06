package gateway

import (
	"context"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

// Delegated prompt authoring (prompt_scoped_write, prompt_scoped_publish):
// what a team role may write, and the context its writes run in. The logic
// is the Enterprise module's (ee/promptscoped); these are the gates.

func (s *Server) promptAccess(ctx context.Context, r *http.Request) (store.PromptDelegatedAccess, error) {
	session, _ := s.readSession(r)
	if eehooks.PromptAccess == nil || !s.current(r).Features["prompt_scoped_write"] || (session.Role != "user" && session.Role != "team_admin") {
		return store.PromptDelegatedAccess{Teams: []string{}, Prompts: map[store.PromptRef]store.PromptActions{}}, nil
	}
	return eehooks.PromptAccess(serverHost{s}, ctx, r)
}

func (s *Server) withPromptActions(ctx context.Context, r *http.Request, entries []promptEntry) ([]promptEntry, error) {
	session, _ := s.readSession(r)
	// Existing read-only profiles remain independent of the new authoring state.
	if session.Role == "admin" || !s.current(r).Features["prompt_scoped_write"] {
		return entries, nil
	}
	access, e := s.promptAccess(ctx, r)
	if e != nil {
		return nil, e
	}
	for i := range entries {
		actions := access.Prompts[store.PromptRef{Team: entries[i].Team, ID: entries[i].ID}]
		entries[i].Actions = &actions
	}
	return entries, nil
}

func (s *Server) promptWriteContext(w http.ResponseWriter, r *http.Request) (context.Context, context.CancelFunc, bool) {
	budget, cancelBudget := s.adminStoreContext(r.Context(), 5*time.Second)
	session, _ := s.readSession(r)
	if session.Role == "admin" {
		return budget, cancelBudget, true
	}
	if eehooks.ScopedPromptWriteContext == nil {
		cancelBudget()
		problem(w, 404, "feature_disabled", "Scoped prompt writing is disabled")
		return nil, func() {}, false
	}
	return eehooks.ScopedPromptWriteContext(serverHost{s}, w, r, budget, cancelBudget)
}

// pinRequestConfig makes c the configuration the rest of the request reads.
func pinRequestConfig(r *http.Request, ctx context.Context, c *config.Config) {
	*r = *r.WithContext(context.WithValue(ctx, configContextKey{}, c))
}
