// Package artifacts is the Enterprise artifacts feature, under the m7gtw
// Enterprise License: pages agents publish through five tools of the
// gateway's own MCP server, stored in the database or a private object
// store, opened in a sandboxed viewer and shared inside an organization.
// The core reaches it only through internal/eehooks; a build without this
// package leaves the feature off.
//
// Every page belongs to the console user its key acts as, and to that key's
// team and organization. Who may open a page is decided in one SQL predicate
// (store.ArtifactReader), so a page is never listed, counted, found or
// opened outside its audience, and a missing page and an unreadable one
// answer alike.
package artifacts

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// flag is the feature flag that turns the module on; its edition is
// "enterprise" in internal/config/feature_editions.go.
const flag = "artifacts"

// resourcePrefix starts the ui:// URI of a page.
const resourcePrefix = "ui://artifacts/"

var (
	artifactID = lazyregexp.New(`^art_[0-9a-f]{24}$`)
	// publicToken is a public link's token: 32 random bytes in hex.
	publicToken = lazyregexp.New(`^[0-9a-f]{64}$`)
)

// visibilities a page may have.
var visibilities = []string{"private", "team", "organization", "public"}

type module struct{ h eehooks.ArtifactsHost }

func init() {
	eehooks.ArtifactTools = tools
	eehooks.ArtifactResources = func(ctx context.Context, h eehooks.ArtifactsHost, r *http.Request, actor eehooks.ArtifactActor) ([]eehooks.ArtifactResource, error) {
		return (&module{h: h}).resources(ctx, r, actor)
	}
	eehooks.ReadArtifactResource = func(ctx context.Context, h eehooks.ArtifactsHost, r *http.Request, actor eehooks.ArtifactActor, uri string) (eehooks.ArtifactResource, bool, error) {
		return (&module{h: h}).readResource(ctx, r, actor, uri)
	}
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.ArtifactRoute {
		return eehooks.ArtifactRoute{Pattern: pattern, Handler: func(h eehooks.ArtifactsHost) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.ArtifactAdminRoutes = append(eehooks.ArtifactAdminRoutes,
		route("GET /api/admin/artifacts", func(m *module) http.HandlerFunc { return m.library }),
		route("GET /api/admin/artifacts/{id}", func(m *module) http.HandlerFunc { return m.detail }),
		route("PUT /api/admin/artifacts/{id}/sharing", func(m *module) http.HandlerFunc { return m.sharing }),
		route("DELETE /api/admin/artifacts/{id}", func(m *module) http.HandlerFunc { return m.remove }),
		route("GET /api/admin/artifacts/settings", func(m *module) http.HandlerFunc { return m.getSettings }),
		route("PUT /api/admin/artifacts/settings", func(m *module) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) { m.writeSettings(w, r, false) }
		}),
		route("DELETE /api/admin/artifacts/settings", func(m *module) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) { m.writeSettings(w, r, true) }
		}),
		route("GET /api/admin/artifacts/objects", func(m *module) http.HandlerFunc { return m.listObjects }),
		route("DELETE /api/admin/artifacts/objects", func(m *module) http.HandlerFunc { return m.removeObject }),
		route("POST /api/admin/artifacts/objects/adopt", func(m *module) http.HandlerFunc { return m.adoptObjects }),
	)
	eehooks.ArtifactViewRoutes = append(eehooks.ArtifactViewRoutes,
		route("GET /artifacts/view/{id}", func(m *module) http.HandlerFunc { return m.viewPage }),
		route("GET /artifacts/public/{token}", func(m *module) http.HandlerFunc { return m.publicPage }),
	)
	eehooks.BackgroundJobs = append(eehooks.BackgroundJobs, func(ctx context.Context, h eehooks.Host) {
		if host, ok := h.(eehooks.ArtifactsHost); ok {
			(&module{h: host}).maintain(ctx)
		}
	})
}

