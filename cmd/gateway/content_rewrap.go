package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os/signal"
	"syscall"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// contentRewrapLockTimeout bounds the wait on one batch's row locks: a
// capture being revealed or deleted holds its row only for that request.
const contentRewrapLockTimeout = 5 * time.Second

func validContentRewrapArguments(args []string) bool {
	return len(args) == 2 && args[0] == "content-rewrap" && (args[1] == "--check" || args[1] == "--apply") ||
		len(args) == 3 && args[0] == "content-rewrap" && args[1] == "--apply" && args[2] == "--unused-current-key"
}

// contentRewrap rewraps content-capture data keys under the current content
// key. Unlike provider reencryption it runs beside serving replicas:
// each batch commits on its own and every update is a compare-and-swap, so an
// interrupted run is resumed by running it again.
//
// Exit 0: nothing left to rewrap. 3: a check found records to rewrap, or an
// apply finished while records written meanwhile with the previous key
// remain (rerun). 1: configuration, storage, a lock timeout, cancellation, an
// unknown commit outcome, or records that name an unconfigured key or do not
// authenticate (left untouched).
func contentRewrap(apply, unusedCurrent bool, getenv func(string) string, stdout io.Writer) (code int) {
	started := time.Now()
	log := slog.New(telemetry.NewContextHandler(slog.NewJSONHandler(stdout, nil)))
	var nonce [16]byte
	if _, e := rand.Read(nonce[:]); e != nil {
		log.Error("content_rewrap_failed", "reason", "request_id_unavailable")
		return 1
	}
	request := hex.EncodeToString(nonce[:])
	span := telemetry.NewRoot("")
	span.RequestID = request
	ctx := telemetry.ContextWithSpan(context.Background(), span)
	log = log.With("correlation_id", request)
	c, e := loadStartupConfig(getenv)
	if e != nil {
		log.ErrorContext(ctx, "content_rewrap_failed", "reason", "invalid_configuration")
		return 1
	}
	opts := c.Storage.Reencrypt.Effective()
	if e = opts.Validate(); e != nil {
		log.ErrorContext(ctx, "content_rewrap_failed", "reason", "invalid_reencryption_policy")
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, opts.Duration())
	defer cancel()
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log, finish, e := newMaintenanceTelemetry(ctx, c, stdout, getenv, started, "gateway.content_rewrap")
	if e != nil {
		log = slog.New(telemetry.NewContextHandler(slog.NewJSONHandler(stdout, nil))).With("correlation_id", request)
		log.ErrorContext(ctx, "content_rewrap_failed", "reason", "telemetry_configuration_unavailable")
		return 1
	}
	defer func() { finish(code) }()
	if !c.Features["content_key_rotation"] {
		log.ErrorContext(ctx, "content_rewrap_failed", "reason", "content_key_rotation_disabled")
		return 1
	}
	keys, e := config.ContentEncryptionKeys(c.Storage)
	if e != nil || len(keys) == 0 {
		log.ErrorContext(ctx, "content_rewrap_failed", "reason", "content_keys_unavailable")
		return 1
	}
	// A key maintenance step never applies a schema migration.
	storage := c.Storage
	disabled := false
	storage.Database.AutoMigrate = &disabled
	database, e := store.OpenMaintenance(ctx, config.Secret(c.Storage.DatabaseURLEnv), storage)
	if e != nil {
		log.ErrorContext(ctx, "content_rewrap_failed", "reason", "database_schema_unavailable")
		return 1
	}
	defer database.Close()
	// The command's own environment chooses the target key. When no stored
	// record uses it yet, nothing shows that the serving replicas hold it:
	// moving every record to a key they lack would make them all unreadable.
	// That case needs an explicit acknowledgement.
	if apply && !unusedCurrent {
		usage, uerr := database.ContentKeyUsage(ctx)
		if uerr != nil {
			log.ErrorContext(ctx, "content_rewrap_failed", "reason", "status_unavailable")
			return 1
		}
		used := false
		for _, u := range usage {
			used = used || (u.Ref == keys[0].Ref && u.Records > 0)
		}
		if !used && len(usage) > 0 {
			log.ErrorContext(ctx, "content_rewrap_failed", "reason", "current_key_unused")
			return 1
		}
	}
	result, e := database.RewrapContentCaptures(ctx, keys[0].Ref, store.ContentRewrapOptions{BatchSize: opts.PageSize, Apply: apply, RequestID: request, LockTimeout: contentRewrapLockTimeout}, gateway.ContentRewrapTransform(keys))
	if e != nil {
		// Committed batches stay committed: report them, never a rollback.
		log.ErrorContext(ctx, "content_rewrap_failed", "reason", contentRewrapReason(e, ctx.Err()), "rewrapped", result.Rewrapped, "batches", result.Batches)
		return 1
	}
	// The task text of agent runs is wrapped by the same key:
	// the same pass, counted with the records.
	tasks, e := database.RewrapAgentRunTasks(ctx, keys[0].Ref, store.ContentRewrapOptions{BatchSize: opts.PageSize, Apply: apply, RequestID: request, LockTimeout: contentRewrapLockTimeout}, gateway.AgentTaskRewrapTransform(keys))
	result.Scanned, result.Pending, result.Rewrapped, result.AlreadyCurrent = result.Scanned+tasks.Scanned, result.Pending+tasks.Pending, result.Rewrapped+tasks.Rewrapped, result.AlreadyCurrent+tasks.AlreadyCurrent
	result.UnknownKey, result.Unreadable, result.Vanished, result.Batches = result.UnknownKey+tasks.UnknownKey, result.Unreadable+tasks.Unreadable, result.Vanished+tasks.Vanished, result.Batches+tasks.Batches
	if e != nil {
		log.ErrorContext(ctx, "content_rewrap_failed", "reason", contentRewrapReason(e, ctx.Err()), "rewrapped", result.Rewrapped, "batches", result.Batches)
		return 1
	}
	// Topic summaries are wrapped by the same key too.
	sums, e2 := database.RewrapTopicSummaries(ctx, keys[0].Ref, store.ContentRewrapOptions{BatchSize: opts.PageSize, Apply: apply, RequestID: request, LockTimeout: contentRewrapLockTimeout}, gateway.TopicSummaryRewrapTransform(keys))
	result.Scanned, result.Pending, result.Rewrapped, result.AlreadyCurrent = result.Scanned+sums.Scanned, result.Pending+sums.Pending, result.Rewrapped+sums.Rewrapped, result.AlreadyCurrent+sums.AlreadyCurrent
	result.UnknownKey, result.Unreadable, result.Vanished, result.Batches = result.UnknownKey+sums.UnknownKey, result.Unreadable+sums.Unreadable, result.Vanished+sums.Vanished, result.Batches+sums.Batches
	if e2 != nil {
		log.ErrorContext(ctx, "content_rewrap_failed", "reason", contentRewrapReason(e2, ctx.Err()), "rewrapped", result.Rewrapped, "batches", result.Batches)
		return 1
	}
	event := "content_rewrap_checked"
	if apply {
		event = "content_rewrap_applied"
	}
	// A replica still writing with the previous key adds records behind the
	// cursor; the live count, not this run, says whether retirement is safe.
	remaining := int64(0)
	if usage, uerr := database.ContentKeyUsage(ctx); uerr == nil {
		for _, u := range usage {
			if u.Ref != keys[0].Ref {
				remaining += u.Records
			}
		}
	} else {
		log.ErrorContext(ctx, "content_rewrap_failed", "reason", "status_unavailable", "rewrapped", result.Rewrapped)
		return 1
	}
	log.InfoContext(ctx, event, "scanned", result.Scanned, "pending", result.Pending, "rewrapped", result.Rewrapped, "already_current", result.AlreadyCurrent, "unknown_key", result.UnknownKey, "unreadable", result.Unreadable, "vanished", result.Vanished, "batches", result.Batches, "remaining", remaining, "applied", result.Applied)
	if result.UnknownKey > 0 || result.Unreadable > 0 {
		log.ErrorContext(ctx, "content_rewrap_failed", "reason", "records_left_untouched", "unknown_key", result.UnknownKey, "unreadable", result.Unreadable)
		return 1
	}
	if remaining > 0 {
		return 3
	}
	return 0
}

func contentRewrapReason(err, contextErr error) string {
	switch {
	case errors.Is(err, store.ErrContentRewrapOutcome):
		return "commit_outcome_unknown"
	case contextErr != nil:
		return "cancelled_or_deadline"
	case errors.Is(err, store.ErrContentRewrapBusy):
		return "record_lock_timeout"
	}
	return "rewrap_failed"
}
