package main

import (
	"log/slog"

	"github.com/m7gtw/gateway/internal/store"
)

// logDatabaseBoot reports what opening PostgreSQL took: one line per applied
// migration, then a summary. An upgrade shows here how long each new schema
// step held the database and how long this replica waited for another one
// holding the migration lock.
func logDatabaseBoot(log *slog.Logger, boot store.Boot) {
	if log == nil {
		return
	}
	for _, step := range boot.Applied {
		logMigrationApplied(log, step)
	}
	logDatabaseReady(log, boot)
}

// logMigrationApplied is one committed schema step. `gateway migrate` logs it
// as the step commits, so a run that fails later still shows its progress.
func logMigrationApplied(log *slog.Logger, step store.AppliedMigration) {
	log.Info("migration_applied", "version", step.Version, "duration_ms", step.Duration.Milliseconds())
}

func logDatabaseReady(log *slog.Logger, boot store.Boot) {
	// migration_mode is "verify" when storage.database.auto_migrate false let
	// this process only check the schema (migrations_ms is then that check).
	log.Info("database_ready", "connect_ms", boot.Connect.Milliseconds(), "migration_lock_wait_ms", boot.LockWait.Milliseconds(),
		"schema_from", boot.SchemaFrom, "schema_to", boot.SchemaTo, "migrations_applied", len(boot.Applied), "migrations_ms", boot.Migrations.Milliseconds(),
		"migration_mode", boot.Mode)
	// A replica from before the rename wrote under a retired flag id; the boot
	// moved it to the new id (overrides and approved grants). One line per
	// id, with the value a collision discarded. Remove with the pass once
	// upgrades from builds before the rename are no longer supported.
	for _, r := range boot.RenamedFeatureIDs {
		attrs := []any{"from", r.Old, "to", r.New, "override", r.Override, "grant", r.Grant}
		if r.Discarded != nil {
			attrs = append(attrs, "kept", r.Kept, "discarded_enabled", *r.Discarded)
		}
		log.Warn("retired_feature_id_renamed", attrs...)
	}
}
