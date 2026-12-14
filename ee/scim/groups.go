package scim

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// SCIM Groups: the IdP manages groups and their members; the
// console decides which group, if any, maps to a team. An unbound group is
// stored and grants nothing.

const scimGroupSchema = "urn:ietf:params:scim:schemas:core:2.0:Group"

func init() {
	g := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.SCIMRoute {
		return route(pattern, func(m *module) http.HandlerFunc {
			next := handler(m)
			return m.scim(func(w http.ResponseWriter, r *http.Request) {
				if !m.h.Config(r).Features["scim_groups"] {
					scimError(w, 404, "", "SCIM groups are disabled")
					return
				}
				next(w, r.WithContext(store.WithAuditActor(r.Context(), "scim")))
			})
		})
	}
	eehooks.SCIMRoutes = append(eehooks.SCIMRoutes,
		g("GET /scim/v2/Groups", func(m *module) http.HandlerFunc { return m.scimListGroups }),
		g("POST /scim/v2/Groups", func(m *module) http.HandlerFunc { return m.scimCreateGroup }),
		g("GET /scim/v2/Groups/{id}", func(m *module) http.HandlerFunc { return m.scimGetGroup }),
		g("PUT /scim/v2/Groups/{id}", func(m *module) http.HandlerFunc { return m.scimPutGroup }),
		g("PATCH /scim/v2/Groups/{id}", func(m *module) http.HandlerFunc { return m.scimPatchGroup }),
		g("DELETE /scim/v2/Groups/{id}", func(m *module) http.HandlerFunc { return m.scimDeleteGroup }),
		route("GET /scim/v2/ResourceTypes", func(m *module) http.HandlerFunc { return m.scim(m.scimResourceTypes) }),
		route("GET /api/admin/scim-groups", func(m *module) http.HandlerFunc { return m.adminListSCIMGroups }),
		route("PUT /api/admin/scim-groups/{id}/team", func(m *module) http.HandlerFunc { return m.adminBindSCIMGroup }),
	)
}

func (m *module) scimResourceTypes(w http.ResponseWriter, r *http.Request) {
	types := []map[string]any{{"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:ResourceType"}, "id": "User", "name": "User", "endpoint": "/Users", "schema": scimUserSchema}}
	if m.h.Config(r).Features["scim_groups"] {
		types = append(types, map[string]any{"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:ResourceType"}, "id": "Group", "name": "Group", "endpoint": "/Groups", "schema": scimGroupSchema})
	}
	scimJSON(w, 200, map[string]any{"schemas": []string{scimListSchema}, "totalResults": len(types), "itemsPerPage": len(types), "startIndex": 1, "Resources": types})
}

func scimGroupResource(g store.SCIMGroup, withMembers bool) map[string]any {
	v := map[string]any{
		"schemas":     []string{scimGroupSchema},
		"id":          g.ID,
		"displayName": g.DisplayName,
		"meta":        map[string]any{"resourceType": "Group", "created": g.CreatedAt, "lastModified": g.UpdatedAt, "location": "/scim/v2/Groups/" + g.ID},
	}
	if g.ExternalID != "" {
		v["externalId"] = g.ExternalID
	}
	if withMembers {
		members := []map[string]string{}
		for _, id := range g.Members {
			members = append(members, map[string]string{"value": id, "$ref": "/scim/v2/Users/" + id, "type": "User"})
		}
		v["members"] = members
	}
	return v
}

var scimGroupFilter = lazyregexp.New(`^(?i:(displayName|externalId))\s+(?i:eq)\s+"((?:[^"\\]|\\.){1,255})"$`)

