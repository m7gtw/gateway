package eehooks

import (
	"context"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Artifacts (artifacts, Enterprise): pages agents publish through tools of
// the gateway's own MCP server. The core lists and calls the tools inside
// its MCP ingress (every check of a tool call stays there), serves their
// pages as ui:// resources under the MCP Apps content policy, and mounts
// the module's viewer and console routes; ee/artifacts sets the hooks.

// ArtifactActor is the console user an artifact operation acts as: the
// signed-in user, or the user an MCP key is bound to.
type ArtifactActor struct {
	UserID string
	// Publish, Share and Manage are the user's effective artifacts:*
	// permissions (roles, custom role ceilings, organization admin).
	Publish, Share, Manage bool
	// ManageAll is a manager of every page; ManageOrganization the one
	// organization an organization admin manages.
	ManageAll          bool
	ManageOrganization string
	// Operate is the global operator who edits the artifacts settings
	// (features:manage): the one who reads what spans every organization,
	// the object store's objects and their counts.
	Operate bool
	// KeyID and KeyTeam name the key of an MCP call; empty for a sign-in.
	KeyID, KeyTeam string
	// AuditActor names the actor on audit rows.
	AuditActor string
}

// ArtifactTool is one tool of the gateway's own server, served for the
// module. Run returns a status below 400 with a result, or a refusal whose
// body says why; Offered says whether the actor sees the tool at all.
type ArtifactTool struct {
	Name, Title, Description          string
	Schema                            map[string]any
	ReadOnly, Destructive, Idempotent bool
	// LargeArgument names the one string argument that may be larger than
	// the schema validator's bound (64 KiB of arguments); the tool bounds
	// it itself.
	LargeArgument string
	Offered       func(actor ArtifactActor) bool
	Run           func(ctx context.Context, h ArtifactsHost, r *http.Request, actor ArtifactActor, args map[string]any) (status int, body any)
}

// ArtifactResource is a page as an MCP Apps resource: its ui:// URI, its
// title, and on a read its document.
type ArtifactResource struct {
	URI, Name, Text string
}

// ArtifactsHost is what the artifacts module needs from the gateway beyond
// Host: the session as an actor, the configuration control of its
// settings, a client address for the public links' limit, and its signals.
type ArtifactsHost interface {
	Host
	// ArtifactSession is the signed-in console user of a request as an
	// actor; false without a session. An error is a storage failure.
	ArtifactSession(r *http.Request) (ArtifactActor, bool, error)
	// ClientAddress is the request's validated client address (the trusted
	// forwarding rules applied), for a limiter key only: never logged or
	// stored.
	ClientAddress(r *http.Request) string
	// PublicOrigin is the external origin of links the gateway hands out
	// (mcp_execution.ingress.public_origin), "" when unset.
	PublicOrigin() string
	// Base is the configuration as YAML declares it; RefreshControl reads
	// the stored configuration, and Published is the configuration in force
	// with its version.
	Base() *config.Config
	RefreshControl(ctx context.Context) error
	Published() (*config.Config, int64)
	// ReadAdminJSON reads a bounded JSON object body.
	ReadAdminJSON(w http.ResponseWriter, r *http.Request, maxBytes int64) ([]byte, bool)
	// ValidCandidate copies the running configuration, applies change and
	// validates the whole candidate.
	ValidCandidate(change func(*config.Config) error) error
	// ArtifactView counts one viewer opening by access (signed_in, public)
	// and outcome; ArtifactObjects reports the object store's pending
	// objects, those whose deletion failed, and the orphans left in a store
	// the gateway no longer configures.
	ArtifactView(access, outcome string)
	ArtifactObjects(pending, failed, orphaned int64)
	// ArtifactsPolicyLoaded is how long ago this process loaded the
	// public-link policy of its YAML artifacts block: when it started, or
	// when a change of the YAML changed that policy since.
	ArtifactsPolicyLoaded() time.Duration
}

// ArtifactRoute is a route of the module: under /api/admin (console) or at
// the top level (viewer).
type ArtifactRoute struct {
	Pattern string
	Handler func(ArtifactsHost) http.HandlerFunc
}

// Set by ee/artifacts. Nil: artifacts are not in the build and the flag
// serves nothing.
var (
	// ArtifactTools is the module's tools.
	ArtifactTools func(c *config.Config) []ArtifactTool
	// ArtifactResources lists the pages the actor may open as resources,
	// newest first; ReadArtifactResource reads one by URI (false: none the
	// actor may open, answered as an unknown resource).
	ArtifactResources    func(ctx context.Context, h ArtifactsHost, r *http.Request, actor ArtifactActor) ([]ArtifactResource, error)
	ReadArtifactResource func(ctx context.Context, h ArtifactsHost, r *http.Request, actor ArtifactActor, uri string) (ArtifactResource, bool, error)
	// ArtifactAdminRoutes are mounted under /api/admin, ArtifactViewRoutes
	// at the top level.
	ArtifactAdminRoutes []ArtifactRoute
	ArtifactViewRoutes  []ArtifactRoute
)
