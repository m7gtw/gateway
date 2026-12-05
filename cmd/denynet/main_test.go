//go:build linux || darwin

package main

import (
	"net"
	"reflect"
	"strings"
	"testing"
)

// The relayed ports come from every GATEWAY_TEST_ variable that names a
// loopback address, as a URL or a bare host:port, and from nothing else.
func TestServiceEndpoints(t *testing.T) {
	ports, err := serviceEndpoints([]string{
		"GATEWAY_TEST_DATABASE_URL=postgres://user:secret@127.0.0.1:5433/db?sslmode=disable",
		"GATEWAY_TEST_REDIS_URL=redis://127.0.0.1:6380/0",
		"GATEWAY_TEST_MEMCACHED_ADDRESS=127.0.0.1:11212",
		"GATEWAY_TEST_ANALYTICS=localhost:9001",
		"GATEWAY_TEST_SAME_PORT=127.0.0.1:5433",
		"GATEWAY_TEST_CLICKHOUSE_USER=gateway_test",
		"GATEWAY_TEST_RUN_ID=0123456789abcdef",
		"GATEWAY_TEST_EMPTY=",
		"GATEWAY_TEST_NOT_A_PORT=127.0.0.1:http",
		"GATEWAY_TEST_OUT_OF_RANGE=127.0.0.1:70000",
		"DATABASE_URL=postgres://u:p@10.0.0.5:5432/db",
		"NOT_AN_ENTRY",
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{5433, 6380, 9001, 11212}; !reflect.DeepEqual(ports, want) {
		t.Fatalf("ports %v, want %v", ports, want)
	}
	for _, entry := range []string{"GATEWAY_TEST_DATABASE_URL=postgres://u:p@10.0.0.5:5432/db", "GATEWAY_TEST_REDIS_URL=redis://cache.example:6379/0", "GATEWAY_TEST_MEMCACHED_ADDRESS=[::1]:11211"} {
		if _, err := serviceEndpoints([]string{entry}); err == nil || !strings.Contains(err.Error(), "not on loopback") {
			t.Errorf("%s: %v, want a refusal", entry, err)
		}
	}
}

// A report proves the denial only when every part of it holds.
func TestVerdict(t *testing.T) {
	denied := dialResult{Class: "denied", Error: "connect: operation not permitted"}
	unreachable := dialResult{Class: "unreachable", Error: "connect: network is unreachable"}
	timeouts := []dialResult{{Class: "timeout"}, {Class: "timeout"}}
	good := report{Loopback: "ok", IPv4: denied, IPv6: denied, Services: map[int]string{5433: "ok"}, Namespace: "net:[2]"}
	if problems := verdict(good, timeouts, []int{5433}, "net:[1]"); len(problems) != 0 {
		t.Fatalf("a complete proof refused: %v", problems)
	}
	if problems := verdict(good, timeouts, []int{5433}, ""); len(problems) != 0 {
		t.Fatalf("a complete sandbox proof refused: %v", problems)
	}
	namespaced := good
	namespaced.IPv4, namespaced.IPv6 = unreachable, unreachable
	if problems := verdict(namespaced, timeouts, []int{5433}, "net:[1]"); len(problems) != 0 {
		t.Fatalf("no route out of the namespace refused: %v", problems)
	}
	// Without a namespace, a missing route is not the sandbox's refusal.
	if problems := verdict(namespaced, timeouts, []int{5433}, ""); len(problems) != 2 {
		t.Fatalf("no route without a sandbox accepted: %v", problems)
	}
	for name, tc := range map[string]struct {
		change          func(*report)
		controls        []dialResult
		parentNamespace string
		want            string
	}{
		"loopback down":        {func(r *report) { r.Loopback = "connection refused" }, timeouts, "net:[1]", "loopback unreachable"},
		"loopback not probed":  {func(r *report) { r.Loopback = "" }, timeouts, "net:[1]", "loopback unreachable"},
		"public address open":  {func(r *report) { r.IPv4 = dialResult{Class: "connected"} }, timeouts, "net:[1]", "192.0.2.1:9 was not refused"},
		"public timeout":       {func(r *report) { r.IPv6 = dialResult{Class: "timeout"} }, timeouts, "net:[1]", "was not refused (timeout"},
		"public name resolves": {func(r *report) { r.Resolved = []string{"203.0.113.7"} }, timeouts, "net:[1]", "example.com resolved"},
		"service unreachable":  {func(r *report) { r.Services = map[int]string{5433: "connection refused"} }, timeouts, "net:[1]", "port 5433 unreachable"},
		"service not probed":   {func(r *report) { r.Services = map[int]string{} }, timeouts, "net:[1]", "port 5433 unreachable"},
		"service listing":      {func(r *report) { r.Services[0] = "GATEWAY_TEST_X names 10.0.0.5" }, timeouts, "net:[1]", "names 10.0.0.5"},
		"proxy kept":           {func(r *report) { r.Proxies = []string{"HTTPS_PROXY"} }, timeouts, "net:[1]", "proxy variables reached"},
		"same namespace":       {func(r *report) { r.Namespace = "net:[1]" }, timeouts, "net:[1]", "same"},
		"control also denied":  {func(r *report) {}, []dialResult{{Class: "timeout"}, denied}, "", "unwrapped control was refused too"},
	} {
		seen := good
		seen.Services = map[int]string{5433: "ok"}
		tc.change(&seen)
		problems := verdict(seen, tc.controls, []int{5433}, tc.parentNamespace)
		if tc.want == "same" {
			tc.want = "this process's network namespace"
		}
		if len(problems) != 1 || !strings.Contains(problems[0], tc.want) {
			t.Errorf("%s: %v, want one problem with %q", name, problems, tc.want)
		}
	}
}

// classify tells an immediate refusal from a dial that got through or was
// refused by the far end.
func TestClassify(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		if conn, err := listener.Accept(); err == nil {
			conn.Close()
		}
	}()
	if got := classify(listener.Addr().String()); got.Class != "connected" {
		t.Errorf("open loopback port: %+v", got)
	}
	address := listener.Addr().String()
	listener.Close()
	if got := classify(address); got.Class != "other" || !strings.Contains(got.Error, "refused") {
		t.Errorf("closed loopback port: %+v", got)
	}
}
