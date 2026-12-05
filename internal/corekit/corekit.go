// Package corekit holds the small values and pure helpers that the gateway
// core and the Enterprise modules (ee/) both use: flag names, bounds, the
// forms of identifiers, and functions without any state. Each lives here
// once, so the two sides cannot drift. It imports nothing of the gateway
// itself; anything that needs the gateway's state goes through a host
// interface (internal/eehooks) instead.
package corekit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// AppSubkindAgent and AppSubkindLLM are the subkinds of an application span.
const AppSubkindAgent = "agent"

const AppSubkindLLM = "llm"

// EndUserPagesFlag enables the end user and session pages.
const EndUserPagesFlag = "end_user_pages"

// MaxFeedbackKey bounds X-Gateway-Feedback-Key.
const MaxFeedbackKey = 200

// SessionHeader is the request header that names the end user session.
const SessionHeader = "X-Gateway-Session-Id"

// StatusClientClosedRequest is the status recorded when the client went away
// before the answer (the de facto 499 "client closed request"). Nobody reads
// the body; the status exists for the request log, metrics and usage, so a
// disconnect is not counted as a 502/503 of the gateway or the provider.
const StatusClientClosedRequest = 499

// TraceQueryFlag turns the whole language on: OR, NOT, parentheses, value
// lists, ranges, child. and parent. terms, text search, any-field facets,
// the query on request logs, rules and alerts, and saved views. With it
// off the trace explorer keeps the first subset (terms joined by AND).
const TraceQueryFlag = "trace_query"

// SafeIdentityID is the form of an identity ID (a team, a key, an organization).
var SafeIdentityID = lazyregexp.New(`^[a-z][a-z0-9_-]{1,63}$`)

// ScopedFeatureReader reads the features each team may use under the plan entitlements.
type ScopedFeatureReader interface {
	TeamFeatureAccess(context.Context, config.PlanEntitlementsConfig, []string) (map[string][]string, error)
}

// BoundAttributes encodes the allowlisted attributes, dropping keys in a
// fixed order until the object fits spans.max_attribute_bytes, and says so.
func BoundAttributes(m map[string]any, max int) json.RawMessage {
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	if len(b) <= max {
		return b
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// Longest values go first: they are what made the object too big.
	for len(b) > max && len(keys) > 0 {
		longest, size := 0, -1
		for i, k := range keys {
			v, _ := json.Marshal(m[k])
			if len(v) > size {
				longest, size = i, len(v)
			}
		}
		delete(m, keys[longest])
		keys = append(keys[:longest], keys[longest+1:]...)
		m["attributes_truncated"] = true
		b, _ = json.Marshal(m)
	}
	return b
}

// BoundText cuts a value at a rune boundary; names and labels are bounded
// by the table's CHECKs.
func BoundText(v string, max int) string {
	if len(v) <= max {
		return v
	}
	for max > 0 && (v[max]&0xC0) == 0x80 {
		max--
	}
	return v[:max]
}

// ConsoleActor is who a console session acts as in audit and ownership.
func ConsoleActor(session consolesession.Session) string {
	if session.CredentialID != "" {
		return session.CredentialID
	}
	if session.UserID != "" {
		return session.UserID
	}
	// The shared viewer token is not the bootstrap administrator:
	// store checks that grant bootstrap_admin global authority must not
	// apply to it.
	if session.Role == "viewer" {
		return "bootstrap_viewer"
	}
	return "bootstrap_admin"
}

// ConsoleRoleGlobal reports whether a built-in role is gateway-wide: it
// reads every team. Every other role is scoped to the session's teams (an
// organization admin, to the teams of its organization).
func ConsoleRoleGlobal(role string) bool {
	return role == "admin" || role == "viewer" || role == "operator"
}

// ContainsString reports whether values holds want.
func ContainsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// CsvSafe keeps spreadsheet formulas out of exported identifiers.
func CsvSafe(v string) string {
	if v != "" && (v[0] == '=' || v[0] == '+' || v[0] == '-' || v[0] == '@') {
		return "'" + v
	}
	return v
}

// CustomRoleUserAllowed reports whether a console user may act given the state of its custom role: an unchecked or invalid role refuses.
func CustomRoleUserAllowed(c *config.Config, u *identityrepo.ConsoleUser) bool {
	if u == nil {
		return false
	}
	if u.CustomRoleID != "" {
		return u.CustomRoleChecked && u.CustomRoleValid
	}
	if !u.CustomRoleChecked && (c.Features["custom_roles"] || c.Features["custom_roles_management"]) {
		return false
	}
	return true
}

// HexID reports whether v is n lowercase hexadecimal digits.
func HexID(v string, n int) bool {
	if len(v) != n {
		return false
	}
	for _, c := range v {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// IsStatementTimeout reports a query the database cancelled at its statement timeout.
func IsStatementTimeout(err error) bool {
	return err != nil && strings.Contains(err.Error(), "SQLSTATE 57014")
}

// IsTraceQueryError reports a trace query the reader wrote wrong.
func IsTraceQueryError(err error) bool { return errors.Is(err, store.ErrTraceQuery) }

// Itoa formats a non-negative integer.
func Itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// KeyAdminTeams lists the memberships where a team administrator may manage
// keys. Without membership_roles it keeps the legacy meaning: all of them.
func KeyAdminTeams(c *config.Config, session consolesession.Session) []string {
	if session.Role != "team_admin" {
		return []string{}
	}
	if c.Features["membership_roles"] {
		return append([]string{}, session.AdminTeamIDs...)
	}
	return append([]string{}, session.TeamIDs...)
}

// NonNil is v, or an empty list in place of nil (for JSON).
func NonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// OrganizationAdminsEnabled reports whether the multi-tenant mode is on.
func OrganizationAdminsEnabled(c *config.Config) bool {
	return c.Features["organization_admins"] && c.Features["organizations"]
}

// PanicStack is the goroutine stack for a recovered panic, bounded so a deep
// recursion cannot produce a log line of megabytes.
func PanicStack() string {
	stack := debug.Stack()
	const limit = 16 << 10
	if len(stack) > limit {
		stack = append(stack[:limit:limit], "\n...truncated"...)
	}
	return string(stack)
}

// ParseTraceQuery reads q for a scope and a reader.
func ParseTraceQuery(scope, q string, vis querylang.Visibility, full bool) (*querylang.Expr, error) {
	return querylang.Parse(q, querylang.Options{Scope: scope, Vis: vis, Basic: !full})
}

// PrefixAll puts prefix before every value of list.
func PrefixAll(prefix string, list []string) []string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = prefix + v
	}
	return out
}

// PreviewUserText is the text of the last user message of a projected
// conversation.
func PreviewUserText(messages json.RawMessage) string {
	var list []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(messages, &list) != nil {
		return ""
	}
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].Role != "user" {
			continue
		}
		var text string
		if json.Unmarshal(list[i].Content, &text) == nil {
			return text
		}
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(list[i].Content, &parts) == nil {
			texts := []string{}
			for _, p := range parts {
				if p.Text != "" {
					texts = append(texts, p.Text)
				}
			}
			return strings.Join(texts, " ")
		}
		return ""
	}
	return ""
}