// tools is the module's tools, with the bounds of the configuration in
// force in their schemas.
func tools(c *config.Config) []eehooks.ArtifactTool {
	p := c.Artifacts.Effective()
	id := map[string]any{"type": "string", "minLength": 28, "maxLength": 28, "description": "the page's ID (art_ and 24 hex digits), as artifact_publish or artifact_list returned it"}
	users := func(description string) map[string]any {
		return map[string]any{"type": "array", "maxItems": max(p.MaxInvites, 1), "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 320}, "description": description}
	}
	visibility := map[string]any{"type": "string", "enum": visibilities, "description": "private (the owner and invited users), team (the key's team), organization (everyone in the organization) or public (a link anyone can open; only when the gateway allows public links)"}
	limit := map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "description": "at most this many pages, newest first (default 20)"}
	object := func(properties map[string]any, required ...string) map[string]any {
		out := map[string]any{"type": "object", "properties": properties}
		if len(required) > 0 {
			out["required"] = required
		}
		return out
	}
	always := func(eehooks.ArtifactActor) bool { return true }
	return []eehooks.ArtifactTool{
		{Name: "artifact_publish", Title: "Publish a page",
			Description: "Publish a self-contained HTML page or a Markdown document and get a link people open behind the console sign-in. With artifact_id, update that page in place: same ID and link. A retry with the same idempotency_key returns the same page.",
			Schema: object(map[string]any{
				"title":           map[string]any{"type": "string", "minLength": 1, "maxLength": p.MaxTitleChars},
				"format":          map[string]any{"type": "string", "enum": []string{"html", "markdown"}},
				"content":         map[string]any{"type": "string", "description": "the whole page, at most " + strconv.Itoa(p.MaxContentBytes) + " UTF-8 bytes: one HTML document with inline scripts and styles (it runs sandboxed, with no network), or Markdown (rendered as text; HTML in it is shown, not run)"},
				"artifact_id":     id,
				"visibility":      visibility,
				"share_with":      users("console users of the organization to invite, by e-mail or user ID; replaces the invited users"),
				"idempotency_key": map[string]any{"type": "string", "minLength": 1, "maxLength": 200, "description": "any string unique to this publish: a retry with the same key and content returns the same page"},
			}, "title", "format", "content"),
			// With artifact_id it replaces a page's content in place, so it is
			// not an additive-only update (destructiveHint).
			Destructive: true, Idempotent: true, LargeArgument: "content", Offered: func(a eehooks.ArtifactActor) bool { return a.Publish },
			Run: func(ctx context.Context, h eehooks.ArtifactsHost, r *http.Request, actor eehooks.ArtifactActor, args map[string]any) (int, any) {
				return (&module{h: h}).publish(ctx, r, actor, args)
			}},
		{Name: "artifact_list", Title: "List pages", Description: "Pages you can open: yours (mine), those others shared with you (shared), or, for an administrator, every page you manage (managed). Metadata and links only.",
			Schema:   object(map[string]any{"view": map[string]any{"type": "string", "enum": []string{"mine", "shared", "managed"}, "description": "default mine"}, "limit": limit}),
			ReadOnly: true, Idempotent: true, Offered: always,
			Run: func(ctx context.Context, h eehooks.ArtifactsHost, r *http.Request, actor eehooks.ArtifactActor, args map[string]any) (int, any) {
				return (&module{h: h}).list(ctx, r, actor, text(args, "view"), "", limitOf(args))
			}},
		{Name: "artifact_find", Title: "Find pages", Description: "Pages you can open whose title contains the query, case folded. Metadata and links only.",
			Schema:   object(map[string]any{"query": map[string]any{"type": "string", "minLength": 1, "maxLength": 200}, "limit": limit}, "query"),
			ReadOnly: true, Idempotent: true, Offered: always,
			Run: func(ctx context.Context, h eehooks.ArtifactsHost, r *http.Request, actor eehooks.ArtifactActor, args map[string]any) (int, any) {
				return (&module{h: h}).list(ctx, r, actor, "all", text(args, "query"), limitOf(args))
			}},
		{Name: "artifact_share", Title: "Share a page", Description: "Change who can open one of your pages: its visibility, and console users of the organization to invite or remove, by e-mail or user ID. An administrator may also restrict a page they manage.",
			Schema: object(map[string]any{"artifact_id": id, "visibility": visibility,
				"add_users": users("users to invite"), "remove_users": users("users to remove")}, "artifact_id"),
			// It can remove invited users and narrow the visibility, so it is
			// not an additive-only update (destructiveHint).
			Destructive: true, Idempotent: true, Offered: func(a eehooks.ArtifactActor) bool { return a.Share || a.Manage },
			Run: func(ctx context.Context, h eehooks.ArtifactsHost, r *http.Request, actor eehooks.ArtifactActor, args map[string]any) (int, any) {
				in := shareInput{Visibility: text(args, "visibility"), Add: list(args, "add_users"), Remove: list(args, "remove_users")}
				return (&module{h: h}).share(ctx, r, actor, text(args, "artifact_id"), in)
			}},
		{Name: "artifact_delete", Title: "Delete a page", Description: "Delete one of your pages, or, for an administrator, a page you manage. Its link stops working at once.",
			Schema:      object(map[string]any{"artifact_id": id}, "artifact_id"),
			Destructive: true, Idempotent: true, Offered: func(a eehooks.ArtifactActor) bool { return a.Publish || a.Manage },
			Run: func(ctx context.Context, h eehooks.ArtifactsHost, r *http.Request, actor eehooks.ArtifactActor, args map[string]any) (int, any) {
				return (&module{h: h}).delete(ctx, r, actor, text(args, "artifact_id"))
			}},
	}
}

