package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/controlrepo"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// GitOps source of truth (gitops_source_of_truth). With
// gitops.source_of_truth: file the YAML wins for every object it declares:
// its console override is ignored on every reload, and writes to it are
// refused with 409 source_of_truth_file. Rows that exist only in the
// database keep working until an administrator applies a reviewed plan
// with gitops.prune on.

func (s *Server) gitopsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/source-of-truth", s.sourceOfTruthPlan)
	mux.HandleFunc("POST /api/admin/source-of-truth/apply", s.applySourceOfTruth)
}

// withoutFileOwnedOverrides returns a copy of the snapshot without the
// overrides of objects the YAML declares, when the file is the source of
// truth; the snapshot's own maps are never changed.
func (s *Server) withoutFileOwnedOverrides(snapshot controlrepo.Snapshot) controlrepo.Snapshot {
	if !s.base.SourceOfTruthFile() {
		return snapshot
	}
	declared := s.base.DeclaredIDs()
	owned := func(kind string) map[string]bool {
		set := map[string]bool{}
		for _, id := range declared[kind] {
			set[id] = true
		}
		return set
	}
	snapshot.Models = withoutOwned(snapshot.Models, owned("models"))
	snapshot.Providers = withoutOwned(snapshot.Providers, owned("providers"))
	snapshot.MCP = withoutOwned(snapshot.MCP, owned("mcp_servers"))
	snapshot.RatePolicies = withoutOwned(snapshot.RatePolicies, owned("rate_policies"))
	snapshot.AccessGroups = withoutOwned(snapshot.AccessGroups, owned("access_groups"))
	snapshot.Guardrails = withoutOwned(snapshot.Guardrails, owned("guardrails"))
	snapshot.Policies = withoutOwned(snapshot.Policies, owned("guardrail_policies"))
	snapshot.Agents = withoutOwned(snapshot.Agents, owned("agents"))
	snapshot.AlertChannels = withoutOwned(snapshot.AlertChannels, owned("alert_channels"))
	snapshot.Features = withoutOwned(snapshot.Features, owned("features"))
	if len(declared["price_book"]) > 0 {
		snapshot.PriceBook = nil
	}
	return snapshot
}

func withoutOwned[V any](rows map[string]V, owned map[string]bool) map[string]V {
	if rows == nil {
		return nil
	}
	out := make(map[string]V, len(rows))
	for id, v := range rows {
		if !owned[id] {
			out[id] = v
		}
	}
	return out
}

// SourceOfTruthPlan is the dry run: which console rows the file shadows,
// which exist only in the database, and the digest an apply must name.
type SourceOfTruthPlan struct {
	SourceOfTruth string                `json:"source_of_truth"`
	Prune         bool                  `json:"prune"`
	Version       int64                 `json:"version"`
	Kinds         []string              `json:"kinds"`
	Declared      map[string][]string   `json:"declared"`
	Shadowed      []store.SourceRemoval `json:"shadowed"`
	DatabaseOnly  []store.SourceRemoval `json:"database_only"`
	Digest        string                `json:"digest"`
}

