package topicsapi

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// The read of the stored Topics settings (topicSettings, topicsapi.go) had
// a fixed 2 s bound: a database that held gateway_topic_settings longer
// made the first read fall back to the YAML block, so the worker and the
// console ran on settings the operator had replaced. It now takes the
// admin step bound (storage.database.admin_timeout, 30 s in the fixture):
// held 3.6 s, the stored settings are still the ones in force.
func TestTopicsStepsFollowTheDatabaseBoundsPostgres(t *testing.T) {
	s, db, _ := ownershipFixture(t, "http://127.0.0.1:1")
	ctx := t.Context()
	stored := config.TopicsConfig{SummaryModel: "stored-summariser"}
	version, err := db.SetTopicSettings(ctx, &stored, 0, "bounds-test")
	if err != nil {
		t.Fatal(err)
	}
	m := moduleOf(s)
	released := gatewaytest.HoldTables(t, 3600*time.Millisecond, "gateway_topic_settings")
	start := time.Now()
	view := m.topicSettings(ctx)
	took := time.Since(start)
	<-released
	if view.Source != "api" || view.Version != version || view.Raw.SummaryModel != "stored-summariser" {
		t.Fatalf("settings read held 3.6 s fell back after %v: source %q version %d (want api %d) summary %q", took, view.Source, view.Version, version, view.Raw.SummaryModel)
	}
	if took < 3*time.Second {
		t.Fatal("the read did not wait for the held table", took)
	}
}

// The worker's read of the settings holds no lock while it waits on the
// database: a console handler that forgets the cached settings (a settings
// save) or reads them returns at once instead of waiting out the worker's
// read. A read that started before the forget does not store its older
// view. Before, the read held the module's state lock for its whole bound.
func TestTopicSettingsReadHoldsNoLockPostgres(t *testing.T) {
	s, db, _ := ownershipFixture(t, "http://127.0.0.1:1")
	ctx := t.Context()
	stored := config.TopicsConfig{SummaryModel: "stored-summariser"}
	if _, err := db.SetTopicSettings(ctx, &stored, 0, "bounds-test"); err != nil {
		t.Fatal(err)
	}
	m := moduleOf(s)
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	released := gatewaytest.HoldTables(t, 3*time.Second, "gateway_topic_settings")
	read := make(chan topicSettingsView, 1)
	go func() { read <- m.workerTopicSettings(ctx) }()
	for deadline := time.Now().Add(15 * time.Second); ; {
		var waiting bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE relation='gateway_topic_settings'::regclass AND NOT granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the worker's read never waited on the held table")
		}
	}
	forgot := make(chan struct{})
	go func() {
		m.forgetTopicSettings()
		close(forgot)
	}()
	select {
	case <-forgot:
	case <-released:
		t.Fatal("forgetting the settings waited for the worker's read")
	}
	<-released
	if view := <-read; view.Source != "api" {
		t.Fatal("the worker's read", view.Source)
	}
	m.st().mu.Lock()
	cached := !m.st().loadedAt.IsZero()
	m.st().mu.Unlock()
	if cached {
		t.Fatal("a read that started before the forget stored its view")
	}
}
