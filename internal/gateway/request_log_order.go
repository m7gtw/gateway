package gateway

import (
	"net/http"
	"net/url"

	"github.com/m7gtw/gateway/internal/store"
)

// Unlike legacy unrelated parameters, these new controls are strict. A typo,
// duplicate or a disabled flag must not silently change the result order.
func parseLogOrdering(r *http.Request, enabled bool) (string, string, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", "", store.ErrLogOrdering
	}
	sort, order := "at", "desc"
	for _, name := range []string{"sort", "order"} {
		values, exists := q[name]
		if !exists {
			continue
		}
		if !enabled || len(values) != 1 || values[0] == "" {
			return "", "", store.ErrLogOrdering
		}
		if name == "sort" {
			sort = values[0]
		} else {
			order = values[0]
		}
	}
	if sort != "at" && sort != "duration_ms" && sort != "status" || order != "asc" && order != "desc" {
		return "", "", store.ErrLogOrdering
	}
	return sort, order, nil
}
