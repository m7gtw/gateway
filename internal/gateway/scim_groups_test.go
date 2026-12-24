package gateway

import (
	"net/url"
	"strconv"
)

func itoa64(v int64) string { return strconv.FormatInt(v, 10) }

func urlQuery(v string) string { return url.QueryEscape(v) }
