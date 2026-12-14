package artifacts

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"html"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The viewer. A page never loads as a document of the gateway's origin:
// /artifacts/view/{id} (behind the console sign-in) and
// /artifacts/public/{token} (a public link) answer a shell with no script
// of its own, under a strict policy, that frames the page twice:
//
//   - the shell: Content-Security-Policy shellPolicy (the CSP sandbox gives
//     it an opaque origin; frame-ancestors 'none' and X-Frame-Options DENY
//     keep it out of any frame), no-referrer, no-store;
//   - the outer frame: a srcdoc document whose only content is a meta
//     Content-Security-Policy (framePolicy) and the inner frame;
//   - the inner frame: sandbox="allow-scripts" (no same origin, forms,
//     popups, top navigation or downloads) with referrerpolicy no-referrer,
//     whose srcdoc is the page. A Markdown page is rendered to text first,
//     its HTML escaped, and its frame allows no script at all.
//
// srcdoc frames inherit the policies of their parents, so the page runs
// under all three: no network (default-src 'none', no connect-src), no
// nested frame (frame-src 'none'), no form target, no base URL, and only
// inline script and style and data: or blob: images, fonts and media.

// framePolicy is the outer frame's meta policy.
const framePolicy = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; media-src data: blob:; base-uri 'none'; form-action 'none'; frame-src 'none'"

// shellPolicy is the shell's own policy: what the page may use (the frames
// inherit it), plus what only a response header can say.
const shellPolicy = framePolicy + "; frame-ancestors 'none'; sandbox allow-scripts"

// pagePolicy is the policy of the viewer's own messages (sign-in needed,
// not found): no script, no frame, and only the viewer's own style, by its
// hash. The shell keeps 'unsafe-inline' because the page it frames inherits
// its policy and may carry inline style; a message frames nothing.
var pagePolicy = "default-src 'none'; style-src '" + styleHash(viewerStyle) + "'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// styleHash is the CSP source that admits exactly one inline style element.
func styleHash(style string) string {
	sum := sha256.Sum256([]byte(style))
	return "sha256-" + base64.StdEncoding.EncodeToString(sum[:])
}

const viewerStyle = `html,body{margin:0;height:100%;font:14px system-ui,sans-serif;color:#18181b;background:#fafafa}body{display:flex;flex-direction:column}header{padding:8px 16px;border-bottom:1px solid #e4e4e7;background:#fff}header h1{font-size:16px;margin:0}header p{margin:2px 0 0;color:#52525b;font-size:12px}iframe{flex:1;border:0;width:100%;background:#fff}main{max-width:36rem;margin:15vh auto;padding:0 16px}a{color:#2563eb}`

// headers sets what every viewer answer carries.
func headers(w http.ResponseWriter, policy string) {
	h := w.Header()
	h.Set("Content-Security-Policy", policy)
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Type", "text/html; charset=utf-8")
}

