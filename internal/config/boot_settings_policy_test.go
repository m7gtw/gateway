package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestHTTPBootPolicyStrictAndCapturedPrecedence(t *testing.T) {
	for _, raw := range []string{`null`, `{}`, `{"read_timeout":"30s","read_header_timeout":"5s","idle_timeout":"1m","listen":":1"}`, `{"read_timeout":"30s","read_header_timeout":"5s","idle_timeout":"1m","idle_timeout":"2m"}`, `{"Read_timeout":"30s","read_header_timeout":"5s","idle_timeout":"1m"}`, `{"read_timeout":null,"read_header_timeout":"5s","idle_timeout":"1m"}`, `{"read_timeout":"0s","read_header_timeout":"5s","idle_timeout":"1m"}`, `{"read_timeout":"30s","read_header_timeout":"0s","idle_timeout":"1m"}`, `{"read_timeout":"30s","read_header_timeout":"5s","idle_timeout":"0s"}`} {
		var p HTTPBootPolicy
		if json.Unmarshal([]byte(raw), &p) == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	s := ServerConfig{ReadTimeout: "45s", ReadHeaderTimeout: "7s", IdleTimeout: "2m"}
	var err error
	s, err = s.Capture(func(k string) string {
		if k == "GATEWAY_HTTP_READ_TIMEOUT" {
			return "50s"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	p := HTTPBootPolicy{}
	selected, err := s.SelectHTTPBootPolicy(&p)
	if err != nil {
		t.Fatal(err)
	}
	values, sources := selected.HTTPBootState()
	if *values != (HTTPBootPolicy{"50s", "5s", "1m", 4096}) || *sources != (HTTPBootSources{"environment", "console", "console", "console"}) {
		t.Fatal(values, sources)
	}
	if selected.ReadTimeout != "45s" || selected.ReadHeaderTimeout != "7s" || selected.IdleTimeout != "2m" {
		t.Fatal("raw YAML mutated")
	}
	for i, row := range selected.Settings() {
		if i > 0 && (row.Value != nil || row.Source != nil) {
			t.Fatal("legacy console ownership mislabeled")
		}
	}
	reverted, err := selected.SelectHTTPBootPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	values, sources = reverted.HTTPBootState()
	if *values != (HTTPBootPolicy{"50s", "7s", "2m", 4096}) || *sources != (HTTPBootSources{"environment", "yaml", "yaml", "default"}) {
		t.Fatal(values, sources)
	}
	if _, err = (ServerConfig{}).SelectHTTPBootPolicy(&p); err == nil {
		t.Fatal("unowned capture accepted")
	}
}

// GATEWAY_HTTP_IDLE_TIMEOUT overrides server.idle_timeout for one process,
// so an image started with its built-in configuration behind a load
// balancer can keep connections open longer than the balancer does. It wins
// over the YAML and a console policy, like the read timeout's override, has
// the YAML field's bounds and never echoes a refused value. The frozen
// catalogs keep the field's sources; the settings row says environment.
func TestHTTPIdleTimeoutEnvironmentOverride(t *testing.T) {
	env := func(value string) func(string) string {
		return func(k string) string {
			if k == IdleTimeoutEnvironment {
				return value
			}
			return ""
		}
	}
	s, err := (ServerConfig{IdleTimeout: "2m"}).Capture(env("330s"))
	if err != nil {
		t.Fatal(err)
	}
	limits, _ := s.AppliedHTTP()
	values, sources := s.HTTPBootState()
	if limits.IdleTimeout != 330*time.Second || values.IdleTimeout != "5m30s" || sources.IdleTimeout != "environment" || s.IdleTimeout != "2m" {
		t.Fatal(limits, values, sources)
	}
	if row := s.Settings()[2]; row.Source == nil || *row.Source != "environment" || *row.Value != "5m30s" {
		t.Fatal(row)
	}
	selected, err := s.SelectHTTPBootPolicy(&HTTPBootPolicy{"30s", "5s", "1m", 0})
	if err != nil {
		t.Fatal(err)
	}
	values, sources = selected.HTTPBootState()
	if values.IdleTimeout != "5m30s" || sources.IdleTimeout != "environment" || sources.ReadTimeout != "console" {
		t.Fatal("a console policy replaced the environment's idle timeout", values, sources)
	}
	if empty, err := (ServerConfig{IdleTimeout: "2m"}).Capture(env("")); err != nil || empty.boot.sources[2] != "yaml" {
		t.Fatal("an empty variable is not an override", err)
	}
	for _, bad := range []string{"-7s", "31m", "soon"} {
		_, err := (ServerConfig{}).Capture(env(bad))
		if err == nil || strings.Contains(err.Error(), bad) {
			t.Fatal("accepted or echoed", bad, err)
		}
	}
}

// The backlog is optional on the wire so bodies stored before this change keep
// loading, and a default zero is omitted so older replicas can still read an
// override that leaves it alone.
func TestHTTPBootPolicyListenBacklog(t *testing.T) {
	durations := `"read_timeout":"30s","read_header_timeout":"5s","idle_timeout":"1m"`
	for raw, want := range map[string]int{`{` + durations + `}`: 0, `{` + durations + `,"listen_backlog":0}`: 0, `{` + durations + `,"listen_backlog":200}`: 200, `{` + durations + `,"listen_backlog":65535}`: 65535} {
		var p HTTPBootPolicy
		if err := json.Unmarshal([]byte(raw), &p); err != nil || p.ListenBacklog != want {
			t.Fatal(raw, err, p.ListenBacklog)
		}
	}
	for _, backlog := range []string{`null`, `"4096"`, `4096.5`, `1e3`, `199`, `65536`, `-1`, `true`} {
		var p HTTPBootPolicy
		if json.Unmarshal([]byte(`{`+durations+`,"listen_backlog":`+backlog+`}`), &p) == nil {
			t.Fatal("accepted backlog", backlog)
		}
	}
	var p HTTPBootPolicy
	if json.Unmarshal([]byte(`{"read_timeout":"30s","read_header_timeout":"5s","listen_backlog":4096}`), &p) == nil {
		t.Fatal("backlog replaced a required duration")
	}
	if raw, _ := json.Marshal(HTTPBootPolicy{"30s", "5s", "1m", 0}); string(raw) != `{`+durations+`}` {
		t.Fatal("default backlog changed the stored shape", string(raw))
	}
	if raw, _ := json.Marshal(HTTPBootPolicy{"30s", "5s", "1m", 300}); string(raw) != `{`+durations+`,"listen_backlog":300}` {
		t.Fatal(string(raw))
	}
	s, err := (ServerConfig{ListenBacklog: 8192}).Capture(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		policy *HTTPBootPolicy
		value  int
		source string
	}{{nil, 8192, "yaml"}, {&HTTPBootPolicy{}, 4096, "console"}, {&HTTPBootPolicy{ListenBacklog: 300}, 300, "console"}} {
		selected, err := s.SelectHTTPBootPolicy(tc.policy)
		if err != nil {
			t.Fatal(err)
		}
		values, sources := selected.HTTPBootState()
		limits, _ := selected.AppliedHTTP()
		if values.ListenBacklog != tc.value || limits.ListenBacklog != tc.value || sources.ListenBacklog != tc.source || selected.ListenBacklog != 8192 {
			t.Fatal(tc.policy, values, sources)
		}
	}
	if _, err := s.SelectHTTPBootPolicy(&HTTPBootPolicy{ListenBacklog: 100}); err == nil {
		t.Fatal("out-of-range console backlog selected")
	}
	if got := (HTTPBootPolicy{ListenBacklog: 300}).ProspectiveServer(ServerConfig{ListenBacklog: 8192}); got.ListenBacklog != 300 {
		t.Fatal("candidate validation ignores the backlog")
	}
}

// A console override never inherits YAML, so an explicit default backlog is
// the same choice as zero and is stored without the field.
func TestHTTPBootPolicyStoredDropsDefaultBacklog(t *testing.T) {
	for in, want := range map[int]int{0: 0, 4096: 0, 200: 200, 8192: 8192} {
		p := HTTPBootPolicy{"30s", "5s", "1m", in}
		if got := p.Stored(); got.ListenBacklog != want || got.ReadTimeout != "30s" || p.ListenBacklog != in {
			t.Fatal(in, got)
		}
	}
	raw, _ := json.Marshal(HTTPBootPolicy{"30s", "5s", "1m", 4096}.Stored())
	if string(raw) != `{"read_timeout":"30s","read_header_timeout":"5s","idle_timeout":"1m"}` {
		t.Fatal(string(raw))
	}
	s, _ := (ServerConfig{}).Capture(nil)
	for _, p := range []HTTPBootPolicy{{ListenBacklog: 4096}, {}} {
		selected, err := s.SelectHTTPBootPolicy(&p)
		values, sources := selected.HTTPBootState()
		if err != nil || values.ListenBacklog != 4096 || sources.ListenBacklog != "console" {
			t.Fatal("zero and the default select different listeners", p)
		}
	}
}

func TestHTTPSettingsForCatalog(t *testing.T) {
	s, _ := (ServerConfig{ListenBacklog: 300}).Capture(nil)
	for version, want := range map[int]int{1: 3, 24: 3, ListenBacklogCatalogVersion: 4} {
		rows := s.SettingsForCatalog(version)
		if len(rows) != want || rows[len(rows)-1].Key != map[int]string{3: "server.idle_timeout", 4: "server.listen_backlog"}[want] {
			t.Fatal(version, rows)
		}
	}
	if rows := s.SettingsForCatalog(1); cap(rows) != 3 {
		t.Fatal("legacy rows can grow into the backlog row")
	}
}