func text(args map[string]any, name string) string {
	v, _ := args[name].(string)
	return v
}

func list(args map[string]any, name string) []string {
	raw, ok := args[name].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func limitOf(args map[string]any) int {
	if n, ok := args["limit"].(float64); ok && n >= 1 && n <= 50 {
		return int(n)
	}
	return 20
}

// refusal is a tool or route refusal: its status, a fixed code and a
// message that names only settings and bounds.
func refusal(status int, code, message string) (int, any) {
	return status, map[string]any{"error": code, "message": message}
}

func notFound() (int, any) { return refusal(404, "not_found", "Artifact not found") }

// reader is the actor as the store reads for it, with the policy in force.
func reader(actor eehooks.ArtifactActor, c *config.Config, manage bool) store.ArtifactReader {
	out := store.ArtifactReader{UserID: actor.UserID, Policy: c.Artifacts.Effective()}
	if manage {
		out.ManageAll, out.ManageOrganization = actor.ManageAll, actor.ManageOrganization
	}
	return out
}

// manages reports whether the actor manages the page: every page, or the
// pages of its organization.
func manages(actor eehooks.ArtifactActor, a store.Artifact) bool {
	return actor.ManageAll || actor.ManageOrganization != "" && actor.ManageOrganization == a.OrganizationID
}

// owns reports whether the actor owns or manages the page.
func owns(actor eehooks.ArtifactActor, a store.Artifact) bool {
	return a.OwnerUserID == actor.UserID && actor.UserID != "" || manages(actor, a)
}

// link is the page's viewer URL: absolute with the ingress's public URL,
// else a path on the gateway.
func (m *module) link(path string) string { return m.h.PublicOrigin() + path }

// view is a page as tools and the console show it: metadata, never content.
func (m *module) view(c *config.Config, actor eehooks.ArtifactActor, a store.Artifact) map[string]any {
	p := c.Artifacts.Effective()
	limit := p.Cap(a.OrganizationID, a.TeamID)
	out := map[string]any{"id": a.ID, "title": a.Title, "format": a.Format, "visibility": a.Visibility, "audience": a.Audience(), "owner_user_id": a.OwnerUserID, "owner_name": a.OwnerName,
		"team_id": a.TeamID, "organization_id": a.OrganizationID, "size_bytes": a.SizeBytes, "content_sha256": a.ContentSHA256, "version": a.Version,
		"created_at": a.CreatedAt.UTC().Format(time.RFC3339), "updated_at": a.UpdatedAt.UTC().Format(time.RFC3339), "invited_users": len(a.Invites),
		"link": m.link("/artifacts/view/" + a.ID), "max_audience": limit, "over_cap": config.ArtifactAudienceRank(a.SignedInAudience()) > config.ArtifactAudienceRank(limit) || a.Visibility == "public" && limit != config.ArtifactAudiencePublic}
	if owns(actor, a) {
		out["invites"] = a.Invites
		invitees := make([]map[string]string, 0, len(a.Invites))
		for i, id := range a.Invites {
			name := ""
			if i < len(a.InviteeNames) {
				name = a.InviteeNames[i]
			}
			invitees = append(invitees, map[string]string{"id": id, "name": name})
		}
		out["invitees"] = invitees
		out["public_views"] = a.PublicViews
		if a.PublicToken != "" {
			out["public_url"] = m.link("/artifacts/public/" + a.PublicToken)
		}
	}
	if appResource(c, a) {
		out["resource_uri"] = resourcePrefix + a.ID
	}
	return out
}

// appResource reports whether the page is an MCP App resource: mcp_apps is
// on and its content fits mcp_execution.apps.max_resource_bytes. A larger
// page would only be refused when read, so it is neither named nor listed.
// (A Markdown page is rendered first, which may still make it larger.)
func appResource(c *config.Config, a store.Artifact) bool {
	return c.Features["mcp_apps"] && a.SizeBytes <= c.MCPExecution.Apps.Effective().MaxResourceBytes
}

// storeFailure answers a storage failure: 503, logged once by the caller.
func storeFailure() (int, any) {
	return refusal(503, "storage_unavailable", "Artifact storage unavailable")
}

// validTitle checks a title: 1 to max_title_chars characters, no control
// character.
func validTitle(title string, maxChars int) bool {
	n := utf8.RuneCountInString(title)
	return n >= 1 && n <= maxChars && !strings.ContainsFunc(title, unicode.IsControl)
}

func newID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "art_" + hex.EncodeToString(b[:])
}

func newToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// publish stores a page, or updates the actor's page in place.
func (m *module) publish(ctx context.Context, r *http.Request, actor eehooks.ArtifactActor, args map[string]any) (int, any) {
	c := m.h.Config(r)
	p := c.Artifacts.Effective()
	if !actor.Publish || actor.UserID == "" {
		return refusal(403, "permission_denied", "Publishing pages needs artifacts:publish")
	}
	title, format, content := strings.TrimSpace(text(args, "title")), text(args, "format"), text(args, "content")
	switch {
	case !validTitle(title, p.MaxTitleChars):
		return refusal(400, "invalid_title", "A title is 1 to artifacts.max_title_chars characters without control characters")
	case format != "html" && format != "markdown":
		return refusal(400, "invalid_format", "format is html or markdown")
	case len(content) > p.MaxContentBytes:
		return refusal(413, "content_too_large", "The content exceeds artifacts.max_content_bytes")
	case !utf8.ValidString(content):
		return refusal(400, "invalid_content", "The content is not UTF-8 text")
	}
	// One copy of the content as bytes serves the digest and the upload.
	raw := []byte(content)
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	key := text(args, "idempotency_key")
	db := m.h.Store()
	step, cancel := m.h.AdminStoreContext(ctx, 5*time.Second)
	defer cancel()
	if key != "" {
		// A retry finds its page before anything is written.
		id, stored, err := db.ArtifactByIdempotencyKey(step, actor.UserID, key)
		switch {
		case err != nil:
			m.h.Log().ErrorContext(ctx, "artifact_publish_failed", "request_id", m.h.RequestID(r), "error_class", "storage")
			return storeFailure()
		case id != "" && stored != digest:
			return refusal(409, "idempotency_conflict", "This idempotency_key was used for other content; send a new key")
		case id != "":
			a, err := db.Artifact(step, reader(actor, c, false), id)
			if err != nil {
				return notFound()
			}
			out := m.view(c, actor, a)
			out["reused"] = true
			return 200, out
		}
	}
	in := store.ArtifactPublish{ID: text(args, "artifact_id"), OwnerUserID: actor.UserID, KeyID: actor.KeyID, TeamID: actor.KeyTeam, Title: title, Format: format, SHA256: digest, Size: len(content), IdempotencyKey: key, MaxPerUser: p.MaxPerUser, RequestID: m.h.RequestID(r)}
	var stored store.Artifact
	if in.ID != "" {
		if !artifactID.MatchString(in.ID) {
			return notFound()
		}
		var err error
		stored, err = db.Artifact(step, reader(actor, c, false), in.ID)
		if errors.Is(err, store.ErrArtifactNotFound) || err == nil && stored.OwnerUserID != actor.UserID {
			return notFound()
		}
		if err != nil {
			return storeFailure()
		}
		in.Update, in.TeamID, in.OrganizationID = true, stored.TeamID, stored.OrganizationID
	} else {
		in.ID = newID()
		organization, err := db.TeamOrganization(step, actor.KeyTeam)
		if err != nil {
			return storeFailure()
		}
		in.OrganizationID = organization
	}
	sharing, decide, status, body := m.sharingFor(step, c, actor, stored, in.OrganizationID, in.TeamID, shareInput{Visibility: text(args, "visibility"), Replace: list(args, "share_with"), replaces: args["share_with"] != nil})
	if status != 0 {
		return status, body
	}
	// The content: in the database, or in the object store under a key of
	// its own. Unchanged content keeps the object it has, in the store
	// configured now: nothing is written twice.
	objects := m.objects()
	switch {
	case objects == nil:
		in.Content = content
	case in.Update && stored.ContentSHA256 == digest && stored.StorageKey != "" && inStore(objects, stored.StorageStore):
		// A page recorded before stores were is bound to this one now.
		in.StorageKey, in.StorageStore = stored.StorageKey, objects.id()
	default:
		in.StorageKey, in.StorageStore = objects.name(in.ID, digest), objects.id()
		if err := db.NoteArtifactObjectWrite(step, store.ArtifactObject{Key: in.StorageKey, Store: in.StorageStore, Size: len(raw)}); err != nil {
			return storeFailure()
		}
		if err := objects.put(ctx, in.StorageKey, raw); err != nil {
			m.h.Log().ErrorContext(ctx, "artifact_object_write_failed", "request_id", m.h.RequestID(r), "error_class", objectErrorClass(err))
			return refusal(503, "object_store_unavailable", "The object store did not accept the page; nothing was published")
		}
	}
	// The step that records the page starts after the upload: the upload
	// has the object store's own bound, and a slow one that succeeded must
	// not leave too little of the database's bound to commit it.
	record, cancelRecord := m.h.AdminStoreContext(ctx, 5*time.Second)
	defer cancelRecord()
	a, reused, replaced, err := db.PublishArtifact(store.WithAuditActor(record, actor.AuditActor), in, sharing, decide)
	var refused *decisionError
	switch {
	case errors.As(err, &refused):
		return refused.status, refused.body
	case errors.Is(err, store.ErrArtifactNotFound):
		return notFound()
	case errors.Is(err, store.ErrArtifactLimit):
		return refusal(409, "artifact_limit", "You own artifacts.max_per_user pages; delete one to publish another")
	case errors.Is(err, store.ErrArtifactIdempotency):
		return refusal(409, "idempotency_conflict", "This idempotency_key was used for other content; send a new key")
	case err != nil:
		m.h.Log().ErrorContext(ctx, "artifact_publish_failed", "request_id", m.h.RequestID(r), "error_class", "storage")
		return storeFailure()
	}
	// Committed: from here the publish has succeeded, whatever happens to
	// the object it replaced (deleted now, by the sweep, or reported as
	// orphaned when its store is no longer configured).
	if replaced.Key != "" {
		m.deleteObject(ctx, objects, replaced)
	}
	out := m.view(c, actor, a)
	out["reused"], out["updated"] = reused, in.Update && !reused
	return 200, out
}