// message answers a short script-free page.
func message(w http.ResponseWriter, status int, title, body string) {
	headers(w, pagePolicy)
	// gateway:problem-policy the viewer's own 401, 404 and 429 pages; storage failures go through Fail, which logs them
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>` + html.EscapeString(title) + `</title><style>` + viewerStyle + `</style></head><body><main><h1>` + html.EscapeString(title) + `</h1>` + body + `</main></body></html>`))
}

// notFound answers a page that does not exist or that the reader may not
// open, alike: a page to a browser, the API's problem to anything else.
func (m *module) notFoundPage(w http.ResponseWriter, r *http.Request) {
	if !strings.Contains(r.Header.Get("Accept"), "text/html") {
		w.Header().Set("Cache-Control", "private, no-store")
		m.h.Problem(w, http.StatusNotFound, "not_found", "Artifact not found")
		return
	}
	message(w, http.StatusNotFound, "Page not found", `<p>This page does not exist, or it is not shared with you.</p><p><a href="/">Open the console</a></p>`)
}

// shell renders the viewer of one page with its content.
func shell(a store.Artifact, content string, public bool) string {
	inner := `<iframe sandbox="allow-scripts" referrerpolicy="no-referrer" title="` + html.EscapeString(a.Title) + `" srcdoc="` + html.EscapeString(content) + `"></iframe>`
	if a.Format == "markdown" {
		inner = `<iframe sandbox="" referrerpolicy="no-referrer" title="` + html.EscapeString(a.Title) + `" srcdoc="` + html.EscapeString(markdownDocument(a.Title, content)) + `"></iframe>`
	}
	outer := `<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="` + framePolicy + `"><style>html,body{margin:0;height:100%}iframe{border:0;width:100%;height:100%;display:block}</style></head><body>` + inner + `</body></html>`
	by := "by " + a.OwnerName
	if public {
		by = "Public page"
	}
	return `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="referrer" content="no-referrer"><title>` + html.EscapeString(a.Title) + `</title><style>` + viewerStyle + `</style></head><body>` +
		`<header><h1>` + html.EscapeString(a.Title) + `</h1><p>` + html.EscapeString(by) + ` · updated ` + a.UpdatedAt.UTC().Format("2006-01-02 15:04 UTC") + `</p></header>` +
		`<iframe sandbox="allow-scripts" referrerpolicy="no-referrer" title="` + html.EscapeString(a.Title) + `" srcdoc="` + html.EscapeString(outer) + `"></iframe></body></html>`
}

// serve writes the viewer of a page.
func serve(w http.ResponseWriter, a store.Artifact, content string, public bool) {
	headers(w, shellPolicy)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(shell(a, content, public))) // #nosec G705 -- shell escapes every value of the page (title, owner, content) with html.EscapeString; the content only lands in a sandboxed srcdoc under shellPolicy
}

// viewPage serves a page to a signed-in console user who may open it.
func (m *module) viewPage(w http.ResponseWriter, r *http.Request) {
	const access = "signed_in"
	c := m.h.Config(r)
	if !c.Features[flag] || m.h.Store() == nil {
		m.h.ArtifactView(access, "not_found")
		m.notFoundPage(w, r)
		return
	}
	actor, ok, err := m.h.ArtifactSession(r)
	if err != nil {
		m.h.ArtifactView(access, "unavailable")
		m.h.Fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Console session storage unavailable", err)
		return
	}
	if !ok {
		m.h.ArtifactView(access, "signed_out")
		// A link opened from another site arrives without the console's
		// SameSite=Strict cookie: the same link followed from here carries
		// it. The answer is the same for every ID.
		message(w, http.StatusUnauthorized, "Sign in to open this page", `<p>This page is shared inside the console. If you are signed in, continue; otherwise sign in first and open the link again.</p><p><a href="`+html.EscapeString(r.URL.EscapedPath())+`">Continue</a> · <a href="/">Sign in</a></p>`)
		return
	}
	id := r.PathValue("id")
	if !artifactID.MatchString(id) {
		m.h.ArtifactView(access, "not_found")
		m.notFoundPage(w, r)
		return
	}
	step, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	a, err := m.h.Store().ArtifactContent(step, reader(actor, c, actor.Manage), id)
	if errors.Is(err, store.ErrArtifactNotFound) {
		m.h.ArtifactView(access, "not_found")
		m.notFoundPage(w, r)
		return
	}
	if err != nil {
		m.h.ArtifactView(access, "unavailable")
		m.h.Fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Artifact storage unavailable", err)
		return
	}
	content, err := m.content(r.Context(), a)
	if err != nil {
		m.h.ArtifactView(access, "unavailable")
		m.h.Fail(w, r, http.StatusServiceUnavailable, "object_store_unavailable", "The page's content could not be read", errors.New(objectErrorClass(err)))
		return
	}
	m.h.ArtifactView(access, "served")
	m.h.Log().InfoContext(r.Context(), "artifact_view", "request_id", m.h.RequestID(r), "artifact_id", a.ID, "user_id", actor.UserID, "organization_id", a.OrganizationID, "team_id", a.TeamID, "access", access)
	serve(w, a, content, false)
}

// publicPage serves a public link: only while public links are on and the
// page's caps still allow the public, at most public_views_per_minute from
// one client (an IPv4 address or an IPv6 /64) on this replica.
func (m *module) publicPage(w http.ResponseWriter, r *http.Request) {
	const access = "public"
	c := m.h.Config(r)
	p := c.Artifacts.Effective()
	token := r.PathValue("token")
	if !c.Features[flag] || m.h.Store() == nil || !p.PublicLinks || !publicToken.MatchString(token) {
		m.h.ArtifactView(access, "not_found")
		m.notFoundPage(w, r)
		return
	}
	if !publicViews.admit(m.h.ClientAddress(r), p.PublicViewsPerMinute, time.Now()) {
		m.h.ArtifactView(access, "rate_limited")
		w.Header().Set("Retry-After", "60")
		message(w, http.StatusTooManyRequests, "Too many requests", `<p>Try again in a minute.</p>`)
		return
	}
	step, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	db := m.h.Store()
	a, err := db.PublicArtifact(step, token)
	if err == nil && p.Cap(a.OrganizationID, a.TeamID) != config.ArtifactAudiencePublic {
		err = store.ErrArtifactNotFound
	}
	if errors.Is(err, store.ErrArtifactNotFound) {
		m.h.ArtifactView(access, "not_found")
		m.notFoundPage(w, r)
		return
	}
	if err == nil {
		err = db.CountPublicArtifactView(step, a.ID)
	}
	if err != nil {
		m.h.ArtifactView(access, "unavailable")
		m.h.Fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Artifact storage unavailable", err)
		return
	}
	content, err := m.content(r.Context(), a)
	if err != nil {
		m.h.ArtifactView(access, "unavailable")
		m.h.Fail(w, r, http.StatusServiceUnavailable, "object_store_unavailable", "The page's content could not be read", errors.New(objectErrorClass(err)))
		return
	}
	m.h.ArtifactView(access, "served")
	m.h.Log().InfoContext(r.Context(), "artifact_view", "request_id", m.h.RequestID(r), "artifact_id", a.ID, "organization_id", a.OrganizationID, "team_id", a.TeamID, "access", access)
	serve(w, a, content, true)
}

// viewLimiter counts public views per client in the current minute, in
// this process: the addresses are never written anywhere. A client is its
// IPv4 address or its IPv6 /64, which one host holds whole, so changing
// addresses inside it gains nothing. At most viewLimiterAddresses clients
// are tracked in a minute; past that the one seen first is forgotten to
// make room, so the memory stays bounded and a burst of addresses never
// locks every new reader out.
type viewLimiter struct {
	mu     sync.Mutex
	minute int64
	counts map[string]int
	// order holds the clients of the minute as first seen, a ring once
	// full; next is the oldest then.
	order []string
	next  int
}

const viewLimiterAddresses = 100000

var publicViews = &viewLimiter{}

func (l *viewLimiter) admit(address string, perMinute int, now time.Time) bool {
	client := viewClient(address)
	l.mu.Lock()
	defer l.mu.Unlock()
	if minute := now.Unix() / 60; minute != l.minute || l.counts == nil {
		l.minute, l.counts, l.order, l.next = minute, map[string]int{}, l.order[:0], 0
	}
	if _, seen := l.counts[client]; !seen {
		if len(l.order) < viewLimiterAddresses {
			l.order = append(l.order, client)
		} else {
			delete(l.counts, l.order[l.next])
			l.order[l.next] = client
			l.next = (l.next + 1) % viewLimiterAddresses
		}
	}
	l.counts[client]++
	return l.counts[client] <= perMinute
}

// viewClient is the limiter's key of an address: the IPv4 address (an
// IPv4-mapped IPv6 address included) or the IPv6 /64.
func viewClient(address string) string {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return address
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is6() {
		prefix, _ := ip.Prefix(64)
		return prefix.String()
	}
	return ip.String()
}

// markdownDocument renders Markdown as a document of text: headings,
// paragraphs, lists, quotes, rules, code blocks, emphasis and inline code.
// Everything else, HTML included, is shown as the text it is: every byte
// of the source is escaped before any markup is added, and no link, image
// or attribute is ever produced.
func markdownDocument(title, source string) string {
	var b strings.Builder
	b.WriteString(`<!doctype html><html><head><meta charset="utf-8"><title>` + html.EscapeString(title) + `</title><style>body{font:16px/1.6 system-ui,sans-serif;color:#18181b;max-width:46rem;margin:24px auto;padding:0 16px}pre{background:#f4f4f5;padding:12px;overflow:auto;white-space:pre-wrap}code{background:#f4f4f5;padding:0 3px}blockquote{border-left:3px solid #d4d4d8;margin:0;padding-left:12px;color:#52525b}</style></head><body>`)
	lines := strings.Split(strings.ReplaceAll(source, "\r\n", "\n"), "\n")
	var paragraph []string
	list := ""
	flush := func() {
		if len(paragraph) > 0 {
			b.WriteString("<p>" + inline(strings.Join(paragraph, " ")) + "</p>")
			paragraph = nil
		}
		if list != "" {
			b.WriteString("</" + list + ">")
			list = ""
		}
	}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "```"):
			flush()
			var code []string
			for i++; i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "```"); i++ {
				code = append(code, lines[i])
			}
			b.WriteString("<pre><code>" + html.EscapeString(strings.Join(code, "\n")) + "</code></pre>")
		case trimmed == "":
			flush()
		case strings.HasPrefix(trimmed, "#"):
			flush()
			level := len(trimmed) - len(strings.TrimLeft(trimmed, "#"))
			if level > 6 || len(trimmed) > level && trimmed[level] != ' ' {
				paragraph = append(paragraph, trimmed)
				continue
			}
			tag := "h" + strconv.Itoa(level)
			b.WriteString("<" + tag + ">" + inline(strings.TrimSpace(trimmed[level:])) + "</" + tag + ">")
		case trimmed == "---" || trimmed == "***" || trimmed == "___":
			flush()
			b.WriteString("<hr>")
		case strings.HasPrefix(trimmed, "> "):
			flush()
			b.WriteString("<blockquote>" + inline(strings.TrimPrefix(trimmed, "> ")) + "</blockquote>")
		case strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "+ "):
			if len(paragraph) > 0 || list == "ol" {
				flush()
			}
			if list == "" {
				list = "ul"
				b.WriteString("<ul>")
			}
			b.WriteString("<li>" + inline(trimmed[2:]) + "</li>")
		case orderedItem(trimmed) > 0:
			if len(paragraph) > 0 || list == "ul" {
				flush()
			}
			if list == "" {
				list = "ol"
				b.WriteString("<ol>")
			}
			b.WriteString("<li>" + inline(trimmed[orderedItem(trimmed):]) + "</li>")
		default:
			if list != "" {
				flush()
			}
			paragraph = append(paragraph, trimmed)
		}
	}
	flush()
	b.WriteString("</body></html>")
	return b.String()
}

