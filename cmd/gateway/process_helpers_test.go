package main

import (
	"os"
	"testing"
)

// TestMain serves the child processes some tests start from this test
// binary: with a helper's variable set, the process runs that helper instead
// of the tests and exits. The parents also pass -test.run=^$, so a child that
// missed its variable runs no test rather than all of them.
func TestMain(m *testing.M) {
	if profile := os.Getenv("GATEWAY_RUNTIME_HELPER_PROFILE"); profile != "" {
		runtimeProcessHelper(profile)
	}
	if os.Getenv("GATEWAY_MIGRATE_BOOT_HELPER") != "" {
		migrationBootProcessHelper()
	}
	if os.Getenv("GATEWAY_BOOT_RETRY_HELPER") != "" {
		bootRetryProcessHelper()
	}
	if os.Getenv("GATEWAY_FAKE_AGY_HELPER") != "" {
		fakeAgyHelper()
	}
	os.Exit(m.Run())
}