func overrideIDs[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func buildSourceOfTruthPlan(base *config.Config, snapshot controlrepo.Snapshot) SourceOfTruthPlan {
	mode := "db"
	if base.SourceOfTruthFile() {
		mode = "file"
	}
	plan := SourceOfTruthPlan{SourceOfTruth: mode, Prune: mode == "file" && base.GitOps.Prune, Version: snapshot.Version, Kinds: config.GitOpsKinds, Declared: base.DeclaredIDs(), Shadowed: []store.SourceRemoval{}, DatabaseOnly: []store.SourceRemoval{}}
	rows := map[string][]string{
		"models": overrideIDs(snapshot.Models), "providers": overrideIDs(snapshot.Providers), "mcp_servers": overrideIDs(snapshot.MCP),
		"rate_policies": overrideIDs(snapshot.RatePolicies), "access_groups": overrideIDs(snapshot.AccessGroups), "guardrails": overrideIDs(snapshot.Guardrails),
		"guardrail_policies": overrideIDs(snapshot.Policies), "agents": overrideIDs(snapshot.Agents), "alert_channels": overrideIDs(snapshot.AlertChannels),
		"features": overrideIDs(snapshot.Features),
	}
	if snapshot.PriceBook != nil {
		rows["price_book"] = []string{"price_book"}
	}
	for _, kind := range config.GitOpsKinds {
		declared := map[string]bool{}
		for _, id := range plan.Declared[kind] {
			declared[id] = true
		}
		for _, id := range rows[kind] {
			if declared[id] {
				plan.Shadowed = append(plan.Shadowed, store.SourceRemoval{Kind: kind, ID: id, Reason: "shadowed"})
			} else {
				plan.DatabaseOnly = append(plan.DatabaseOnly, store.SourceRemoval{Kind: kind, ID: id, Reason: "database_only"})
			}
		}
	}
	digest := sha256.New()
	_ = json.NewEncoder(digest).Encode([]any{plan.SourceOfTruth, plan.Prune, plan.Version, plan.Shadowed, plan.DatabaseOnly})
	plan.Digest = hex.EncodeToString(digest.Sum(nil))
	return plan
}

// PlanSourceOfTruth computes the dry run against the stored control state.
func (s *Server) PlanSourceOfTruth(ctx context.Context) (SourceOfTruthPlan, error) {
	if s.store == nil {
		return SourceOfTruthPlan{}, errNoStorage
	}
	// The stored state only: a dry run reconciles nothing.
	snapshot, err := s.store.ControlSnapshot(ctx)
	if err != nil {
		return SourceOfTruthPlan{}, err
	}
	return buildSourceOfTruthPlan(s.base, snapshot), nil
}

var (
	errSourceOfTruthDB    = errors.New("the database is the source of truth")
	errSourceOfTruthStale = errors.New("the plan changed since the dry run")
)

// ApplySourceOfTruth deletes what a reviewed plan lists: the shadowed
// rows, and the database-only rows only when gitops.prune is on. The
// digest must match the current plan and the result must validate, or
// nothing changes.
func (s *Server) ApplySourceOfTruth(ctx context.Context, digest, requestID string) (SourceOfTruthPlan, int64, error) {
	if !s.base.SourceOfTruthFile() {
		return SourceOfTruthPlan{}, 0, errSourceOfTruthDB
	}
	snapshot, err := s.store.ControlSnapshot(ctx)
	if err != nil {
		return SourceOfTruthPlan{}, 0, err
	}
	plan := buildSourceOfTruthPlan(s.base, snapshot)
	if digest != plan.Digest {
		return plan, 0, errSourceOfTruthStale
	}
	removals := append([]store.SourceRemoval{}, plan.Shadowed...)
	if plan.Prune {
		removals = append(removals, plan.DatabaseOnly...)
		// The remaining configuration must still validate on its own.
		proposed := snapshot
		proposed.Models, proposed.Providers, proposed.MCP = maps.Clone(snapshot.Models), maps.Clone(snapshot.Providers), maps.Clone(snapshot.MCP)
		proposed.RatePolicies, proposed.AccessGroups, proposed.Guardrails = maps.Clone(snapshot.RatePolicies), maps.Clone(snapshot.AccessGroups), maps.Clone(snapshot.Guardrails)
		proposed.Policies, proposed.Agents, proposed.AlertChannels, proposed.Features = maps.Clone(snapshot.Policies), maps.Clone(snapshot.Agents), maps.Clone(snapshot.AlertChannels), maps.Clone(snapshot.Features)
		for _, r := range plan.DatabaseOnly {
			switch r.Kind {
			case "models":
				delete(proposed.Models, r.ID)
			case "providers":
				delete(proposed.Providers, r.ID)
			case "mcp_servers":
				delete(proposed.MCP, r.ID)
			case "rate_policies":
				delete(proposed.RatePolicies, r.ID)
			case "access_groups":
				delete(proposed.AccessGroups, r.ID)
			case "guardrails":
				delete(proposed.Guardrails, r.ID)
			case "guardrail_policies":
				delete(proposed.Policies, r.ID)
			case "agents":
				delete(proposed.Agents, r.ID)
			case "alert_channels":
				delete(proposed.AlertChannels, r.ID)
			case "features":
				delete(proposed.Features, r.ID)
			case "price_book":
				proposed.PriceBook = nil
			}
		}
		if err := s.ValidateControlSnapshot(proposed); err != nil {
			return plan, 0, &sourceOfTruthInvalid{err}
		}
	}
	version, err := s.store.ApplySourceOfTruth(ctx, removals, plan.Version, s.base.PriceBook, requestID)
	if errors.Is(err, store.ErrConflict) {
		return plan, 0, errSourceOfTruthStale
	}
	if err != nil {
		return plan, 0, err
	}
	if err := s.RefreshControl(ctx); err != nil {
		return plan, version, &sourceOfTruthCommitted{version, err}
	}
	after, err := s.PlanSourceOfTruth(ctx)
	if err != nil {
		return plan, version, &sourceOfTruthCommitted{version, err}
	}
	return after, version, nil
}

type sourceOfTruthInvalid struct{ err error }

// sourceOfTruthCommitted is a refresh failure after the apply committed.
type sourceOfTruthCommitted struct {
	version int64
	err     error
}

func (e *sourceOfTruthCommitted) Error() string { return e.err.Error() }

func (e *sourceOfTruthInvalid) Error() string {
	return "pruned configuration is invalid: " + e.err.Error()
}

func (s *Server) sourceOfTruthPlan(w http.ResponseWriter, r *http.Request) {
	if !s.gitopsReady(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	plan, err := s.PlanSourceOfTruth(ctx)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Control state unavailable", err)
		return
	}
	if session, _ := s.readSession(r); corekit.ScopedConsoleRole(session.Role) && corekit.OrganizationAdminsEnabled(s.current(r)) {
		plan = withoutTenantRows(plan)
	}
	writeCatalogJSON(w, 200, plan)
}

// withoutTenantRows is the plan a team-scoped session reads in
// multi-tenant mode: organization admins write rate policies on
// their own teams, so their IDs are an organization's data and leave the
// plan, as they leave the scoped configuration view. The digest and the
// control version go too: only a global administrator applies a plan, and
// the version moves when another organization writes a policy.
func withoutTenantRows(plan SourceOfTruthPlan) SourceOfTruthPlan {
	keep := func(rows []store.SourceRemoval) []store.SourceRemoval {
		out := []store.SourceRemoval{}
		for _, row := range rows {
			if row.Kind != "rate_policies" {
				out = append(out, row)
			}
		}
		return out
	}
	declared := map[string][]string{}
	for kind, ids := range plan.Declared {
		if kind != "rate_policies" {
			declared[kind] = ids
		}
	}
	plan.Declared, plan.Shadowed, plan.DatabaseOnly, plan.Digest, plan.Version = declared, keep(plan.Shadowed), keep(plan.DatabaseOnly), "", 0
	return plan
}

func (s *Server) applySourceOfTruth(w http.ResponseWriter, r *http.Request) {
	if !s.gitopsReady(w, r, true) {
		return
	}
	var input struct {
		Digest string `json:"digest"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF || len(input.Digest) != 64 {
		problem(w, 400, "invalid_request", "Send the digest of the dry run you reviewed")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	plan, version, err := s.ApplySourceOfTruth(ctx, input.Digest, requestIDOf(r))
	var invalid *sourceOfTruthInvalid
	var removal *store.SourceRemovalError
	var committed *sourceOfTruthCommitted
	switch {
	case errors.As(err, &committed):
		s.fail(w, r, 503, "configuration_unavailable", "The plan was applied at configuration version "+strconv.FormatInt(committed.version, 10)+"; this replica has not reloaded yet", committed.err)
	case errors.Is(err, errSourceOfTruthDB):
		problem(w, 409, "source_of_truth_db", "The database is the source of truth; set gitops.source_of_truth: file to apply a plan")
	case errors.Is(err, errSourceOfTruthStale):
		problem(w, 409, "plan_changed", "The configuration changed since the dry run; review the plan again. Nothing was applied")
	case errors.As(err, &invalid):
		problem(w, 422, "prune_invalid", invalid.Error()+"; nothing was applied")
	case errors.As(err, &removal):
		problem(w, 409, "prune_blocked", removal.Error()+"; nothing was applied")
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Source of truth apply failed", err)
	default:
		writeCatalogJSON(w, 200, map[string]any{"version": version, "plan": plan})
	}
}

func (s *Server) gitopsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.base.FeatureOn("gitops_source_of_truth") {
		problem(w, 404, "feature_disabled", "GitOps source of truth is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return false
	}
	return true
}

// fileOwnedRoutes maps each write route of a covered kind to that kind and
// the path value naming the object.
var fileOwnedRoutes = map[string][2]string{
	"PUT /api/admin/models/{id}":                                      {"models", "id"},
	"POST /api/admin/models/{id}/routing-versions/{version}/rollback": {"models", "id"},
	"DELETE /api/admin/models/{id}":                                   {"models", "id"},
	"POST /api/admin/models/{id}/unpublish":                           {"models", "id"},
	"PUT /api/admin/providers/{id}":                                   {"providers", "id"},
	"DELETE /api/admin/providers/{id}":                                {"providers", "id"},
	"PUT /api/admin/mcp/servers/{id}":                                 {"mcp_servers", "id"},
	"DELETE /api/admin/mcp/servers/{id}":                              {"mcp_servers", "id"},
	"PUT /api/admin/rate-policies/{id}":                               {"rate_policies", "id"},
	"DELETE /api/admin/rate-policies/{id}":                            {"rate_policies", "id"},
	"PUT /api/admin/access-groups/{id}":                               {"access_groups", "id"},
	"DELETE /api/admin/access-groups/{id}":                            {"access_groups", "id"},
	"PUT /api/admin/guardrails/{id}":                                  {"guardrails", "id"},
	"DELETE /api/admin/guardrails/{id}":                               {"guardrails", "id"},
	"PUT /api/admin/guardrail-policies/{id}":                          {"guardrail_policies", "id"},
	"DELETE /api/admin/guardrail-policies/{id}":                       {"guardrail_policies", "id"},
	"PUT /api/admin/agents/{agent_id}":                                {"agents", "agent_id"},
	"DELETE /api/admin/agents/{agent_id}":                             {"agents", "agent_id"},
	// The kill switch writes an agent override; a YAML agent's would be
	// discarded on reload, so it is refused rather than falsely accepted.
	"POST /api/admin/agents/{agent_id}/kill_switch": {"agents", "agent_id"},
	// A template applies as a policy with the template's ID.
	"POST /api/admin/guardrail-policies/templates/{id}/apply": {"guardrail_policies", "id"},
	"PUT /api/admin/alert-channels/{id}":                      {"alert_channels", "id"},
	"DELETE /api/admin/alert-channels/{id}":                   {"alert_channels", "id"},
	"PUT /api/admin/features/{id}":                            {"features", "id"},
	"DELETE /api/admin/features/{id}":                         {"features", "id"},
	"PUT /api/admin/price-book":                               {"price_book", ""},
	"DELETE /api/admin/price-book":                            {"price_book", ""},
}

// refuseFileOwnedWrite answers 409 to a write on an object the YAML owns.
func (s *Server) refuseFileOwnedWrite(w http.ResponseWriter, r *http.Request) bool {
	route, ok := fileOwnedRoutes[r.Pattern]
	if !ok || !s.base.SourceOfTruthFile() {
		return false
	}
	id := "price_book"
	if route[1] != "" {
		id = r.PathValue(route[1])
	}
	if !s.base.Declares(route[0], id) {
		return false
	}
	problem(w, 409, "source_of_truth_file", "The YAML is the source of truth for "+route[0]+" "+strconv.Quote(id)+" (gitops.source_of_truth: file); change the file and reload")
	return true
}
