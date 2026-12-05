// Package testservices hands integration tests the services of the owned
// test fixture (scripts/with-test-services.py), and refuses to let a test
// skip when that fixture is running but did not supply what the test needs.
//
// Every analytics-store test skipped when GATEWAY_TEST_CLICKHOUSE_ADDRESS was
// unset, and no gate set it, so all of them skipped in every gate and in CI
// with the runs green. The fixture now runs a ClickHouse server; this
// package makes a missing service (PostgreSQL, Redis, Memcached or
// ClickHouse) a failure wherever the fixture is active, so the skip cannot
// hide again. Outside the fixture (a plain `go test` on a workstation, or the
// fast gate's Go round, which runs without services by design) the tests
// still skip.
//
// Only test files import this package (scripts/test-support-packages.txt).
package testservices

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// The variables the fixture sets for a test process. FixtureRun is set only
// by the owned fixture, once its services are healthy, and names the run.
// The test hygiene check (go run ./cmd/testhygiene) refuses a test
// elsewhere that skips when one of the others is unset.
const (
	FixtureRun         = "GATEWAY_TEST_RUN_ID"
	DatabaseURL        = "GATEWAY_TEST_DATABASE_URL"
	RedisURL           = "GATEWAY_TEST_REDIS_URL"
	MemcachedAddress   = "GATEWAY_TEST_MEMCACHED_ADDRESS"
	ClickHouseAddress  = "GATEWAY_TEST_CLICKHOUSE_ADDRESS"
	ClickHouseUser     = "GATEWAY_TEST_CLICKHOUSE_USER"
	ClickHousePassword = "GATEWAY_TEST_CLICKHOUSE_PASSWORD"
)

// Database returns the URL of the test PostgreSQL server. Inside the owned
// fixture a missing variable fails the test; outside it the test is skipped.
func Database(t testing.TB) string {
	t.Helper()
	return service(t, "PostgreSQL", DatabaseURL)
}

// Redis returns the URL of the test Redis server, as Database does.
func Redis(t testing.TB) string {
	t.Helper()
	return service(t, "Redis", RedisURL)
}

// Memcached returns the address of the test Memcached server, as Database
// does.
func Memcached(t testing.TB) string {
	t.Helper()
	return service(t, "Memcached", MemcachedAddress)
}

// ClickHouse returns the address of the test ClickHouse server (native
// protocol); the user and password are in ClickHouseUser and
// ClickHousePassword. Inside the owned fixture a missing variable fails the
// test; outside it the test is skipped.
func ClickHouse(t testing.TB) string {
	t.Helper()
	return service(t, "ClickHouse", ClickHouseAddress, ClickHouseUser, ClickHousePassword)
}

func service(t testing.TB, label string, names ...string) string {
	t.Helper()
	value, err := lookup(os.Getenv, label, names...)
	if err != nil {
		t.Fatal(err)
	}
	if value == "" {
		t.Skip("set " + strings.Join(names, ", ") + " for the " + label + " integration, or run through scripts/with-test-services.py")
	}
	return value
}

// lookup decides from the environment: the first variable's value, nothing
// (skip), or an error when the fixture is active and any of the variables
// is missing. Outside the fixture a developer's own server needs only the
// first variable.
func lookup(getenv func(string) string, label string, names ...string) (string, error) {
	value := getenv(names[0])
	if getenv(FixtureRun) == "" {
		return value, nil
	}
	for _, name := range names {
		if getenv(name) == "" {
			return "", errors.New("the owned test fixture is active (" + FixtureRun + " is set) but " + name + " is not: the " + label + " tests would skip; the fixture must run its " + label + " service")
		}
	}
	return value, nil
}
