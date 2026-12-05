package gateway

import (
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// The HTTP filters are shared by usage JSON, CSV and valuation. They are exact
// identifiers, not expressions; team authorization remains scopedTeam's job.
// originFilter reads the origin filter: one of the fixed
// origins, only with evaluation_tracing on.
func originFilter(w http.ResponseWriter, q url.Values, c *config.Config) (string, bool) {
	values := q["origin"]
	if len(values) == 0 || len(values) == 1 && values[0] == "" {
		return "", true
	}
	if !evaltypes.TracingOn(c) || len(values) != 1 || !validOrigin(values[0]) {
		problem(w, 400, "invalid_origin", "origin requires evaluation_tracing and one of app, evaluation, experiment, playground, helper, shadow, replay")
		return "", false
	}
	return values[0], true
}

// helperKindFilter reads the helper sub-kind filter: one of
// store.HelperKinds, only with origin=helper.
func helperKindFilter(w http.ResponseWriter, q url.Values, origin string) (string, bool) {
	values := q["helper_kind"]
	if len(values) == 0 || len(values) == 1 && values[0] == "" {
		return "", true
	}
	if origin != "helper" || len(values) != 1 || !store.ValidHelperKind(values[0]) {
		problem(w, 400, "invalid_helper_kind", "helper_kind requires origin=helper and one of "+strings.Join(store.HelperKinds, ", "))
		return "", false
	}
	return values[0], true
}

func analyticsFilter(w http.ResponseWriter, r *http.Request, team string) (store.Filter, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		problem(w, 400, "invalid_filter", "Invalid query encoding")
		return store.Filter{}, false
	}
	for _, name := range []string{"principal", "model", "team", "provider", "key_id", "operation"} {
		values := q[name]
		if len(values) > 1 || len(q.Get(name)) > 256 || !utf8.ValidString(q.Get(name)) {
			problem(w, 400, "invalid_filter", "Filters must be single exact values up to 256 bytes")
			return store.Filter{}, false
		}
		for _, c := range q.Get(name) {
			if unicode.IsControl(c) {
				problem(w, 400, "invalid_filter", "Filter cannot contain control characters")
				return store.Filter{}, false
			}
		}
	}
	from, to, err := parseAdminRange(r)
	if err != nil {
		problem(w, 400, "invalid_range", "Range must be valid and within 90 days")
		return store.Filter{}, false
	}
	c, _ := r.Context().Value(configContextKey{}).(*config.Config)
	tracking := c != nil && c.Features["end_user_tracking"]
	endUser := q.Get("end_user")
	if len(q["end_user"]) > 0 && (!tracking || len(q["end_user"]) != 1 || !corekit.ValidEndUser(endUser)) {
		problem(w, 400, "invalid_end_user", "end_user requires end_user_tracking and one value of 1–128 printable characters")
		return store.Filter{}, false
	}
	team, ok := organizationFilter(w, q, c, team)
	if !ok {
		return store.Filter{}, false
	}
	origin, ok := originFilter(w, q, c)
	if !ok {
		return store.Filter{}, false
	}
	helperKind, ok := helperKindFilter(w, q, origin)
	if !ok {
		return store.Filter{}, false
	}
	// The same filter reaches report, comparison, CSV and valuation queries
	// through the shared predicate; the ranking is added only with the flag.
	return store.Filter{Origin: origin, HelperKind: helperKind, OriginBreakdown: evaltypes.TracingOn(c), From: from, To: to, Principal: q.Get("principal"), Model: q.Get("model"), Team: team, Provider: q.Get("provider"), KeyID: q.Get("key_id"), Operation: q.Get("operation"), EndUser: endUser, EndUserBreakdown: tracking}, true
}
