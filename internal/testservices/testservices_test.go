package testservices

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func environment(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

// The guard: inside the owned fixture a missing ClickHouse variable
// is an error (the test fails), never an empty answer (the test skips).
func TestClickHouseMissingInsideTheFixtureFails(t *testing.T) {
	complete := map[string]string{
		FixtureRun:         "0123456789abcdef0123456789abcdef",
		ClickHouseAddress:  "127.0.0.1:9000",
		ClickHouseUser:     "gateway_test",
		ClickHousePassword: "unit-only",
	}
	for _, missing := range []string{ClickHouseAddress, ClickHouseUser, ClickHousePassword} {
		values := map[string]string{}
		for k, v := range complete {
			if k != missing {
				values[k] = v
			}
		}
		address, err := clickHouse(environment(values))
		if err == nil || address != "" || !strings.Contains(err.Error(), missing) {
			t.Fatalf("without %s inside the fixture: address %q, error %v", missing, address, err)
		}
		if strings.Contains(err.Error(), "unit-only") {
			t.Fatal("the error echoes a credential")
		}
	}
	address, err := clickHouse(environment(complete))
	if err != nil || address != "127.0.0.1:9000" {
		t.Fatalf("complete fixture: %q, %v", address, err)
	}
}

// Outside the fixture a plain `go test` still skips without a server, and
// a developer's own server needs only the address.
func TestClickHouseOutsideTheFixtureSkipsOrUsesTheAddress(t *testing.T) {
	if address, err := clickHouse(environment(nil)); err != nil || address != "" {
		t.Fatalf("no fixture, no server: %q, %v", address, err)
	}
	if address, err := clickHouse(environment(map[string]string{ClickHouseAddress: "127.0.0.1:9000"})); err != nil || address != "127.0.0.1:9000" {
		t.Fatalf("no fixture, own server: %q, %v", address, err)
	}
}

// The helper itself, through a real test binary: run TestClickHouseGuardChild
// in a child process with a controlled environment and read its verdict.
func TestClickHouseHelperFailsInsideTheFixtureAndSkipsOutside(t *testing.T) {
	run := func(env ...string) string {
		cmd := exec.Command(os.Args[0], "-test.run=^TestClickHouseGuardChild$", "-test.v", "-test.count=1")
		cmd.Env = append([]string{"GATEWAY_TESTSERVICES_CHILD=1"}, env...)
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	if out := run(FixtureRun + "=0123456789abcdef0123456789abcdef"); !strings.Contains(out, "--- FAIL: TestClickHouseGuardChild") || strings.Contains(out, "--- SKIP") {
		t.Fatalf("inside the fixture without ClickHouse the test must fail, got:\n%s", out)
	}
	if out := run(); !strings.Contains(out, "--- SKIP: TestClickHouseGuardChild") {
		t.Fatalf("outside the fixture without ClickHouse the test must skip, got:\n%s", out)
	}
}

func TestClickHouseGuardChild(t *testing.T) {
	if os.Getenv("GATEWAY_TESTSERVICES_CHILD") != "1" {
		t.Skip("child process of TestClickHouseHelperFailsInsideTheFixtureAndSkipsOutside")
	}
	ClickHouse(t)
}
