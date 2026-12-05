package gateway

import (
	"context"
	"net/http"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Origin links (decided 2026-11-24). How an
// in-process call relates to the request that made it is said by the call
// site, never inferred from a request or key ID and never read from a
// client:
//
//   - a helper call is the gateway's own feature call (origin helper)
//     with a closed sub-kind (store.HelperKinds) and its parent request;
//   - a request-level fallback attempt keeps its caller's origin and
//     names its parent request; it is not a client request of its own;
//   - a batch line is the submitter's own request (origin app) with its
//     batch.
//
// The link is set on the context of one internalCall (or of the one
// in-process request a vector store builds); internalCall moves it to the
// inner request and clears it otherwise, so a nested call never inherits
// its parent's link.

type callLinkNextKey struct{}
type callLinkKey struct{}

type callLink struct {
	helperKind string
	parent     string
	origin     string
	batchID    string
}

// Helper sub-kinds, the machine identifiers of store.HelperKinds. ask_ai
// is the product's m7 ai, keeping its existing identifier.
const (
	helperClassifier     = "classifier"
	helperSummary        = "summary"
	helperAskAI          = "ask_ai"
	helperCacheEmbedding = "cache_embedding"
	helperToolSearch     = "tool_search"
	helperVectorStore    = "vector_store"
	helperModelTest      = "model_test"
)

// asHelper marks the next internalCall of ctx as a helper call of kind,
// made for the request parent.
func asHelper(ctx context.Context, kind, parent string) context.Context {
	return context.WithValue(ctx, callLinkNextKey{}, &callLink{helperKind: kind, parent: parent})
}

// asFallbackAttempt marks the next internalCall as a request-level
// fallback attempt of r: it keeps r's origin and names r as its parent.
func asFallbackAttempt(ctx context.Context, r *http.Request) context.Context {
	u := usageFor(r)
	if u == nil {
		u = &usageState{}
	}
	// A fallback of a helper call is still that helper's call.
	if link := callLinkOf(r.Context()); link != nil && link.helperKind != "" {
		return context.WithValue(ctx, callLinkNextKey{}, &callLink{helperKind: link.helperKind, parent: requestIDOf(r)})
	}
	return context.WithValue(ctx, callLinkNextKey{}, &callLink{origin: requestOrigin(r, u), parent: requestIDOf(r)})
}

// asBatchLine marks the next internalCall as a line of batch id.
func asBatchLine(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, callLinkNextKey{}, &callLink{origin: "app", batchID: id})
}

// withHelperRequest puts a helper link on the context of an in-process
// request built without internalCall (vector store embeddings and OCR).
func withHelperRequest(ctx context.Context, kind, parent string) context.Context {
	return context.WithValue(ctx, callLinkKey{}, &callLink{helperKind: kind, parent: parent})
}

// innerCallLink moves the next-call link of ctx onto the inner context of
// one internalCall, and clears both otherwise.
func innerCallLink(ctx, inner context.Context) context.Context {
	link, _ := ctx.Value(callLinkNextKey{}).(*callLink)
	return context.WithValue(context.WithValue(inner, callLinkNextKey{}, (*callLink)(nil)), callLinkKey{}, link)
}

func callLinkOf(ctx context.Context) *callLink {
	link, _ := ctx.Value(callLinkKey{}).(*callLink)
	return link
}

// applyOriginLinks stamps the origin and its links on a usage event: all
// empty with evaluation_tracing off, so a row is exactly the row of before.
func applyOriginLinks(e *store.UsageEvent, c *config.Config, r *http.Request, u *usageState) {
	// The prompt revision the request was built from is set
	// on every path that writes a usage event, as the origin is.
	applyPromptRevision(e, c, u)
	// The recognized client is stamped on the same paths.
	e.Client = requestClient(c, r, u)
	e.Origin = usageOrigin(c, r, u)
	if e.Origin == "" {
		return
	}
	link := callLinkOf(r.Context())
	if link == nil {
		return
	}
	if e.Origin == "helper" {
		e.HelperKind = link.helperKind
	}
	e.ParentRequestID, e.BatchID = corekit.BoundText(link.parent, 256), corekit.BoundText(link.batchID, 256)
}