// shareInput is a change of who a page reaches: a visibility, users to
// add or remove, or (publish's share_with) the whole list of invited
// users.
type shareInput struct {
	Visibility string   `json:"visibility"`
	Add        []string `json:"add_users"`
	Remove     []string `json:"remove_users"`
	Replace    []string `json:"-"`
	replaces   bool
	Version    *int `json:"version"`
}

// decisionError is a refusal decided inside the store's transaction.
type decisionError struct {
	status int
	body   any
}

func (e *decisionError) Error() string { return "artifact change refused" }

func decided(status int, body any) error { return &decisionError{status: status, body: body} }

// sharingFor turns a change into what the store sets and the decision it
// takes on the page as it will be: the audience within its cap (public
// only with public_links), at most max_invites invited users, a manager who
// does not own the page only narrowing it, and, with a version, the page
// unchanged since it was read. stored is the page before (zero for a new
// one). A status other than 0 is a refusal before anything is written.
func (m *module) sharingFor(ctx context.Context, c *config.Config, actor eehooks.ArtifactActor, stored store.Artifact, organization, team string, in shareInput) (store.ArtifactSharing, store.ArtifactDecision, int, any) {
	p := c.Artifacts.Effective()
	var sharing store.ArtifactSharing
	if in.Visibility != "" {
		if !slices.Contains(visibilities, in.Visibility) {
			status, body := refusal(400, "invalid_visibility", "visibility is private, team, organization or public")
			return sharing, nil, status, body
		}
		if in.Visibility == "public" && !p.PublicLinks {
			status, body := refusal(403, "public_links_disabled", "Public links are disabled on this gateway (artifacts.public_links)")
			return sharing, nil, status, body
		}
		v := in.Visibility
		sharing.Visibility = &v
		if v == "public" {
			// The policy is reported before a link is made under it
			// (store.ReportArtifactLinkPolicy): a replica of a deploy that
			// goes back to it makes it the newest first, so the replicas of
			// the policy it leaves never revoke the link.
			if err := m.h.Store().ReportArtifactLinkPolicy(ctx, p, m.policyLoaded(c)); err != nil {
				status, body := storeFailure()
				return sharing, nil, status, body
			}
			sharing.PublicToken = newToken()
		}
	}
	resolve := func(refs []string) ([]string, int, any) {
		if len(refs) == 0 {
			return nil, 0, nil
		}
		ids, unknown, err := m.h.Store().ArtifactInvitees(ctx, organization, refs)
		if err != nil {
			status, body := storeFailure()
			return nil, status, body
		}
		if unknown != "" {
			status, body := refusal(400, "unknown_user", "Invite console users of this page's organization, by e-mail or user ID; one of them is not one")
			return nil, status, body
		}
		return ids, 0, nil
	}
	if in.replaces || in.Add != nil || in.Remove != nil {
		invitees := slices.Clone(stored.Invites)
		if in.replaces {
			invitees = []string{}
		}
		for _, refs := range [][]string{in.Replace, in.Add} {
			ids, status, body := resolve(refs)
			if status != 0 {
				return sharing, nil, status, body
			}
			for _, id := range ids {
				if !slices.Contains(invitees, id) && id != stored.OwnerUserID && id != actor.UserID {
					invitees = append(invitees, id)
				}
			}
		}
		removed, status, body := resolve(in.Remove)
		if status != 0 {
			return sharing, nil, status, body
		}
		invitees = slices.DeleteFunc(invitees, func(id string) bool { return slices.Contains(removed, id) })
		if invitees == nil {
			invitees = []string{}
		}
		if len(invitees) > p.MaxInvites {
			status, body := refusal(400, "too_many_invites", "A page is shared with at most artifacts.max_invites users")
			return sharing, nil, status, body
		}
		sharing.Invitees = invitees
	}
	if sharing.Visibility == nil && sharing.Invitees == nil {
		return sharing, nil, 0, nil
	}
	decide := func(before, a store.Artifact) error {
		if in.Version != nil && before.ID != "" && a.Version != *in.Version {
			return decided(refusal(409, "version_conflict", "The page changed since it was read; reload it"))
		}
		limit := p.Cap(organization, team)
		if config.ArtifactAudienceRank(a.Audience()) > config.ArtifactAudienceRank(limit) {
			return decided(refusal(403, "audience_over_cap", "This page may reach at most "+limit+" (artifacts.max_audience and the audience caps of its organization and team)"))
		}
		if before.ID != "" && before.OwnerUserID != actor.UserID && widens(before, a) {
			return decided(refusal(403, "manager_widens", "An administrator restricts a page they do not own; only its owner widens it"))
		}
		return nil
	}
	return sharing, decide, 0, nil
}