func (m *module) scimListGroups(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var displayName, externalID string
	if f := strings.TrimSpace(q.Get("filter")); f != "" {
		match := scimGroupFilter.FindStringSubmatch(f)
		if match == nil {
			scimError(w, 400, "invalidFilter", "Only displayName eq or externalId eq filters are supported")
			return
		}
		value := strings.ReplaceAll(match[2], `\"`, `"`)
		if strings.EqualFold(match[1], "displayName") {
			displayName = value
		} else {
			externalID = value
		}
	}
	start, _ := strconv.Atoi(q.Get("startIndex"))
	count, err := strconv.Atoi(q.Get("count"))
	if start < 1 {
		start = 1
	}
	if err != nil || count < 0 || count > scimMaxResults {
		count = scimMaxResults
	}
	withMembers := !strings.Contains(strings.ToLower(q.Get("excludedAttributes")), "members")
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	groups, total, err := m.h.Store().ListSCIMGroups(ctx, displayName, externalID, start-1, count)
	if err != nil {
		m.scimFailure(w, r, 503, "Group storage unavailable", err)
		return
	}
	resources := []map[string]any{}
	for _, g := range groups {
		resources = append(resources, scimGroupResource(g, withMembers))
	}
	scimJSON(w, 200, map[string]any{"schemas": []string{scimListSchema}, "totalResults": total, "itemsPerPage": len(resources), "startIndex": start, "Resources": resources})
}

func (m *module) scimGetGroup(w http.ResponseWriter, r *http.Request) {
	g, err := m.h.Store().SCIMGroupByID(r.Context(), r.PathValue("id"))
	if err != nil {
		m.scimGroupFailure(w, r, err)
		return
	}
	scimJSON(w, 200, scimGroupResource(g, !strings.Contains(strings.ToLower(r.URL.Query().Get("excludedAttributes")), "members")))
}

type scimMember struct {
	Value string `json:"value"`
}

func memberIDs(in []scimMember) []string {
	out := make([]string, 0, len(in))
	for _, member := range in {
		out = append(out, member.Value)
	}
	return out
}

func (m *module) scimGroupFailure(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrSCIMGroupNotFound):
		scimError(w, 404, "", "Group not found")
	case errors.Is(err, store.ErrSCIMGroupConflict):
		scimError(w, 409, "uniqueness", "displayName or externalId already in use")
	case errors.Is(err, store.ErrSCIMMemberUnknown):
		scimError(w, 400, "invalidValue", "Members must be users provisioned by SCIM")
	default:
		m.scimFailure(w, r, 503, "Group storage unavailable", err)
	}
}

func (m *module) scimCreateGroup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DisplayName string       `json:"displayName"`
		ExternalID  string       `json:"externalId"`
		Members     []scimMember `json:"members"`
	}
	if !decodeSCIM(w, r, &in) {
		return
	}
	if !scimText(in.DisplayName, 255) || (in.ExternalID != "" && !scimText(in.ExternalID, 255)) || len(in.Members) > 10000 {
		scimError(w, 400, "invalidValue", "displayName is required (1-255 printable characters)")
		return
	}
	// The group change and its team sync are one admin store step, under
	// its named bound.
	step, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	sync, ok := m.scimTeamSync(step, w, r)
	if !ok {
		return
	}
	g, err := m.h.Store().CreateSCIMGroup(step, in.DisplayName, in.ExternalID, memberIDs(in.Members), m.h.RequestID(r), sync)
	if err != nil {
		m.scimGroupFailure(w, r, err)
		return
	}
	m.logSCIMTeamSync(r, sync)
	scimJSON(w, 201, scimGroupResource(g, true))
}

func (m *module) scimPutGroup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DisplayName string       `json:"displayName"`
		Members     []scimMember `json:"members"`
	}
	if !decodeSCIM(w, r, &in) {
		return
	}
	if !scimText(in.DisplayName, 255) {
		scimError(w, 400, "invalidValue", "displayName is required")
		return
	}
	// The group change and its team sync are one admin store step, under
	// its named bound.
	step, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	sync, ok := m.scimTeamSync(step, w, r)
	if !ok {
		return
	}
	g, err := m.h.Store().UpdateSCIMGroup(step, r.PathValue("id"), &in.DisplayName, memberIDs(in.Members), nil, nil, m.h.RequestID(r), sync)
	if err != nil {
		m.scimGroupFailure(w, r, err)
		return
	}
	m.logSCIMTeamSync(r, sync)
	scimJSON(w, 200, scimGroupResource(g, true))
}

// members[value eq "id"] as Entra ID and Okta send for a single removal.
var scimMemberPath = lazyregexp.New(`^(?i:members)\[(?i:value)\s+(?i:eq)\s+"([^"]{1,255})"\]$`)

