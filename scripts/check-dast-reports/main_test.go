package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, profile := range []string{"shipped", "all-flags"} {
		for _, pass := range []string{"inference", "admin"} {
			dir := filepath.Join(root, profile+"-"+pass)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			write(t, dir, "scan.json", fmt.Sprintf(`{"profile":%q,"passes":[%q],"declared":10,"imported":8,"provider_reached":1}`, profile, pass))
			write(t, dir, "zap-report.json", `{"site":[{"alerts":[]}]}`)
			var lines []string
			for _, route := range requiredRoutes {
				if strings.HasPrefix(route, "GET") == (pass == "admin") {
					lines = append(lines, fmt.Sprintf(`{"msg":"request","route":%q,"status":200}`, route))
				}
			}
			write(t, dir, "gateway.log", strings.Join(lines, "\n"))
		}
	}
	return root
}
func TestReports(t *testing.T) {
	root := fixture(t)
	if err := check(root, nil); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, file, data string }{
		{"wrong profile", "scan.json", `{"profile":"all-flags","passes":["admin"],"declared":10,"imported":8,"provider_reached":1}`},
		{"duplicate pass", "scan.json", `{"profile":"shipped","passes":["inference"],"declared":10,"imported":8,"provider_reached":1}`},
		{"missing coverage", "scan.json", `{"profile":"shipped","passes":["admin"]}`},
		{"low imports", "scan.json", `{"profile":"shipped","passes":["admin"],"declared":10,"imported":7,"provider_reached":1}`},
		{"no reports", "zap-report.json", `{"site":null}`}, {"missing alerts", "zap-report.json", `{"site":[{}]}`},
		{"unaccepted", "zap-report.json", `{"site":[{"alerts":[{"pluginid":"99-1","riskcode":1,"instances":[{"method":"GET","uri":"http://example.test/"}]}]}]}`},
		{"no requests", "gateway.log", "startup"}, {"server error", "gateway.log", `{"msg":"request","route":"GET /ui","status":500}`},
		{"panic", "gateway.log", "panic: recorded"}, {"outage", "gateway.log", `{"msg":"request","route":"GET /ui","status":503}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t)
			write(t, filepath.Join(root, "shipped-admin"), tc.file, tc.data)
			if err := check(root, nil); err == nil {
				t.Fatal("accepted invalid evidence")
			}
		})
	}
	if err := check(root, policy{{"42", "GET /ui"}: false}); err == nil {
		t.Fatal("accepted unused exception")
	}
	if err := check(root, policy{{"42", "GET /ui"}: true}); err != nil {
		t.Fatal(err)
	}
}
func TestAlertIdentity(t *testing.T) {
	var part report
	const raw = `{"site":[{"alerts":[{"pluginid":"99-1","riskcode":"3","instances":[{"method":"get","uri":"http://example.test/a%2Fb?q=x"}]}]}]}`
	if err := json.Unmarshal([]byte(raw), &part); err != nil {
		t.Fatal(err)
	}
	e := evidence{seen: map[key]bool{}}
	for _, op := range []string{"POST /a%2Fb", "GET /a/b"} {
		if err := e.alerts(part, policy{{"99-1", op}: false}); err == nil {
			t.Fatal("accepted", op)
		}
	}
	if err := e.alerts(part, policy{{"99-1", "GET /a%2Fb"}: false}); err != nil {
		t.Fatal(err)
	}
}
func TestExceptions(t *testing.T) {
	data, err := os.ReadFile("../../scripts/dast-exceptions.yaml")
	if err != nil {
		t.Fatal(err)
	}
	got, err := exceptions(strings.NewReader(string(data)))
	if err != nil || len(got) == 0 {
		t.Fatal(got, err)
	}
	const valid = "rules:\n  - id: 9\n    paths: [GET /a]\n    statement: reviewed for this exact response\n"
	for _, bad := range []string{"{}", valid + "---\nrules: []", strings.Replace(valid, "/a", "/*", 1), strings.Replace(valid, "GET /a", "GET /a, GET /a", 1), valid + "    extra: true\n"} {
		if _, err := exceptions(strings.NewReader(bad)); err == nil {
			t.Fatal("accepted malformed policy")
		}
	}
}

func TestMalformedRowAfterValidRequest(t *testing.T) {
	e := evidence{routes: map[string]routeState{}}
	log := "{\"msg\":\"request\",\"status\":200}\n{\"msg\":\"request\",\"status\":\"oops\"}"
	if err := e.log(strings.NewReader(log)); err == nil {
		t.Fatal("accepted malformed request after a valid one")
	}
	if err := e.log(strings.NewReader("startup")); err == nil {
		t.Fatal("previous pass masked empty log")
	}
}
func TestZeroImportsInOnePass(t *testing.T) {
	root := fixture(t)
	for _, pass := range []string{"inference", "admin"} {
		count := 20
		if pass == "admin" {
			count = 0
		}
		write(t, filepath.Join(root, "shipped-"+pass), "scan.json", fmt.Sprintf(`{"profile":"shipped","passes":[%q],"declared":10,"imported":%d,"provider_reached":1}`, pass, count))
	}
	if err := check(root, nil); err == nil {
		t.Fatal("accepted a pass with zero imports")
	}
}
