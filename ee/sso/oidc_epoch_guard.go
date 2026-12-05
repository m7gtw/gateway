package sso

import (
	"context"
	"log/slog"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

// checkOIDCSessionEpoch (oidc_epoch_guard) refuses startup with a
// legacy OIDC session_epoch that would revive retired session cookies: one
// used before that is not the latest, or an empty epoch once one was
// recorded. Advancing to a never-used epoch records it as the latest. Off
// by default; the epoch stays an operator procedure without the flag.
// checkOIDCSessionEpoch only reads; recordOIDCSessionEpoch, called once every
// other boot step passed, records a new epoch, so a boot that fails in
// between never blocks a rollback to the previous epoch.
func checkOIDCSessionEpoch(ctx context.Context, db *store.Store, c *config.Config) error {
	if !oidcEpochGuarded(c, db) {
		return nil
	}
	_, err := db.CheckOIDCSessionEpoch(ctx, c.Admin.OIDC.SessionEpoch)
	return err
}

func oidcEpochGuarded(c *config.Config, db *store.Store) bool {
	return c.Features["oidc_epoch_guard"] && c.Features["oidc_login"] && c.Admin.OIDC != nil && db != nil
}

// recordOIDCSessionEpoch admits the epoch again under the lock (another
// replica may have advanced since the check) and records it when new.
func recordOIDCSessionEpoch(ctx context.Context, db *store.Store, c *config.Config, log *slog.Logger) error {
	if !oidcEpochGuarded(c, db) {
		return nil
	}
	status, err := db.AdmitOIDCSessionEpoch(ctx, c.Admin.OIDC.SessionEpoch)
	if err != nil {
		return err
	}
	if status.Advanced && log != nil {
		// The sequence is safe to log; the epoch value itself is not logged.
		log.Info("oidc_session_epoch_advanced", "sequence", status.Sequence)
	}
	return nil
}

func init() {
	eehooks.CheckOIDCSessionEpoch = checkOIDCSessionEpoch
	eehooks.RecordOIDCSessionEpoch = recordOIDCSessionEpoch
}
