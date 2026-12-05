// Package testservices hands integration tests the services of the owned
// test fixture (scripts/with-test-services.py), and refuses to let a test
// skip when that fixture is running but did not supply what the test needs.
//
// Every analytics-store test skipped when GATEWAY_TEST_CLICKHOUSE_ADDRESS was
// unset, and no gate set it, so all of them skipped in every gate and in CI
// with the runs green. The fixture now runs a ClickHouse server; this
// package makes a missing one a failure wherever the fixture is active, so
// the skip cannot hide again. Outside the fixture (a plain `go test` on a
// workstation) the tests still skip.
//
// Only test files import this package (scripts/test-support-packages.txt).
package testservices

import (
	"errors"
	"os"
	"testing"
)

// The variables the fixture sets for a test process. FixtureRun is set only
// by the owned fixture, once its services are healthy, and names the run.
const (
	FixtureRun         = "GATEWAY_TEST_RUN_ID"
	ClickHouseAddress  = "GATEWAY_TEST_CLICKHOUSE_ADDRESS"
	ClickHouseUser     = "GATEWAY_TEST_CLICKHOUSE_USER"
	ClickHousePassword = "GATEWAY_TEST_CLICKHOUSE_PASSWORD"
)

// ClickHouse returns the address of the test ClickHouse server (native
// protocol); the user and password are in ClickHouseUser and
// ClickHousePassword. Inside the owned fixture a missing variable fails the
// test; outside it the test is skipped.
func ClickHouse(t testing.TB) string {
	t.Helper()
	address, err := clickHouse(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	if address == "" {
		t.Skip("set " + ClickHouseAddress + " (and _USER, _PASSWORD) for the ClickHouse integration, or run through scripts/with-test-services.py")
	}
	return address
}

// clickHouse decides from the environment: an address, nothing (skip), or
// an error when the fixture is active and a variable it must set is missing.
func clickHouse(getenv func(string) string) (string, error) {
	address := getenv(ClickHouseAddress)
	if getenv(FixtureRun) == "" {
		return address, nil
	}
	for _, name := range []string{ClickHouseAddress, ClickHouseUser, ClickHousePassword} {
		if getenv(name) == "" {
			return "", errors.New("the owned test fixture is active (" + FixtureRun + " is set) but " + name + " is not: the analytics-store tests would skip; the fixture must run its ClickHouse service")
		}
	}
	return address, nil
}