// orderedItem is the length of an ordered list marker ("12. "), 0 for none.
func orderedItem(s string) int {
	n := 0
	for n < len(s) && n < 9 && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	if n == 0 || n+1 >= len(s) || s[n] != '.' || s[n+1] != ' ' {
		return 0
	}
	return n + 2
}

// inline escapes a line, then marks `code`, **strong** and *em*, never
// inside code.
func inline(s string) string {
	var b strings.Builder
	parts := strings.Split(s, "`")
	for i, part := range parts {
		switch {
		case i%2 == 1 && i < len(parts)-1:
			b.WriteString("<code>" + html.EscapeString(part) + "</code>")
		default:
			if i%2 == 1 {
				b.WriteString("`")
			}
			b.WriteString(emphasis(html.EscapeString(part)))
		}
	}
	return b.String()
}

// emphasis pairs ** and * markers in escaped text.
func emphasis(s string) string {
	for _, m := range []struct{ marker, tag string }{{"**", "strong"}, {"*", "em"}} {
		parts := strings.Split(s, m.marker)
		if len(parts) < 3 {
			continue
		}
		var b strings.Builder
		for i, part := range parts {
			switch {
			case i == 0:
			case i%2 == 1 && i < len(parts)-1:
				b.WriteString("<" + m.tag + ">")
			case i%2 == 0:
				b.WriteString("</" + m.tag + ">")
			default:
				b.WriteString(m.marker)
			}
			b.WriteString(part)
		}
		s = b.String()
	}
	return s
}
