package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// native-mfa-reset is the explicit maintenance recovery for a console
// identity whose factors and recovery codes are lost, notably the
// shared admin or viewer, which no administrator can reset over HTTP. It
// needs the database and configuration, removes the factors and leaves the
// same restricted enrollment latch as an administrator reset: the printed
// one-time ticket plus the identity's own first factor enroll a new factor.
// There is no HTTP bypass.

var nativeMFAResetPrincipal = lazyregexp.New(`^(usr_[A-Za-z0-9_-]{1,120}|shared:admin|shared:viewer)$`)

func validNativeMFAResetArguments(args []string) bool {
	return len(args) == 4 && args[0] == "native-mfa-reset" && args[1] == "--principal" && nativeMFAResetPrincipal.MatchString(args[2]) && args[3] == "--apply"
}

func nativeMFAReset(principal string, getenv func(string) string, stdout, stderr io.Writer) int {
	c, err := loadStartupConfig(getenv)
	if err != nil {
		fmt.Fprintln(stderr, "native-mfa-reset: invalid configuration")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	storage := c.Storage
	disabled := false
	storage.Database.AutoMigrate = &disabled
	database, err := store.OpenMaintenance(ctx, config.Secret(c.Storage.DatabaseURLEnv), storage)
	if err != nil {
		fmt.Fprintln(stderr, "native-mfa-reset: database or schema unavailable")
		return 1
	}
	defer database.Close()
	ticket, hash, err := gateway.NewNativeMFATicket()
	if err != nil {
		fmt.Fprintln(stderr, "native-mfa-reset: cannot create a ticket")
		return 1
	}
	expires, err := database.ResetNativeMFA(ctx, principal, hash, c.Admin.LocalMFABase().Durations().Ticket, "maintenance", "native-mfa-reset")
	if errors.Is(err, store.ErrNativeMFANotEnrolled) {
		fmt.Fprintln(stderr, "native-mfa-reset: this identity has no MFA to reset")
		return 3
	}
	if err != nil {
		fmt.Fprintln(stderr, "native-mfa-reset: reset failed")
		return 1
	}
	// The ticket is printed once to stdout for the operator to hand over
	// privately; it is never logged.
	_ = json.NewEncoder(stdout).Encode(map[string]any{"principal": principal, "enrollment_ticket": ticket, "ticket_expires_at": expires.UTC()})
	return 0
}
