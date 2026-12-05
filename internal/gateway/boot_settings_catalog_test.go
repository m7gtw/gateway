package gateway

import (
	"encoding/json"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Without the V25 selector the restart DTO members are byte-identical to the
// three-duration shape a console from before the listen backlog reads.
func TestBootStateForCatalogKeepsLegacyBytes(t *testing.T) {
	policy := &config.HTTPBootPolicy{ReadTimeout: "30s", ReadHeaderTimeout: "5s", IdleTimeout: "1m", ListenBacklog: 4096}
	sources := &config.HTTPBootSources{ReadTimeout: "environment", ReadHeaderTimeout: "yaml", IdleTimeout: "default", ListenBacklog: "console"}
	for _, version := range []int{1, 24} {
		p, s := bootStateForCatalog(version, policy, sources)
		rawPolicy, _ := json.Marshal(p)
		rawSources, _ := json.Marshal(s)
		if string(rawPolicy) != `{"read_timeout":"30s","read_header_timeout":"5s","idle_timeout":"1m"}` || string(rawSources) != `{"read_timeout":"environment","read_header_timeout":"yaml","idle_timeout":"default"}` {
			t.Fatal(version, string(rawPolicy), string(rawSources))
		}
	}
	p, s := bootStateForCatalog(25, policy, sources)
	rawPolicy, _ := json.Marshal(p)
	rawSources, _ := json.Marshal(s)
	if string(rawPolicy) != `{"read_timeout":"30s","read_header_timeout":"5s","idle_timeout":"1m","listen_backlog":4096}` || string(rawSources) != `{"read_timeout":"environment","read_header_timeout":"yaml","idle_timeout":"default","listen_backlog":"console"}` {
		t.Fatal(string(rawPolicy), string(rawSources))
	}
	for _, version := range []int{1, 25} {
		p, s := bootStateForCatalog(version, nil, nil)
		if raw, _ := json.Marshal(map[string]any{"p": p, "s": s}); string(raw) != `{"p":null,"s":null}` {
			t.Fatal("unowned capture must stay paired null", version, string(raw))
		}
	}
}

// A restart pending only for the backlog is invisible below the
// backlog's catalog version, so a console built before it can explain the flag.
func TestLegacyPendingIgnoresTheBacklog(t *testing.T) {
	desired := &config.HTTPBootPolicy{ReadTimeout: "30s", ReadHeaderTimeout: "5s", IdleTimeout: "1m", ListenBacklog: 0}
	applied := &config.HTTPBootPolicy{ReadTimeout: "30s", ReadHeaderTimeout: "5s", IdleTimeout: "1m", ListenBacklog: 300}
	sources := &config.HTTPBootSources{ReadTimeout: "console", ReadHeaderTimeout: "console", IdleTimeout: "console", ListenBacklog: "console"}
	dv, ds := bootStateForCatalog(24, desired, sources)
	av, as := bootStateForCatalog(24, applied, sources)
	if legacyPending(dv, ds, av, as) {
		t.Fatal("legacy view reports a restart its members cannot show")
	}
	changed := *applied
	changed.ReadTimeout = "45s"
	av, as = bootStateForCatalog(24, &changed, sources)
	if !legacyPending(dv, ds, av, as) {
		t.Fatal("legacy view hides a pending duration")
	}
}