// ProblemCodeOf reads error.code from a gateway problem body.
func ProblemCodeOf(body []byte) string {
	var p struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &p)
	return p.Error.Code
}

// PropagateTrace sets W3C traceparent and X-Request-Id on an outbound call
// so the downstream service can be correlated with this request.
func PropagateTrace(ctx context.Context, req *http.Request) {
	span := telemetry.FromContext(ctx)
	if span.TraceID != "" {
		req.Header.Set("traceparent", span.Traceparent())
		req.Header.Set("X-Request-Id", span.RequestID)
	}
}

// RandomHex is n random bytes in hexadecimal.
func RandomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// RecoverWorker keeps a panic in a background goroutine from killing the
// process: the panic is logged with its stack and the goroutine ends. Use as
// `defer recoverWorker(log, "name")` at the top of the goroutine.
func RecoverWorker(log *slog.Logger, name string) {
	if p := recover(); p != nil {
		if log == nil {
			log = slog.Default()
		}
		log.Error("background_panic", "worker", name, "error", fmt.Sprint(p), "stack", PanicStack())
	}
}

// ScopedConsoleRole reports whether a built-in role is scoped to the teams of its session.
func ScopedConsoleRole(role string) bool {
	return role == "team_viewer" || role == "team_admin" || role == "user"
}

// SessionPairs lists sessions as (team, session) pairs.
func SessionPairs(list []store.EndUserSession) [][2]string {
	out := make([][2]string, len(list))
	for i, e := range list {
		out[i] = [2]string{e.TeamID, e.SessionID}
	}
	return out
}

// ShortDuration formats a duration without its zero units.
func ShortDuration(d time.Duration) string {
	v := d.String()
	if strings.HasSuffix(v, "m0s") {
		v = strings.TrimSuffix(v, "0s")
	}
	if strings.HasSuffix(v, "h0m") {
		v = strings.TrimSuffix(v, "0m")
	}
	return v
}

// SpanStatus is the status of a span.
func SpanStatus(failed bool) string {
	if failed {
		return "error"
	}
	return "ok"
}

// SplitList splits a comma-separated list, trimmed and without empty values.
func SplitList(raw string) []string {
	out := []string{}
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// TopicsHelperKey reports whether a key ID is a map's helper identity:
// calls that are never captured nor judged as the team's own traffic.
func TopicsHelperKey(id string) bool { return strings.HasPrefix(id, store.TopicPrincipal("")) }

// UnionStrings adds to a the values of b it lacks, sorted.
func UnionStrings(a, b []string) []string {
	for _, v := range b {
		if !ContainsString(a, v) {
			a = append(a, v)
		}
	}
	sort.Strings(a)
	return a
}

// ValidEndUser bounds client-declared attribution. It is untrusted metadata:
// never authorization, routing, cache identity, billing or a log/metric label.
func ValidEndUser(v string) bool {
	if v == "" || len(v) > 128 || !utf8.ValidString(v) {
		return false
	}
	for _, c := range v {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}

// ValidFeedbackKey accepts 1-200 printable ASCII characters without
// spaces: ticket and incident numbers, URLs, UUIDs.
func ValidFeedbackKey(v string) bool {
	if v == "" || len(v) > MaxFeedbackKey {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x21 || v[i] > 0x7e {
			return false
		}
	}
	return true
}

// ValidName reports whether name is a trimmed, non-empty, single-line name of at most max runes.
func ValidName(name string, max int) bool {
	return strings.TrimSpace(name) == name && name != "" && utf8.RuneCountInString(name) <= max && !strings.ContainsAny(name, "\r\n\x00")
}

// WriteJSON writes v as a JSON answer.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	// gateway:problem-logged callers own failure causes before this JSON serialization primitive
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteManagedJSON writes body as a JSON answer that is never cached.
func WriteManagedJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	// gateway:problem-logged callers own failure causes before this JSON serialization primitive
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
