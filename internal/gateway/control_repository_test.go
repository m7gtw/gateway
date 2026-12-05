package gateway

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/controlrepo"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

type controlReaderFixture struct {
	controlrepo.Repository
	snapshot controlrepo.Snapshot
	failure  error
}

func (r *controlReaderFixture) ControlSnapshot(context.Context) (controlrepo.Snapshot, error) {
	return r.snapshot, r.failure
}

func TestControlCandidateValidationHasNoPublicationOrControllerEffects(t *testing.T) {
	s, _ := adminFixture(t)
	s.base.Features["logging_management"] = true
	s.base.Storage.DatabaseURLEnv = "TEST_CONTROL_COMPONENT_DATABASE"
	t.Setenv("TEST_CONTROL_COMPONENT_DATABASE", "postgres://fixture@127.0.0.1/unused")
	var err error
	s.base.Logging, err = s.base.Logging.CaptureLevel("info")
	if err != nil {
		t.Fatal(err)
	}
	level, output := loggingTestController(s)
	before, version, logs := s.config.Load(), s.version.Load(), output.String()
	warn := "warn"
	snapshot := controlrepo.Snapshot{Version: 1, LoggingLevel: &warn}
	if err = s.ValidateControlSnapshot(snapshot); err != nil {
		t.Fatal(err)
	}
	if s.config.Load() != before || s.version.Load() != version || level.Level() != slog.LevelInfo || output.String() != logs {
		t.Fatal("validation applied candidate state before commit")
	}
	candidate, _, err := s.buildControlCandidate(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	candidate.Features["ui"] = false
	candidate.Models[0].Targets[0].Model = "owned-candidate"
	if !s.base.Features["ui"] || s.base.Models[0].Targets[0].Model == "owned-candidate" {
		t.Fatal("candidate aliases its immutable base")
	}
	bad := "not-a-level"
	snapshot.LoggingLevel = &bad
	if s.ValidateControlSnapshot(snapshot) == nil {
		t.Fatal("invalid complete candidate accepted")
	}
	if s.config.Load() != before || level.Level() != slog.LevelInfo || output.String() != logs {
		t.Fatal("failed validation had runtime effects")
	}
}

func TestControlReaderPublishesOnlyValidSnapshotsAndRetainsLastOnFailure(t *testing.T) {
	s, _ := adminFixture(t)
	s.base.Features["logging_management"] = true
	s.base.Storage.DatabaseURLEnv = "TEST_CONTROL_READER_DATABASE"
	t.Setenv("TEST_CONTROL_READER_DATABASE", "postgres://fixture@127.0.0.1/unused")
	var err error
	s.base.Logging, err = s.base.Logging.CaptureLevel("info")
	if err != nil {
		t.Fatal(err)
	}
	level, _ := loggingTestController(s)
	warn := "warn"
	reader := &controlReaderFixture{snapshot: controlrepo.Snapshot{Version: 1, LoggingLevel: &warn}}
	s.SetControlRepository(reader)
	if s.store != nil {
		t.Fatal("native reader unexpectedly installed PostgreSQL")
	}
	if err = s.RefreshControl(t.Context()); err != nil {
		t.Fatal(err)
	}
	accepted := s.config.Load()
	if level.Level() != slog.LevelWarn || s.version.Load() != 1 {
		t.Fatal("accepted snapshot not applied")
	}
	reader.failure = errors.New("controlled storage unavailable")
	if s.RefreshControl(t.Context()) == nil || s.config.Load() != accepted || s.version.Load() != 1 {
		t.Fatal("storage failure replaced last accepted state")
	}
	reader.failure = nil
	bad := "not-a-level"
	reader.snapshot = controlrepo.Snapshot{Version: 2, LoggingLevel: &bad}
	if s.RefreshControl(t.Context()) == nil || s.config.Load() != accepted || level.Level() != slog.LevelWarn {
		t.Fatal("corrupt snapshot replaced last valid state")
	}
	s.SetControlRepository(nil)
	if s.controlRepository() != nil {
		t.Fatal("missing persistence fabricated a repository")
	}
}

func TestControlCandidateOwnsNestedSnapshotOverrides(t *testing.T) {
	s, _ := adminFixture(t)
	s.base.Storage.DatabaseURLEnv = "TEST_CONTROL_OWNED_DATABASE"
	t.Setenv("TEST_CONTROL_OWNED_DATABASE", "postgres://fixture@127.0.0.1/unused")
	model := s.base.Models[0]
	model.Targets = append([]config.Target(nil), model.Targets...)
	snapshot := controlrepo.Snapshot{Models: map[string]config.Model{model.ID: model}}
	candidate, _, err := s.buildControlCandidate(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	candidate.Models[0].Targets[0].Model = "returned-owner"
	if snapshot.Models[model.ID].Targets[0].Model == "returned-owner" {
		t.Fatal("candidate aliases caller snapshot")
	}
	model.Targets[0].Model = "caller-owner"
	if candidate.Models[0].Targets[0].Model == "caller-owner" {
		t.Fatal("snapshot can mutate assembled candidate")
	}
}

func TestControlCostValidationDistinguishesNewEditsFromHistoricalFallback(t *testing.T) {
	s, _ := adminFixture(t)
	s.base.Storage.DatabaseURLEnv = "TEST_CONTROL_COST_DATABASE"
	t.Setenv("TEST_CONTROL_COST_DATABASE", "postgres://fixture@127.0.0.1/unused")
	policy := config.CostAdjustments{Discounts: map[string]float64{"global": -0.1}}
	after := controlrepo.Snapshot{CostAdjustments: &policy}
	if err := s.ValidateControlTransition(nil, after); err != nil {
		t.Fatal("historical cost tolerance changed", err)
	}
	if err := s.ValidateControlTransition(&controlrepo.Snapshot{}, after); err == nil {
		t.Fatal("new invalid financial policy accepted")
	}
	before := after
	if err := s.ValidateControlTransition(&before, after); err != nil {
		t.Fatal("unrelated mutation rejected historical fallback", err)
	}
}

func TestControlBootCandidateKeepsInstalledSecretPolicy(t *testing.T) {
	if os.Getenv("GATEWAY_CONTROL_BOOT_POLICY_CHILD") != "1" {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(ctx, executable, "-test.run=^TestControlBootCandidateKeepsInstalledSecretPolicy$")
		command.Env = append(os.Environ(), "GATEWAY_CONTROL_BOOT_POLICY_CHILD=1")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("isolated credential-policy regression failed: %v %s", err, output)
		}
		return
	}
	s, _ := adminFixture(t)
	s.base.Storage.DatabaseURLEnv = "TEST_CONTROL_BOOT_DATABASE"
	t.Setenv("TEST_CONTROL_BOOT_DATABASE", "postgres://fixture@127.0.0.1/unused")
	path := filepath.Join(t.TempDir(), "synthetic-secret")
	if err := os.WriteFile(path, []byte("synthetic-policy-marker"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_CONTROL_POLICY_PROBE", "")
	t.Setenv("TEST_CONTROL_POLICY_PROBE_FILE", path)
	boot, err := cloneConfig(s.base)
	if err != nil {
		t.Fatal(err)
	}
	boot.Features["secret_files"] = true
	if err = boot.Validate(); err != nil {
		t.Fatal(err)
	}
	if config.Secret("TEST_CONTROL_POLICY_PROBE") != "synthetic-policy-marker" {
		t.Fatal("owned boot credential policy not installed")
	}
	if err = s.ValidateControlSnapshot(controlrepo.Snapshot{BootSettings: &config.HTTPBootPolicy{}}); err != nil {
		t.Fatal(err)
	}
	if config.Secret("TEST_CONTROL_POLICY_PROBE") != "synthetic-policy-marker" {
		t.Fatal("boot-policy candidate changed installed credential resolver")
	}
}
