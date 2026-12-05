package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
	"io"
	"log/slog"
	"os/signal"
	"syscall"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

func validReencryptArguments(args []string) bool {
	return len(args) == 2 && args[0] == "reencrypt" && args[1] == "--check" || len(args) == 3 && args[0] == "reencrypt" && args[1] == "--apply" && args[2] == "--offline"
}
func reencrypt(apply bool, getenv func(string) string, stdout, stderr io.Writer) (code int) {
	started := time.Now()
	log := slog.New(telemetry.NewContextHandler(slog.NewJSONHandler(stdout, nil)))
	var nonce [16]byte
	if _, e := rand.Read(nonce[:]); e != nil {
		log.Error("provider_reencryption_failed", "reason", "request_id_unavailable")
		return 1
	}
	request := hex.EncodeToString(nonce[:])
	span := telemetry.NewRoot("")
	span.RequestID = request
	ctx := telemetry.ContextWithSpan(context.Background(), span)
	log = log.With("correlation_id", request)
	c, e := loadStartupConfig(getenv)
	if e != nil {
		log.ErrorContext(ctx, "provider_reencryption_failed", "reason", "invalid_configuration")
		return 1
	}
	opts := c.Storage.Reencrypt.Effective()
	if e = opts.Validate(); e != nil {
		log.ErrorContext(ctx, "provider_reencryption_failed", "reason", "invalid_reencryption_policy")
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, opts.Duration())
	defer cancel()
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log, finish, e := newReencryptTelemetry(ctx, c, stdout, getenv, started)
	if e != nil {
		log = slog.New(telemetry.NewContextHandler(slog.NewJSONHandler(stdout, nil))).With("correlation_id", request)
		log.ErrorContext(ctx, "provider_reencryption_failed", "reason", "telemetry_configuration_unavailable")
		return 1
	}
	defer func() { finish(code) }()
	if !c.Features["provider_key_rotation"] {
		log.ErrorContext(ctx, "provider_reencryption_failed", "reason", "provider_key_rotation_disabled")
		return 1
	}
	ring, e := c.ProviderSecretRing()
	if e != nil {
		log.ErrorContext(ctx, "provider_reencryption_failed", "reason", "provider_keyring_unavailable")
		return 1
	}
	// An administrative encryption step must never apply a schema migration,
	// even when auto_migrate or its environment override enables normal boot DDL.
	storage := c.Storage
	disabled := false
	storage.Database.AutoMigrate = &disabled
	database, e := store.OpenMaintenance(ctx, config.Secret(c.Storage.DatabaseURLEnv), storage)
	if e != nil {
		log.ErrorContext(ctx, "provider_reencryption_failed", "reason", "database_schema_unavailable")
		return 1
	}
	defer database.Close()
	result, e := database.ReencryptProviderSecrets(ctx, store.ReencryptOptions{PageSize: opts.PageSize, MaxCiphertextBytes: int64(opts.MaxCiphertextMiB) << 20, Apply: apply, RequestID: request}, ring.Reencrypt)
	if e != nil {
		logReencryptFailureContext(log, ctx, e, ctx.Err())
		return 1
	}
	event := "provider_reencryption_checked"
	if apply {
		event = "provider_reencryption_applied"
	}
	log.InfoContext(ctx, event, "scanned", result.Scanned, "needs_reencryption", result.NeedsReencryption, "already_current", result.AlreadyCurrent, "rewritten", result.Rewritten, "applied", result.Applied, "snapshot_only", true)
	if !apply && result.NeedsReencryption > 0 {
		return 3
	}
	return 0
}

func logReencryptFailureContext(log *slog.Logger, ctx context.Context, err, contextErr error) {
	reason := "reencryption_failed"
	if errors.Is(err, store.ErrReencryptOutcomeUnknown) {
		reason = "commit_outcome_unknown"
	} else if contextErr != nil {
		reason = "cancelled_or_deadline"
	} else if errors.Is(err, store.ErrReencryptBusy) {
		reason = "writers_not_quiesced"
	} else if errors.Is(err, store.ErrReencryptValue) {
		reason = "ciphertext_invalid_or_oversized"
	}
	// A failed COMMIT can have succeeded on the server. Never attach applied:false
	// or a rollback promise to an unknown outcome.
	log.ErrorContext(ctx, "provider_reencryption_failed", "reason", reason)
}
