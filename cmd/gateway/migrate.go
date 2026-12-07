package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/signal"
	"syscall"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// migrateExitPending is the status of `gateway migrate --check` when the
// database lacks migrations this binary has: distinct from 0 (current), 1
// (could not tell) and 2 (usage), so a script can branch on it.
const migrateExitPending = 3

// migrate is the deliberate schema step for storage.database.auto_migrate
// false: it applies the pending migrations under the same advisory lock and
// timeouts as a booting gateway, logs the same database_ready line, and exits
// without opening the listener. With check it only reports, changing nothing.
// It reads the same configuration and database URL as the server.
func migrate(check bool, getenv func(string) string, stdout, stderr io.Writer) int {
	c, err := loadStartupConfig(getenv)
	if err != nil {
		if diagnosis := config.SecretManagerDiagnosis(); diagnosis != "" {
			err = fmt.Errorf("%w; %s", err, diagnosis)
		}
		fmt.Fprintf(stderr, "invalid configuration: %v\n", err)
		return 1
	}
	level := slog.LevelInfo
	switch c.Logging.EffectiveLevel() {
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	log := slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: level}))
	// The same override the server reads: a value the server would refuse is
	// refused here too, before anything connects. Empty means not set.
	if _, err := c.Storage.Database.CaptureAutoMigrate(getenv); err != nil {
		log.Error("migration_failed", "error", err)
		return 1
	}
	// The time limit override applies to this command as it does to the server.
	settings, err := c.Storage.Database.CaptureMigrationTimeout(getenv)
	if err != nil {
		log.Error("migration_failed", "error", err)
		return 1
	}
	c.Storage.Database = settings
	databaseURL := config.Secret(c.Storage.DatabaseURLEnv)
	if databaseURL == "" {
		log.Error("migration_failed", "error", c.Storage.DatabaseRequired())
		return 1
	}
	opts := c.Storage.Database.Normalized()
	ctx, cancel := context.WithTimeout(context.Background(), opts.Duration(opts.StartupTimeout)+opts.Duration(opts.MigrationTimeout))
	defer cancel()
	// A stopped Job or Ctrl-C cancels the step in flight: PostgreSQL rolls it
	// back and the next run resumes after the last committed one.
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if check {
		status, err := store.CheckConfigured(ctx, databaseURL, c.Storage)
		if err != nil {
			log.Error("migration_check_failed", "error", err)
			return 1
		}
		log.Info("schema_status", "schema_current", status.Current, "schema_required", status.Required,
			"migrations_pending", len(status.Pending), "up_to_date", status.UpToDate())
		if !status.UpToDate() {
			return migrateExitPending
		}
		return 0
	}
	// Each step is logged as it commits: a run that fails or is stopped later
	// still shows what it applied, and the failure names the step it stopped at.
	database, err := store.MigrateConfigured(ctx, databaseURL, c.Storage, func(step store.AppliedMigration) {
		logMigrationApplied(log, step)
	})
	if err != nil {
		var step *store.MigrationStepError
		if errors.As(err, &step) {
			log.Error("migration_failed", "failed_step", step.Version, "schema_reached", step.Reached, "error", err)
		} else {
			log.Error("migration_failed", "error", err)
		}
		return 1
	}
	logDatabaseReady(log, database.Boot())
	database.Close()
	return 0
}