func (m *module) scimPatchGroup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Operations []struct {
			Op    string          `json:"op"`
			Path  string          `json:"path"`
			Value json.RawMessage `json:"value"`
		} `json:"Operations"`
	}
	if !decodeSCIM(w, r, &in) {
		return
	}
	if len(in.Operations) == 0 || len(in.Operations) > 100 {
		scimError(w, 400, "invalidSyntax", "PatchOp needs 1-100 Operations")
		return
	}
	var displayName *string
	// Operations apply in order (RFC 7644 section 3.5.2). Until one sets the whole
	// list, members holds what each touched member ends as (true: in the
	// group) on top of the stored list; once one does, set is the list and
	// later operations change it.
	members := map[string]bool{}
	var set map[string]bool
	replaceAll := func(ids []string) {
		set = map[string]bool{}
		for _, id := range ids {
			set[id] = true
		}
		clear(members)
	}
	apply := func(in bool, ids ...string) {
		for _, id := range ids {
			switch {
			case set == nil:
				members[id] = in
			case in:
				set[id] = true
			default:
				delete(set, id)
			}
		}
	}
	readMembers := func(raw json.RawMessage) ([]string, bool) {
		var list []scimMember
		if len(raw) == 0 || string(raw) == "null" {
			return []string{}, true
		}
		if json.Unmarshal(raw, &list) != nil {
			var one scimMember
			if json.Unmarshal(raw, &one) != nil {
				return nil, false
			}
			list = []scimMember{one}
		}
		return memberIDs(list), true
	}
	for _, op := range in.Operations {
		kind := strings.ToLower(op.Op)
		path := strings.TrimSpace(op.Path)
		switch {
		case kind == "remove" && scimMemberPath.MatchString(path):
			apply(false, scimMemberPath.FindStringSubmatch(path)[1])
		case kind == "remove" && strings.EqualFold(path, "members") && (len(op.Value) == 0 || string(op.Value) == "null"):
			// No value and no filter on a multi-valued attribute: every
			// member is removed (RFC 7644 section 3.5.2.2).
			replaceAll(nil)
		case strings.EqualFold(path, "members"):
			ids, ok := readMembers(op.Value)
			if !ok {
				scimError(w, 400, "invalidValue", "members must be a list of {value}")
				return
			}
			switch kind {
			case "add":
				apply(true, ids...)
			case "remove":
				apply(false, ids...)
			case "replace":
				replaceAll(ids)
			default:
				scimError(w, 400, "invalidSyntax", "op must be add, remove or replace")
				return
			}
		case strings.EqualFold(path, "displayName"):
			var name string
			if kind != "replace" || json.Unmarshal(op.Value, &name) != nil || !scimText(name, 255) {
				scimError(w, 400, "invalidValue", "displayName must be replaced by a string")
				return
			}
			displayName = &name
		case path == "" && kind == "replace":
			// Entra ID sends {"op":"replace","value":{"displayName":...}}.
			var obj struct {
				DisplayName *string         `json:"displayName"`
				Members     json.RawMessage `json:"members"`
			}
			if json.Unmarshal(op.Value, &obj) != nil {
				scimError(w, 400, "invalidValue", "Operation value must be an object when path is empty")
				return
			}
			if obj.DisplayName != nil {
				if !scimText(*obj.DisplayName, 255) {
					scimError(w, 400, "invalidValue", "displayName must be 1-255 printable characters")
					return
				}
				displayName = obj.DisplayName
			}
			if len(obj.Members) > 0 {
				ids, ok := readMembers(obj.Members)
				if !ok {
					scimError(w, 400, "invalidValue", "members must be a list of {value}")
					return
				}
				replaceAll(ids)
			}
		case strings.EqualFold(path, "externalId"):
			// Accepted and kept stable: the externalId set at creation is
			// what the IdP reconciles on.
		default:
			scimError(w, 400, "invalidPath", "Only members and displayName can be changed")
			return
		}
	}
	var replace, add, remove []string
	if set != nil {
		replace = make([]string, 0, len(set))
		for id := range set {
			replace = append(replace, id)
		}
	}
	for id, in := range members {
		if in {
			add = append(add, id)
		} else {
			remove = append(remove, id)
		}
	}
	// The group change and its team sync are one admin store step, under
	// its named bound.
	step, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	sync, ok := m.scimTeamSync(step, w, r)
	if !ok {
		return
	}
	g, err := m.h.Store().UpdateSCIMGroup(step, r.PathValue("id"), displayName, replace, add, remove, m.h.RequestID(r), sync)
	if err != nil {
		m.scimGroupFailure(w, r, err)
		return
	}
	m.logSCIMTeamSync(r, sync)
	scimJSON(w, 200, scimGroupResource(g, true))
}