// widens reports whether after reaches anyone before did not: a wider
// visibility or audience, or an invitee before did not have, even one
// that takes the place of an invitee removed. A manager who does not own a
// page may only restrict it, so any of these refuses its change.
func widens(before, after store.Artifact) bool {
	return slices.Index(visibilities, after.Visibility) > slices.Index(visibilities, before.Visibility) ||
		config.ArtifactAudienceRank(after.Audience()) > config.ArtifactAudienceRank(before.Audience()) ||
		slices.ContainsFunc(after.Invites, func(id string) bool { return !slices.Contains(before.Invites, id) })
}

// share changes who a page reaches, for its owner or a manager.
func (m *module) share(ctx context.Context, r *http.Request, actor eehooks.ArtifactActor, id string, in shareInput) (int, any) {
	c := m.h.Config(r)
	if !actor.Share && !actor.Manage {
		return refusal(403, "permission_denied", "Sharing pages needs artifacts:share")
	}
	if !artifactID.MatchString(id) {
		return notFound()
	}
	step, cancel := m.h.AdminStoreContext(ctx, 5*time.Second)
	defer cancel()
	db := m.h.Store()
	stored, err := db.Artifact(step, reader(actor, c, actor.Manage), id)
	if errors.Is(err, store.ErrArtifactNotFound) {
		return notFound()
	}
	if err != nil {
		return storeFailure()
	}
	isOwner := stored.OwnerUserID == actor.UserID && actor.UserID != ""
	// A page the actor reads but neither owns nor manages, or owns without
	// artifacts:share, is not theirs to change: the same answer as none.
	if !(isOwner && actor.Share) && !manages(actor, stored) {
		return notFound()
	}
	if in.Visibility == "" && in.Add == nil && in.Remove == nil {
		return refusal(400, "nothing_to_change", "Send a visibility, add_users or remove_users")
	}
	sharing, decide, status, body := m.sharingFor(step, c, actor, stored, stored.OrganizationID, stored.TeamID, in)
	if status != 0 {
		return status, body
	}
	a, _, err := db.ShareArtifact(store.WithAuditActor(step, actor.AuditActor), reader(actor, c, actor.Manage), id, sharing, decide, m.h.RequestID(r))
	var refused *decisionError
	switch {
	case errors.As(err, &refused):
		return refused.status, refused.body
	case errors.Is(err, store.ErrArtifactNotFound):
		return notFound()
	case err != nil:
		return storeFailure()
	}
	return 200, m.view(c, actor, a)
}

