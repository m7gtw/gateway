package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTopicsCLI(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" "+string(body))
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			http.Error(w, `{"error":{"code":"unauthorized"}}`, 401)
			return
		}
		switch {
		case r.Method == "DELETE":
			w.WriteHeader(204)
		case strings.HasSuffix(r.URL.Path, "/tm_missing"):
			http.Error(w, `{"error":{"code":"not_found","message":"Not found"}}`, 404)
		default:
			_, _ = w.Write([]byte(`{"maps":[{"id":"tm_1"}]}`))
		}
	}))
	defer srv.Close()
	env := map[string]string{"GATEWAY_URL": srv.URL + "/", "GATEWAY_ADMIN_TOKEN": "secret-token"}
	file := filepath.Join(t.TempDir(), "map.json")
	if err := os.WriteFile(file, []byte(`{"team_id":"t1","name":"Support","facets":["intent"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		full := append([]string{"topics"}, args...)
		if refuseArguments(full, &errOut) {
			return 2, out.String(), errOut.String()
		}
		code := topicsCLI(full, func(k string) string { return env[k] }, strings.NewReader(`{"team_id":"t1","name":"In","facets":["signals"]}`), &out, &errOut)
		return code, out.String(), errOut.String()
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"maps"}, "GET /api/v1/admin/topics/maps "},
		{[]string{"settings"}, "GET /api/v1/admin/topics/settings "},
		{[]string{"map", "tm_1"}, "GET /api/v1/admin/topics/maps/tm_1 "},
		{[]string{"runs", "tm_1"}, "GET /api/v1/admin/topics/maps/tm_1/runs "},
		{[]string{"topics", "tm_1", "intent"}, "GET /api/v1/admin/topics/maps/tm_1/topics?facet=intent "},
		{[]string{"topic", "tp_1"}, "GET /api/v1/admin/topics/tp_1 "},
		{[]string{"summaries", "tm_1", "intent", "tp_1"}, "GET /api/v1/admin/topics/summaries?facet=intent&map=tm_1&topic=tp_1 "},
		{[]string{"create", file}, `POST /api/v1/admin/topics/maps {"team_id":"t1","name":"Support","facets":["intent"]}`},
		{[]string{"estimate", "-"}, `POST /api/v1/admin/topics/maps/estimate {"team_id":"t1","name":"In","facets":["signals"]}`},
		{[]string{"refresh", "tm_1"}, "POST /api/v1/admin/topics/maps/tm_1/refresh {}"},
		{[]string{"pause", "tm_1"}, `PATCH /api/v1/admin/topics/maps/tm_1 {"status":"paused"}`},
		{[]string{"resume", "tm_1"}, `PATCH /api/v1/admin/topics/maps/tm_1 {"status":"active"}`},
		{[]string{"rename", "tp_1", "Data Exports"}, `PATCH /api/v1/admin/topics/tp_1 {"name":"Data Exports"}`},
		{[]string{"delete", "tm_1"}, "DELETE /api/v1/admin/topics/maps/tm_1 "},
	} {
		seen = nil
		code, out, errOut := run(c.args...)
		if code != 0 || len(seen) != 1 || seen[0] != c.want || errOut != "" || !strings.Contains(out, `"`) {
			t.Fatalf("%v: exit %d, sent %q, out %q, err %q", c.args, code, seen, out, errOut)
		}
		if strings.Contains(out+errOut, "secret-token") {
			t.Fatal("the token was printed")
		}
	}
	if _, out, _ := run("maps"); !strings.Contains(out, "\n  \"maps\": [") {
		t.Fatal("output is not indented JSON:", out)
	}
	// A refusal: the API's problem on stderr, exit 1.
	if code, out, errOut := run("map", "tm_missing"); code != 1 || out != "" || !strings.Contains(errOut, "not_found") {
		t.Fatal("refusal", code, out, errOut)
	}
	// Usage errors never reach the gateway.
	seen = nil
	for _, bad := range [][]string{{}, {"nope"}, {"map"}, {"maps", "extra"}, {"summaries", "tm_1"}, {"rename", "tp_1"}} {
		if code, _, errOut := run(bad...); code != 2 || !strings.Contains(errOut, "usage: gateway topics") {
			t.Fatal("accepted", bad, code)
		}
	}
	if code, _, errOut := run("create", filepath.Join(t.TempDir(), "missing.json")); code != 2 || !strings.Contains(errOut, "JSON") {
		t.Fatal("a missing file", code, errOut)
	}
	if len(seen) != 0 {
		t.Fatal("a usage error sent a request", seen)
	}
	env["GATEWAY_ADMIN_TOKEN"] = ""
	if code, _, errOut := run("maps"); code != 2 || !strings.Contains(errOut, "GATEWAY_ADMIN_TOKEN") {
		t.Fatal("no token", code, errOut)
	}
	env["GATEWAY_ADMIN_TOKEN"], env["GATEWAY_URL"] = "secret-token", "ftp://x"
	if code, _, _ := run("maps"); code != 2 {
		t.Fatal("a non-HTTP URL", code)
	}
	env["GATEWAY_URL"] = "http://127.0.0.1:1"
	if code, _, errOut := run("maps"); code != 1 || strings.Contains(errOut, "secret-token") {
		t.Fatal("unreachable", code, errOut)
	}
}