func (m *module) scimDeleteGroup(w http.ResponseWriter, r *http.Request) {
	// The group change and its team sync are one admin store step, under
	// its named bound.
	step, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	sync, ok := m.scimTeamSync(step, w, r)
	if !ok {
		return
	}
	if err := m.h.Store().DeleteSCIMGroup(step, r.PathValue("id"), m.h.RequestID(r), sync); err != nil {
		m.scimGroupFailure(w, r, err)
		return
	}
	m.logSCIMTeamSync(r, sync)
	w.WriteHeader(http.StatusNoContent)
}

// Console side: list groups with their binding and bind one to a team.
func (m *module) adminListSCIMGroups(w http.ResponseWriter, r *http.Request) {
	if !m.h.ConsoleUsers(w, r, false) {
		return
	}
	if !m.h.Config(r).Features["scim_groups"] {
		m.h.Problem(w, 404, "feature_disabled", "SCIM groups are disabled")
		return
	}
	groups, _, err := m.h.Store().ListSCIMGroups(r.Context(), "", "", 0, 1000)
	if err != nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "SCIM groups unavailable", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": groups})
}

func (m *module) adminBindSCIMGroup(w http.ResponseWriter, r *http.Request) {
	if !m.h.ConsoleUsers(w, r, true) {
		return
	}
	if !m.h.Config(r).Features["scim_groups"] {
		m.h.Problem(w, 404, "feature_disabled", "SCIM groups are disabled")
		return
	}
	var in struct {
		TeamID string `json:"team_id"`
	}
	if !m.h.DecodeJSON(w, r, &in) {
		return
	}
	ctx := store.WithAuditActor(r.Context(), m.h.ConsoleActor(r))
	g, err := m.h.Store().BindSCIMGroup(ctx, r.PathValue("id"), in.TeamID, m.h.RequestID(r))
	switch {
	case errors.Is(err, store.ErrSCIMGroupNotFound):
		m.h.Problem(w, 404, "group_not_found", "Unknown SCIM group")
	case errors.Is(err, store.ErrIdentityNotFound):
		m.h.Problem(w, 422, "team_not_found", "Unknown or deleted team")
	case err != nil:
		m.h.Fail(w, r, 503, "storage_unavailable", "SCIM group binding failed", err)
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(g)
	}
}

// scimTeamSync is the team sync a SCIM group change runs in its own
// transaction: nil when idp_team_sync is off or the mapping's source is not
// scim. A sync that fails rolls the group change back and answers 503, so
// the IdP's retry of the same change does all of it again.
func (m *module) scimTeamSync(ctx context.Context, w http.ResponseWriter, r *http.Request) (*store.SCIMTeamSync, bool) {
	if !m.h.Config(r).Features["idp_team_sync"] {
		return nil, true
	}
	policy, _, _, err := m.idpTeamMapping(ctx)
	if err != nil {
		m.scimFailure(w, r, 503, "Team membership could not be synchronized", err)
		return nil, false
	}
	if policy.Source != "scim" {
		return nil, true
	}
	return &store.SCIMTeamSync{Origin: "scim", Mapping: idpTeamMappingID(policy), Desired: func(groups []string) map[string]string { return desiredIdPTeams(policy, groups) }}, true
}

// idpTeamMappingID names a mapping by what it maps, in any order of its
// lines: the same ID gives every user the same teams.
func idpTeamMappingID(policy config.IdPTeamSync) string {
	lines := make([]string, 0, len(policy.Mappings))
	for _, mapping := range policy.Mappings {
		lines = append(lines, mapping.Group+"\x00"+mapping.Team)
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\x01")))
	return hex.EncodeToString(sum[:])
}

func (m *module) logSCIMTeamSync(r *http.Request, sync *store.SCIMTeamSync) {
	if sync != nil && sync.Added+sync.Removed > 0 {
		m.h.Log().InfoContext(r.Context(), "idp_team_sync", "request_id", m.h.RequestID(r), "origin", "scim", "added", sync.Added, "removed", sync.Removed)
	}
}