// delete deletes a page for its owner or a manager, then its object.
func (m *module) delete(ctx context.Context, r *http.Request, actor eehooks.ArtifactActor, id string) (int, any) {
	c := m.h.Config(r)
	if !actor.Publish && !actor.Manage {
		return refusal(403, "permission_denied", "Deleting pages needs artifacts:publish or artifacts:manage")
	}
	if !artifactID.MatchString(id) {
		return notFound()
	}
	step, cancel := m.h.AdminStoreContext(ctx, 5*time.Second)
	defer cancel()
	a, err := m.h.Store().DeleteArtifact(store.WithAuditActor(step, actor.AuditActor), reader(actor, c, actor.Manage), id, m.h.RequestID(r))
	if errors.Is(err, store.ErrArtifactNotFound) {
		return notFound()
	}
	if err != nil {
		return storeFailure()
	}
	if a.StorageKey != "" {
		m.deleteObject(ctx, m.objects(), store.ArtifactObject{Key: a.StorageKey, Store: a.StorageStore, Size: a.SizeBytes})
	}
	return 200, map[string]any{"id": a.ID, "deleted": true}
}

// list lists pages for the actor: mine, shared, managed or all (mine and
// shared), matching search when given.
func (m *module) list(ctx context.Context, r *http.Request, actor eehooks.ArtifactActor, view, search string, limit int) (int, any) {
	c := m.h.Config(r)
	if view == "" {
		view = "mine"
	}
	q := store.ArtifactQuery{View: view, Search: strings.TrimSpace(search), Limit: limit}
	manage := false
	switch view {
	case "mine", "shared":
	case "all":
		q.View = ""
	case "managed":
		if !actor.Manage {
			return refusal(403, "permission_denied", "The managed view needs artifacts:manage")
		}
		manage = true
	default:
		return refusal(400, "invalid_view", "view is mine, shared or managed")
	}
	step, cancel := m.h.AdminStoreContext(ctx, 5*time.Second)
	defer cancel()
	items, err := m.h.Store().ListArtifacts(step, reader(actor, c, manage), q)
	if err != nil {
		return storeFailure()
	}
	out := make([]any, 0, len(items))
	for _, a := range items {
		out = append(out, m.view(c, actor, a))
	}
	return 200, map[string]any{"artifacts": out, "view": view}
}

