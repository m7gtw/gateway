package config

import (
	"strings"
	"testing"
)

// The bound named in the error is the number of built-in roles, not a
// stale constant (it said 6 while seven roles exist).
func TestLocalMFARequiredRolesBoundNamesEveryBuiltInRole(t *testing.T) {
	roles := append(append([]string(nil), LocalMFARoles...), "admin")
	err := LocalMFAPolicy{RequiredRoles: roles}.Validate()
	if err == nil || !strings.Contains(err.Error(), "at most 7 roles") || len(LocalMFARoles) != 7 {
		t.Fatal(err)
	}
	if err := (LocalMFAPolicy{RequiredRoles: append([]string(nil), LocalMFARoles...)}).Validate(); err != nil {
		t.Fatal("every built-in role at once refused:", err)
	}
}
