package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestPromptScopedBaseFenceAndIngressIntersectionPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	ctx := context.Background()
	if err := db.EnsureDeclaredTeams(ctx, []config.Key{{Team: "platform"}, {Team: "foreign"}}); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("synthetic scoped prompt token"))
	user, err := db.CreateConsoleUser(ctx, "Scoped reader", "team_viewer", []string{"platform", "foreign"}, digest[:], "test", "request")
	if err != nil {
		t.Fatal(err)
	}
	actor := store.WithAuditActor(ctx, user.ID)
	p := managedPrompt()
	fp, _ := config.PromptFingerprint(p)
	if _, err = db.SavePrompt(ctx, p, 0, store.PromptBase{Definition: &p, Fingerprint: fp, Declared: []store.PromptRef{{Team: p.Team, ID: p.ID}}}, "admin-request"); err != nil {
		t.Fatal(err)
	}
	state, v, err := db.ScopedPromptDetail(actor, p.ID, "", 1, []string{"platform"}, []config.PromptDefinition{p}, nil)
	if err != nil || state.Team != "platform" || v.Actor != "" || v.RequestID != "" {
		t.Fatalf("authorized=%+v %+v %v", state, v, err)
	}
	_, history, err := db.ScopedPromptVersions(actor, p.ID, "", []string{"platform"}, []config.PromptDefinition{p}, nil)
	if err != nil || len(history) != 1 || history[0].Actor != "" || history[0].RequestID != "" {
		t.Fatalf("history=%+v %v", history, err)
	}
	changed := p
	changed.Name = "Changed same owner"
	if _, _, err = db.ScopedPromptDetail(actor, p.ID, "", 1, []string{"platform"}, []config.PromptDefinition{changed}, nil); !errors.Is(err, store.ErrPromptNotFound) {
		t.Fatalf("stale same-owner visible: %v", err)
	}
	// The YAML now declares the ID for another team. A definition is the
	// base of its own team's prompt only: the stored prompt, made on the old
	// base, stays hidden until an administrator reconciles it, and the other
	// team sees its own bare definition, never the stored revisions.
	changed = p
	changed.Team = "foreign"
	for _, team := range []string{"platform", "foreign"} {
		inventory, e := db.ScopedPromptInventory(actor, []string{team}, []config.PromptDefinition{changed}, nil)
		if e != nil || len(inventory.States) != 0 || (team == "platform") != (len(inventory.YAML) == 0) || team == "foreign" && inventory.YAML[0].Team != "foreign" {
			t.Fatalf("owner mismatch resurrected %+v %v", inventory, e)
		}
		if _, _, e = db.ScopedPromptDetail(actor, p.ID, "", 1, []string{team}, []config.PromptDefinition{changed}, nil); !errors.Is(e, store.ErrPromptNotFound) {
			t.Fatalf("owner mismatch detail: %v", e)
		}
	}
	foreign := p
	foreign.ID = "foreign-base"
	foreign.Team = "foreign"
	inventory, err := db.ScopedPromptInventory(actor, []string{"platform"}, []config.PromptDefinition{foreign}, nil)
	if err != nil || len(inventory.YAML) != 0 {
		t.Fatalf("expanded beyond ingress %+v %v", inventory, err)
	}
	if _, err = db.ScopedPromptInventory(ctx, []string{"platform"}, nil, nil); !errors.Is(err, store.ErrTeamForbidden) {
		t.Fatalf("unnamed actor accepted: %v", err)
	}
}