// content is the page's content: from its row, or from the object store
// after the store's access check let the reader through. The object is
// read from the store configured now, whatever store the page recorded: a
// configuration that reaches the same bucket, or one its objects were
// copied to, keeps the page readable, and an object not there is a
// storage failure. Only deletes never cross stores (deleteObject).
func (m *module) content(ctx context.Context, a store.Artifact) (string, error) {
	if a.StorageKey == "" {
		return a.Content, nil
	}
	objects := m.objects()
	if objects == nil {
		return "", errObjectStoreOff
	}
	raw, err := objects.get(ctx, a.StorageKey, config.ArtifactsMaxMaxContentBytes)
	return string(raw), err
}

// resourcesListed is how many pages resources lists at most, and
// resourcesScanned how many pages of the library one listing reads.
const (
	resourcesListed  = 50
	resourcesScanned = 1000
)

// resources lists the pages the actor may open that are MCP Apps
// resources, newest first, at most resourcesListed: it reads the library a
// page at a time until it has that many, the library ends, or it read
// resourcesScanned pages (a library of pages too large to be resources).
func (m *module) resources(ctx context.Context, r *http.Request, actor eehooks.ArtifactActor) ([]eehooks.ArtifactResource, error) {
	step, cancel := m.h.AdminStoreContext(ctx, 5*time.Second)
	defer cancel()
	c := m.h.Config(r)
	out := []eehooks.ArtifactResource{}
	q := store.ArtifactQuery{Limit: resourcesListed}
	for scanned := 0; scanned < resourcesScanned; {
		items, err := m.h.Store().ListArtifacts(step, reader(actor, c, false), q)
		if err != nil {
			return nil, err
		}
		for _, a := range items {
			if appResource(c, a) && len(out) < resourcesListed {
				out = append(out, eehooks.ArtifactResource{URI: resourcePrefix + a.ID, Name: a.Title})
			}
		}
		scanned += len(items)
		if len(out) == resourcesListed || len(items) < q.Limit {
			break
		}
		last := items[len(items)-1]
		q.Before = &store.ArtifactCursor{UpdatedAt: last.UpdatedAt, ID: last.ID}
	}
	return out, nil
}

// readResource reads one page as an MCP Apps document: HTML as it is,
// Markdown rendered as text.
func (m *module) readResource(ctx context.Context, r *http.Request, actor eehooks.ArtifactActor, uri string) (eehooks.ArtifactResource, bool, error) {
	id := strings.TrimPrefix(uri, resourcePrefix)
	if !artifactID.MatchString(id) {
		return eehooks.ArtifactResource{}, false, nil
	}
	step, cancel := m.h.AdminStoreContext(ctx, 5*time.Second)
	defer cancel()
	a, err := m.h.Store().ArtifactContent(step, reader(actor, m.h.Config(r), actor.Manage), id)
	if errors.Is(err, store.ErrArtifactNotFound) {
		return eehooks.ArtifactResource{}, false, nil
	}
	if err != nil {
		return eehooks.ArtifactResource{}, false, err
	}
	body, err := m.content(ctx, a)
	if err != nil {
		return eehooks.ArtifactResource{}, false, err
	}
	if a.Format == "markdown" {
		body = markdownDocument(a.Title, body)
	}
	return eehooks.ArtifactResource{URI: uri, Name: a.Title, Text: body}, true, nil
}
