package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// source-of-truth and import-identities. The first prints the
// GitOps dry run (--plan) or applies a reviewed one (--apply <digest>), with
// the same checks as the API. The second is the one-off user and team
// import: --dry-run previews, --apply creates teams and invitations and
// prints each invitation token once.

var planDigest = lazyregexp.New(`^[0-9a-f]{64}$`)

func validSourceOfTruthArguments(args []string) bool {
	return len(args) == 2 && args[0] == "source-of-truth" && args[1] == "--plan" ||
		len(args) == 3 && args[0] == "source-of-truth" && args[1] == "--apply" && planDigest.MatchString(args[2])
}

func validImportIdentitiesArguments(args []string) bool {
	return len(args) == 4 && args[0] == "import-identities" && args[1] == "--file" && args[2] != "" && (args[3] == "--dry-run" || args[3] == "--apply")
}

// maintenanceServer opens the configured database without migrating and
// builds a gateway over it, refreshed once.
func maintenanceServer(ctx context.Context, name string, getenv func(string) string, stderr io.Writer) (*gateway.Server, func(), bool) {
	c, err := loadStartupConfig(getenv)
	if err != nil {
		fmt.Fprintln(stderr, name+": invalid configuration")
		return nil, nil, false
	}
	storage := c.Storage
	disabled := false
	storage.Database.AutoMigrate = &disabled
	database, err := store.OpenMaintenance(ctx, config.Secret(c.Storage.DatabaseURLEnv), storage)
	if err != nil {
		fmt.Fprintln(stderr, name+": database or schema unavailable")
		return nil, nil, false
	}
	srv := gateway.New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.SetStore(database, 0)
	if err := srv.RefreshControl(ctx); err != nil {
		database.Close()
		fmt.Fprintln(stderr, name+": control state unavailable")
		return nil, nil, false
	}
	return srv, database.Close, true
}

func sourceOfTruth(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	srv, closeDB, ok := maintenanceServer(ctx, "source-of-truth", getenv, stderr)
	if !ok {
		return 1
	}
	defer closeDB()
	ctx = store.WithAuditActor(ctx, "source-of-truth")
	if args[1] == "--plan" {
		plan, err := srv.PlanSourceOfTruth(ctx)
		if err != nil {
			fmt.Fprintln(stderr, "source-of-truth: plan unavailable")
			return 1
		}
		return printJSON(stdout, plan)
	}
	plan, version, err := srv.ApplySourceOfTruth(ctx, args[2], "cli-source-of-truth")
	if err != nil {
		fmt.Fprintln(stderr, "source-of-truth: nothing applied:", err)
		return 3
	}
	return printJSON(stdout, map[string]any{"version": version, "plan": plan})
}

func importIdentities(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	data, err := os.ReadFile(args[2]) // #nosec G703 -- operator-supplied path of a local CLI, not a request input
	if err != nil || len(data) > 4<<20 {
		fmt.Fprintln(stderr, "import-identities: cannot read the file (at most 4 MiB)")
		return 1
	}
	if _, err := gateway.ParseIdentityImport(data); err != nil {
		fmt.Fprintln(stderr, "import-identities:", err)
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	srv, closeDB, ok := maintenanceServer(ctx, "import-identities", getenv, stderr)
	if !ok {
		return 1
	}
	defer closeDB()
	rows, err := srv.ImportIdentities(ctx, data, args[3] == "--apply", "cli-import-identities")
	if err != nil {
		printJSON(stdout, map[string]any{"rows": rows})
		fmt.Fprintln(stderr, "import-identities: stopped:", err)
		return 3
	}
	return printJSON(stdout, map[string]any{"rows": rows})
}

func printJSON(stdout io.Writer, v any) int {
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if encoder.Encode(v) != nil {
		return 1
	}
	return 0
}
