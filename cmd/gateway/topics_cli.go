package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// gateway topics: the management commands of Topics. They are a
// client of a running gateway's admin API, so they work from any machine
// that reaches it and do exactly what the caller's token may do there: the
// same permissions, team and organization scope and content rule as the
// console. They read no gateway configuration and open no database.
//
//	GATEWAY_URL          the gateway's base URL (default http://127.0.0.1:8080)
//	GATEWAY_ADMIN_TOKEN  an admin API token; never passed as an argument
//
// Output is the API's JSON, indented, on stdout; a refusal is the API's
// problem on stderr. Exit 0 done, 1 refused or unreachable, 2 usage.

const topicsUsage = `usage: gateway topics <command>
  settings                           the effective settings and their source
  facets                             the facets
  findings                           the finding kinds and thresholds
  maps                               the maps you see
  map <map-id>                       one map with its unit counts and spend
  runs <map-id>                      the fits of a map
  topics <map-id> [facet]            the topics of a map's facet with their figures
  topic <topic-id>                   one topic
  summaries <map-id> <facet> [topic-id]   the newest summaries of a facet or of one topic
  create <file.json>                 create a map from a JSON file (- for stdin)
  estimate <file.json>               what a map would spend, with no model call
  refresh <map-id>                   fit a live map again now
  pause <map-id> | resume <map-id>   stop or resume a map
  rename <topic-id> <name>           name and pin a topic
  delete <map-id>                    delete a map
environment: GATEWAY_URL (default http://127.0.0.1:8080), GATEWAY_ADMIN_TOKEN
`

// topicsCommands maps a command to its argument counts (min, max).
var topicsCommands = map[string][2]int{
	"settings": {0, 0}, "facets": {0, 0}, "findings": {0, 0}, "maps": {0, 0}, "map": {1, 1}, "runs": {1, 1}, "topics": {1, 2}, "topic": {1, 1}, "summaries": {2, 3},
	"create": {1, 1}, "estimate": {1, 1}, "refresh": {1, 1}, "pause": {1, 1}, "resume": {1, 1}, "rename": {2, 2}, "delete": {1, 1},
}

func validTopicsArguments(args []string) bool {
	if len(args) < 2 {
		return false
	}
	bounds, ok := topicsCommands[args[1]]
	return ok && len(args)-2 >= bounds[0] && len(args)-2 <= bounds[1]
}

func topicsCLI(args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	base := strings.TrimRight(getenv("GATEWAY_URL"), "/")
	if base == "" {
		base = "http://127.0.0.1:8080"
	}
	if u, err := url.Parse(base); err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		fmt.Fprintln(stderr, "GATEWAY_URL must be an http or https URL")
		return 2
	}
	token := getenv("GATEWAY_ADMIN_TOKEN")
	if token == "" {
		fmt.Fprintln(stderr, "GATEWAY_ADMIN_TOKEN is not set")
		return 2
	}
	rest := args[2:]
	seg := func(i int) string { return url.PathEscape(rest[i]) }
	method, path := "GET", ""
	var body []byte
	switch args[1] {
	case "settings", "facets", "findings", "maps":
		path = "/topics/" + args[1]
	case "map":
		path = "/topics/maps/" + seg(0)
	case "runs":
		path = "/topics/maps/" + seg(0) + "/runs"
	case "topics":
		path = "/topics/maps/" + seg(0) + "/topics"
		if len(rest) == 2 {
			path += "?facet=" + url.QueryEscape(rest[1])
		}
	case "topic":
		path = "/topics/" + seg(0)
	case "summaries":
		q := url.Values{"map": {rest[0]}, "facet": {rest[1]}}
		if len(rest) == 3 {
			q.Set("topic", rest[2])
		}
		path = "/topics/summaries?" + q.Encode()
	case "create", "estimate":
		// A file is held to the same 64 KiB as stdin: a larger one is cut
		// and then refused as invalid JSON, never read whole into memory.
		source := stdin
		if rest[0] != "-" {
			file, err := os.Open(rest[0]) // #nosec G304 G703 -- operator-supplied path of a local CLI, not a request input
			if err != nil {
				fmt.Fprintln(stderr, "the map file must hold one JSON object")
				return 2
			}
			defer file.Close()
			source = file
		}
		var err error
		body, err = io.ReadAll(io.LimitReader(source, 64<<10))
		if err != nil || !json.Valid(body) {
			fmt.Fprintln(stderr, "the map file must hold one JSON object")
			return 2
		}
		method, path = "POST", "/topics/maps"
		if args[1] == "estimate" {
			path += "/estimate"
		}
	case "refresh":
		method, path, body = "POST", "/topics/maps/"+seg(0)+"/refresh", []byte(`{}`)
	case "pause", "resume":
		status := map[string]string{"pause": "paused", "resume": "active"}[args[1]]
		method, path, body = "PATCH", "/topics/maps/"+seg(0), []byte(`{"status":"`+status+`"}`)
	case "rename":
		body, _ = json.Marshal(map[string]any{"name": rest[1]})
		method, path = "PATCH", "/topics/"+seg(0)
	case "delete":
		method, path = "DELETE", "/topics/maps/"+seg(0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, base+"/api/v1/admin"+path, bytes.NewReader(body)) // #nosec G704 -- the operator's own GATEWAY_URL, checked as http(s) above, with escaped path segments
	if err != nil {
		fmt.Fprintln(stderr, "the request could not be built")
		return 1
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req) // #nosec G704 -- the operator's own GATEWAY_URL, checked as http(s) above
	if err != nil {
		// The error may quote the URL, never the token.
		fmt.Fprintln(stderr, "the gateway could not be reached at "+base)
		return 1
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	out := stdout
	if resp.StatusCode >= 300 {
		out = stderr
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		var pretty bytes.Buffer
		if json.Indent(&pretty, bytes.TrimSpace(raw), "", "  ") == nil {
			raw = pretty.Bytes()
		}
		fmt.Fprintln(out, string(raw))
	} else if resp.StatusCode < 300 {
		fmt.Fprintln(stdout, `{"ok":true}`)
	}
	if resp.StatusCode >= 300 {
		return 1
	}
	return 0
}
