package gateway

import (
	"net/url"
	"strings"
)

// Quota has a lifetime-aware V3; request-rate status deliberately remains V1/V2.
func quotaStatusVersion(raw string) (int, bool) {
	version, seen := 1, false
	for _, part := range strings.Split(raw, "&") {
		key, value, _ := strings.Cut(part, "=")
		decoded, e := url.QueryUnescape(key)
		if e != nil || decoded != "status_version" {
			continue
		}
		if seen {
			return 0, false
		}
		seen = true
		value, e = url.QueryUnescape(value)
		if e != nil {
			return 0, false
		}
		switch value {
		case "1":
			version = 1
		case "2":
			version = 2
		case "3":
			version = 3
		case "4":
			version = 4
		case "5":
			version = 5
		default:
			return 0, false
		}
	}
	return version, true
}
