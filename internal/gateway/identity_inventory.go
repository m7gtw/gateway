package gateway

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// The query is deliberately closed: misspelled filters must not silently widen
// an identity inventory. Membership is never accepted from query parameters.
func parseInventoryQuery(rawQuery, kind string) (store.InventoryFilter, error) {
	f := store.InventoryFilter{Limit: 25}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return f, store.ErrInventoryFilter
	}
	allowed := map[string]bool{"limit": true, "offset": true, "search": true, "team_id": true, "status": true, "sort": true, "order": true}
	switch kind {
	case "keys":
		allowed["kind"] = true
		allowed["organization_id"], allowed["project_id"], allowed["owner_id"], allowed["created_by"] = true, true, true, true
	case "teams":
		allowed["source"], allowed["organization_id"] = true, true
	case "users":
		allowed["role"] = true
	default:
		return f, store.ErrInventoryFilter
	}
	for name, values := range q {
		if !allowed[name] || len(values) != 1 {
			return f, store.ErrInventoryFilter
		}
	}
	for name, target := range map[string]*int{"limit": &f.Limit, "offset": &f.Offset} {
		if values, exists := q[name]; exists {
			// Avoid accepting whitespace, signs or alternate integer syntax.
			if values[0] == "" {
				return f, store.ErrInventoryFilter
			}
			for _, digit := range values[0] {
				if digit < '0' || digit > '9' {
					return f, store.ErrInventoryFilter
				}
			}
			*target, err = strconv.Atoi(values[0])
			if err != nil {
				return f, store.ErrInventoryFilter
			}
		}
	}
	f.Search, f.TeamID, f.Status = q.Get("search"), q.Get("team_id"), q.Get("status")
	f.Kind, f.Source, f.Role = q.Get("kind"), q.Get("source"), q.Get("role")
	f.OrganizationID, f.ProjectID, f.OwnerID, f.CreatedBy = q.Get("organization_id"), q.Get("project_id"), q.Get("owner_id"), q.Get("created_by")
	f.Sort, f.Order = q.Get("sort"), q.Get("order")
	if f.TeamID != "" && !corekit.SafeIdentityID.MatchString(f.TeamID) {
		return f, store.ErrInventoryFilter
	}
	return f, store.ValidateInventoryFilter(kind, f)
}

func (s *Server) inventoryRequest(w http.ResponseWriter, r *http.Request, kind, feature string) (store.InventoryFilter, []string, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.identityEnabled(w, r, "identity_inventory", false) {
		return store.InventoryFilter{}, nil, false
	}
	if !s.current(r).Features[feature] {
		problem(w, http.StatusNotFound, "feature_disabled", "Identity management feature is disabled")
		return store.InventoryFilter{}, nil, false
	}
	f, err := parseInventoryQuery(r.URL.RawQuery, kind)
	if err != nil {
		problem(w, http.StatusBadRequest, "invalid_inventory_filter", "Invalid identity inventory filters")
		return f, nil, false
	}
	session, _ := s.readSession(r) // requireSession pinned this request's authorization snapshot.
	if !corekit.ScopedConsoleRole(session.Role) {
		return f, nil, true
	}
	if f.Status == "deleted" {
		problem(w, http.StatusForbidden, "role_forbidden", "Deleted identities require global inventory access")
		return f, nil, false
	}
	if f.TeamID != "" {
		allowed := false
		for _, teamID := range session.TeamIDs {
			allowed = allowed || teamID == f.TeamID
		}
		if !allowed {
			problem(w, http.StatusForbidden, "team_forbidden", "This team is outside the session membership")
			return f, nil, false
		}
	}
	// Empty memberships must be a non-nil, deny-all scope, never global nil.
	return f, append([]string{}, session.TeamIDs...), true
}

func (s *Server) inventoryResponse(w http.ResponseWriter, r *http.Request, page any, err error) {
	if err != nil {
		s.fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Identity inventory unavailable", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(page)
}

func (s *Server) keyInventory(w http.ResponseWriter, r *http.Request) {
	f, scope, ok := s.inventoryRequest(w, r, "keys", "identity_management")
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	session, _ := s.readSession(r)
	page, err := s.store.ListManagedKeyInventory(store.WithOrganizationScope(ctx, session.OrganizationID), f, scope)
	s.inventoryResponse(w, r, page, err)
}

func (s *Server) teamInventory(w http.ResponseWriter, r *http.Request) {
	f, scope, ok := s.inventoryRequest(w, r, "teams", "team_management")
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	page, err := s.store.ListTeamInventory(ctx, f, scope)
	for i := range page.Items {
		withYAMLRequire(s.current(r), &page.Items[i].Team)
	}
	if err == nil && s.current(r).Features["team_policy_enforcement"] {
		ids := make([]string, len(page.Items))
		for i := range page.Items {
			ids[i] = page.Items[i].ID
		}
		overrides, policyErr := s.store.TeamPolicyOverrides(ctx, ids)
		if policyErr != nil {
			err = policyErr
		} else {
			for i := range page.Items {
				policy := baseTeamPolicy(s.current(r), page.Items[i].ID)
				view := &store.TeamPolicyView{AllowedModels: []string{}, Scopes: []string{}, Source: "default"}
				if policy != nil {
					view.Source = "yaml"
				}
				if override, exists := overrides[page.Items[i].ID]; exists {
					policy, view.Source = &override, "console"
				}
				if policy != nil {
					view.AllowedModels = append(view.AllowedModels, policy.AllowedModels...)
					view.Scopes = append(view.Scopes, policy.Scopes...)
				}
				page.Items[i].Policy = view
			}
		}
	}
	s.inventoryResponse(w, r, page, err)
}

func (s *Server) userInventory(w http.ResponseWriter, r *http.Request) {
	f, _, ok := s.inventoryRequest(w, r, "users", "console_users")
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	page, err := s.store.ListConsoleUserInventory(ctx, f)
	s.inventoryResponse(w, r, page, err)
}
