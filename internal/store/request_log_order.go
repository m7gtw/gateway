package store

import "errors"

var ErrLogOrdering = errors.New("invalid request log ordering")

// SQL identifiers and keywords come solely from this closed table. No user
// value is interpolated. The unique ID tie-breaker makes equal values stable.
func logOrdering(sort, order string) (string, error) {
	if sort == "" {
		sort = "at"
	}
	if order == "" {
		order = "desc"
	}
	column := map[string]string{"at": "occurred_at", "duration_ms": "duration_ms", "status": "status"}[sort]
	direction := map[string]string{"asc": "ASC", "desc": "DESC"}[order]
	if column == "" || direction == "" {
		return "", ErrLogOrdering
	}
	return column + " " + direction + ",id " + direction, nil
}
